package gateway

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"

	"github.com/accuknox/agentz/internal/authorization"
	"github.com/accuknox/agentz/internal/gateway/apiutil"
	gatewaydb "github.com/accuknox/agentz/internal/gateway/db"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	"github.com/accuknox/agentz/internal/gateway/workflow"
	"github.com/accuknox/agentz/internal/link"
	"github.com/accuknox/agentz/internal/runtime/configuration"
	pb "github.com/accuknox/agentz/internal/runtime/runtimepb"
	inputworkflow "github.com/accuknox/agentz/internal/workflow"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

const (
	scheduleConfiguration = "WorkflowSchedule"

	restrictionPause  = "suspend"
	restrictionDelete = "delete"

	scheduleListTimeout  = 3 * time.Second
	scheduleWriteTimeout = 20 * time.Second
	restrictionTimeout   = 8 * time.Second
	restrictionRetry     = 15 * time.Second
)

var errRestrictionPending = errors.New("the cluster has not finished applying a schedule change")

func scheduleNotFound(name string) *apiutil.APIError {
	return apiutil.NotFound("workflow schedule not found", fmt.Errorf("workflow schedule %q not found", name))
}

func scheduleCreating() *apiutil.APIError {
	return apiutil.Conflict("This schedule is still being created. Try again shortly", errBadRequest)
}

// scheduleAccess authorizes work on an agent's schedules on a customer cluster.
// Changes an agent makes itself are attributed to that agent.
func (s *Service) scheduleAccess(ctx context.Context, agent string) (resourceAccess, *apiutil.APIError) {
	access, apiErr := s.resolveAgentAccess(ctx, agent, authorization.OperationUseSharedAgent)
	if apiErr == nil && access.userID == "" {
		auth, _ := requestAuthState(ctx)
		access.userID = auth.actorID
	}
	return access, apiErr
}

func (s *Service) scheduleClient(a resourceAccess) (pb.WorkflowSchedulesClient, error) {
	conn, err := s.clusterConn(a.installationID)
	if err != nil {
		return nil, err
	}
	return pb.NewWorkflowSchedulesClient(conn), nil
}

func decodeSchedule(item *pb.ScheduleRecord) (*agentzv1alpha1.WorkflowSchedule, error) {
	obj := &agentzv1alpha1.WorkflowSchedule{}
	if err := decodeConfiguration(item, "", &obj.ObjectMeta, &obj.Spec, &obj.Status); err != nil {
		return nil, fmt.Errorf("decode schedule %s: %w", item.Name, err)
	}
	return obj, nil
}

// scheduleSummary is all the control plane keeps of a schedule. Its inputs stay
// on the cluster.
func scheduleSummary(obj *agentzv1alpha1.WorkflowSchedule) ([]byte, error) {
	summary := agentzv1alpha1.WorkflowSchedule{
		ObjectMeta: metav1.ObjectMeta{Name: obj.Name, CreationTimestamp: obj.CreationTimestamp},
		Spec:       obj.Spec,
		Status: agentzv1alpha1.WorkflowScheduleStatus{
			LastScheduledAt: obj.Status.LastScheduledAt,
		},
	}
	summary.Spec.Inputs.Raw = nil
	return json.Marshal(summary)
}

// placedSchedule is a schedule on a customer cluster. live is nil while the
// cluster cannot confirm it, and then the row's summary stands in.
type placedSchedule struct {
	row          gatewaydb.WorkflowSchedule
	change       string
	changeSince  time.Time
	live         *agentzv1alpha1.WorkflowSchedule
	unreachable  bool
	lastObserved *agentzv1alpha1.WorkflowSchedule
}

func (p placedSchedule) object() *agentzv1alpha1.WorkflowSchedule {
	if p.live != nil {
		return p.live
	}
	return p.lastObserved
}

