package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"google.golang.org/grpc"
	"google.golang.org/grpc/status"
	"k8s.io/utils/ptr"

	"github.com/accuknox/agentz/internal/gateway/apiutil"
	gatewaydb "github.com/accuknox/agentz/internal/gateway/db"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	workflowstore "github.com/accuknox/agentz/internal/gateway/workflow"
	workflowdb "github.com/accuknox/agentz/internal/gateway/workflow/db"
	"github.com/accuknox/agentz/internal/link"
	"github.com/accuknox/agentz/internal/runtime"
	"github.com/accuknox/agentz/internal/runtime/configuration"
	pb "github.com/accuknox/agentz/internal/runtime/runtimepb"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

const (
	workflowConfiguration = "WorkflowDefinition"

	// maxWorkflowMessage leaves room for the rest of one message to a cluster.
	maxWorkflowMessage = link.MaxMessage - 32<<10

	workflowCallTimeout  = 15 * time.Second
	workflowDeleteWait   = 8 * time.Second
	workflowDeletePoll   = 500 * time.Millisecond
	workflowRepairBudget = 3 * time.Second
)

func init() {
	configurationRepairs[workflowConfiguration] = (*Service).repairWorkflow
}

func (s *Service) workflowClient(a resourceAccess) (pb.WorkflowsClient, error) {
	conn, err := s.clusterConn(a.installationID)
	if err != nil {
		return nil, err
	}
	return pb.NewWorkflowsClient(conn), nil
}

// workflowError explains a call a cluster refused.
func workflowError(err error) *apiutil.APIError {
	if fields := runtime.WorkflowFields(err); len(fields) > 0 {
		message := status.Convert(err).Message()
		if strings.HasPrefix(fields[0].Field, "schedules.") {
			return apiutil.NewError(http.StatusConflict, "workflow_schedule_inputs_incompatible", message, err, fields...)
		}
		return apiutil.BadRequest(message, err, fields...)
	}
	return configurationError(err)
}

func workflowPublications(ctx context.Context, q gatewaydb.Querier, a resourceAccess, agents []string, name string) (map[workflowstore.Key]gatewaydb.GatewayListWorkflowPublicationsRow, error) {
	rows, err := q.GatewayListWorkflowPublications(ctx, gatewaydb.GatewayListWorkflowPublicationsParams{
		TenantNamespace: a.namespace,
		AgentNames:      agents,
		WorkflowName:    name,
	})
	if err != nil {
		return nil, fmt.Errorf("list workflow publications: %w", err)
	}
	publications := make(map[workflowstore.Key]gatewaydb.GatewayListWorkflowPublicationsRow, len(rows))
	for _, row := range rows {
		publications[workflowstore.Key{AgentName: row.AgentName, WorkflowName: row.WorkflowName}] = row
	}
	return publications, nil
}

func publicationView(row gatewaydb.GatewayListWorkflowPublicationsRow, actors map[string]gatewayapi.ResourceActor) *gatewayapi.WorkflowPublication {
	view := &gatewayapi.WorkflowPublication{}
	if row.ActiveID.Valid {
		view.ActiveRevision = new(uuid.UUID(row.ActiveID.Bytes))
		view.PublishedAt = &row.ActiveAt.Time
	}
	if row.Outcome != "pending" && row.Outcome != "rejected" {
		return view
	}
	change := &gatewayapi.WorkflowChange{
		Revision: row.OperationID,
		Action:   gatewayapi.WorkflowChangePublish,
		State:    gatewayapi.WorkflowChangeState(row.Outcome),
		Actor:    actors[row.ActorID],
		At:       row.ConfirmedAt,
	}
	if row.Action == "delete" {
		change.Action = gatewayapi.WorkflowChangeDelete
	}
	view.Change = change
	return view
}

