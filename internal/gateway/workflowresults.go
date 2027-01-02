package gateway

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/riverqueue/river"
	"golang.org/x/sync/errgroup"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/util/retry"

	"github.com/accuknox/agentz/internal/authorization"
	gatewaydb "github.com/accuknox/agentz/internal/gateway/db"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	"github.com/accuknox/agentz/internal/gateway/workflow"
	pb "github.com/accuknox/agentz/internal/runtime/runtimepb"
	"github.com/accuknox/agentz/internal/workflow/results"
	api "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

type pendingResultsArgs struct{}

// Kind identifies the sweep that collects results workers still hold.
func (pendingResultsArgs) Kind() string { return "pending_worker_results" }

type resultSource struct {
	gatewaydb.GatewayPendingResultsRow
	receive func(context.Context, uuid.UUID, string) (more bool, err error)
	repeat  bool
}

// A missed notification or a failed exchange is repaired from the next report.
func (s *Service) receivePendingResults(ctx context.Context, _ *river.Job[pendingResultsArgs]) error {
	if s.clusters == nil {
		return nil
	}
	rows, err := s.db.queries.GatewayPendingResults(ctx)
	if err != nil {
		return err
	}
	steps := func(ctx context.Context, installation uuid.UUID, org string) (bool, error) {
		return false, s.receiveStepResults(ctx, installation, org)
	}
	queue := make(chan resultSource, 2*len(rows))
	for _, row := range rows {
		if row.Workflows {
			queue <- resultSource{row, s.receiveWorkflowResults, false}
		}
		if row.Steps {
			queue <- resultSource{row, steps, false}
		}
	}
	// Repeats queue behind every first page. None starts after five seconds, though one already running may outlast the sweep interval.
	started := time.Now()
	var group sync.WaitGroup
	for range 4 {
		group.Go(func() {
			for ctx.Err() == nil {
				select {
				case next := <-queue:
					if next.repeat && time.Since(started) >= 5*time.Second {
						continue
					}
					call, cancel := context.WithTimeout(ctx, 10*time.Second)
					more, err := next.receive(call, next.InstallationID, next.OrganizationID)
					cancel()
					if err != nil {
						slog.WarnContext(
							ctx, "receive worker results", slog.String("installation", next.InstallationID.String()),
							slog.Any("err", err),
						)
						continue
					}
					if more {
						next.repeat = true
						queue <- next
					}
				default:
					return
				}
			}
		})
	}
	group.Wait()
	return nil
}

func (s *Service) receiveWorkflowResults(ctx context.Context, installation uuid.UUID, org string) (more bool, err error) {
	client := pb.NewWorkflowResultsClient(s.clusters.Conn(installation))
	ref := &pb.WorkflowResultScope{
		InstallationId: installation.String(),
		OrganizationId: org,
	}
	page, err := client.Pending(ctx, ref)
	if err != nil {
		return false, err
	}
	var failed error
	// A serial round trip per result dominates a page. Four fit in the exchanges a link keeps ready for interactive calls.
	var receipts errgroup.Group
	receipts.SetLimit(4)
	for _, item := range page.Results {
		var result results.Completion
		malformed := item.Etag == "" || len(item.ResultJson) > results.MaxBytes
		if malformed || json.Unmarshal(item.ResultJson, &result) != nil {
			failed = errors.New("invalid pending workflow result")
			continue
		}
		identity := api.InstallationIdentity{
			InstallationID: installation.String(),
			OrganizationID: org,
		}
		if err := result.Validate(identity); err != nil {
			failed = err
			continue
		}
		digest := sha256.Sum256(item.ResultJson)
		if err := s.commitWorkflowResult(ctx, installation, &result, digest[:]); err != nil {
			failed = err
			continue
		}
		receipts.Go(func() error {
			_, err := client.Acknowledge(ctx, &pb.WorkflowResultReceipt{
				Scope:        ref,
				WorkspaceUid: result.Run.Spec.Delivery.WorkspaceUID,
				RunUid:       string(result.Run.UID),
				Etag:         item.Etag,
			})
			return err
		})
	}
	if err := receipts.Wait(); err != nil {
		failed = err
	}
	return page.More && len(page.Results) > 0, failed
}

