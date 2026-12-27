package gateway

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/riverqueue/river"
	"golang.org/x/sync/singleflight"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"

	"github.com/accuknox/agentz/internal/gateway/apiutil"
	gatewaydb "github.com/accuknox/agentz/internal/gateway/db"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	workflowstore "github.com/accuknox/agentz/internal/gateway/workflow"
	"github.com/accuknox/agentz/internal/link"
	pb "github.com/accuknox/agentz/internal/runtime/runtimepb"
	"github.com/accuknox/agentz/internal/steps"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

const (
	runsFresh       = 2 * time.Second
	runsRefresh     = 5 * time.Second
	runsRetry       = 15 * time.Second
	runsCallTimeout = 5 * time.Second
	// runCacheLag is how long a run can be missing from a cluster's cache after
	// it was reported.
	runCacheLag  = time.Minute
	runStopPoll  = 2 * time.Second
	runStopWait  = 6 * time.Second
	runStopRetry = 15 * time.Second
)

// placedAccess is the authority requireAgentBoundAccess confirmed for an agent on
// a customer cluster.
func (auth requestAuth) placedAccess() resourceAccess {
	return resourceAccess{
		installationID: auth.installationID,
		userID:         cmp.Or(auth.userID, auth.actorID),
		organizationID: auth.organizationID,
		namespace:      auth.tenantNamespace,
		workspaceID:    auth.workspaceID,
		owner:          metav1.OwnerReference{UID: auth.workspaceUID},
		authorized:     true,
	}
}

// placedRunViews shares one incremental read of a workspace's runs among its
// viewers.
type placedRunViews struct {
	loads singleflight.Group
	mu    sync.Mutex
	seen  map[string]placedRunView
}

type placedRunView struct {
	version string
	readAt  time.Time
	partial bool
}

func (v *placedRunViews) get(workspaceUID string) placedRunView {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.seen[workspaceUID]
}

func (v *placedRunViews) put(workspaceUID string, view placedRunView) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.seen == nil {
		v.seen = map[string]placedRunView{}
	}
	for key, old := range v.seen {
		if view.readAt.Sub(old.readAt) > time.Hour {
			delete(v.seen, key)
		}
	}
	v.seen[workspaceUID] = view
}

type observedRun struct {
	RunUID       string          `json:"run_uid"`
	AgentName    string          `json:"agent_name"`
	WorkflowName string          `json:"workflow_name"`
	RunName      string          `json:"run_name"`
	ScheduleUID  string          `json:"schedule_uid"`
	Detail       json.RawMessage `json:"detail"`
	Delivery     json.RawMessage `json:"delivery,omitempty"`
	CreatedAt    time.Time       `json:"created_at"`
}

// observeRuns keeps what a cluster reported for when it cannot be reached.
func (s *Service) observeRuns(ctx context.Context, a resourceAccess, readAt time.Time, items ...*pb.WorkflowRunRecord) error {
	if len(items) == 0 {
		return nil
	}
	installation, err := uuid.Parse(a.installationID)
	if err != nil {
		return err
	}
	observed := make([]observedRun, 0, len(items))
	for _, item := range items {
		var detail gatewayapi.WorkflowRunDetail
		if err := json.Unmarshal(item.DetailJson, &detail); err != nil {
			return fmt.Errorf("decode run %s: %w", item.Name, err)
		}
		observed = append(observed, observedRun{
			RunUID:       item.Uid,
			AgentName:    detail.AgentName,
			WorkflowName: detail.WorkflowName,
			RunName:      item.Name,
			ScheduleUID:  item.ScheduleUid,
			Detail:       item.DetailJson,
			Delivery:     item.DeliveryJson,
			CreatedAt:    item.CreatedAt.AsTime(),
		})
	}
	raw, err := json.Marshal(observed)
	if err != nil {
		return err
	}
	return s.db.queries.GatewayObserveWorkflowRuns(ctx, gatewaydb.GatewayObserveWorkflowRunsParams{
		InstallationID:  installation,
		WorkspaceID:     a.workspaceID,
		TenantNamespace: a.namespace,
		ObservedAt:      readAt,
		Runs:            raw,
	})
}