// attachPublications adds how each workflow was published, and the ones whose
// first revision is not active yet.
func (s *Service) attachPublications(ctx context.Context, a resourceAccess, agents []string, saved []gatewayapi.WorkspaceWorkflow) ([]gatewayapi.WorkspaceWorkflow, error) {
	publications, err := workflowPublications(ctx, s.db.queries, a, agents, "")
	if err != nil {
		return nil, err
	}
	users := make([]string, 0, len(publications))
	for _, row := range publications {
		users = append(users, row.ActorID)
	}
	actors, err := s.resourceActors(ctx, users...)
	if err != nil {
		return nil, err
	}
	for i := range saved {
		key := workflowstore.Key{
			AgentName:    saved[i].AgentName,
			WorkflowName: saved[i].Workflow.WorkflowName,
		}
		if row, ok := publications[key]; ok {
			saved[i].Workflow.Publication = publicationView(row, actors)
			delete(publications, key)
		}
	}
	for key, row := range publications {
		saved = append(saved, gatewayapi.WorkspaceWorkflow{
			AgentName: key.AgentName,
			Workflow: gatewayapi.WorkflowSummary{
				WorkflowName: key.WorkflowName,
				Title:        row.Title,
				Summary:      row.Summary,
				UpdatedAt:    row.ConfirmedAt,
				Publication:  publicationView(row, actors),
			},
		})
	}
	slices.SortStableFunc(saved, func(x, y gatewayapi.WorkspaceWorkflow) int {
		return y.Workflow.UpdatedAt.Compare(x.Workflow.UpdatedAt)
	})
	return saved, nil
}

// placedWorkflow reads the active revision, or the first one while its cluster
// has not confirmed it.
func (s *Service) placedWorkflow(ctx context.Context, a resourceAccess, agent, name string) (gatewayapi.Workflow, *apiutil.APIError) {
	view, err := workflowstore.Get(ctx, s.db.pool, a.namespace, agent, name)
	missing := errors.Is(err, workflowstore.ErrWorkflowNotFound)
	if err != nil && !missing {
		return view, workflowstore.MapGetError(err)
	}
	publications, publicationErr := workflowPublications(ctx, s.db.queries, a, []string{agent}, name)
	if publicationErr != nil {
		return view, apiutil.RequestFailed(publicationErr)
	}
	row, ok := publications[workflowstore.Key{AgentName: agent, WorkflowName: name}]
	if !ok && missing {
		return view, workflowstore.MapGetError(err)
	}
	if !ok {
		return view, nil
	}
	if missing {
		raw, err := s.db.queries.GatewayGetWorkflowRevision(ctx, gatewaydb.GatewayGetWorkflowRevisionParams{
			OperationID:     row.OperationID,
			TenantNamespace: a.namespace,
			AgentName:       agent,
			WorkflowName:    name,
		})
		if err != nil {
			return view, mapGatewayStoreError("read workflow revision", err)
		}
		if err := json.Unmarshal(raw, &view); err != nil {
			return view, apiutil.RequestFailed(fmt.Errorf("decode workflow revision: %w", err))
		}
		view.CreatedAt, view.UpdatedAt = row.ConfirmedAt, row.ConfirmedAt
	}
	actors, err := s.resourceActors(ctx, row.ActorID)
	if err != nil {
		return view, apiutil.RequestFailed(err)
	}
	view.Publication = publicationView(row, actors)
	return view, nil
}

