package gateway

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/riverqueue/river"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/accuknox/agentz/internal/gateway/apiutil"
	gatewaydb "github.com/accuknox/agentz/internal/gateway/db"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	"github.com/accuknox/agentz/internal/link"
	"github.com/accuknox/agentz/internal/runtime/runtimepb"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

const inheritanceTimeout = 10 * time.Second

// readWorkspaceInheritance falls back to the recorded selection while the
// Workspace's cluster cannot be read.
func (s *Service) readWorkspaceInheritance(ctx context.Context, workspace gatewaydb.Workspace, resourceType gatewayapi.InheritedResourceType) ([]gatewayapi.WorkspaceInheritedResource, *string, *apiutil.APIError) {
	kind, resource, mapped := inheritedResourceKind(resourceType)
	if !mapped {
		return nil, nil, apiutil.BadRequest("unknown inherited resource type", errBadRequest)
	}
	resources, err := s.workspaceInheritedResources(ctx, workspace, resourceType)
	if !workspace.InstallationID.Valid {
		if err != nil {
			return nil, nil, apiutil.RequestFailed(err)
		}
		return resources, nil, nil
	}
	var unavailable *string
	if err != nil {
		apiErr := inheritanceError(err)
		if apiErr.Status != http.StatusServiceUnavailable {
			return nil, nil, apiErr
		}
		selected, err := s.workspaceResourceSelection(ctx, workspace.ID, workspace.OrganizationID)
		if err != nil {
			return nil, nil, apiutil.RequestFailed(err)
		}
		unavailable = &apiErr.Message
		resources = []gatewayapi.WorkspaceInheritedResource{}
		for _, name := range selected.Names(kind) {
			resources = append(resources, gatewayapi.WorkspaceInheritedResource{
				Name:      name,
				Selected:  true,
				Status:    gatewayapi.ResourceLifecycleUnknown,
				Consumers: []gatewayapi.InheritedResourceConsumer{},
			})
		}
	}
	pending, err := s.db.queries.GatewayListPendingInheritance(ctx, gatewaydb.GatewayListPendingInheritanceParams{
		WorkspaceID:    workspace.ID,
		OrganizationID: workspace.OrganizationID,
	})
	if err != nil {
		return nil, nil, apiutil.RequestFailed(err)
	}
	for i := range resources {
		waiting := slices.ContainsFunc(pending, func(row gatewaydb.GatewayListPendingInheritanceRow) bool {
			return row.Resource == resource && row.ResourceName == resources[i].Name
		})
		if waiting {
			resources[i].Pending = &waiting
		}
	}
	return resources, unavailable, nil
}

// inheritanceError keeps the cluster's explanation of a refusal.
func inheritanceError(err error) *apiutil.APIError {
	// The link has its own refusals, which say nothing about the selection.
	if link.Undelivered(err) {
		return clusterCallError(err)
	}
	message := status.Convert(err).Message()
	switch status.Code(err) {
	case codes.NotFound:
		return apiutil.NewFieldError(
			http.StatusBadRequest,
			"bad_request",
			"selected Organisation resource was not found",
			err,
			"names",
			message,
		)
	case codes.FailedPrecondition:
		return apiutil.NewFieldError(
			http.StatusConflict,
			"resource_consumed",
			"an inherited resource is still consumed",
			err,
			"names",
			message,
		)
	case codes.Aborted:
		return apiutil.Conflict("The inherited resources changed. Review the current selection.", err)
	}
	return clusterCallError(err)
}

func (s *Service) listWorkerInheritance(ctx context.Context, installation uuid.UUID, ref *runtimepb.WorkspaceRef, kind agentzv1alpha1.OrganizationResourceKind) ([]*runtimepb.InheritedResource, error) {
	ctx, cancel := context.WithTimeout(ctx, inheritanceTimeout)
	defer cancel()
	client := runtimepb.NewWorkspacesClient(s.clusters.Conn(installation))
	req := &runtimepb.ListInheritedRequest{Workspace: ref, Kind: string(kind)}
	var items []*runtimepb.InheritedResource
	for {
		page, err := client.ListInherited(ctx, req)
		if err != nil {
			return nil, err
		}
		items = append(items, page.Items...)
		if page.Next == "" {
			return items, nil
		}
		if page.Next <= req.After {
			return nil, errors.New("inherited resource pages did not advance")
		}
		req.After = page.Next
	}
}

type inheritedMetadata struct {
	Name string `json:"name"`
}

type inheritedObject struct {
	Metadata inheritedMetadata `json:"metadata"`
	Status   json.RawMessage   `json:"status,omitempty"`
}

