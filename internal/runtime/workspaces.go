package runtime

import (
	"context"
	"sync"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	coordinationv1 "k8s.io/client-go/kubernetes/typed/coordination/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/accuknox/agentz/internal/runtime/runtimepb"
	api "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

type workspaces struct {
	runtimepb.UnimplementedWorkspacesServer
	client       client.Client
	reader       client.Reader
	leases       coordinationv1.LeasesGetter
	results      *WorkflowResults
	observations runtimepb.ObservationsClient
}

// workerTenant returns the only organization this installation serves.
func workerTenant(ctx context.Context, reader client.Reader, ref *runtimepb.WorkspaceRef) (*api.Tenant, error) {
	if ref.GetOrganizationId() == "" {
		return nil, status.Error(codes.InvalidArgument, "organization identity is required")
	}
	var installation api.Installation
	var tenant api.Tenant
	var tenantErr error
	var reads sync.WaitGroup
	reads.Go(func() {
		tn := api.ScopeNamespace(api.ResourceScopeOrganisation, ref.OrganizationId)
		tenantErr = reader.Get(ctx, client.ObjectKey{Name: tn}, &tenant)
	})
	err := reader.Get(ctx, client.ObjectKey{Name: api.InstallationName}, &installation)
	reads.Wait()
	if err != nil {
		return nil, err
	}
	identity := installation.Spec.Identity
	foreign := identity == nil || identity.OrganizationID != ref.OrganizationId || !installation.DeletionTimestamp.IsZero()
	if !foreign && ref.InstallationId != "" {
		foreign = identity.InstallationID != ref.InstallationId
	}
	if foreign {
		return nil, status.Error(codes.PermissionDenied, "workspace does not belong to this installation")
	}
	if tenantErr != nil {
		return nil, tenantErr
	}
	changed := tenant.Spec.OrganizationID != ref.OrganizationId || tenant.UID == ""
	if changed || !tenant.DeletionTimestamp.IsZero() {
		return nil, status.Error(codes.FailedPrecondition, "workspace organization identity changed")
	}
	return &tenant, nil
}

func workerWorkspace(ctx context.Context, reader client.Reader, ref *runtimepb.WorkspaceRef) (*api.Tenant, *api.Workspace, error) {
	if ref.GetWorkspaceId() == "" {
		return nil, nil, status.Error(codes.InvalidArgument, "workspace identity is required")
	}
	var ws api.Workspace
	var wsErr error
	var read sync.WaitGroup
	read.Go(func() {
		name := api.ScopeNamespace(api.ResourceScopeWorkspace, ref.WorkspaceId)
		wsErr = reader.Get(ctx, client.ObjectKey{Name: name}, &ws)
	})
	tenant, err := workerTenant(ctx, reader, ref)
	read.Wait()
	if err != nil {
		return nil, nil, err
	}
	if apierrors.IsNotFound(wsErr) {
		return tenant, nil, nil
	}
	if wsErr != nil {
		return nil, nil, wsErr
	}
	changed := ws.Spec.WorkspaceID != ref.WorkspaceId || ws.Spec.OrganizationID != ref.OrganizationId
	changed = changed || ws.Spec.Type != api.WorkspaceTypeGeneral || !metav1.IsControlledBy(&ws, tenant)
	if changed || ref.Uid != "" && string(ws.UID) != ref.Uid {
		return nil, nil, status.Error(codes.FailedPrecondition, "workspace identity changed")
	}
	return tenant, &ws, nil
}

// ReadyWorkspace resolves a bound workspace before accessing its namespace on the worker.
func ReadyWorkspace(ctx context.Context, reader client.Reader, ref *runtimepb.WorkspaceRef) (*api.Workspace, error) {
	if ref.GetUid() == "" {
		return nil, status.Error(codes.InvalidArgument, "workspace UID is required")
	}
	_, ws, err := workerWorkspace(ctx, reader, ref)
	if err != nil {
		return nil, err
	}
	leaving := ws == nil || !ws.DeletionTimestamp.IsZero() || ws.Annotations[removingWorkspace] != ""
	if leaving || workspaceState(ws) != runtimepb.WorkspaceObservation_READY {
		return nil, status.Error(codes.FailedPrecondition, "workspace is not ready")
	}
	return ws, nil
}

func workspaceState(ws *api.Workspace) runtimepb.WorkspaceObservation_State {
	observed := ws.Status.ObservedAttempt == ws.Spec.ProvisioningAttempt && ws.Status.ObservedGeneration == ws.Generation
	switch {
	case !observed:
		return runtimepb.WorkspaceObservation_PENDING
	case ws.Status.State == api.WorkspaceStateReady && ws.Status.Namespace == ws.Name:
		return runtimepb.WorkspaceObservation_READY
	case ws.Status.State == api.WorkspaceStateFailed:
		return runtimepb.WorkspaceObservation_FAILED
	}
	return runtimepb.WorkspaceObservation_PENDING
}

// Provision replays the same attempt by observing the Workspace the controller owns.
func (s *workspaces) Provision(ctx context.Context, req *runtimepb.ProvisionWorkspaceRequest) (*runtimepb.WorkspaceObservation, error) {
	if req.Attempt < 1 {
		return nil, status.Error(codes.InvalidArgument, "invalid provisioning attempt")
	}
	ref := req.Workspace
	tenant, ws, err := workerWorkspace(ctx, s.reader, ref)
	if err != nil {
		return nil, err
	}
	marker, err := s.removalMarker(ctx, tenant, ref, false)
	if err != nil {
		return nil, err
	}
	if marker || ws != nil && ws.Annotations[removingWorkspace] != "" {
		return nil, status.Error(codes.FailedPrecondition, "workspace is retired")
	}
	switch {
	case ws == nil:
		if ref.Uid != "" {
			return nil, status.Error(codes.FailedPrecondition, "the original workspace is missing")
		}
		name := api.ScopeNamespace(api.ResourceScopeWorkspace, ref.WorkspaceId)
		owner := metav1.NewControllerRef(tenant, api.SchemeGroupVersion.WithKind("Tenant"))
		owner.BlockOwnerDeletion = nil
		ws = &api.Workspace{
			ObjectMeta: metav1.ObjectMeta{
				Name: name,
				Labels: map[string]string{
					api.TenantOrganizationIDLabel: tenant.Name,
					api.WorkspaceNameLabel:        name,
				},
				Annotations:     map[string]string{api.WorkspaceIDAnnotation: ref.WorkspaceId},
				OwnerReferences: []metav1.OwnerReference{*owner},
			},
			Spec: api.WorkspaceSpec{
				Type:                api.WorkspaceTypeGeneral,
				WorkspaceID:         ref.WorkspaceId,
				OrganizationID:      ref.OrganizationId,
				ProvisioningAttempt: req.Attempt,
			},
		}
		if err := s.client.Create(ctx, ws); err != nil {
			return nil, err
		}
	case !ws.DeletionTimestamp.IsZero() || ws.Spec.ProvisioningAttempt > req.Attempt:
		return nil, status.Error(codes.FailedPrecondition, "workspace attempt is obsolete")
	case ws.Spec.ProvisioningAttempt < req.Attempt:
		ws.Spec.ProvisioningAttempt = req.Attempt
		if err := s.client.Update(ctx, ws); err != nil {
			return nil, err
		}
	}
	return &runtimepb.WorkspaceObservation{Uid: string(ws.UID), State: workspaceState(ws)}, nil
}