// syncPlacedRuns brings the control plane's copy of a workspace's runs up to
// date. An error means the copy is only as recent as each run's observation.
func (s *Service) syncPlacedRuns(ctx context.Context, a resourceAccess) error {
	key := string(a.owner.UID)
	if view := s.placedRuns.get(key); !view.partial && time.Since(view.readAt) < runsFresh {
		return nil
	}
	result := s.placedRuns.loads.DoChan(key, func() (any, error) {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), runsCallTimeout)
		defer cancel()
		return nil, s.readPlacedRuns(ctx, a)
	})
	select {
	case <-ctx.Done():
		return ctx.Err()
	case loaded := <-result:
		return loaded.Err
	}
}

func (s *Service) readPlacedRuns(ctx context.Context, a resourceAccess) error {
	client, err := s.workflowClient(a)
	if err != nil {
		return err
	}
	installation, err := uuid.Parse(a.installationID)
	if err != nil {
		return err
	}
	key := string(a.owner.UID)
	readAt := time.Now()
	version := s.placedRuns.get(key).version
	stream, err := client.ListRuns(ctx, &pb.ListRunsRequest{
		Agent:        &pb.AgentRef{Scope: a.configurationScope()},
		AfterVersion: version,
	})
	if err != nil {
		return err
	}
	live := []string{}
	remaining := 32 << 20
	for {
		page, err := stream.Recv()
		if err != nil {
			return err
		}
		if err := s.observeRuns(ctx, a, readAt, page.Items...); err != nil {
			return err
		}
		for _, uid := range page.LiveUids {
			remaining -= len(uid) + 16 // Include each string header, even for empty IDs.
		}
		if remaining < 0 {
			return status.Error(codes.ResourceExhausted, "The workflow run inventory is too large")
		}
		live = append(live, page.LiveUids...)
		version = page.Version
		if !page.More {
			break
		}
		if len(page.Items) > 0 {
			// A later sync can resume the changes, but needs a fresh inventory.
			s.placedRuns.put(key, placedRunView{version: version, readAt: readAt, partial: true})
		}
	}
	// A lost final status cannot authorize deletion.
	if _, err := stream.Recv(); err != io.EOF {
		if err != nil {
			return err
		}
		return status.Error(codes.Unavailable, "Unexpected page after the run list ended")
	}
	err = s.db.queries.GatewayForgetWorkflowRuns(ctx, gatewaydb.GatewayForgetWorkflowRunsParams{
		InstallationID:  installation,
		TenantNamespace: a.namespace,
		RunUids:         live,
		SettledBefore:   readAt.Add(-runCacheLag),
	})
	if err != nil {
		return err
	}
	s.placedRuns.put(key, placedRunView{version: version, readAt: readAt})
	return nil
}

// runView describes a run on a customer cluster. confirmed means the cluster
// answered just now.
func runView(row gatewaydb.WorkflowRun, confirmed bool) (gatewayapi.WorkflowRunDetail, error) {
	var view gatewayapi.WorkflowRunDetail
	if err := json.Unmarshal(row.Detail, &view); err != nil {
		return view, fmt.Errorf("decode run %s: %w", row.RunName, err)
	}
	if !confirmed {
		view.ObservedAt = &row.ObservedAt
	}
	// Token accounting ends by itself, which a stored report cannot show.
	if view.CompletedAt != nil && time.Since(*view.CompletedAt) > agentzv1alpha1.WorkflowRunTokenWindow {
		view.OrchestratorTokensPending = nil
	}
	switch {
	case row.DeleteRequested:
		view.StopRequested = new(gatewayapi.WorkflowRunDetailStopDelete)
	case row.CancelRequestedBy.Valid:
		view.StopRequested = new(gatewayapi.WorkflowRunDetailStopCancel)
	}
	if len(row.Delivery) > 0 {
		view.DeliveryStatus = new(
			cmp.Or(gatewayapi.WorkflowDeliveryStatus(row.DeliveryStatus.String), gatewayapi.WorkflowDeliveryStatusPending),
		)
	}
	return view, nil
}