// publishWorkflow sends a complete revision to the agent's cluster. The previous
// one stays active until the cluster confirms the new one.
func (s *Service) publishWorkflow(ctx context.Context, a resourceAccess, agent string, req gatewayapi.CreateWorkflowRequest, key *uuid.UUID) (gatewayapi.Workflow, *apiutil.APIError) {
	var zero gatewayapi.Workflow
	id := ptr.Deref(key, uuid.New())
	if key != nil {
		previous, err := s.db.queries.ConfigurationAttempt(ctx, id)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return zero, apiutil.RequestFailed(err)
		}
		if err == nil {
			return s.repeatPublication(ctx, a, agent, req, previous)
		}
	}
	ref, apiErr := s.agentRef(ctx, a, agent)
	if apiErr != nil {
		return zero, apiErr
	}
	if apiErr := s.workflowsSupported(ctx, a); apiErr != nil {
		return zero, apiErr
	}
	if apiErr := s.settleWorkflow(ctx, a, agent, req.WorkflowName); apiErr != nil {
		return zero, apiErr
	}
	write, apiErr := workflowWrite(ref, agent, req)
	if apiErr != nil {
		return zero, apiErr
	}
	var row gatewaydb.ConfigurationChange
	var fresh bool
	err := pgx.BeginFunc(ctx, s.db.workflows, func(tx pgx.Tx) error {
		rows, err := workflowstore.LockDefinitions(ctx, tx, a.namespace, agent, nil)
		if err != nil {
			return err
		}
		exists, err := workflowstore.Replaceable(rows, req)
		if err != nil {
			return err
		}
		q := gatewaydb.New(tx)
		editing, err := q.GatewayWorkflowScheduleChangePending(ctx, gatewaydb.GatewayWorkflowScheduleChangePendingParams{
			WorkspaceID:  a.workspaceID,
			AgentName:    agent,
			WorkflowName: req.WorkflowName,
		})
		if err != nil {
			return err
		}
		if editing {
			message := "A schedule of this workflow is still being saved. Try again shortly"
			return apiutil.Conflict(message, errors.New("schedule change pending"))
		}
		action, tag := "create", ""
		if exists {
			publications, err := workflowPublications(ctx, q, a, []string{agent}, req.WorkflowName)
			if err != nil {
				return err
			}
			action, tag = "edit", publications[workflowstore.Key{AgentName: agent, WorkflowName: req.WorkflowName}].ActiveEtag
		}
		name := agentzv1alpha1.WorkflowDefinitionName(agent, req.WorkflowName)
		var apiErr *apiutil.APIError
		row, fresh, apiErr = reserveConfiguration(ctx, q, a, workflowConfiguration, name, action, id, tag, write)
		if apiErr != nil {
			return apiErr
		}
		if !fresh {
			return nil
		}
		err = q.GatewayStageWorkflowRevision(ctx, gatewaydb.GatewayStageWorkflowRevisionParams{
			OperationID:     id,
			TenantNamespace: a.namespace,
			AgentName:       agent,
			WorkflowName:    req.WorkflowName,
			Definition:      write.DefinitionJson,
		})
		if err != nil {
			return err
		}
		return q.GatewayTrackWorkflowChange(ctx, gatewaydb.GatewayTrackWorkflowChangeParams{
			TenantNamespace: a.namespace,
			AgentName:       agent,
			WorkflowName:    req.WorkflowName,
			OperationID:     id,
		})
	})
	if err != nil {
		return zero, workflowstore.MapMutationError(err)
	}
	if apiErr := s.sendPublication(ctx, a, row, fresh, write); apiErr != nil {
		return zero, apiErr
	}
	return s.placedWorkflow(ctx, a, agent, req.WorkflowName)
}

// workflowsSupported refuses a cluster that needs an upgrade before a change is
// recorded, so nothing is left waiting for its confirmation.
func (s *Service) workflowsSupported(ctx context.Context, a resourceAccess) *apiutil.APIError {
	reported, apiErr := s.readyCluster(ctx, a)
	if apiErr != nil || len(reported.Features) == 0 {
		return apiErr
	}
	stage, _ := pb.Lookup(pb.Workflows_Stage_FullMethodName)
	if guidance := link.FeatureGuidance(stage.Service, stage.Contract, reported); guidance != "" {
		return apiutil.NewError(http.StatusServiceUnavailable, "cluster_incompatible", guidance, errBadRequest)
	}
	return nil
}

