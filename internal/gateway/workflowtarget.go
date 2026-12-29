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
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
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
	"github.com/accuknox/agentz/internal/workflow"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

const (
	workflowConfiguration = "Workflow"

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

type workflowTarget struct {
	stage   func(context.Context, *pb.WorkflowWrite) (*pb.WorkflowRecord, error)
	publish func(context.Context, *pb.WorkflowWrite) (*pb.WorkflowRecord, error)
	resolve func(context.Context, *pb.ConfigurationChange) (*pb.WorkflowRecord, error)
	remove  func(context.Context, *pb.ConfigurationChange) (*pb.WorkflowDeletion, error)
}

func (s *Service) workflowTarget(a resourceAccess) (workflowTarget, error) {
	if a.installationID == "" {
		target := configuration.Target{Reader: s.kube.authorityReader(), Writer: s.kube.client}
		local := runtime.HostedWorkflows(target, a.namespace, s.execution())
		return workflowTarget{
			stage:   local.Stage,
			publish: local.Publish,
			resolve: local.Resolve,
			remove:  local.Delete,
		}, nil
	}
	remote, err := s.workflowClient(a)
	if err != nil {
		return workflowTarget{}, err
	}
	return workflowTarget{
		stage: remoteCall(remote.Stage),
		publish: func(ctx context.Context, req *pb.WorkflowWrite) (*pb.WorkflowRecord, error) {
			return runtime.PublishRemoteWorkflow(ctx, remote, req)
		},
		resolve: remoteCall(remote.Resolve),
		remove:  remoteCall(remote.Delete),
	}, nil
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

func (s *Service) workflowPublication(ctx context.Context, ns, agent, name string) (*gatewaydb.GatewayListWorkflowPublicationsRow, error) {
	rows, err := s.db.queries.GatewayListWorkflowPublications(ctx, gatewaydb.GatewayListWorkflowPublicationsParams{
		TenantNamespace: ns,
		AgentNames:      []string{agent},
		WorkflowName:    name,
	})
	if err != nil {
		return nil, fmt.Errorf("read workflow publication: %w", err)
	}
	if len(rows) == 0 {
		return nil, nil
	}
	return &rows[0], nil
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

func (s *Service) listWorkflows(ctx context.Context, ns string, agents []string) ([]gatewayapi.WorkspaceWorkflow, error) {
	rows, err := s.db.queries.GatewayListWorkflowPublications(ctx, gatewaydb.GatewayListWorkflowPublicationsParams{
		TenantNamespace: ns,
		AgentNames:      agents,
	})
	if err != nil {
		return nil, err
	}
	var users []string
	for _, row := range rows {
		if row.Outcome == "pending" || row.Outcome == "rejected" {
			users = append(users, row.ActorID)
		}
	}
	actors, err := s.resourceActors(ctx, users...)
	if err != nil {
		return nil, err
	}
	workflows := make([]gatewayapi.WorkspaceWorkflow, 0, len(rows))
	for _, row := range rows {
		workflows = append(workflows, gatewayapi.WorkspaceWorkflow{
			AgentName: row.AgentName,
			Workflow: gatewayapi.WorkflowSummary{
				WorkflowName: row.WorkflowName,
				Title:        row.Title,
				Summary:      row.Summary,
				Lock:         row.LockState,
				UpdatedAt:    cmp.Or(row.ActiveAt.Time, row.ConfirmedAt),
				Publication:  publicationView(row, actors),
			},
		})
	}
	return workflows, nil
}

// publishedWorkflow reads the active revision, or the first one while its cluster
// has not confirmed it.
func (s *Service) publishedWorkflow(ctx context.Context, ns, agent, name string) (gatewayapi.Workflow, *apiutil.APIError) {
	var view gatewayapi.Workflow
	row, err := s.workflowPublication(ctx, ns, agent, name)
	if err != nil {
		return view, apiutil.RequestFailed(err)
	}
	if row == nil {
		return view, workflowstore.MapGetError(workflowstore.ErrWorkflowNotFound)
	}
	id := row.OperationID
	if row.ActiveID.Valid {
		id = row.ActiveID.Bytes
	}
	view, apiErr := s.workflowRevision(ctx, ns, agent, name, id.String())
	if apiErr != nil {
		return view, apiErr
	}
	view.Lock = row.LockState
	view.CreatedAt = row.CreatedAt
	view.UpdatedAt = cmp.Or(row.ActiveAt.Time, row.ConfirmedAt)
	var actors map[string]gatewayapi.ResourceActor
	if row.Outcome == "pending" || row.Outcome == "rejected" {
		actors, err = s.resourceActors(ctx, row.ActorID)
		if err != nil {
			return view, apiutil.RequestFailed(err)
		}
	}
	view.Publication = publicationView(*row, actors)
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
		rows, err := workflowstore.LockDefinitions(ctx, tx, a.namespace, agent, []string{req.WorkflowName})
		if err != nil {
			return err
		}
		action, tag := "create", ""
		if len(rows) != 0 {
			if !ptr.Deref(req.Replace, false) {
				return apiutil.Conflict("workflow already exists. Read it and use replace: true to submit a complete replacement", nil)
			}
			if err := workflowstore.RequireUnlocked(rows); err != nil {
				return err
			}
			action, tag = "edit", rows[0].ActiveEtag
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
		name := agentzv1alpha1.WorkflowName(agent, req.WorkflowName)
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
	return s.publishedWorkflow(ctx, a.namespace, agent, req.WorkflowName)
}

// workflowsSupported refuses a cluster that needs an upgrade before a change is
// recorded, so nothing is left waiting for its confirmation.
func (s *Service) workflowsSupported(ctx context.Context, a resourceAccess) *apiutil.APIError {
	if a.installationID == "" {
		return nil
	}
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
		row.Kind == workflowConfiguration && row.Name == agentzv1alpha1.WorkflowName(agent, req.WorkflowName)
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
	return s.publishedWorkflow(ctx, a.namespace, agent, req.WorkflowName)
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
	if len(raw) > workflow.MaxDefinitionBytes {
		message := "The workflow exceeds 8 MiB. Shorten its instructions or split it"
		return nil, apiutil.NewError(http.StatusRequestEntityTooLarge, "request_too_large", message, errBadRequest)
	}
	return &pb.WorkflowWrite{Agent: ref, DefinitionJson: raw}, nil
}

func (s *Service) sendPublication(ctx context.Context, a resourceAccess, row gatewaydb.ConfigurationChange, fresh bool, write *pb.WorkflowWrite) *apiutil.APIError {
	client, err := s.workflowTarget(a)
	if err != nil {
		return configurationError(err)
	}
	ctx, cancel := context.WithTimeout(ctx, workflowCallTimeout)
	defer cancel()
	// submitConfiguration keeps only the status of a refusal, not its fields.
	var refused error
	var apiErr *apiutil.APIError
	switch {
	case !fresh && row.Uid != "":
		apiErr = s.resolveWorkflow(ctx, a, client, row)
	default:
		var item *pb.WorkflowRecord
		row, item, apiErr = submitConfiguration(ctx, s, a, row, fresh, configurationWriter[*pb.WorkflowRecord]{
			stage: func(ctx context.Context, change *pb.ConfigurationChange) (*pb.WorkflowRecord, error) {
				return client.stage(ctx, &pb.WorkflowWrite{Agent: write.Agent, Change: change})
			},
			save: func(ctx context.Context, change *pb.ConfigurationChange) (*pb.WorkflowRecord, error) {
				write.Change = change
				var record *pb.WorkflowRecord
				record, refused = client.publish(ctx, write)
				return record, refused
			},
		})
		if apiErr == nil {
			return s.confirmPublication(ctx, a, row, item)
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

// confirmPublication advances the saved revision only after the cluster accepts it.
func (s *Service) confirmPublication(ctx context.Context, a resourceAccess, row gatewaydb.ConfigurationChange, item *pb.WorkflowRecord) *apiutil.APIError {
	if !confirms(item, row) {
		return configurationConflict()
	}
	agent, name, _ := strings.Cut(row.Name, ".")
	tag := configuration.Revision(new(recordMeta(item)))
	err := pgx.BeginFunc(ctx, s.db.workflows, func(tx pgx.Tx) error {
		if err := workflowstore.LockAgent(ctx, tx, a.namespace, agent); err != nil {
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
		_, err = q.GatewayActivateWorkflowRevision(ctx, gatewaydb.GatewayActivateWorkflowRevisionParams{
			OperationID:     row.OperationID,
			ActiveEtag:      tag,
			TenantNamespace: a.namespace,
			AgentName:       agent,
			WorkflowName:    name,
		})
		return err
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
	publication, err := s.workflowPublication(ctx, a.namespace, agent, name)
	if err != nil {
		return apiutil.RequestFailed(err)
	}
	if publication == nil || publication.Outcome != "pending" {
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
	client, err := s.workflowTarget(a)
	if err != nil {
		return configurationError(err)
	}
	return s.resolveWorkflow(ctx, a, client, row)
}

// resolveWorkflow asks the cluster whether a publication took effect. One that
// did not is closed there for good.
func (s *Service) resolveWorkflow(ctx context.Context, a resourceAccess, client workflowTarget, row gatewaydb.ConfigurationChange) *apiutil.APIError {
	item, err := client.resolve(ctx, configurationChange(a, row))
	if err != nil {
		return s.failedConfiguration(ctx, row, err)
	}
	if item.Decision == "-"+row.OperationID.String()+"."+row.Digest {
		return s.closedPublication(ctx, a, row, item)
	}
	return s.confirmPublication(ctx, a, row, item)
}

// closedPublication rejects a publication its cluster closed. Closing replaces
// the tag the next publication must name, so both are recorded together.
func (s *Service) closedPublication(ctx context.Context, a resourceAccess, row gatewaydb.ConfigurationChange, item *pb.WorkflowRecord) *apiutil.APIError {
	if item.Name != row.Name || item.Uid != row.Uid || item.ResourceId != row.ResourceID {
		return configurationConflict()
	}
	agent, name, _ := strings.Cut(row.Name, ".")
	err := pgx.BeginFunc(ctx, s.db.workflows, func(tx pgx.Tx) error {
		if err := workflowstore.LockAgent(ctx, tx, a.namespace, agent); err != nil {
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

// deleteWorkflows records the deletion of every named workflow or of none,
// and reports whether their cluster has confirmed all of them.
func (s *Service) deleteWorkflows(ctx context.Context, a resourceAccess, agent string, names []string, key *uuid.UUID) (bool, *apiutil.APIError) {
	names = slices.Compact(slices.Sorted(slices.Values(names)))
	operation := func(name string) uuid.UUID {
		if key == nil {
			return uuid.New()
		}
		return uuid.NewSHA1(*key, []byte(name))
	}
	var pending []gatewaydb.ConfigurationChange
	err := pgx.BeginFunc(ctx, s.db.workflows, func(tx pgx.Tx) error {
		rows, err := workflowstore.LockDefinitions(ctx, tx, a.namespace, agent, names)
		if err != nil {
			return err
		}
		q := gatewaydb.New(tx)
		list, err := q.GatewayListWorkflowPublications(ctx, gatewaydb.GatewayListWorkflowPublicationsParams{
			TenantNamespace: a.namespace,
			AgentNames:      []string{agent},
		})
		if err != nil {
			return err
		}
		publications := make(map[string]gatewaydb.GatewayListWorkflowPublicationsRow, len(list))
		for _, row := range list {
			publications[row.WorkflowName] = row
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
				definition := agentzv1alpha1.WorkflowName(agent, name)
				same := previous.Kind == workflowConfiguration && previous.Name == definition && previous.WorkspaceID == a.workspaceID
				if !same || previous.Action != "delete" {
					return configurationConflict()
				}
				if previous.Outcome == "pending" {
					pending = append(pending, previous)
				}
				continue
			}
			if _, ok := publications[name]; !ok {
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
			publication := publications[name]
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
	client, err := s.workflowTarget(a)
	if err != nil {
		return configurationError(err)
	}
	deletion, err := client.remove(ctx, configurationChange(a, row))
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
		if err := workflowstore.LockAgent(ctx, tx, a.namespace, agent); err != nil {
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
		return q.GatewayDropWorkflowRevisions(ctx, gatewaydb.GatewayDropWorkflowRevisionsParams{
			TenantNamespace: a.namespace,
			AgentName:       agent,
			WorkflowName:    name,
		})
	})
	return s.closedWorkflow(ctx, row, "deleted", err)
}