// decodeInheritance rebuilds typed objects, so both targets share one reading of
// their status.
func decodeInheritance(items []*runtimepb.InheritedResource, list ctrlclient.ObjectList) error {
	objects := make([]inheritedObject, 0, len(items))
	for _, item := range items {
		objects = append(objects, inheritedObject{Metadata: inheritedMetadata{item.Name}, Status: item.StatusJson})
	}
	data, err := json.Marshal(map[string]any{"items": objects})
	if err != nil {
		return fmt.Errorf("encode inherited resources: %w", err)
	}
	return json.Unmarshal(data, list)
}

// ListClusterInheritedResources handles GET
// /api/cluster/{clusterId}/inherited-resource/{resourceType}.
func (s *Service) ListClusterInheritedResources(w http.ResponseWriter, r *http.Request, clusterID gatewayapi.ClusterIDPath, resourceType gatewayapi.InheritedResourceTypePath) {
	id := pgtype.UUID{Bytes: clusterID, Valid: true}
	rows, apiErr := s.readClusters(r.Context(), id)
	if apiErr == nil && len(rows) == 0 {
		apiErr = clusterNotFound(clusterID)
	}
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	// readClusters has checked the claims.
	claims, _ := externalWorkspaceClaims(r.Context())
	// A Workspace without an ID stands for the one being created.
	creating := gatewaydb.Workspace{OrganizationID: claims.OrganizationID, InstallationID: id}
	resources, err := s.workspaceInheritedResources(r.Context(), creating, resourceType)
	if err != nil {
		apiutil.WriteError(w, r, inheritanceError(err))
		return
	}
	apiutil.WriteJSON(w, http.StatusOK, gatewayapi.ListWorkspaceInheritedResourcesResponse{
		ResourceType: resourceType,
		Resources:    resources,
	})
}

// checkWorkerSelection confirms that a new Workspace's selection exists on its
// cluster. It checks authority first, since the names belong to that cluster.
func (s *Service) checkWorkerSelection(ctx context.Context, claims gatewayClaims, installation pgtype.UUID, selected agentzv1alpha1.SelectedOrganizationResources) *apiutil.APIError {
	allowed, err := s.db.queries.GatewayIsActiveSuperadmin(ctx, gatewaydb.GatewayIsActiveSuperadminParams{
		UserID:         claims.UserID,
		OrganizationID: claims.OrganizationID,
	})
	if err != nil {
		return apiutil.RequestFailed(fmt.Errorf("authorize workspace create: %w", err))
	}
	if !allowed {
		// CreateWorkspace records the denial.
		return nil
	}
	_, apiErr := s.workspacePlacement(ctx, s.db.queries, claims.OrganizationID, installation)
	if apiErr != nil {
		return apiErr
	}
	ref := &runtimepb.WorkspaceRef{
		OrganizationId: claims.OrganizationID,
		InstallationId: uuid.UUID(installation.Bytes).String(),
	}
	var fields []gatewayapi.FieldError
	for _, item := range inheritedKinds {
		names := selected.Names(item.kind)
		if len(names) == 0 {
			continue
		}
		available, err := s.listWorkerInheritance(ctx, installation.Bytes, ref, item.kind)
		if err != nil {
			return inheritanceError(err)
		}
		for i, name := range names {
			found := slices.ContainsFunc(available, func(resource *runtimepb.InheritedResource) bool { return resource.Name == name })
			message := "was not found on this cluster"
			if slices.Contains(names[:i], name) {
				found, message = false, "must be unique"
			}
			if !found {
				fields = append(fields, gatewayapi.FieldError{
					Field:   fmt.Sprintf("%s[%d]", item.field, i),
					Message: message,
				})
			}
		}
	}
	if len(fields) > 0 {
		return apiutil.BadRequest("selected Organisation resources are invalid", errBadRequest, fields...)
	}
	return nil
}

// pendingDeleteFields rejects resources whose deletion is already recorded. Hold
// GatewayLockOrganization, which reserving a deletion takes as well.
func pendingDeleteFields(ctx context.Context, q gatewaydb.Querier, organizationID string, installation pgtype.UUID, selected agentzv1alpha1.SelectedOrganizationResources) ([]gatewayapi.FieldError, error) {
	var fields []gatewayapi.FieldError
	for _, item := range inheritedKinds {
		names := selected.Names(item.kind)
		if len(names) == 0 {
			continue
		}
		deleting, err := q.GatewayPendingOrganizationDeletes(ctx, gatewaydb.GatewayPendingOrganizationDeletesParams{
			OrganizationID: organizationID,
			InstallationID: uuid.UUID(installation.Bytes).String(),
			Kind:           string(item.kind),
			Names:          names,
		})
		if err != nil {
			return nil, fmt.Errorf("find Organisation resources being deleted: %w", err)
		}
		for _, name := range deleting {
			fields = append(fields, gatewayapi.FieldError{
				Field:   fmt.Sprintf("%s[%d]", item.field, slices.Index(names, name)),
				Message: name + " is being deleted",
			})
		}
	}
	return fields, nil
}