// A receipt outlives both the chat input and the run. No worker call holds a database lock.
func (s *Service) commitWorkflowResult(ctx context.Context, installation uuid.UUID, c *results.Completion, digest []byte) error {
	run := &c.Run
	d := run.Spec.Delivery
	key := gatewaydb.GatewayGetWorkflowResultReceiptParams{
		InstallationID: installation,
		RunUid:         string(run.UID),
	}
	release, err := s.lockChatInputs(ctx, c.WorkspaceID, run.Spec.AgentName, d.SessionID, "")
	if err != nil {
		return err
	}
	defer release()
	record := func(tx pgx.Tx) error {
		q := gatewaydb.New(tx)
		receipt, err := q.GatewayGetWorkflowResultReceipt(ctx, key)
		if err == nil {
			if !bytes.Equal(receipt.Digest, digest) {
				return errors.New("workflow result conflicts with committed receipt")
			}
			return nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		var scheduleUID string
		if run.Spec.ScheduleRef != nil {
			scheduleUID = string(metav1.GetControllerOf(run).UID)
		}
		allowed, err := workflowResultAllowed(ctx, q, installation, c, scheduleUID)
		if err != nil {
			return err
		}
		outcome := gatewayapi.WorkflowDeliveryStatusUndeliverable
		switch {
		case run.Status.Quiet:
			outcome = gatewayapi.WorkflowDeliveryStatusQuiet
		case allowed:
			n, err := enqueueWorkflowResult(ctx, q, c.WorkspaceID, run)
			if err != nil {
				return err
			}
			if n != 1 {
				return errors.New("workflow result enqueue was not confirmed")
			}
			outcome = gatewayapi.WorkflowDeliveryStatusEnqueued
		}
		view := workflow.RunDetail(run)
		// This snapshot survives pruning. Only a live run can still report usage.
		view.OrchestratorTokensPending = nil
		detail, err := json.Marshal(view)
		if err != nil {
			return err
		}
		delivery, err := json.Marshal(d)
		if err != nil {
			return err
		}
		recordErr := q.GatewayRecordWorkflowResult(ctx, gatewaydb.GatewayRecordWorkflowResultParams{
			InstallationID: installation,
			OrganizationID: c.Installation.OrganizationID,
			WorkspaceID:    c.WorkspaceID,
			WorkerUid:      d.WorkspaceUID,
			AgentName:      run.Spec.AgentName,
			AgentUid:       d.AgentUID,
			WorkflowName:   run.Spec.WorkflowName,
			RunUid:         string(run.UID),
			RunName:        run.Name,
			ScheduleUid:    scheduleUID,
			Detail:         detail,
			Delivery:       delivery,
			CreatedAt:      run.CreationTimestamp.Time,
			DeliveryStatus: string(outcome),
		})
		if recordErr != nil {
			return recordErr
		}
		return q.GatewayRecordWorkflowResultReceipt(ctx, gatewaydb.GatewayRecordWorkflowResultReceiptParams{
			InstallationID: installation,
			RunUid:         string(run.UID),
			Digest:         digest,
			Outcome:        string(outcome),
		})
	}
	conflicted := func(err error) bool {
		conflict, ok := errors.AsType[*pgconn.PgError](err)
		return ok && (conflict.Code == "40001" || conflict.Code == "40P01")
	}
	commit := func() error {
		return pgx.BeginTxFunc(ctx, s.db.pool, pgx.TxOptions{IsoLevel: pgx.Serializable}, record)
	}
	return retry.OnError(retry.DefaultRetry, conflicted, commit)
}

func workflowResultAllowed(ctx context.Context, q *gatewaydb.Queries, installation uuid.UUID, c *results.Completion, scheduleUID string) (bool, error) {
	run := &c.Run
	d := run.Spec.Delivery
	org := c.Installation.OrganizationID
	existing, err := q.GatewayLockWorkflowResultRun(ctx, gatewaydb.GatewayLockWorkflowResultRunParams{
		InstallationID: installation,
		RunUid:         string(run.UID),
	})
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return false, err
	}
	if err == nil {
		var original api.WorkflowDelivery
		decodeErr := json.Unmarshal(existing.Delivery, &original)
		sameAgent := existing.WorkspaceID == c.WorkspaceID && existing.AgentName == run.Spec.AgentName
		sameRun := existing.WorkflowName == run.Spec.WorkflowName && existing.RunName == run.Name && existing.ScheduleUid == scheduleUID
		if !sameAgent || !sameRun || decodeErr != nil || original != *d {
			return false, errors.New("workflow result disagrees with the admitted run")
		}
		if existing.DeleteRequested {
			return false, nil
		}
	}
	target, err := q.GatewayLockWorkflowDestination(ctx, gatewaydb.GatewayLockWorkflowDestinationParams{
		InstallationID: installation,
		OrganizationID: org,
		WorkspaceID:    c.WorkspaceID,
		WorkerUid:      d.WorkspaceUID,
		AgentName:      run.Spec.AgentName,
		SessionID:      d.SessionID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	sameSession := target.Generation == d.Generation && target.CreatedAt.Time.UnixMicro() == d.SessionCreatedAt
	if !sameSession || target.KubernetesUid != d.AgentUID {
		return false, nil
	}
	if scheduleUID != "" {
		schedule, err := q.GatewayLockWorkflowSchedule(ctx, gatewaydb.GatewayLockWorkflowScheduleParams{
			WorkspaceID:   c.WorkspaceID,
			KubernetesUid: scheduleUID,
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return false, nil
		}
		if err != nil {
			return false, fmt.Errorf("confirm workflow schedule: %w", err)
		}
		sameScope := schedule.InstallationID == installation && schedule.OrganizationID == org && schedule.AgentName == run.Spec.AgentName
		sameSchedule := schedule.WorkflowName == run.Spec.WorkflowName && schedule.Name == run.Spec.ScheduleRef.Name
		retired := schedule.Restriction == "delete" || schedule.DeletedAt.Valid
		if !sameScope || !sameSchedule || retired {
			return false, nil
		}
	}
	_, err = q.GatewayShareActiveOrganizationMember(ctx, gatewaydb.GatewayShareActiveOrganizationMemberParams{
		OrganizationID: org,
		UserID:         d.ActorID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	effective, err := authorization.New(q).Resolve(ctx, authorization.Subject{OrganizationID: org, UserID: d.ActorID})
	if err != nil {
		return false, err
	}
	actor := resourceAccess{
		organizationID: org,
		workspaceID:    c.WorkspaceID,
		userID:         d.ActorID,
		effective:      effective,
	}
	return resolveAgentUseAccess(ctx, q, actor, run.Spec.AgentName)
}