func (p placedSchedule) view() (gatewayapi.WorkflowSchedule, error) {
	view, err := workflow.ScheduleView(p.object())
	if err != nil {
		return view, err
	}
	if p.live != nil {
		view.Revision = new(configuration.Revision(p.live))
	}
	if p.unreachable && p.row.KubernetesUid != "" {
		view.ObservedAt = &p.row.ObservedAt
	}
	switch {
	case p.row.Restriction != "":
		view.PendingChange = &gatewayapi.WorkflowSchedulePendingChange{
			Action:      gatewayapi.WorkflowSchedulePendingChangeAction(p.row.Restriction),
			RequestedAt: p.row.RestrictedAt.Time,
		}
	case p.change != "":
		view.PendingChange = &gatewayapi.WorkflowSchedulePendingChange{
			Action:      gatewayapi.WorkflowSchedulePendingChangeAction(p.change),
			RequestedAt: p.changeSince,
		}
		if p.change == "create" {
			view.NextRunAt = nil
		}
	}
	return view, nil
}

// placedSchedules returns the schedules of a workspace's agents, live where the
// cluster answers.
func (s *Service) placedSchedules(ctx context.Context, a resourceAccess, agents ...string) ([]placedSchedule, error) {
	rows, err := s.db.queries.GatewayListWorkflowSchedules(ctx, gatewaydb.GatewayListWorkflowSchedulesParams{
		WorkspaceID: a.workspaceID,
		AgentNames:  agents,
	})
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	readAt := time.Now()
	live, liveErr := s.readPlacedSchedules(ctx, a)
	if liveErr != nil {
		slog.DebugContext(ctx, "read schedules on cluster", "workspace", a.workspaceID, "err", liveErr)
	}
	observed := gatewaydb.GatewayObserveWorkflowSchedulesParams{
		WorkspaceID: a.workspaceID,
		ObservedAt:  readAt,
	}
	var gone []uuid.UUID
	schedules := make([]placedSchedule, 0, len(rows))
	for _, row := range rows {
		item := placedSchedule{
			row:         row.WorkflowSchedule,
			change:      row.PendingAction,
			changeSince: cmp.Or(row.PendingSince.Time, row.WorkflowSchedule.ObservedAt),
			live:        live[row.WorkflowSchedule.KubernetesUid],
			unreachable: liveErr != nil,
		}
		// The rows were read first, so a confirmed schedule missing from the
		// cluster was deleted there.
		confirmed := item.row.KubernetesUid != "" && item.change != "create" && item.row.Restriction == ""
		if liveErr == nil && item.live == nil && confirmed {
			gone = append(gone, item.row.ID)
			continue
		}
		if item.live != nil {
			summary, err := scheduleSummary(item.live)
			if err != nil {
				return nil, err
			}
			observed.Uids = append(observed.Uids, item.row.KubernetesUid)
			observed.Observations = append(observed.Observations, string(summary))
		} else {
			item.lastObserved = &agentzv1alpha1.WorkflowSchedule{}
			if err := json.Unmarshal(item.row.Observation, item.lastObserved); err != nil {
				return nil, fmt.Errorf("decode summary of schedule %q: %w", item.row.Name, err)
			}
		}
		schedules = append(schedules, item)
	}
	if len(gone) > 0 {
		if err := s.db.queries.GatewayFinishScheduleDeletion(ctx, gone); err != nil {
			return nil, err
		}
	}
	if len(observed.Uids) > 0 {
		if err := s.db.queries.GatewayObserveWorkflowSchedules(ctx, observed); err != nil {
			slog.WarnContext(ctx, "keep schedule summaries", "workspace", a.workspaceID, "err", err)
		}
	}
	return schedules, nil
}