func runSummaryView(detail gatewayapi.WorkflowRunDetail) gatewayapi.WorkflowRunSummary {
	summary := gatewayapi.WorkflowRunSummary{
		Name:            detail.Name,
		WorkflowName:    detail.WorkflowName,
		TriggerType:     detail.TriggerType,
		ScheduleName:    detail.ScheduleName,
		WebhookApiKeyId: detail.WebhookApiKeyId,
		StageCounts:     detail.StageCounts,
		TimeoutSeconds:  detail.TimeoutSeconds,
		Status:          detail.Status,
		Reason:          detail.Reason,
		Message:         detail.Message,
		Quiet:           detail.Quiet,
		Revision:        detail.Revision,
		ObservedAt:      detail.ObservedAt,
		DeliveryStatus:  detail.DeliveryStatus,
		ScheduledFor:    detail.ScheduledFor,
		CreatedAt:       detail.CreatedAt,
		StartedAt:       detail.StartedAt,
		CompletedAt:     detail.CompletedAt,
		DurationSeconds: detail.DurationSeconds,
	}
	if detail.StopRequested != nil {
		summary.StopRequested = new(gatewayapi.WorkflowRunSummaryStopRequested(*detail.StopRequested))
	}
	return summary
}

// visibleRun lets the caller see a run delivered into a chat only when they can
// see that chat.
func (s *Service) visibleRun(ctx context.Context, a resourceAccess, row gatewaydb.WorkflowRun) (bool, error) {
	if len(row.Delivery) == 0 {
		return true, nil
	}
	var delivery agentzv1alpha1.WorkflowDelivery
	if err := json.Unmarshal(row.Delivery, &delivery); err != nil {
		return false, fmt.Errorf("decode delivery of run %s: %w", row.RunName, err)
	}
	err := s.authorizeWorkflowDelivery(ctx, a, row.AgentName, &delivery)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

// placedRunList returns the runs of a workflow the caller can see, newest first,
// and whether their cluster just confirmed them.
func (s *Service) placedRunList(ctx context.Context, a resourceAccess, query gatewaydb.GatewayListWorkflowRunsParams) ([]gatewaydb.WorkflowRun, bool, error) {
	err := s.syncPlacedRuns(ctx, a)
	confirmed := err == nil
	if err != nil {
		slog.InfoContext(ctx, "serve last confirmed runs", "workspace", a.workspaceID, "err", err)
	}
	query.TenantNamespace = a.namespace
	deliveries, err := s.db.queries.GatewayListWorkflowRunDeliveries(ctx, gatewaydb.GatewayListWorkflowRunDeliveriesParams{
		TenantNamespace: a.namespace,
		AgentName:       query.AgentName,
		WorkflowName:    query.WorkflowName,
	})
	if err != nil {
		return nil, false, fmt.Errorf("list workflow run deliveries: %w", err)
	}
	// Only explicitly authorized deliveries can enter the page, even if new runs arrive.
	query.VisibleDeliveries = nil
	for _, d := range deliveries {
		seen, err := s.visibleRun(ctx, a, gatewaydb.WorkflowRun{
			AgentName: query.AgentName,
			RunName:   d.RunName,
			Delivery:  d.Delivery,
		})
		if err != nil {
			return nil, false, err
		}
		if seen {
			query.VisibleDeliveries = append(query.VisibleDeliveries, string(d.Delivery))
		}
	}
	rows, err := s.db.queries.GatewayListWorkflowRuns(ctx, query)
	if err != nil {
		return nil, false, fmt.Errorf("list workflow runs: %w", err)
	}
	return rows, confirmed, nil
}

func (s *Service) writePlacedRuns(w http.ResponseWriter, r *http.Request, a resourceAccess, agent, workflowName string, params gatewayapi.ListWorkflowRunsParams, limit, offset int) {
	// A NUL cannot match a stored key or be represented in PostgreSQL jsonb.
	if id := params.WebhookApiKeyId; id != nil && strings.ContainsRune(*id, 0) {
		apiutil.WriteJSON(w, http.StatusOK, gatewayapi.ListWorkflowRunsResponse{
			WorkflowRuns: []gatewayapi.WorkflowRunSummary{},
		})
		return
	}
	// The four filter fields have the same JSON names and values as the stored detail.
	params.Limit, params.PageToken = nil, nil
	filters, err := json.Marshal(params)
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	rows, confirmed, err := s.placedRunList(r.Context(), a, gatewaydb.GatewayListWorkflowRunsParams{
		AgentName:    agent,
		WorkflowName: workflowName,
		Filters:      filters,
		PageSize:     int32(limit + 1),
		PageOffset:   int64(offset),
	})
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	resp := gatewayapi.ListWorkflowRunsResponse{}
	if len(rows) > limit {
		rows = rows[:limit]
		resp.NextPageToken = encodeOffsetToken(offset + limit)
	}
	resp.WorkflowRuns = make([]gatewayapi.WorkflowRunSummary, len(rows))
	for i, row := range rows {
		view, err := runView(row, confirmed)
		if err != nil {
			apiutil.WriteError(w, r, apiutil.RequestFailed(err))
			return
		}
		resp.WorkflowRuns[i] = runSummaryView(view)
	}
	apiutil.WriteJSON(w, http.StatusOK, resp)
}

func (s *Service) latestPlacedRuns(ctx context.Context, a resourceAccess, agents []string) (map[workflowstore.Key]gatewayapi.WorkflowRunSummary, error) {
	confirmed := s.syncPlacedRuns(ctx, a) == nil
	rows, err := s.db.queries.GatewayLatestWorkflowRuns(ctx, gatewaydb.GatewayLatestWorkflowRunsParams{
		TenantNamespace: a.namespace,
		AgentNames:      agents,
	})
	if err != nil {
		return nil, fmt.Errorf("list latest workflow runs: %w", err)
	}
	runs := make(map[workflowstore.Key]gatewayapi.WorkflowRunSummary, len(rows))
	for _, row := range rows {
		view, err := runView(row, confirmed)
		if err != nil {
			return nil, err
		}
		runs[workflowstore.Key{AgentName: row.AgentName, WorkflowName: row.WorkflowName}] = runSummaryView(view)
	}
	return runs, nil
}

// placedWebhookTriggers lists the newest run of each webhook key.
func (s *Service) placedWebhookTriggers(ctx context.Context, a resourceAccess, agent, workflowName string) ([]gatewayapi.WorkflowWebhookTrigger, error) {
	if err := s.syncPlacedRuns(ctx, a); err != nil {
		slog.InfoContext(ctx, "serve last confirmed webhook runs", "workspace", a.workspaceID, "err", err)
	}
	rows, err := s.db.queries.GatewayListWebhookRuns(ctx, gatewaydb.GatewayListWebhookRunsParams{
		TenantNamespace: a.namespace,
		AgentName:       agent,
		WorkflowName:    workflowName,
	})
	if err != nil {
		return nil, fmt.Errorf("list webhook runs: %w", err)
	}
	items := make([]gatewayapi.WorkflowWebhookTrigger, len(rows))
	for i, row := range rows {
		items[i] = gatewayapi.WorkflowWebhookTrigger{
			ApiKeyId:        row.ApiKeyID,
			LastTriggeredAt: row.CreatedAt,
			WorkflowName:    row.WorkflowName,
		}
	}
	return items, nil
}

// placedRun is a run as its cluster describes it now, or last did.
type placedRun struct {
	row        gatewaydb.WorkflowRun
	view       gatewayapi.WorkflowRunDetail
	definition []byte
	// pruned runs left only their record and delivery receipt.
	pruned bool
}

func runNotFound(name string) *apiutil.APIError {
	return apiutil.NotFound("get workflow run not found", fmt.Errorf("workflow run %q not found", name))
}

func (s *Service) readPlacedRun(ctx context.Context, a resourceAccess, agent, workflowName, name string, withDefinition bool) (placedRun, *apiutil.APIError) {
	var run placedRun
	item, err := s.livePlacedRun(ctx, a, agent, workflowName, name, withDefinition)
	missing := status.Code(err) == codes.NotFound && !link.Undelivered(err)
	if err == nil {
		run.definition = item.DefinitionJson
		if err := s.observeRuns(ctx, a, time.Now(), item); err != nil {
			return run, apiutil.RequestFailed(err)
		}
	}
	confirmed := err == nil
	stored := gatewaydb.GatewayGetWorkflowRunParams{
		TenantNamespace: a.namespace,
		AgentName:       agent,
		WorkflowName:    workflowName,
		RunName:         name,
	}
	run.row, err = s.db.queries.GatewayGetWorkflowRun(ctx, stored)
	if err != nil {
		return run, mapGatewayStoreError("get workflow run", err)
	}
	if missing {
		run.pruned = true
		err := s.db.queries.GatewayForgetWorkflowRun(ctx, gatewaydb.GatewayForgetWorkflowRunParams{
			InstallationID: run.row.InstallationID,
			RunUid:         run.row.RunUid,
		})
		if err != nil {
			return run, apiutil.RequestFailed(err)
		}
		// Only a pruned run with a delivery receipt is still there.
		run.row, err = s.db.queries.GatewayGetWorkflowRun(ctx, stored)
		if err != nil {
			return run, mapGatewayStoreError("get workflow run", err)
		}
	}
	visible, err := s.visibleRun(ctx, a, run.row)
	if err != nil {
		return run, apiutil.RequestFailed(err)
	}
	if !visible {
		return run, runNotFound(name)
	}
	// A pruned run can no longer change.
	run.view, err = runView(run.row, confirmed || missing)
	if err != nil {
		return run, apiutil.RequestFailed(err)
	}
	return run, nil
}

func (s *Service) livePlacedRun(ctx context.Context, a resourceAccess, agent, workflowName, name string, withDefinition bool) (*pb.WorkflowRunRecord, error) {
	ref, apiErr := s.agentRef(ctx, a, agent)
	if apiErr != nil {
		return nil, apiErr
	}
	client, err := s.workflowClient(a)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, runsCallTimeout)
	defer cancel()
	return client.GetRun(ctx, &pb.GetRunRequest{
		Agent:        ref,
		WorkflowName: workflowName,
		Name:         name,
		Definition:   withDefinition,
	})
}

