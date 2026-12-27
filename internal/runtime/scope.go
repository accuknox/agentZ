package runtime

import (
	"context"
	"encoding/json"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	coordinationv1 "k8s.io/client-go/kubernetes/typed/coordination/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/accuknox/agentz/internal/networkpolicy"
	"github.com/accuknox/agentz/internal/runtime/configuration"
	pb "github.com/accuknox/agentz/internal/runtime/runtimepb"
	api "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// scopedTarget resolves the scope of each request to a namespace on the target.
type scopedTarget struct {
	configuration.Target
	// hosted is the only scope the local gateway may use. It is nil on a worker.
	hosted *metav1.ObjectMeta
	// destinations limits the hosts resources may name. Hosted leaves it zero.
	destinations networkpolicy.Destinations
	// leases holds the record of a removed installation on a worker.
	leases coordinationv1.LeasesGetter
}

func hostedTarget(target configuration.Target, namespace string, owner metav1.OwnerReference) scopedTarget {
	return scopedTarget{
		Target: target,
		hosted: &metav1.ObjectMeta{
			Namespace:       namespace,
			OwnerReferences: []metav1.OwnerReference{owner},
		},
	}
}

// scope returns the namespace and owner of objects created in scope.
func (s *scopedTarget) scope(ctx context.Context, scope *pb.ConfigurationScope) (metav1.ObjectMeta, error) {
	if scope.GetActorId() == "" {
		return metav1.ObjectMeta{}, status.Error(codes.InvalidArgument, "Actor required")
	}
	if s.hosted != nil && scope.InstallationId == "" {
		return *s.hosted, nil
	}
	if s.hosted != nil || scope.InstallationId == "" || scope.GetWorkspace().GetInstallationId() != scope.InstallationId {
		return metav1.ObjectMeta{}, status.Error(codes.PermissionDenied, "Installation does not match placement")
	}
	obj, err := ReadyScope(ctx, s.Reader, scope.Workspace)
	// An unavailable scope says nothing about a prior write's decision.
	if status.Code(err) == codes.FailedPrecondition {
		return metav1.ObjectMeta{}, status.Error(codes.Unavailable, status.Convert(err).Message())
	}
	if err != nil {
		return metav1.ObjectMeta{}, err
	}
	kind := "Workspace"
	if _, organization := obj.(*api.Tenant); organization {
		kind = "Tenant"
		if err := s.installationOpen(ctx, obj.GetName(), scope.InstallationId); err != nil {
			return metav1.ObjectMeta{}, err
		}
	}
	owner := metav1.NewControllerRef(obj, api.SchemeGroupVersion.WithKind(kind))
	owner.BlockOwnerDeletion = nil
	return metav1.ObjectMeta{
		Namespace:       obj.GetName(),
		OwnerReferences: []metav1.OwnerReference{*owner},
	}, nil
}

// installationOpen refuses organization writes that were still in flight when
// the installation was removed.
func (s *scopedTarget) installationOpen(ctx context.Context, namespace, installation string) error {
	if s.leases == nil {
		return nil
	}
	_, err := s.leases.Leases(namespace).Get(ctx, retirementLease(installation), metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return status.Error(codes.Unavailable, "Cannot verify that this cluster accepts changes")
	}
	return status.Error(codes.FailedPrecondition, "This cluster is being removed")
}

var errConfigurationChanged = status.Error(codes.Aborted, "The configuration changed. Review it before deleting.")

// removeResource deletes the configuration that change last read, once check
// allows it, and reports whether its name is free again.
func (s *scopedTarget) removeResource(ctx context.Context, obj client.Object, change *pb.ConfigurationChange, check func() error, explain func(error) error) (bool, error) {
	key := client.ObjectKeyFromObject(obj)
	err := s.Get(ctx, key, obj)
	if apierrors.IsNotFound(err) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	annotations := obj.GetAnnotations()
	if change.Uid == "" || string(obj.GetUID()) != change.Uid || annotations[configuration.ResourceID] != change.ResourceId {
		return false, status.Error(codes.Aborted, "The original resource has been replaced")
	}
	if !obj.GetDeletionTimestamp().IsZero() {
		return false, nil
	}
	if obj.GetGeneration() != change.Generation || annotations[configuration.Decision] != change.Predecessor {
		return false, errConfigurationChanged
	}
	if err := check(); err != nil {
		return false, err
	}
	if err := configuration.Delete(ctx, s.Target, obj); err != nil {
		return false, explain(err)
	}
	err = s.Get(ctx, key, obj)
	return apierrors.IsNotFound(err), client.IgnoreNotFound(err)
}

func requestScope(scope *pb.ConfigurationScope) api.ResourceScope {
	if scope.GetWorkspace().GetWorkspaceId() == "" {
		return api.ResourceScopeOrganisation
	}
	return api.ResourceScopeWorkspace
}

// recordJSON encodes the settings and status of a resource's record.
func recordJSON(spec, observed any) (specJSON, statusJSON []byte, err error) {
	if specJSON, err = json.Marshal(spec); err != nil {
		return nil, nil, err
	}
	statusJSON, err = json.Marshal(observed)
	return specJSON, statusJSON, err
}

// ReadyScope returns the Workspace ref names, or the organization's Tenant when
// it names none. The object's name is the namespace of the scope's resources.
func ReadyScope(ctx context.Context, reader client.Reader, ref *pb.WorkspaceRef) (client.Object, error) {
	if ref.GetWorkspaceId() != "" {
		return ReadyWorkspace(ctx, reader, ref)
	}
	if ref.GetInstallationId() == "" || ref.GetUid() != "" {
		return nil, status.Error(codes.InvalidArgument, "organization scope needs an installation and no workspace")
	}
	tenant, err := workerTenant(ctx, reader, ref)
	if err != nil {
		return nil, err
	}
	ready := apimeta.IsStatusConditionTrue(tenant.Status.Conditions, api.TenantConditionReady)
	if !ready || tenant.Status.Namespace != tenant.Name {
		return nil, status.Error(codes.FailedPrecondition, "organization is not ready on this cluster")
	}
	return tenant, nil
}

// deletionNamespace admits a workspace that is not ready, since what it
// holds must still be removable.
func (s *scopedTarget) deletionNamespace(ctx context.Context, scope *pb.ConfigurationScope) (string, error) {
	if s.hosted != nil {
		meta, err := s.scope(ctx, scope)
		return meta.Namespace, err
	}
	ref := scope.GetWorkspace()
	if scope.GetInstallationId() == "" || ref.GetInstallationId() != scope.GetInstallationId() || ref.GetUid() == "" {
		return "", status.Error(codes.InvalidArgument, "workspace identity is required")
	}
	if _, _, err := workerWorkspace(ctx, s.Reader, ref); err != nil {
		return "", err
	}
	return api.ScopeNamespace(api.ResourceScopeWorkspace, ref.WorkspaceId), nil
}

// CheckWorkspace confirms that ref names a Workspace on this cluster, whatever
// its state. An error without a gRPC status leaves that unknown.
func CheckWorkspace(ctx context.Context, reader client.Reader, ref *pb.WorkspaceRef) error {
	if ref.GetUid() == "" || ref.GetInstallationId() == "" {
		return status.Error(codes.InvalidArgument, "workspace identity is required")
	}
	_, ws, err := workerWorkspace(ctx, reader, ref)
	if err == nil && ws == nil {
		return status.Error(codes.FailedPrecondition, "the workspace is not on this cluster")
	}
	return err
}
