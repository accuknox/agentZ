package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	gatewaydb "github.com/accuknox/agentz/internal/gateway/db"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	"github.com/accuknox/agentz/internal/runtime"
	"github.com/accuknox/agentz/internal/runtime/runtimepb"
)

type provisionWorkspaceArgs struct {
	OrganizationID string    `json:"organization_id"`
	WorkspaceID    string    `json:"workspace_id"`
	InstallationID uuid.UUID `json:"installation_id"`
}

// Kind identifies the job that creates a workspace on its cluster.
func (provisionWorkspaceArgs) Kind() string { return "provision_workspace" }

func (s *Service) enqueueWorkspace(ctx context.Context, tx pgx.Tx, org, id string, installation uuid.UUID) error {
	_, err := s.cleanup.InsertTx(ctx, tx, provisionWorkspaceArgs{
		OrganizationID: org,
		WorkspaceID:    id,
		InstallationID: installation,
	}, &river.InsertOpts{Queue: clusterQueue})
	return err
}

func workerWorkspaceRef(row gatewaydb.Workspace) *runtimepb.WorkspaceRef {
	return &runtimepb.WorkspaceRef{
		OrganizationId: row.OrganizationID,
		WorkspaceId:    row.ID,
		Uid:            row.WorkerUid.String,
		InstallationId: uuid.UUID(row.InstallationID.Bytes).String(),
	}
}

func (s *Service) provisionWorkerWorkspace(ctx context.Context, job *river.Job[provisionWorkspaceArgs]) error {
	row, err := s.db.queries.GatewayGetWorkspace(ctx, gatewaydb.GatewayGetWorkspaceParams{
		ID:             job.Args.WorkspaceID,
		OrganizationID: job.Args.OrganizationID,
	})
	if err != nil {
		return err
	}
	if !row.InstallationID.Valid || row.InstallationID.Bytes != job.Args.InstallationID {
		return errors.New("workspace placement mismatch")
	}
	if row.DeletedAt.Valid || row.State != gatewaydb.WorkspaceStateProvisioning {
		return nil
	}
	if s.clusters == nil {
		return river.JobSnooze(time.Minute)
	}
	conn := s.clusters.Conn(row.InstallationID.Bytes)
	call, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	result, err := runtimepb.NewWorkspacesClient(conn).Provision(call, &runtimepb.ProvisionWorkspaceRequest{
		Workspace: workerWorkspaceRef(row),
		Attempt:   row.ProvisioningAttempt,
	})
	if err != nil {
		switch status.Code(err) {
		case codes.FailedPrecondition, codes.PermissionDenied, codes.InvalidArgument:
			_, err = s.failWorkspaceProvisioning(ctx, row, "Workspace identity could not be verified. Contact a cluster administrator.")
			return err
		default:
			return river.JobSnooze(15 * time.Second)
		}
	}
	if err := s.bindWorkspaceUID(ctx, row, result.Uid); err != nil {
		return err
	}
	row.WorkerUid = pgtype.Text{String: result.Uid, Valid: true}
	switch result.State {
	case runtimepb.WorkspaceObservation_READY:
		// Members must never see a ready Workspace that is missing what it inherits.
		refused, err := s.applyInheritance(ctx, row, nil)
		if refused {
			_, err = s.failWorkspaceProvisioning(ctx, row,
				"An inherited resource is no longer available on this cluster. Retry to continue without it.")
			return err
		}
		if err != nil {
			return river.JobSnooze(15 * time.Second)
		}
		return pgx.BeginFunc(ctx, s.db.pool, func(tx pgx.Tx) error {
			q := gatewaydb.New(tx)
			changed, err := q.GatewayTransitionWorkspaceProvisioning(ctx, gatewaydb.GatewayTransitionWorkspaceProvisioningParams{
				ID:                  row.ID,
				OrganizationID:      row.OrganizationID,
				ProvisioningAttempt: row.ProvisioningAttempt,
				State:               gatewaydb.WorkspaceStateReady,
				UpdatedAt:           pgtype.Timestamptz{Time: time.Now(), Valid: true},
			})
			if err != nil || changed == 0 {
				return err
			}
			return createWorkspaceEventTrail(ctx, q, workspaceEventTrail{
				organizationID: row.OrganizationID,
				workspaceID:    row.ID,
				actorType:      gatewaydb.EventTrailActorSystem,
				action:         "workspace.ready",
				result:         gatewaydb.EventTrailResultSucceeded,
				before:         []gatewayapi.EventTrailField{{Field: gatewayapi.EventTrailFieldState, Value: "provisioning"}},
				after:          []gatewayapi.EventTrailField{{Field: gatewayapi.EventTrailFieldState, Value: "ready"}},
			})
		})
	case runtimepb.WorkspaceObservation_FAILED:
		_, err = s.failWorkspaceProvisioning(ctx, row, "Workspace setup failed. Retry provisioning or contact an administrator.")
		return err
	default:
		return river.JobSnooze(2 * time.Second)
	}
}