func (s *Service) placedRunDefinition(ctx context.Context, a resourceAccess, agent, workflowName, name string) (gatewayapi.Workflow, *apiutil.APIError) {
	var definition gatewayapi.Workflow
	run, apiErr := s.readPlacedRun(ctx, a, agent, workflowName, name, true)
	if apiErr != nil {
		return definition, apiErr
	}
	raw := run.definition
	if raw == nil {
		revision, err := uuid.Parse(ptr.Deref(run.view.Revision, ""))
		if err != nil {
			return definition, apiutil.RequestFailed(fmt.Errorf("run %s has no revision: %w", name, err))
		}
		raw, err = s.db.queries.GatewayGetWorkflowRevision(ctx, gatewaydb.GatewayGetWorkflowRevisionParams{
			OperationID:     revision,
			TenantNamespace: a.namespace,
			AgentName:       agent,
			WorkflowName:    workflowName,
		})
		if err != nil {
			return definition, mapGatewayStoreError("read workflow revision", err)
		}
	}
	if err := json.Unmarshal(raw, &definition); err != nil {
		return definition, apiutil.RequestFailed(fmt.Errorf("decode run definition: %w", err))
	}
	definition.AgentName, definition.WorkflowName = agent, workflowName
	return definition, nil
}

// startPlacedRun asks a cluster to admit one run. The cluster names it after
// the request key, so repeating the call cannot admit two.
func (s *Service) startPlacedRun(ctx context.Context, a resourceAccess, agent string, req *pb.StartRunRequest, retryable bool) (gatewayapi.WorkflowRunSummary, *apiutil.APIError) {
	var zero gatewayapi.WorkflowRunSummary
	ref, apiErr := s.agentRef(ctx, a, agent)
	if apiErr != nil {
		return zero, apiErr
	}
	publications, err := workflowPublications(ctx, s.db.queries, a, []string{agent}, req.WorkflowName)
	if err != nil {
		return zero, apiutil.RequestFailed(err)
	}
	publication, ok := publications[workflowstore.Key{AgentName: agent, WorkflowName: req.WorkflowName}]
	switch {
	case !ok:
		return zero, apiutil.NotFound("workflow not found", workflowstore.ErrWorkflowNotFound)
	case publication.Action == "delete" && publication.Outcome == "pending":
		return zero, apiutil.Conflict("This workflow is being deleted", errors.New("workflow deletion pending"))
	case !publication.ActiveID.Valid:
		return zero, apiutil.Conflict(
			"The cluster has not confirmed the first version of this workflow yet",
			errors.New("workflow has no active revision"),
		)
	}
	if err := s.applyScheduleRestrictions(ctx, a, agent); err != nil {
		return zero, configurationError(err)
	}
	client, err := s.workflowClient(a)
	if err != nil {
		return zero, configurationError(err)
	}
	if len(req.InputsJson) > maxWorkflowMessage {
		message := "These inputs are too large for a customer cluster. Pass a reference to the data instead"
		return zero, apiutil.NewError(http.StatusRequestEntityTooLarge, "request_too_large", message, errBadRequest)
	}
	req.Agent = ref
	start := func() (*pb.WorkflowRunRecord, error) {
		ctx, cancel := context.WithTimeout(ctx, workflowCallTimeout)
		defer cancel()
		return client.StartRun(ctx, req)
	}
	item, err := start()
	unknown := func(err error) bool {
		code := status.Code(err)
		return !link.Undelivered(err) && (code == codes.Unavailable || code == codes.DeadlineExceeded || code == codes.Unknown)
	}
	uncertain := err != nil && unknown(err)
	if uncertain {
		item, err = start()
	}
	if err != nil && (unknown(err) || uncertain && link.Undelivered(err)) {
		message := "The connection was lost before the cluster answered, so this run may have started. Check the workflow's runs before you start another."
		if retryable {
			message = "The connection was lost before the cluster answered. Retry with the same Idempotency-Key to get the run it started."
		}
		return zero, apiutil.NewError(http.StatusServiceUnavailable, "run_outcome_unknown", message, err)
	}
	if err != nil {
		return zero, workflowError(err)
	}
	if err := s.observeRuns(ctx, a, time.Now(), item); err != nil {
		// The run exists. The next read of the cluster records it.
		slog.WarnContext(ctx, "record started run", "workspace", a.workspaceID, "run", item.Name, "err", err)
	}
	var detail gatewayapi.WorkflowRunDetail
	if err := json.Unmarshal(item.DetailJson, &detail); err != nil {
		return zero, apiutil.RequestFailed(err)
	}
	if len(item.DeliveryJson) > 0 {
		detail.DeliveryStatus = new(gatewayapi.WorkflowDeliveryStatusPending)
	}
	return runSummaryView(detail), nil
}