// repeatPublication answers a retried request from its first attempt.
func (s *Service) repeatPublication(ctx context.Context, a resourceAccess, agent string, req gatewayapi.CreateWorkflowRequest, row gatewaydb.ConfigurationChange) (gatewayapi.Workflow, *apiutil.APIError) {
	var zero gatewayapi.Workflow
	same := row.OrganizationID == a.organizationID && row.WorkspaceID == a.workspaceID && row.InstallationID == a.installationID &&
		row.Kind == workflowConfiguration && row.Name == agentzv1alpha1.WorkflowDefinitionName(agent, req.WorkflowName)
	if !same || row.Action == "delete" {
		return zero, configurationConflict()
	}
	ref, apiErr := s.agentRef(ctx, a, agent)
	if apiErr != nil {
		return zero, apiErr
	}
	write, apiErr := workflowWrite(ref, agent, req)
	if apiErr != nil {
		return zero, apiErr
	}
	tag := ""
	if row.Action == "edit" {
		tag = changeTag(row)
	}
	row, _, apiErr = s.reserveConfiguration(ctx, a, workflowConfiguration, row.Name, row.Action, row.OperationID, tag, write)
	if apiErr != nil {
		return zero, apiErr
	}
	if row.Outcome == "pending" {
		if apiErr := s.sendPublication(ctx, a, row, false, write); apiErr != nil {
			return zero, apiErr
		}
	}
	return s.placedWorkflow(ctx, a, agent, req.WorkflowName)
}

// workflowWrite leaves out timestamps and the lock, which belong to the control
// plane, so a repeated request is identical.
func workflowWrite(ref *pb.AgentRef, agent string, req gatewayapi.CreateWorkflowRequest) (*pb.WorkflowWrite, *apiutil.APIError) {
	raw, err := json.Marshal(gatewayapi.Workflow{
		AgentName:     agent,
		WorkflowName:  req.WorkflowName,
		Title:         req.Title,
		Summary:       req.Summary,
		Inputs:        req.Inputs,
		ArbitraryJson: req.ArbitraryJson,
		Nodes:         req.Nodes,
		Edges:         req.Edges,
	})
	if err != nil {
		return nil, apiutil.RequestFailed(fmt.Errorf("encode workflow: %w", err))
	}
	if len(raw) > maxWorkflowMessage {
		message := "This workflow is too large for a customer cluster. Shorten its instructions or split it"
		return nil, apiutil.NewError(http.StatusRequestEntityTooLarge, "request_too_large", message, errBadRequest)
	}
	return &pb.WorkflowWrite{Agent: ref, DefinitionJson: raw}, nil
}

func (s *Service) sendPublication(ctx context.Context, a resourceAccess, row gatewaydb.ConfigurationChange, fresh bool, write *pb.WorkflowWrite) *apiutil.APIError {
	client, err := s.workflowClient(a)
	if err != nil {
		return configurationError(err)
	}
	ctx, cancel := context.WithTimeout(ctx, workflowCallTimeout)
	defer cancel()
	// submitConfiguration keeps only the status of a refusal, not its fields.
	var refused error
	call := func(method func(context.Context, *pb.WorkflowWrite, ...grpc.CallOption) (*pb.WorkflowRecord, error)) func(context.Context, *pb.ConfigurationChange) (*pb.WorkflowRecord, error) {
		return func(ctx context.Context, change *pb.ConfigurationChange) (*pb.WorkflowRecord, error) {
			write.Change = change
			item, err := method(ctx, write)
			refused = err
			return item, err
		}
	}
	var apiErr *apiutil.APIError
	switch {
	case !fresh && row.Uid != "":
		apiErr = s.resolveWorkflow(ctx, a, client, row)
	default:
		var item *pb.WorkflowRecord
		row, item, apiErr = submitConfiguration(ctx, s, a, row, fresh, configurationWriter[*pb.WorkflowRecord]{
			stage: call(client.Stage),
			save:  call(client.Publish),
		})
		if apiErr == nil {
			return s.savedWorkflow(ctx, a, row, item)
		}
		// The refused call never reached the cluster, so this revision is not active.
		if apiErr.Code == "cluster_incompatible" {
			return apiErr
		}
		if row.Uid == "" && apiErr.Status < 500 {
			s.discardRejectedStage(ctx, row)
		}
	}
	switch {
	case apiErr == nil:
		return nil
	case apiErr.Status >= http.StatusInternalServerError:
		message := "The cluster has not confirmed which version is active. Check the workflow before publishing again."
		return apiutil.NewError(http.StatusServiceUnavailable, "workflow_publication_pending", message, apiErr)
	case refused != nil && runtime.WorkflowFields(refused) != nil:
		return workflowError(refused)
	}
	return apiErr
}