func (s *Service) readPlacedSchedules(ctx context.Context, a resourceAccess) (map[string]*agentzv1alpha1.WorkflowSchedule, error) {
	client, err := s.scheduleClient(a)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, scheduleListTimeout)
	defer cancel()
	schedules := map[string]*agentzv1alpha1.WorkflowSchedule{}
	req := &pb.ListSchedulesRequest{Scope: a.configurationScope()}
	for {
		page, err := client.List(ctx, req)
		if err != nil {
			return nil, err
		}
		for _, item := range page.Items {
			obj, err := decodeSchedule(item)
			if err != nil {
				return nil, err
			}
			schedules[item.Uid] = obj
		}
		if page.NextPageToken == "" {
			return schedules, nil
		}
		if page.NextPageToken == req.PageToken {
			return nil, status.Error(codes.Unavailable, "Schedule list did not advance")
		}
		req.PageToken = page.NextPageToken
	}
}

// placedSchedule finds one schedule the caller can see.
func (s *Service) placedSchedule(ctx context.Context, a resourceAccess, agent, workflowName, name string) (placedSchedule, *apiutil.APIError) {
	schedules, err := s.placedSchedules(ctx, a, agent)
	if err != nil {
		return placedSchedule{}, apiutil.RequestFailed(err)
	}
	i := slices.IndexFunc(schedules, func(item placedSchedule) bool {
		return item.row.Name == name && item.row.WorkflowName == workflowName
	})
	if i < 0 {
		return placedSchedule{}, scheduleNotFound(name)
	}
	if delivery := schedules[i].object().Spec.Delivery; delivery != nil {
		if err := s.authorizeWorkflowDelivery(ctx, a, agent, delivery); errors.Is(err, pgx.ErrNoRows) {
			return placedSchedule{}, scheduleNotFound(name)
		} else if err != nil {
			return placedSchedule{}, apiutil.RequestFailed(err)
		}
	}
	return schedules[i], nil
}

func (s *Service) createPlacedSchedule(ctx context.Context, a resourceAccess, agent, workflowName string, req gatewayapi.CreateWorkflowScheduleRequest, key *uuid.UUID) (gatewayapi.WorkflowSchedule, *apiutil.APIError) {
	settings := workflow.ScheduleSettings(req)
	planned := &agentzv1alpha1.WorkflowSchedule{
		ObjectMeta: metav1.ObjectMeta{Name: req.Name, CreationTimestamp: metav1.Now()},
		Spec:       inputworkflow.NewScheduleSpec(agent, workflowName, nil),
	}
	if err := inputworkflow.EditSchedule(planned, settings, time.Now()); err != nil {
		return gatewayapi.WorkflowSchedule{}, apiutil.RequestFailed(err)
	}
	// A schedule removed on its cluster holds its name until a read notices.
	holder, err := s.db.queries.GatewayLockWorkflowScheduleName(ctx, gatewaydb.GatewayLockWorkflowScheduleNameParams{
		WorkspaceID: a.workspaceID,
		Name:        req.Name,
	})
	if err == nil {
		_, err = s.placedSchedules(ctx, a, holder.AgentName)
	}
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return gatewayapi.WorkflowSchedule{}, apiutil.RequestFailed(err)
	}
	return s.savePlacedSchedule(ctx, a, scheduleEdit{
		agent:       agent,
		workflow:    workflowName,
		name:        req.Name,
		settings:    settings,
		delivery:    req.Delivery,
		key:         key,
		planned:     planned,
		checkInputs: true,
	})
}

// scheduleEdit creates a schedule when planned is set, and edits revision
// otherwise.
type scheduleEdit struct {
	agent, workflow, name string
	settings              gatewayapi.UpdateWorkflowScheduleRequest
	delivery              *gatewayapi.WorkflowDelivery
	key                   *uuid.UUID
	revision              string
	planned               *agentzv1alpha1.WorkflowSchedule
	checkInputs           bool
}

