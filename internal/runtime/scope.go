package runtime

import (
	"context"
	"encoding/json"
	"errors"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	kruntime "k8s.io/apimachinery/pkg/runtime"
	coordinationv1 "k8s.io/client-go/kubernetes/typed/coordination/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/accuknox/agentz/internal/networkpolicy"
	"github.com/accuknox/agentz/internal/runtime/configuration"
	pb "github.com/accuknox/agentz/internal/runtime/runtimepb"
	"github.com/accuknox/agentz/internal/scope"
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
	placed := scope.InstallationId != "" && scope.GetWorkspace().GetInstallationId() == scope.InstallationId
	if s.hosted != nil || !placed {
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

// locate names obj as change does, in the namespace of its verified scope.
func (s *scopedTarget) locate(ctx context.Context, obj client.Object, change *pb.ConfigurationChange) error {
	meta, err := s.scope(ctx, change.GetScope())
	if err != nil {
		return err
	}
	obj.SetNamespace(meta.Namespace)
	obj.SetName(change.Name)
	return nil
}

// decide commits change to obj with apply, or closes it when apply is nil.
func (s *scopedTarget) decide(ctx context.Context, obj client.Object, change *pb.ConfigurationChange, apply func() error) error {
	if err := s.locate(ctx, obj, change); err != nil {
		return err
	}
	return configuration.Decide(ctx, s.Target, obj, change, apply)
}

// removeResource deletes the live configuration that change last read, once a
// non-nil check allows it, and reports whether its name is free again.
func (s *scopedTarget) removeResource(ctx context.Context, obj client.Object, change *pb.ConfigurationChange, check func() error) (bool, error) {
	if err := s.locate(ctx, obj, change); err != nil {
		return false, err
	}
	key := client.ObjectKeyFromObject(obj)
	err := s.Get(ctx, key, obj)
	if apierrors.IsNotFound(err) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	annotations := obj.GetAnnotations()
	original := change.Uid != "" && string(obj.GetUID()) == change.Uid && annotations[configuration.ResourceID] == change.ResourceId
	if !original {
		return false, status.Error(codes.Aborted, "The original resource has been replaced")
	}
	if !obj.GetDeletionTimestamp().IsZero() {
		return false, nil
	}
	changed := obj.GetGeneration() != change.Generation || annotations[configuration.Decision] != change.Predecessor
	if changed || configuration.Staged(obj) {
		return false, status.Error(codes.Aborted, "The configuration changed. Review it before deleting.")
	}
	if check != nil {
		if err := check(); err != nil {
			return false, err
		}
	}
	err = configuration.Delete(ctx, s.Target, obj)
	if apierrors.IsForbidden(err) {
		// Admission refuses to delete what sandboxes still use.
		return false, status.Error(codes.FailedPrecondition, "Sandboxes still use this resource")
	}
	if err != nil {
		return false, apiError(err, "The resource could not be deleted")
	}
	err = s.Get(ctx, key, obj)
	return apierrors.IsNotFound(err), client.IgnoreNotFound(err)
}

// maxPage leaves room in one link message for the rest of a reply.
const maxPage = 250 << 10

// fitPage reads fewer objects at a time until a page fits in one link message.
// read returns a page and the number of objects it read. The local gateway has
// no such limit.
func fitPage[P proto.Message](hosted bool, read func(client.Limit) (P, int, error)) (P, error) {
	limit := client.Limit(32)
	for {
		page, n, err := read(limit)
		if err != nil || hosted || proto.Size(page) <= maxPage {
			return page, err
		}
		if n <= 1 || limit == 1 {
			var none P
			return none, status.Error(codes.ResourceExhausted, "The configuration is too large to send")
		}
		limit = min(limit, client.Limit(n)) / 2
	}
}

// listNamed reads the object called name into list, or one page of namespace
// when name is empty. obj holds the named object.
func (s *scopedTarget) listNamed(ctx context.Context, list client.ObjectList, obj client.Object, namespace, name, token string, limit client.Limit) error {
	if name == "" {
		return s.List(ctx, list, client.InNamespace(namespace), limit, client.Continue(token))
	}
	err := s.Get(ctx, client.ObjectKey{Namespace: namespace, Name: name}, obj)
	if err != nil {
		return client.IgnoreNotFound(err)
	}
	return apimeta.SetList(list, []kruntime.Object{obj})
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
	sameInstallation := scope.GetInstallationId() != "" && ref.GetInstallationId() == scope.GetInstallationId()
	if !sameInstallation || ref.GetUid() == "" {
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

func (s scopedTarget) sandbox(ctx context.Context, agt *api.Agent) (*api.Sandbox, error) {
	ref := agt.Spec.SandboxRef
	ns, err := scope.SelectedNamespace(ctx, s.Reader, agt.Namespace, scope.Selection{
		Scope: ref.Scope,
		Kind:  api.OrganizationResourceKindSandbox,
		Name:  ref.Name,
	})
	if errors.Is(err, scope.ErrNotSelected) {
		return nil, status.Errorf(codes.FailedPrecondition, "The agent's sandbox %q is no longer shared with this workspace", ref.Name)
	}
	if err != nil {
		return nil, err
	}
	sandbox := &api.Sandbox{}
	err = s.Get(ctx, client.ObjectKey{Namespace: ns, Name: ref.Name}, sandbox)
	if client.IgnoreNotFound(err) != nil {
		return nil, err
	}
	if err != nil || !configuration.Live(sandbox) {
		return nil, status.Errorf(codes.FailedPrecondition, "The agent's sandbox %q is not available on this cluster", ref.Name)
	}
	return sandbox, nil
}