type inheritanceArgs struct {
	OrganizationID string                           `json:"organization_id"`
	WorkspaceID    string                           `json:"workspace_id"`
	InstallationID uuid.UUID                        `json:"installation_id"`
	ActorID        string                           `json:"actor_id"`
	ResourceType   gatewayapi.InheritedResourceType `json:"resource_type"`
}

// Kind identifies the job that finishes a selection its request left unconfirmed.
func (inheritanceArgs) Kind() string { return "apply_inheritance" }

// replaceWorkerInheritance records the new selection beside the old one, then
// asks the cluster to apply it. Until the cluster answers, both sides of the
// change count as in use.
func (s *Service) replaceWorkerInheritance(r *http.Request, claims gatewayClaims, workspace gatewaydb.Workspace, resourceType gatewayapi.InheritedResourceType, names []string) *apiutil.APIError {
	ctx := r.Context()
	kind, resource, _ := inheritedResourceKind(resourceType)
	change := inheritanceArgs{
		OrganizationID: claims.OrganizationID,
		WorkspaceID:    workspace.ID,
		InstallationID: workspace.InstallationID.Bytes,
		ActorID:        claims.UserID,
		ResourceType:   resourceType,
	}
	var refusal *apiutil.APIError
	err := pgx.BeginFunc(ctx, s.db.pool, func(tx pgx.Tx) error {
		q := gatewaydb.New(tx)
		if _, err := q.GatewayLockOrganization(ctx, claims.OrganizationID); err != nil {
			return err
		}
		_, err := q.GatewayLockActiveWorkspace(ctx, gatewaydb.GatewayLockActiveWorkspaceParams{
			ID:             workspace.ID,
			OrganizationID: claims.OrganizationID,
		})
		if errors.Is(err, pgx.ErrNoRows) {
			refusal = workspaceNotFound(workspace.ID)
			return refusal
		}
		if err != nil {
			return err
		}
		pending, err := q.GatewayListPendingInheritance(ctx, gatewaydb.GatewayListPendingInheritanceParams{
			WorkspaceID:    workspace.ID,
			OrganizationID: claims.OrganizationID,
		})
		if err != nil {
			return err
		}
		if len(pending) > 0 {
			refusal = apiutil.NewError(
				http.StatusConflict,
				"inheritance_pending",
				"The previous change is still waiting for this cluster. Try again after it is confirmed.",
				errBadRequest,
			)
			return refusal
		}
		var next agentzv1alpha1.SelectedOrganizationResources
		next.Set(kind, names)
		fields, err := pendingDeleteFields(ctx, q, claims.OrganizationID, workspace.InstallationID, next)
		if err != nil {
			return err
		}
		if len(fields) > 0 {
			refusal = apiutil.NewFieldError(
				http.StatusConflict,
				"resource_deleting",
				"a selected resource is being deleted",
				errBadRequest,
				"names",
				fields[0].Message,
			)
			return refusal
		}
		dropped, err := q.GatewayStageInheritance(ctx, gatewaydb.GatewayStageInheritanceParams{
			WorkspaceID:    workspace.ID,
			OrganizationID: claims.OrganizationID,
			Resource:       resource,
			ResourceNames:  names,
		})
		if err != nil {
			return err
		}
		if dropped > 0 {
			// The cluster cannot see a consumer whose save has yet to reach it.
			saving, err := q.GatewayPendingConsumer(ctx, gatewaydb.GatewayPendingConsumerParams{
				OrganizationID: claims.OrganizationID,
				InstallationID: change.InstallationID.String(),
				WorkspaceID:    workspace.ID,
				Kinds:          inheritingKinds,
			})
			if err != nil {
				return err
			}
			if saving {
				refusal = apiutil.NewError(
					http.StatusConflict,
					"configuration_pending",
					"Another change in this workspace is still being saved and may use this resource. Try again after it is confirmed.",
					errBadRequest,
				)
				return refusal
			}
		}
		_, err = q.GatewayNextInheritanceRevision(ctx, gatewaydb.GatewayNextInheritanceRevisionParams{
			ID:             workspace.ID,
			OrganizationID: claims.OrganizationID,
		})
		if err != nil {
			return err
		}
		_, err = s.cleanup.InsertTx(ctx, tx, change, &river.InsertOpts{
			Queue:       clusterQueue,
			ScheduledAt: time.Now().Add(2 * inheritanceTimeout),
		})
		return err
	})
	if err != nil {
		s.recordWorkspaceInheritanceFailure(r, claims, workspace.ID, resourceType)
		return cmp.Or(refusal, apiutil.RequestFailed(fmt.Errorf("record Workspace inheritance: %w", err)))
	}

	refused, err := s.applyInheritance(ctx, workspace, &change)
	if err == nil {
		return nil
	}
	if refused {
		return inheritanceError(err)
	}
	return apiutil.NewError(
		http.StatusServiceUnavailable,
		"inheritance_pending",
		"The cluster has not confirmed this change yet. Retries are automatic, so you do not need to send it again.",
		err,
	)
}