func (s *Service) savePlacedSchedule(ctx context.Context, a resourceAccess, edit scheduleEdit) (gatewayapi.WorkflowSchedule, *apiutil.APIError) {
	var none gatewayapi.WorkflowSchedule
	if apiErr := s.configurationReady(ctx, a); apiErr != nil {
		return none, apiErr
	}
	ref, apiErr := s.agentRef(ctx, a, edit.agent)
	if apiErr != nil {
		return none, apiErr
	}
	settings, err := json.Marshal(edit.settings)
	if err != nil {
		return none, apiutil.RequestFailed(err)
	}
	write := &pb.ScheduleWrite{
		Agent:        ref,
		WorkflowName: edit.workflow,
		SettingsJson: settings,
	}
	change, fresh, apiErr := s.reserveSchedule(ctx, a, edit, write)
	if apiErr != nil {
		return none, apiErr
	}
	client, err := s.scheduleClient(a)
	if err != nil {
		return none, configurationError(err)
	}
	ctx, cancel := context.WithTimeout(ctx, scheduleWriteTimeout)
	defer cancel()
	change, item, apiErr := submitConfiguration(ctx, s, a, change, fresh, configurationWriter[*pb.ScheduleRecord]{
		stage: func(ctx context.Context, change *pb.ConfigurationChange) (*pb.ScheduleRecord, error) {
			write.Change = change
			return s.stageSchedule(ctx, client, write)
		},
		save:    withChange(write, &write.Change, remoteCall(client.Save)),
		resolve: remoteCall(client.Resolve),
	})
	if apiErr != nil {
		s.dropRejectedSchedule(ctx, a, change)
		return none, apiErr
	}
	return s.savedSchedule(ctx, a, change, item)
}

// stageSchedule records the schedule's UID as soon as it exists, so a result or
// a deletion can always find it.
func (s *Service) stageSchedule(ctx context.Context, client pb.WorkflowSchedulesClient, write *pb.ScheduleWrite) (*pb.ScheduleRecord, error) {
	item, err := client.Stage(ctx, write)
	if err != nil {
		return nil, err
	}
	id, err := uuid.Parse(write.Change.ResourceId)
	if err != nil {
		return nil, err
	}
	bound, err := s.db.queries.GatewayBindWorkflowSchedule(
		ctx, gatewaydb.GatewayBindWorkflowScheduleParams{ID: id, KubernetesUid: item.Uid},
	)
	if err == nil && bound == 0 {
		// Deletion overtook Stage. If the worker is unreachable its controller
		// will collect the abandoned reservation.
		_, cleanupErr := client.Restrict(ctx, &pb.ScheduleRestriction{
			Scope:      write.Change.Scope,
			Name:       write.Change.Name,
			ResourceId: write.Change.ResourceId,
			Uid:        item.Uid,
			Action:     pb.ScheduleRestriction_DELETE,
			Sequence:   1,
		})
		if cleanupErr != nil {
			slog.WarnContext(ctx, "remove abandoned schedule", "schedule", write.Change.Name, "err", cleanupErr)
		}
		err = status.Error(codes.Aborted, "The schedule was deleted while it was being created")
	}
	return item, err
}