type stopRunArgs struct {
	InstallationID uuid.UUID `json:"installation_id" river:"unique"`
	RunUID         string    `json:"run_uid" river:"unique"`
	OrganizationID string    `json:"organization_id"`
}

// Kind identifies the delivery of a run's cancellation or deletion.
func (stopRunArgs) Kind() string { return "stop_workflow_run" }

// stopPlacedRun records a cancellation or deletion before asking the cluster for
// it, and reports whether the cluster confirmed it.
func (s *Service) stopPlacedRun(ctx context.Context, a resourceAccess, run placedRun, canceledBy *string) (bool, *apiutil.APIError) {
	params := gatewaydb.GatewayRequestWorkflowRunStopParams{
		InstallationID:  run.row.InstallationID,
		RunUid:          run.row.RunUid,
		DeleteRequested: canceledBy == nil,
	}
	if canceledBy != nil {
		params.CancelRequestedBy = pgtype.Text{String: *canceledBy, Valid: true}
	}
	err := pgx.BeginFunc(ctx, s.db.pool, func(tx pgx.Tx) error {
		n, err := gatewaydb.New(tx).GatewayRequestWorkflowRunStop(ctx, params)
		if err != nil {
			return err
		}
		if n == 0 {
			return runNotFound(run.row.RunName)
		}
		args := stopRunArgs{
			InstallationID: run.row.InstallationID,
			RunUID:         run.row.RunUid,
			OrganizationID: a.organizationID,
		}
		_, err = s.cleanup.InsertTx(ctx, tx, args, &river.InsertOpts{Queue: clusterQueue, ScheduledAt: time.Now().Add(runStopRetry)})
		return err
	})
	if err != nil {
		return false, mapGatewayStoreError("stop workflow run", err)
	}
	deadline := time.Now().Add(runStopWait)
	for {
		call, cancel := context.WithTimeout(ctx, runsCallTimeout)
		done, err := s.applyRunStop(call, a, run.row.InstallationID, run.row.RunUid)
		cancel()
		if errors.Is(err, workflowstore.ErrWorkflowRunTerminal) {
			return false, apiutil.Conflict("workflow run already finished", err)
		}
		if err != nil {
			slog.InfoContext(ctx, "run stop waits for the cluster", "workspace", a.workspaceID, "run", run.row.RunName, "err", err)
			return false, nil
		}
		if done || time.Now().Add(runStopPoll).After(deadline) {
			return done, nil
		}
		select {
		case <-ctx.Done():
			return false, nil
		case <-time.After(runStopPoll):
		}
	}
}