// savedWorkflow makes a revision its cluster confirmed the saved workflow. Only
// the caller that settles the change writes it.
func (s *Service) savedWorkflow(ctx context.Context, a resourceAccess, row gatewaydb.ConfigurationChange, item *pb.WorkflowRecord) *apiutil.APIError {
	if !confirms(item, row) {
		return configurationConflict()
	}
	agent, name, _ := strings.Cut(row.Name, ".")
	tag := configuration.Revision(new(recordMeta(item)))
	err := pgx.BeginFunc(ctx, s.db.workflows, func(tx pgx.Tx) error {
		if _, err := workflowstore.LockDefinitions(ctx, tx, a.namespace, agent, nil); err != nil {
			return err
		}
		q := gatewaydb.New(tx)
		_, err := q.CompleteConfiguration(ctx, gatewaydb.CompleteConfigurationParams{
			OperationID: row.OperationID,
			Uid:         row.Uid,
			Outcome:     "saved",
			Revision:    tag,
			State:       "active",
		})
		if errors.Is(err, pgx.ErrNoRows) {
			current, err := q.ConfigurationAttempt(ctx, row.OperationID)
			if err != nil {
				return err
			}
			if current.Outcome != "saved" {
				return configurationConflict()
			}
			return nil
		}
		if err != nil {
			return err
		}
		raw, err := q.GatewayGetWorkflowRevision(ctx, gatewaydb.GatewayGetWorkflowRevisionParams{
			OperationID:     row.OperationID,
			TenantNamespace: a.namespace,
			AgentName:       agent,
			WorkflowName:    name,
		})
		if err != nil {
			return fmt.Errorf("read workflow revision: %w", err)
		}
		var definition gatewayapi.Workflow
		if err := json.Unmarshal(raw, &definition); err != nil {
			return fmt.Errorf("decode workflow revision: %w", err)
		}
		_, err = workflowstore.Save(ctx, tx, a.namespace, agent, gatewayapi.CreateWorkflowRequest{
			WorkflowName:  name,
			Title:         definition.Title,
			Summary:       definition.Summary,
			Inputs:        definition.Inputs,
			ArbitraryJson: definition.ArbitraryJson,
			Nodes:         definition.Nodes,
			Edges:         definition.Edges,
			Replace:       new(true),
		})
		if err != nil {
			return err
		}
		return q.GatewayActivateWorkflowRevision(ctx, gatewaydb.GatewayActivateWorkflowRevisionParams{
			OperationID:     row.OperationID,
			ActiveEtag:      tag,
			TenantNamespace: a.namespace,
			AgentName:       agent,
			WorkflowName:    name,
		})
	})
	return s.closedWorkflow(ctx, row, "rejected", err)
}

// closedWorkflow ends a change whose agent was deleted while the change was
// settling. Its workflows went with it.
func (s *Service) closedWorkflow(ctx context.Context, row gatewaydb.ConfigurationChange, outcome string, err error) *apiutil.APIError {
	if err == nil {
		return nil
	}
	failure := workflowstore.MapMutationError(err)
	if failure.Status != http.StatusNotFound {
		return failure
	}
	if apiErr := s.completeConfiguration(ctx, row, outcome, ""); apiErr != nil {
		return apiErr
	}
	if outcome == "deleted" {
		return nil
	}
	return failure
}