// reserveSchedule serializes a schedule's edits with each other and with the
// publication of its workflow, without holding a lock during the cluster call.
func (s *Service) reserveSchedule(ctx context.Context, a resourceAccess, edit scheduleEdit, write *pb.ScheduleWrite) (gatewaydb.ConfigurationChange, bool, *apiutil.APIError) {
	var change gatewaydb.ConfigurationChange
	var fresh bool
	delivery, release, err := s.workflowDelivery(ctx, edit.agent, edit.delivery)
	if err != nil {
		return change, false, mapGatewayStoreError("bind conversation", err)
	}
	defer release()
	if delivery != nil {
		if write.DeliveryJson, err = json.Marshal(delivery); err != nil {
			return change, false, apiutil.RequestFailed(err)
		}
	}
	id := ptr.Deref(edit.key, uuid.New())
	action := "edit"
	if edit.planned != nil {
		action = "create"
	}
	err = pgx.BeginFunc(ctx, s.db.pool, func(tx pgx.Tx) error {
		q := gatewaydb.New(tx)
		if _, err := workflow.LockDefinitions(ctx, tx, a.namespace, edit.agent, []string{edit.workflow}); err != nil {
			return workflow.MapMutationError(err)
		}
		row, err := q.GatewayLockWorkflowScheduleName(ctx, gatewaydb.GatewayLockWorkflowScheduleNameParams{
			WorkspaceID: a.workspaceID,
			Name:        edit.name,
		})
		missing := errors.Is(err, pgx.ErrNoRows)
		if err != nil && !missing {
			return err
		}
		var apiErr *apiutil.APIError
		change, fresh, apiErr = reserveConfiguration(ctx, q, a, scheduleConfiguration, edit.name, action, id, edit.revision, write)
		if apiErr != nil {
			return apiErr
		}
		if !fresh {
			return nil
		}
		switch {
		case edit.planned != nil && !missing:
			return apiutil.Conflict("A schedule with this name already exists, or is still being deleted", errBadRequest)
		case edit.planned == nil && (missing || row.ID.String() != change.ResourceID):
			return scheduleNotFound(edit.name)
		case row.Restriction != "":
			return apiutil.Conflict(
				"This schedule is waiting for the cluster to pause or delete it. Try again once that is done",
				errBadRequest,
			)
		}
		publishing, err := q.GatewayWorkflowPublicationPending(ctx, gatewaydb.GatewayWorkflowPublicationPendingParams{
			OrganizationID: a.organizationID,
			InstallationID: a.installationID,
			WorkspaceID:    a.workspaceID,
			Name:           agentzv1alpha1.WorkflowDefinitionName(edit.agent, edit.workflow),
		})
		if err != nil {
			return err
		}
		if publishing {
			return apiutil.Conflict("This workflow is still being published. Try again once that is done", errBadRequest)
		}
		if edit.checkInputs {
			fields, err := workflow.ValidateScheduleInputs(ctx, tx, a.namespace, edit.agent, edit.workflow, edit.settings.Inputs)
			if err != nil {
				return err
			}
			if len(fields) > 0 {
				return invalidRequest(fields...)
			}
		}
		if edit.planned == nil {
			return nil
		}
		edit.planned.Spec.Delivery = delivery
		return addWorkflowSchedule(ctx, q, a, edit.planned, change.ResourceID)
	})
	if err != nil {
		return change, false, mapGatewayStoreError("save schedule", err)
	}
	return change, fresh, nil
}

func addWorkflowSchedule(ctx context.Context, q *gatewaydb.Queries, a resourceAccess, planned *agentzv1alpha1.WorkflowSchedule, resourceID string) error {
	summary, err := scheduleSummary(planned)
	if err != nil {
		return err
	}
	id, err := uuid.Parse(resourceID)
	if err != nil {
		return err
	}
	installation, err := uuid.Parse(a.installationID)
	if err != nil {
		return err
	}
	return q.GatewayAddWorkflowSchedule(ctx, gatewaydb.GatewayAddWorkflowScheduleParams{
		ID:             id,
		OrganizationID: a.organizationID,
		WorkspaceID:    a.workspaceID,
		InstallationID: installation,
		AgentName:      planned.Spec.AgentName,
		WorkflowName:   planned.Spec.WorkflowName,
		Name:           planned.Name,
		Observation:    summary,
	})
}

