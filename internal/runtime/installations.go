package runtime

import (
	"context"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	coordinationv1 "k8s.io/api/coordination/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	typedcoordinationv1 "k8s.io/client-go/kubernetes/typed/coordination/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/accuknox/agentz/internal/custody"
	pb "github.com/accuknox/agentz/internal/runtime/runtimepb"
	api "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// retirementLease names the record that closes an installation. It lives with
// the Tenant, and a later installation on the same cluster has another name.
func retirementLease(installation string) string { return "retired-installation-" + installation }

type installations struct {
	pb.UnimplementedInstallationsServer
	client       client.Client
	reader       client.Reader
	leases       typedcoordinationv1.LeasesGetter
	observations pb.ObservationsClient
	keys         *custody.Keyring
}

// Retire keeps the Tenant and its records, which reject delayed requests until
// the administrator uninstalls the release.
func (s *installations) Retire(ctx context.Context, req *pb.InstallationRetirement) (*pb.InstallationRetired, error) {
	ref := req.GetOwner()
	organization := ref.GetInstallationId() != "" && ref.GetWorkspaceId() == "" && ref.GetUid() == ""
	if !organization || req.GetActorId() == "" {
		return nil, status.Error(codes.InvalidArgument, "removal needs an installation and an actor")
	}
	tenant, err := workerTenant(ctx, s.reader, ref)
	if err != nil {
		return nil, err
	}
	_, err = s.leases.Leases(tenant.Name).Create(ctx, &coordinationv1.Lease{
		ObjectMeta: metav1.ObjectMeta{Name: retirementLease(ref.InstallationId)},
		Spec:       coordinationv1.LeaseSpec{HolderIdentity: &ref.InstallationId},
	}, metav1.CreateOptions{})
	if err != nil && !apierrors.IsAlreadyExists(err) {
		return nil, err
	}
	// The control plane has confirmed the removal of every workspace it knows.
	var workspaces api.WorkspaceList
	if err := s.reader.List(ctx, &workspaces); err != nil {
		return nil, err
	}
	for i := range workspaces.Items {
		if metav1.IsControlledBy(&workspaces.Items[i], tenant) {
			return nil, status.Error(codes.FailedPrecondition, "A workspace that AgentZ does not know about is still on this cluster")
		}
	}
	empty, err := removeOwnedResources(ctx, s.client, s.reader, tenant, newRemovalScope(req.Resources))
	if err != nil || !empty {
		return &pb.InstallationRetired{}, err
	}
	if s.observations == nil {
		return nil, status.Error(codes.Unavailable, "Cannot verify Lens cleanup")
	}
	retired, err := s.observations.Retire(ctx, ref)
	if err != nil || !retired.Settled {
		return &pb.InstallationRetired{}, err
	}
	if err := s.keys.Close(ctx, ref.InstallationId); err != nil {
		return nil, unknownOutcome(ctx, "destroy recipient keys", err)
	}
	return &pb.InstallationRetired{Complete: true}, nil
}