// settleWorkflow finishes an earlier change to a workflow whose outcome is
// unknown, so the next one builds on what the cluster holds.
func (s *Service) settleWorkflow(ctx context.Context, a resourceAccess, agent, name string) *apiutil.APIError {
	publications, err := workflowPublications(ctx, s.db.queries, a, []string{agent}, name)
	if err != nil {
		return apiutil.RequestFailed(err)
	}
	publication, ok := publications[workflowstore.Key{AgentName: agent, WorkflowName: name}]
	if !ok || publication.Outcome != "pending" {
		return nil
	}
	row, err := s.db.queries.ConfigurationAttempt(ctx, publication.OperationID)
	if err != nil {
		return apiutil.RequestFailed(err)
	}
	publishing := row.Action == "create" && row.Uid == ""
	if publishing && time.Since(row.ConfirmedAt) < workflowCallTimeout {
		return apiutil.Conflict("This workflow is still being published. Try again shortly", errors.New("publication in progress"))
	}
	ctx, cancel := context.WithTimeout(ctx, workflowRepairBudget)
	defer cancel()
	apiErr := s.repairWorkflow(ctx, a, row)
	if apiErr != nil && apiErr.Status >= http.StatusInternalServerError {
		message := "An earlier change to this workflow is waiting for the cluster to confirm it. Try again when the cluster is connected"
		return apiutil.Conflict(message, apiErr)
	}
	return nil
}

// repairWorkflow settles a change whose reply was lost, or finishes a deletion.
func (s *Service) repairWorkflow(ctx context.Context, a resourceAccess, row gatewaydb.ConfigurationChange) *apiutil.APIError {
	if row.Action == "delete" {
		return s.removeWorkflow(ctx, a, row)
	}
	if row.Uid == "" {
		// The reply that named the stage may be lost. Removing it first keeps the
		// change pending, and so retried, until the cluster confirms.
		if apiErr := s.deleteDefinition(ctx, a, row); apiErr != nil {
			return apiErr
		}
		return s.completeConfiguration(ctx, row, "rejected", "")
	}
	client, err := s.workflowClient(a)
	if err != nil {
		return configurationError(err)
	}
	return s.resolveWorkflow(ctx, a, client, row)
}

// resolveWorkflow asks the cluster whether a publication took effect. One that
// did not is closed there for good.
func (s *Service) resolveWorkflow(ctx context.Context, a resourceAccess, client pb.WorkflowsClient, row gatewaydb.ConfigurationChange) *apiutil.APIError {
	item, err := client.Resolve(ctx, configurationChange(a, row))
	if err != nil {
		return s.failedConfiguration(ctx, row, err)
	}
	if item.Decision == "-"+row.OperationID.String()+"."+row.Digest {
		return s.closedPublication(ctx, a, row, item)
	}
	return s.savedWorkflow(ctx, a, row, item)
}

// closedPublication rejects a publication its cluster closed. Closing replaces
// the tag the next publication must name, so both are recorded together.
func (s *Service) closedPublication(ctx context.Context, a resourceAccess, row gatewaydb.ConfigurationChange, item *pb.WorkflowRecord) *apiutil.APIError {
	if item.Name != row.Name || item.Uid != row.Uid || item.ResourceId != row.ResourceID {
		return configurationConflict()
	}
	agent, name, _ := strings.Cut(row.Name, ".")
	err := pgx.BeginFunc(ctx, s.db.workflows, func(tx pgx.Tx) error {
		if _, err := workflowstore.LockDefinitions(ctx, tx, a.namespace, agent, nil); err != nil {
			return err
		}
		q := gatewaydb.New(tx)
		_, err := q.CompleteConfiguration(ctx, gatewaydb.CompleteConfigurationParams{
			OperationID: row.OperationID,
			Uid:         row.Uid,
			Outcome:     "rejected",
		})
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		return q.GatewayCloseWorkflowRevision(ctx, gatewaydb.GatewayCloseWorkflowRevisionParams{
			ClosedEtag:      configuration.Revision(new(recordMeta(item))),
			ReplacedEtag:    changeTag(row),
			TenantNamespace: a.namespace,
			AgentName:       agent,
			WorkflowName:    name,
		})
	})
	if apiErr := s.closedWorkflow(ctx, row, "rejected", err); apiErr != nil {
		return apiErr
	}
	return configurationConflict()
}