// savedSchedule records a decision the cluster has confirmed.
func (s *Service) savedSchedule(ctx context.Context, a resourceAccess, change gatewaydb.ConfigurationChange, item *pb.ScheduleRecord) (gatewayapi.WorkflowSchedule, *apiutil.APIError) {
	var none gatewayapi.WorkflowSchedule
	obj, err := decodeSchedule(item)
	if err != nil {
		return none, apiutil.RequestFailed(err)
	}
	apiErr := s.completeConfiguration(ctx, change, "saved", configuration.Revision(obj))
	if apiErr != nil {
		return none, apiErr
	}
	if err := s.observeSchedule(ctx, a, obj); err != nil {
		return none, apiutil.RequestFailed(err)
	}
	if obj.Spec.Delivery != nil {
		// The conversation may have been deleted after the reservation released it.
		err := s.authorizeWorkflowDelivery(ctx, a, obj.Spec.AgentName, obj.Spec.Delivery)
		if errors.Is(err, pgx.ErrNoRows) {
			_, apiErr := s.restrictSchedule(ctx, a, change.Name, change.ResourceID, restrictionDelete)
			if apiErr != nil {
				return none, apiErr
			}
			return none, apiutil.Conflict("This schedule's conversation was deleted, so the schedule was deleted too", err)
		}
		if err != nil {
			return none, apiutil.RequestFailed(err)
		}
	}
	view, err := workflow.ScheduleView(obj)
	if err != nil {
		return none, apiutil.RequestFailed(err)
	}
	view.Revision = new(configuration.Revision(obj))
	return view, nil
}

func (s *Service) observeSchedule(ctx context.Context, a resourceAccess, obj *agentzv1alpha1.WorkflowSchedule) error {
	summary, err := scheduleSummary(obj)
	if err != nil {
		return err
	}
	return s.db.queries.GatewayObserveWorkflowSchedules(ctx, gatewaydb.GatewayObserveWorkflowSchedulesParams{
		WorkspaceID:  a.workspaceID,
		Uids:         []string{string(obj.UID)},
		Observations: []string{string(summary)},
		ObservedAt:   time.Now(),
	})
}

// dropRejectedSchedule removes what is left of a creation the cluster refused,
// which frees its name.
func (s *Service) dropRejectedSchedule(ctx context.Context, a resourceAccess, change gatewaydb.ConfigurationChange) {
	if change.Action != "create" {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), restrictionTimeout)
	defer cancel()
	current, err := s.db.queries.ConfigurationAttempt(ctx, change.OperationID)
	if err != nil {
		slog.WarnContext(ctx, "read refused schedule", "schedule", change.Name, "err", err)
		return
	}
	if current.Outcome != "rejected" {
		return
	}
	_, apiErr := s.restrictSchedule(ctx, a, change.Name, change.ResourceID, restrictionDelete)
	if apiErr != nil && apiErr.Status != http.StatusNotFound {
		slog.WarnContext(ctx, "remove refused schedule", "schedule", change.Name, "err", apiErr)
	}
}

// repairSchedule settles a write whose response was lost.
func (s *Service) repairSchedule(ctx context.Context, a resourceAccess, change gatewaydb.ConfigurationChange) *apiutil.APIError {
	if change.Uid == "" {
		// Binding and abandonment contend on the same pending, unbound row.
		if apiErr := s.completeConfiguration(ctx, change, "rejected", ""); apiErr != nil {
			return apiErr
		}
		s.dropRejectedSchedule(ctx, a, change)
		return nil
	}
	client, err := s.scheduleClient(a)
	if err != nil {
		return configurationError(err)
	}
	item, err := client.Resolve(ctx, configurationChange(a, change))
	if err != nil {
		failure := s.failedConfiguration(ctx, change, err)
		s.dropRejectedSchedule(ctx, a, change)
		return failure
	}
	_, apiErr := s.savedSchedule(ctx, a, change, item)
	return apiErr
}

