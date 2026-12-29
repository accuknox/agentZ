package runtime

import (
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/accuknox/agentz/internal/runtime/configuration"
	pb "github.com/accuknox/agentz/internal/runtime/runtimepb"
	api "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

func TestWorkspaceRemovalRequiresOriginalStorage(t *testing.T) {
	ctx := t.Context()
	f := newAgentFixture(t, 2)
	s := &workspaces{
		reader: f.client,
		client: f.client,
		leases: f.leases.CoordinationV1(),
	}
	ref := agentScope("one").Workspace
	req := &pb.WorkspaceRemoval{Workspace: ref, ActorId: "admin"}
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	prepare := func(want codes.Code) {
		t.Helper()
		if _, err := s.PrepareRemoval(ctx, req); status.Code(err) != want {
			t.Fatalf("expected %v, got %v", want, err)
		}
	}
	key := client.ObjectKey{
		Name: api.ScopeNamespace(api.ResourceScopeWorkspace, ref.WorkspaceId),
	}
	ws, ns := &api.Workspace{}, &corev1.Namespace{}
	check(f.client.Get(ctx, key, ws))
	check(f.client.Get(ctx, key, ns))
	prepare(codes.FailedPrecondition)
	ns.OwnerReferences = []metav1.OwnerReference{*metav1.NewControllerRef(ws, api.SchemeGroupVersion.WithKind("Workspace"))}
	check(f.client.Update(ctx, ns))
	prepare(codes.DataLoss)
	if _, err := s.Delete(ctx, ref); status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("deleted without storage verification: %v", err)
	}
	agent := &api.Agent{
		ObjectMeta: metav1.ObjectMeta{
			Namespace:       ws.Name,
			Name:            "same",
			OwnerReferences: ns.OwnerReferences,
		},
		Status: api.AgentStatus{Home: &api.AgentHome{VolumeName: "original", VolumeUID: "uid"}},
	}
	check(f.client.Create(ctx, agent))
	req.Resources = []*pb.OwnedResource{{Kind: "Agent", Name: agent.Name, Uid: "retired"}}
	prepare(codes.FailedPrecondition)
	req.Resources[0].Uid = string(agent.UID)
	prepare(codes.FailedPrecondition)
	pvc := &corev1.PersistentVolumeClaim{
		ObjectMeta: metav1.ObjectMeta{
			Namespace:       ws.Name,
			Name:            agent.Name + api.AgentHomeSuffix,
			OwnerReferences: []metav1.OwnerReference{*metav1.NewControllerRef(agent, api.SchemeGroupVersion.WithKind("Agent"))},
		},
		Spec: corev1.PersistentVolumeClaimSpec{VolumeName: "replacement"},
	}
	check(f.client.Create(ctx, pvc))
	prepare(codes.FailedPrecondition)
	check(f.client.Get(ctx, client.ObjectKeyFromObject(pvc), pvc))
	if len(f.deleted) != 0 {
		t.Fatal("deleted unverified resources")
	}
}

func TestWorkspaceRemovalBeforeProvisioning(t *testing.T) {
	ctx := t.Context()
	f := newAgentFixture(t, 1)
	s := &workspaces{
		reader: f.client,
		client: f.client,
		leases: f.leases.CoordinationV1(),
	}
	ref := agentScope("never-created").Workspace
	ref.Uid = ""
	req := &pb.WorkspaceRemoval{Workspace: ref, ActorId: "admin"}
	for range 2 {
		result, err := s.PrepareRemoval(ctx, req)
		if err != nil || result.State != pb.WorkspaceObservation_DELETED {
			t.Fatalf("cleanup: %v %v", result, err)
		}
	}
	_, err := s.Provision(ctx, &pb.ProvisionWorkspaceRequest{Workspace: ref, Attempt: 1})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("late provisioning: %v", err)
	}
}

func TestWorkspaceRemovalRejectsLateCreation(t *testing.T) {
	ctx := t.Context()
	f := newAgentFixture(t, 1)
	s := &workspaces{
		reader: f.client,
		client: f.client,
		leases: f.leases.CoordinationV1(),
	}
	ref := agentScope("one").Workspace
	key := client.ObjectKey{
		Name: api.ScopeNamespace(api.ResourceScopeWorkspace, ref.WorkspaceId),
	}
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	ws, ns := &api.Workspace{}, &corev1.Namespace{}
	check(f.client.Get(ctx, key, ws))
	check(f.client.Get(ctx, key, ns))
	ns.OwnerReferences = []metav1.OwnerReference{*metav1.NewControllerRef(ws, api.SchemeGroupVersion.WithKind("Workspace"))}
	check(f.client.Update(ctx, ns))
	metav1.SetMetaDataAnnotation(&ws.ObjectMeta, removingWorkspace, "settled/"+ref.Uid)
	check(f.client.Update(ctx, ws))
	replacement := &api.Sandbox{
		ObjectMeta: metav1.ObjectMeta{
			Name:            "replacement",
			Namespace:       ws.Name,
			OwnerReferences: ns.OwnerReferences,
		},
	}
	check(f.client.Create(ctx, replacement))
	if _, err := s.Delete(ctx, ref); status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("deleted workspace with a late creation: %v", err)
	}
	check(f.client.Get(ctx, client.ObjectKeyFromObject(replacement), replacement))
	check(f.client.Get(ctx, key, ws))
}

func TestWorkspaceRemovalPrefersBoundIdentity(t *testing.T) {
	const kind = "GuardrailConnection"
	reserved := &pb.OwnedResource{Kind: kind, Name: "screen", ResourceId: "first"}
	bound := &pb.OwnedResource{
		Kind:       kind,
		Name:       "screen",
		ResourceId: "first",
		Uid:        "original",
	}
	other := &pb.OwnedResource{Kind: kind, Name: "screen", ResourceId: "second"}
	for _, records := range [][]*pb.OwnedResource{{reserved, bound, other}, {other, bound, reserved}} {
		scope := newRemovalScope(records)
		obj := &api.GuardrailConnection{
			ObjectMeta: metav1.ObjectMeta{
				Name:        "screen",
				UID:         "replacement",
				Annotations: map[string]string{configuration.ResourceID: "first"},
			},
		}
		if scope.matches(kind, obj) {
			t.Fatal("a reservation overrode a known UID")
		}
		obj.Annotations[configuration.ResourceID] = "second"
		if !scope.matches(kind, obj) {
			t.Fatal("another reservation under the same name was ignored")
		}
	}
}