// applyRunStop repeats safely until the cluster confirms the stop.
func (s *Service) applyRunStop(ctx context.Context, a resourceAccess, installation uuid.UUID, runUID string) (bool, error) {
	row, err := s.db.queries.GatewayGetWorkflowRunByUID(ctx, gatewaydb.GatewayGetWorkflowRunByUIDParams{
		InstallationID: installation,
		RunUid:         runUID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	if !row.DeleteRequested && !row.CancelRequestedBy.Valid {
		return true, nil
	}
	client, err := s.workflowClient(a)
	if err != nil {
		return false, err
	}
	ref := &pb.WorkflowRunRef{
		Agent:        &pb.AgentRef{Scope: a.configurationScope(), Name: row.AgentName},
		WorkflowName: row.WorkflowName,
		Name:         row.RunName,
		Uid:          row.RunUid,
	}
	if row.DeleteRequested {
		deletion, err := client.DeleteRun(ctx, ref)
		if err != nil || !deletion.Complete {
			return false, err
		}
		return true, s.db.queries.GatewayForgetWorkflowRun(ctx, gatewaydb.GatewayForgetWorkflowRunParams{
			InstallationID: installation,
			RunUid:         runUID,
		})
	}
	canceler := row.CancelRequestedBy.String
	message := "Canceled"
	if canceler != "" {
		actors, err := s.resourceActors(ctx, canceler)
		if err != nil {
			return false, err
		}
		if name := ptr.Deref(actors[canceler].Name, ""); name != "" {
			message += " by " + name
		}
	}
	item, err := client.CancelRun(ctx, &pb.CancelRunRequest{Run: ref, UserId: canceler, Message: message})
	code := status.Code(err)
	if err != nil && !link.Undelivered(err) && (code == codes.FailedPrecondition || code == codes.NotFound) {
		clearErr := s.db.queries.GatewayClearWorkflowRunCancel(ctx, gatewaydb.GatewayClearWorkflowRunCancelParams{
			InstallationID: installation,
			RunUid:         runUID,
		})
		return false, errors.Join(workflowstore.ErrWorkflowRunTerminal, clearErr)
	}
	if err != nil {
		return false, err
	}
	if err := s.observeRuns(ctx, a, time.Now(), item); err != nil {
		return false, err
	}
	return true, s.db.queries.GatewayClearWorkflowRunCancel(ctx, gatewaydb.GatewayClearWorkflowRunCancelParams{
		InstallationID: installation,
		RunUid:         runUID,
	})
}

func (s *Service) deliverRunStop(ctx context.Context, job *river.Job[stopRunArgs]) error {
	row, err := s.db.queries.GatewayGetWorkflowRunByUID(ctx, gatewaydb.GatewayGetWorkflowRunByUIDParams{
		InstallationID: job.Args.InstallationID,
		RunUid:         job.Args.RunUID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	workspace, err := s.db.queries.GatewayGetWorkspace(ctx, gatewaydb.GatewayGetWorkspaceParams{
		ID:             row.WorkspaceID,
		OrganizationID: job.Args.OrganizationID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	done, err := s.applyRunStop(ctx, placedAgentAccess(workspace), job.Args.InstallationID, job.Args.RunUID)
	switch {
	case done || errors.Is(err, workflowstore.ErrWorkflowRunTerminal):
		return nil
	case link.Undelivered(err):
		return river.JobSnooze(clusterWait)
	case err != nil:
		slog.WarnContext(ctx, "stop workflow run", "workspace", row.WorkspaceID, "run", row.RunName, "err", err)
	}
	return river.JobSnooze(runStopRetry)
}

// watchPlacedRun streams one run with its steps. While its cluster cannot be
// reached the stream shows the last confirmed state and keeps trying.
func (s *Service) watchPlacedRun(a resourceAccess, agent, workflowName, name string) *stream {
	sent := map[string]string{}
	changed := func(key string, item any) bool {
		raw, _ := json.Marshal(item)
		if sent[key] == string(raw) {
			return false
		}
		sent[key] = string(raw)
		return true
	}
	return &stream{
		update: func(ctx context.Context, out sseWriter) (time.Duration, error) {
			run, apiErr := s.readPlacedRun(ctx, a, agent, workflowName, name, false)
			if apiErr != nil && apiErr.Status == http.StatusNotFound {
				return 0, io.EOF
			}
			if apiErr != nil {
				return 0, apiErr
			}
			event := gatewayapi.WatchWorkflowRunEvent{
				Batches: []gatewayapi.RunBatch{},
				Steps:   []gatewayapi.RunStep{},
			}
			var current gatewayapi.GetStepsResponse
			if run.view.ObservedAt == nil && !run.pruned {
				current, apiErr = s.remoteSteps(ctx, agent, gatewayapi.StepScopeKindWorkflow, name, gatewayapi.GetStepsParams{})
				if apiErr != nil {
					slog.InfoContext(ctx, "read run steps", "workspace", a.workspaceID, "run", name, "err", apiErr.Cause)
				}
			}
			running := run.view.Status == gatewayapi.WorkflowRunStatusPending || run.view.Status == gatewayapi.WorkflowRunStatusRunning
			live := running || apiErr != nil || run.view.StopRequested != nil || run.view.OrchestratorTokensPending != nil ||
				slices.ContainsFunc(current.Steps, func(step gatewayapi.RunStep) bool { return !steps.Finished(step.Status) })
			var refresh time.Duration
			switch {
			case run.view.ObservedAt != nil:
				refresh = runsRetry
			case live:
				refresh = stepRefresh
			case ptr.Deref(run.view.DeliveryStatus, "") == gatewayapi.WorkflowDeliveryStatusPending:
				refresh = runsRefresh
			}
			details := []gatewayapi.WorkflowRunDetail{run.view}
			if err := s.resolveCanceledBy(ctx, details); err != nil {
				return 0, err
			}
			if changed("run", details[0]) {
				event.Run = &details[0]
			}
			for _, batch := range current.Batches {
				if changed(batch.Id, batch) {
					event.Batches = append(event.Batches, batch)
				}
			}
			for _, step := range current.Steps {
				if changed(step.Id, step) {
					event.Steps = append(event.Steps, step)
				}
			}
			if event.Run == nil && len(event.Batches) == 0 && len(event.Steps) == 0 {
				return refresh, nil
			}
			return refresh, out.send("", event)
		},
	}
}

func (s *Service) watchPlacedRuns(a resourceAccess, agent, workflowName string, names []string) *stream {
	query := gatewaydb.GatewayListWorkflowRunsParams{
		AgentName:    agent,
		WorkflowName: workflowName,
		RunNames:     names,
		Filters:      []byte("{}"),
	}
	if len(names) == 0 {
		query.PageSize = 200
	}
	sent := sentItems[gatewayapi.WorkflowRunDetail]{}
	return &stream{
		update: func(ctx context.Context, out sseWriter) (time.Duration, error) {
			rows, confirmed, err := s.placedRunList(ctx, a, query)
			if err != nil {
				return 0, err
			}
			views := make([]gatewayapi.WorkflowRunDetail, len(rows))
			live := make(map[string]bool, len(rows))
			for i, row := range rows {
				view, err := runView(row, confirmed)
				if err != nil {
					return 0, err
				}
				views[i] = view
				live[view.Name] = true
			}
			var gone []string
			for name := range sent {
				if !live[name] {
					gone = append(gone, name)
				}
			}
			var deleted []gatewayapi.WorkflowRunDetail
			for _, name := range gone {
				item, _ := sent.forget(name)
				deleted = append(deleted, item)
			}
			if len(deleted) > 0 {
				err := out.send("DELETE", gatewayapi.WatchWorkflowRunsEvent{WorkflowRuns: deleted})
				if err != nil {
					return 0, err
				}
			}
			if err := s.resolveCanceledBy(ctx, views); err != nil {
				return 0, err
			}
			changed, err := sent.changed(views, func(item gatewayapi.WorkflowRunDetail) string { return item.Name })
			if err != nil {
				return 0, err
			}
			refresh := runsRefresh
			if !confirmed {
				refresh = runsRetry
			}
			if len(changed) == 0 {
				return refresh, nil
			}
			return refresh, out.send("", gatewayapi.WatchWorkflowRunsEvent{WorkflowRuns: changed})
		},
	}
}