// restrictSchedule records a pause or deletion, then tries to apply it. It
// reports whether the cluster has confirmed it. One that has not is retried,
// and comes before any new work for the agent.
func (s *Service) restrictSchedule(ctx context.Context, a resourceAccess, name, id, restriction string) (bool, *apiutil.APIError) {
	var row gatewaydb.WorkflowSchedule
	err := pgx.BeginFunc(ctx, s.db.pool, func(tx pgx.Tx) error {
		q := gatewaydb.New(tx)
		var err error
		row, err = q.GatewayLockWorkflowScheduleName(ctx, gatewaydb.GatewayLockWorkflowScheduleNameParams{
			WorkspaceID: a.workspaceID,
			Name:        name,
		})
		if errors.Is(err, pgx.ErrNoRows) || err == nil && row.ID.String() != id {
			return scheduleNotFound(name)
		}
		if err != nil {
			return err
		}
		if row.Restriction == restriction {
			return nil
		}
		if row.Restriction == restrictionDelete {
			return apiutil.Conflict("This schedule is being deleted", errBadRequest)
		}
		if restriction == restrictionPause && row.KubernetesUid == "" {
			return scheduleCreating()
		}
		row, err = q.GatewayRestrictWorkflowSchedule(ctx, gatewaydb.GatewayRestrictWorkflowScheduleParams{
			ID:           row.ID,
			Restriction:  restriction,
			RestrictedBy: a.userID,
		})
		if err != nil {
			return err
		}
		if restriction == restrictionDelete {
			err := q.GatewayRejectScheduleChanges(ctx, gatewaydb.GatewayRejectScheduleChangesParams{
				OrganizationID: a.organizationID,
				WorkspaceID:    a.workspaceID,
				Names:          []string{name},
			})
			if err != nil {
				return err
			}
		}
		return s.enqueueScheduleRestrictions(ctx, tx, a, row.AgentName)
	})
	if err != nil {
		return false, mapGatewayStoreError("restrict schedule", err)
	}
	if err := s.applyScheduleRestriction(ctx, a, row); err != nil {
		slog.InfoContext(ctx, "schedule change waits for the cluster", "workspace", a.workspaceID, "schedule", name, "err", err)
		return false, nil
	}
	return true, nil
}

// deleteWorkflowSchedules records the deletion of every schedule of a workflow,
// or of an agent when workflowName is empty.
func (s *Service) deleteWorkflowSchedules(ctx context.Context, tx pgx.Tx, a resourceAccess, agent, workflowName string) error {
	if a.installationID == "" {
		return nil
	}
	q := gatewaydb.New(tx)
	names, err := q.GatewayRestrictWorkflowSchedules(ctx, gatewaydb.GatewayRestrictWorkflowSchedulesParams{
		WorkspaceID:  a.workspaceID,
		AgentName:    agent,
		WorkflowName: workflowName,
		RestrictedBy: a.userID,
	})
	if err != nil || len(names) == 0 {
		return err
	}
	err = q.GatewayRejectScheduleChanges(ctx, gatewaydb.GatewayRejectScheduleChangesParams{
		OrganizationID: a.organizationID,
		WorkspaceID:    a.workspaceID,
		Names:          names,
	})
	if err != nil {
		return err
	}
	return s.enqueueScheduleRestrictions(ctx, tx, a, agent)
}

func (s *Service) applyScheduleRestriction(ctx context.Context, a resourceAccess, row gatewaydb.WorkflowSchedule) error {
	client, err := s.scheduleClient(a)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, restrictionTimeout)
	defer cancel()
	a.userID = row.RestrictedBy
	action := pb.ScheduleRestriction_SUSPEND
	if row.Restriction == restrictionDelete {
		action = pb.ScheduleRestriction_DELETE
	}
	applied, err := client.Restrict(ctx, &pb.ScheduleRestriction{
		Scope:      a.configurationScope(),
		Name:       row.Name,
		ResourceId: row.ID.String(),
		Uid:        row.KubernetesUid,
		Action:     action,
		Sequence:   row.RestrictionSequence,
	})
	gone := status.Code(err) == codes.NotFound && !link.Undelivered(err)
	if err != nil && !gone {
		return err
	}
	if gone || row.Restriction == restrictionDelete && applied.Complete {
		return s.db.queries.GatewayFinishScheduleDeletion(ctx, []uuid.UUID{row.ID})
	}
	if !applied.Complete {
		return errRestrictionPending
	}
	obj, err := decodeSchedule(applied.Schedule)
	if err != nil {
		return err
	}
	summary, err := scheduleSummary(obj)
	if err != nil {
		return err
	}
	return s.db.queries.GatewayFinishScheduleSuspension(ctx, gatewaydb.GatewayFinishScheduleSuspensionParams{
		ID:          row.ID,
		Sequence:    row.RestrictionSequence,
		Observation: summary,
	})
}