// applyInheritance sends the recorded selection and settles it with the
// cluster's answer. The cluster decides each revision once, so the request and
// the job can both ask, and only the one that settles it records the event for
// change. An error without refused leaves the change pending.
func (s *Service) applyInheritance(ctx context.Context, row gatewaydb.Workspace, change *inheritanceArgs) (refused bool, err error) {
	row, err = s.db.queries.GatewayGetWorkspace(ctx, gatewaydb.GatewayGetWorkspaceParams{
		ID:             row.ID,
		OrganizationID: row.OrganizationID,
	})
	if err != nil {
		return false, err
	}
	pending, err := s.db.queries.GatewayListPendingInheritance(ctx, gatewaydb.GatewayListPendingInheritanceParams{
		WorkspaceID:    row.ID,
		OrganizationID: row.OrganizationID,
	})
	if err != nil || len(pending) == 0 {
		return false, err
	}
	selected, err := s.workspaceResourceSelection(ctx, row.ID, row.OrganizationID)
	if err != nil {
		return false, err
	}
	req := &runtimepb.SelectInheritedRequest{
		Workspace: workerWorkspaceRef(row),
		Revision:  row.InheritanceRevision,
	}
	for _, item := range inheritedKinds {
		req.Selections = append(req.Selections, &runtimepb.InheritedNames{
			Kind:  string(item.kind),
			Names: selected.Names(item.kind),
		})
	}
	call, cancel := context.WithTimeout(ctx, inheritanceTimeout)
	defer cancel()
	_, answer := runtimepb.NewWorkspacesClient(s.clusters.Conn(row.InstallationID.Bytes)).SelectInherited(call, req)
	if answer != nil {
		apiErr := inheritanceError(answer)
		if apiErr.Status >= http.StatusInternalServerError {
			return false, answer
		}
	}
	// A client that stopped waiting must not lose the cluster's answer.
	settle, cancel := context.WithTimeout(context.WithoutCancel(ctx), inheritanceTimeout)
	defer cancel()
	err = pgx.BeginFunc(settle, s.db.pool, func(tx pgx.Tx) error {
		q := gatewaydb.New(tx)
		settled, err := q.GatewaySettleInheritance(settle, gatewaydb.GatewaySettleInheritanceParams{
			WorkspaceID:    row.ID,
			OrganizationID: row.OrganizationID,
			Revision:       row.InheritanceRevision,
			Accepted:       answer == nil,
		})
		if err != nil || settled == 0 || change == nil {
			return err
		}
		result := gatewaydb.EventTrailResultSucceeded
		if answer != nil {
			result = gatewaydb.EventTrailResultFailed
		}
		return createWorkspaceEventTrail(settle, q, workspaceEventTrail{
			organizationID: row.OrganizationID,
			workspaceID:    row.ID,
			actorType:      gatewaydb.EventTrailActorUser,
			actorID:        change.ActorID,
			action:         "workspace.inheritance.modify",
			result:         result,
			after:          []gatewayapi.EventTrailField{{Field: gatewayapi.EventTrailFieldName, Value: string(change.ResourceType)}},
		})
	})
	if err != nil {
		return false, fmt.Errorf("settle Workspace inheritance: %w", err)
	}
	return answer != nil, answer
}

func (s *Service) finishInheritance(ctx context.Context, job *river.Job[inheritanceArgs]) error {
	row, err := s.db.queries.GatewayGetWorkspace(ctx, gatewaydb.GatewayGetWorkspaceParams{
		ID:             job.Args.WorkspaceID,
		OrganizationID: job.Args.OrganizationID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if row.DeletedAt.Valid {
		return nil
	}
	refused, err := s.applyInheritance(ctx, row, &job.Args)
	if err != nil && !refused {
		return river.JobSnooze(time.Minute)
	}
	return nil
}