// deletePlacedWorkflows records the deletion of every named workflow or of none,
// and reports whether their cluster has confirmed all of them.
func (s *Service) deletePlacedWorkflows(ctx context.Context, a resourceAccess, agent string, names []string, key *uuid.UUID) (bool, *apiutil.APIError) {
	names = slices.Compact(slices.Sorted(slices.Values(names)))
	operation := func(name string) uuid.UUID {
		if key == nil {
			return uuid.New()
		}
		return uuid.NewSHA1(*key, []byte(name))
	}
	var pending []gatewaydb.ConfigurationChange
	err := pgx.BeginFunc(ctx, s.db.workflows, func(tx pgx.Tx) error {
		pending = nil
		rows, err := workflowstore.LockDefinitions(ctx, tx, a.namespace, agent, nil)
		if err != nil {
			return err
		}
		q := gatewaydb.New(tx)
		publications, err := workflowPublications(ctx, q, a, []string{agent}, "")
		if err != nil {
			return err
		}
		var missing []gatewayapi.FieldError
		var targets []string
		for _, name := range names {
			id := operation(name)
			previous, err := q.ConfigurationAttempt(ctx, id)
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return err
			}
			if err == nil {
				definition := agentzv1alpha1.WorkflowDefinitionName(agent, name)
				same := previous.Kind == workflowConfiguration && previous.Name == definition && previous.WorkspaceID == a.workspaceID
				if !same || previous.Action != "delete" {
					return configurationConflict()
				}
				if previous.Outcome == "pending" {
					pending = append(pending, previous)
				}
				continue
			}
			if _, ok := publications[workflowstore.Key{AgentName: agent, WorkflowName: name}]; !ok {
				missing = append(missing, gatewayapi.FieldError{
					Field:   "workflow_names." + name,
					Message: "workflow not found",
				})
			}
			targets = append(targets, name)
		}
		if len(missing) > 0 {
			return apiutil.NotFound("one or more workflows were not found. Nothing was changed", nil, missing...)
		}
		selected := slices.DeleteFunc(rows, func(row workflowdb.WorkflowLockDefinitionsRow) bool {
			return !slices.Contains(targets, row.WorkflowName)
		})
		if err := workflowstore.RequireUnlocked(selected); err != nil {
			return err
		}
		for _, name := range targets {
			publication := publications[workflowstore.Key{AgentName: agent, WorkflowName: name}]
			row, err := s.reserveWorkflowDeletion(ctx, tx, a, publication, operation(name))
			if err != nil {
				return err
			}
			pending = append(pending, row)
		}
		return nil
	})
	if err != nil {
		return false, workflowstore.MapMutationError(err)
	}
	complete := true
	deadline := time.Now().Add(workflowDeleteWait)
	for _, row := range pending {
		done, apiErr := s.awaitWorkflowDeletion(ctx, a, row, deadline)
		if apiErr != nil {
			return false, apiErr
		}
		complete = complete && done
	}
	return complete, nil
}