// applyScheduleRestrictions applies the pauses and deletions an agent's cluster
// has not confirmed. Call it before sending the agent new work, and send none if
// it fails.
func (s *Service) applyScheduleRestrictions(ctx context.Context, a resourceAccess, agent string) error {
	if a.installationID == "" {
		return nil
	}
	rows, err := s.db.queries.GatewayPendingScheduleRestrictions(ctx, gatewaydb.GatewayPendingScheduleRestrictionsParams{
		WorkspaceID: a.workspaceID,
		AgentName:   agent,
	})
	if err != nil {
		return err
	}
	for _, row := range rows {
		if err := s.applyScheduleRestriction(ctx, a, row); err != nil {
			return fmt.Errorf("apply change to schedule %q: %w", row.Name, err)
		}
	}
	return nil
}

type scheduleRestrictionArgs struct {
	InstallationID uuid.UUID `json:"installation_id"`
	OrganizationID string    `json:"organization_id"`
	WorkspaceID    string    `json:"workspace_id"`
	AgentName      string    `json:"agent_name"`
}

// Kind identifies the delivery of pauses and deletions made while a cluster was
// unavailable.
func (scheduleRestrictionArgs) Kind() string { return "schedule_restriction" }

func (s *Service) enqueueScheduleRestrictions(ctx context.Context, tx pgx.Tx, a resourceAccess, agent string) error {
	installation, err := uuid.Parse(a.installationID)
	if err != nil {
		return err
	}
	_, err = s.cleanup.InsertTx(ctx, tx, scheduleRestrictionArgs{
		InstallationID: installation,
		OrganizationID: a.organizationID,
		WorkspaceID:    a.workspaceID,
		AgentName:      agent,
	}, &river.InsertOpts{
		Queue:       clusterQueue,
		ScheduledAt: time.Now().Add(restrictionTimeout),
	})
	return err
}

func (s *Service) deliverScheduleRestrictions(ctx context.Context, job *river.Job[scheduleRestrictionArgs]) error {
	workspace, err := s.db.queries.GatewayGetWorkspace(ctx, gatewaydb.GatewayGetWorkspaceParams{
		ID:             job.Args.WorkspaceID,
		OrganizationID: job.Args.OrganizationID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	err = s.applyScheduleRestrictions(ctx, placedAgentAccess(workspace), job.Args.AgentName)
	if err == nil {
		return nil
	}
	if link.Undelivered(err) {
		return river.JobSnooze(clusterWait)
	}
	slog.WarnContext(ctx, "apply schedule changes", "workspace", job.Args.WorkspaceID, "agent", job.Args.AgentName, "err", err)
	return river.JobSnooze(restrictionRetry)
}

// nextPlacedRuns is workflow.NextRuns for a workspace on a customer cluster.
func (s *Service) nextPlacedRuns(ctx context.Context, a resourceAccess, destinations map[string]map[string]int64) (map[workflow.Key]*time.Time, error) {
	agents := make([]string, 0, len(destinations))
	for name := range destinations {
		agents = append(agents, name)
	}
	schedules, err := s.placedSchedules(ctx, a, agents...)
	if err != nil {
		return nil, err
	}
	objects := make([]agentzv1alpha1.WorkflowSchedule, 0, len(schedules))
	for _, item := range schedules {
		if item.change != "create" {
			objects = append(objects, *item.object())
		}
	}
	return workflow.SoonestRuns(objects, destinations, time.Now()), nil
}