func (s *Service) bindWorkspaceUID(ctx context.Context, row gatewaydb.Workspace, uid string) error {
	if uid == "" || (row.WorkerUid.Valid && row.WorkerUid.String != uid) {
		return errors.New("workspace UID mismatch")
	}
	if row.WorkerUid.Valid {
		return nil
	}
	changed, err := s.db.queries.GatewayBindWorkerWorkspace(ctx, gatewaydb.GatewayBindWorkerWorkspaceParams{
		ID:             row.ID,
		OrganizationID: row.OrganizationID,
		InstallationID: row.InstallationID,
		WorkerUid:      pgtype.Text{String: uid, Valid: true},
	})
	if err != nil {
		return err
	}
	if changed == 0 {
		return river.JobSnooze(time.Second)
	}
	return nil
}

type frozenCredential struct{ ID uuid.UUID }

type frozenResource struct {
	*runtimepb.OwnedResource
	OperationID uuid.UUID `json:"operation_id"`
	Outcome     string
	Action      string
}

type workspaceSnapshot struct {
	Resources   []frozenResource
	Credentials []frozenCredential
	Agents      []*runtimepb.OwnedResource
	Schedules   []*runtimepb.OwnedResource
	Runs        []*runtimepb.OwnedResource
}

func (s *Service) removeWorkerWorkspace(ctx context.Context, row gatewaydb.Workspace, removal gatewaydb.WorkspaceRemoval, actor string) error {
	wait := func(next, problem string) error {
		_, err := s.db.queries.GatewayAdvanceWorkspaceRemoval(ctx, gatewaydb.GatewayAdvanceWorkspaceRemovalParams{
			WorkspaceID: row.ID,
			Phase:       removal.Phase,
			NextPhase:   next,
			Uid:         row.WorkerUid.String,
			Problem:     problem,
		})
		if err != nil {
			return err
		}
		if problem != "" {
			return river.JobSnooze(15 * time.Second)
		}
		return river.JobSnooze(2 * time.Second)
	}
	const offline = "Waiting for the cluster. Local work may continue until it reconnects."
	const conflict = "Cleanup paused. Ask the cluster administrator to verify the original workspace, resources and storage."
	const credentials = "Waiting for the cluster to confirm credential removal."
	if s.clusters == nil {
		return wait(removal.Phase, offline)
	}
	if !row.WorkerUid.Valid {
		// A create may have been admitted just before deletion and lost its reply.
		running := river.NewJobListParams().
			Kinds(provisionWorkspaceArgs{}.Kind()).
			States(rivertype.JobStateRunning).
			Where("args->>'workspace_id' = @workspace", river.NamedArgs{"workspace": row.ID}).
			First(1)
		active, err := s.cleanup.JobList(ctx, running)
		if err != nil {
			return err
		}
		if len(active.Jobs) > 0 {
			return river.JobSnooze(time.Second)
		}
	}
	client := runtimepb.NewWorkspacesClient(s.clusters.Conn(row.InstallationID.Bytes))
	call, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	var result *runtimepb.WorkspaceObservation
	var err error
	ref := workerWorkspaceRef(row)
	switch removal.Phase {
	case "work", "resources":
		var frozen workspaceSnapshot
		if err := json.Unmarshal(removal.Evidence, &frozen); err != nil {
			return err
		}
		resources := make([]*runtimepb.OwnedResource, 0, len(frozen.Resources))
		if len(frozen.Credentials) > 0 {
			// Send reservations first so older workers still prefer the
			// recorded connection if two creations used the same name.
			reserved := gatewaydb.GatewayListReservedGuardrailConnectionsParams{WorkspaceID: row.ID}
			for _, credential := range frozen.Credentials {
				reserved.Ids = append(reserved.Ids, credential.ID)
			}
			pending, err := s.db.queries.GatewayListReservedGuardrailConnections(call, reserved)
			if err != nil {
				return err
			}
			for _, connection := range pending {
				cfg, err := runtime.ParseGuardrailConfiguration(connection.Configuration)
				if err != nil {
					return err
				}
				if !cfg.New {
					continue
				}
				resources = append(resources, &runtimepb.OwnedResource{
					Kind:       guardrailKinds[guardrailConnections],
					Name:       connection.ResourceName,
					Uid:        connection.ResourceUid,
					ResourceId: connection.ResourceID.String(),
				})
			}
		}
		for _, item := range frozen.Resources {
			resources = append(resources, item.OwnedResource)
			// A lost save reply must be resolved while the original resource
			// still exists. Deletes are confirmed by the same removal below.
			repair := configurationRepairs[item.Kind]
			unresolved := removal.Phase == "work" && item.Outcome == "pending" && item.Action != "delete" && item.Uid != ""
			if !unresolved || repair == nil {
				continue
			}
			change, err := s.db.queries.ConfigurationAttempt(call, item.OperationID)
			if err != nil {
				return err
			}
			if change.Outcome == "pending" {
				failure := repair(s, call, configurationRepairAccess(change), change)
				if failure != nil && failure.Status >= 500 {
					return wait(removal.Phase, "Waiting for the cluster to confirm outstanding changes.")
				}
			}
		}
		byKind := map[string][]*runtimepb.OwnedResource{
			"Agent":            frozen.Agents,
			"WorkflowSchedule": frozen.Schedules,
			"WorkflowRun":      frozen.Runs,
		}
		for kind, items := range byKind {
			for _, item := range items {
				item.Kind = kind
			}
			resources = append(resources, items...)
		}
		result, err = client.PrepareRemoval(call, &runtimepb.WorkspaceRemoval{
			Workspace:     ref,
			ActorId:       actor,
			Resources:     resources,
			AgentsRemoved: removal.Phase == "resources",
		})
	case "namespace":
		result, err = client.Delete(call, ref)
	default:
		return fmt.Errorf("invalid workspace removal phase %q", removal.Phase)
	}
	if err != nil {
		switch status.Code(err) {
		case codes.PermissionDenied, codes.FailedPrecondition, codes.DataLoss:
			return wait(removal.Phase, conflict)
		case codes.Unimplemented:
			return wait(removal.Phase, "Update the cluster to continue workspace deletion.")
		default:
			return wait(removal.Phase, offline)
		}
	}
	if result.State == runtimepb.WorkspaceObservation_DELETED {
		if result.Uid != ref.Uid || row.WorkerUid.Valid && removal.Phase != "namespace" {
			return wait(removal.Phase, conflict)
		}
		settled, err := s.credentialsSettled(ctx, row, "")
		if err != nil {
			return err
		}
		if !settled {
			return wait(removal.Phase, credentials)
		}
		return nil
	}
	if err := s.bindWorkspaceUID(ctx, row, result.Uid); err != nil {
		return err
	}
	if result.State != runtimepb.WorkspaceObservation_SETTLED || !row.WorkerUid.Valid {
		return wait(removal.Phase, "")
	}
	if removal.Phase == "work" {
		return wait("agents", "")
	}
	settled, err := s.credentialsSettled(ctx, row, "")
	if err != nil {
		return err
	}
	if !settled {
		return wait("resources", credentials)
	}
	return wait("namespace", "")
}