// reserveWorkflowDeletion records a deletion, which overrides a publication that
// is still unconfirmed.
func (s *Service) reserveWorkflowDeletion(ctx context.Context, tx pgx.Tx, a resourceAccess, publication gatewaydb.GatewayListWorkflowPublicationsRow, id uuid.UUID) (gatewaydb.ConfigurationChange, error) {
	var zero gatewaydb.ConfigurationChange
	q := gatewaydb.New(tx)
	agent, name := publication.AgentName, publication.WorkflowName
	latest, err := q.ConfigurationAttempt(ctx, publication.OperationID)
	if err != nil {
		return zero, err
	}
	if latest.Outcome == "pending" && latest.Action == "delete" {
		return latest, nil
	}
	tag := publication.ActiveEtag
	if latest.Outcome == "pending" {
		_, err := q.CompleteConfiguration(ctx, gatewaydb.CompleteConfigurationParams{
			OperationID: latest.OperationID,
			Uid:         latest.Uid,
			Outcome:     "rejected",
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return zero, configurationConflict()
		}
		if err != nil {
			return zero, err
		}
	}
	if tag == "" {
		// The first revision was refused or superseded, so only its inert or
		// unconfirmed object can exist. Its UID may never have been reported.
		tag = changeTag(latest)
	}
	if err := s.deleteWorkflowSchedules(ctx, tx, a, agent, name); err != nil {
		return zero, err
	}
	row, _, apiErr := reserveConfiguration(ctx, q, a, workflowConfiguration, latest.Name, "delete", id, tag, nil)
	if apiErr != nil {
		return zero, apiErr
	}
	return row, q.GatewayTrackWorkflowChange(ctx, gatewaydb.GatewayTrackWorkflowChangeParams{
		TenantNamespace: a.namespace,
		AgentName:       agent,
		WorkflowName:    name,
		OperationID:     row.OperationID,
	})
}

func (s *Service) awaitWorkflowDeletion(ctx context.Context, a resourceAccess, row gatewaydb.ConfigurationChange, deadline time.Time) (bool, *apiutil.APIError) {
	for {
		call, cancel := context.WithDeadline(ctx, deadline)
		apiErr := s.removeWorkflow(call, a, row)
		cancel()
		if apiErr == nil {
			return true, nil
		}
		if apiErr.Status < http.StatusInternalServerError {
			return false, apiErr
		}
		deleting := errors.Is(apiErr.Cause, errWorkflowDeleting)
		if !deleting || time.Now().Add(workflowDeletePoll).After(deadline) {
			slog.InfoContext(
				ctx, "workflow deletion waits for the cluster", "workspace", a.workspaceID, "workflow", row.Name, "err", apiErr.Cause,
			)
			return false, nil
		}
		select {
		case <-ctx.Done():
			return false, nil
		case <-time.After(workflowDeletePoll):
		}
	}
}

var errWorkflowDeleting = errors.New("the cluster is still deleting the workflow's runs and schedules")

// deleteDefinition removes the object of a change from its cluster. Any error
// leaves that unconfirmed.
func (s *Service) deleteDefinition(ctx context.Context, a resourceAccess, row gatewaydb.ConfigurationChange) *apiutil.APIError {
	client, err := s.workflowClient(a)
	if err != nil {
		return configurationError(err)
	}
	deletion, err := client.Delete(ctx, configurationChange(a, row))
	if err != nil {
		failure := configurationError(err)
		return apiutil.NewError(max(failure.Status, http.StatusServiceUnavailable), failure.Code, failure.Message, err)
	}
	if !deletion.Complete {
		return apiutil.NewError(http.StatusServiceUnavailable, "workflow_deleting", "The workflow is being deleted", errWorkflowDeleting)
	}
	return nil
}

// removeWorkflow finishes a deletion the user asked for, which stays recorded
// until its cluster confirms it.
func (s *Service) removeWorkflow(ctx context.Context, a resourceAccess, row gatewaydb.ConfigurationChange) *apiutil.APIError {
	if apiErr := s.deleteDefinition(ctx, a, row); apiErr != nil {
		return apiErr
	}
	agent, name, _ := strings.Cut(row.Name, ".")
	err := pgx.BeginFunc(ctx, s.db.workflows, func(tx pgx.Tx) error {
		if _, err := workflowstore.LockDefinitions(ctx, tx, a.namespace, agent, nil); err != nil {
			return err
		}
		q := gatewaydb.New(tx)
		_, err := q.CompleteConfiguration(ctx, gatewaydb.CompleteConfigurationParams{
			OperationID: row.OperationID,
			Uid:         row.Uid,
			Outcome:     "deleted",
		})
		if errors.Is(err, pgx.ErrNoRows) {
			// Another request finished it, and the name may be in use again.
			return nil
		}
		if err != nil {
			return err
		}
		_, err = workflowdb.New(tx).WorkflowDeleteMany(ctx, workflowdb.WorkflowDeleteManyParams{
			TenantNamespace: a.namespace,
			AgentName:       agent,
			WorkflowNames:   []string{name},
		})
		if err != nil {
			return err
		}
		return q.GatewayDropWorkflowRevisions(ctx, gatewaydb.GatewayDropWorkflowRevisionsParams{
			TenantNamespace: a.namespace,
			AgentName:       agent,
			WorkflowName:    name,
		})
	})
	return s.closedWorkflow(ctx, row, "deleted", err)
}
