package runtime

import (
	"encoding/json"
	"slices"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	kruntime "k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	pb "github.com/accuknox/agentz/internal/runtime/runtimepb"
	api "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// TestInheritanceIsScopedToTheCluster selects one organization sandbox from two
// workspaces, and keeps it for one after the other lets go.
func TestInheritanceIsScopedToTheCluster(t *testing.T) {
	t.Parallel()
	const installation = "aa8d77a1-a4dd-4bf8-a205-abc47884d153"
	org := api.ScopeNamespace(api.ResourceScopeOrganisation, "org-1")
	tenant := &api.Tenant{
		ObjectMeta: metav1.ObjectMeta{Name: org, UID: "tenant-uid"},
		Spec:       api.TenantSpec{OrganizationID: "org-1"},
		Status: api.TenantStatus{
			Namespace: org,
			Conditions: []metav1.Condition{
				{Type: api.TenantConditionReady, Status: metav1.ConditionTrue},
			},
		},
	}
	workspace := func(id string) *api.Workspace {
		owner := *metav1.NewControllerRef(tenant, api.SchemeGroupVersion.WithKind("Tenant"))
		return &api.Workspace{
			ObjectMeta: metav1.ObjectMeta{
				Name:            api.ScopeNamespace(api.ResourceScopeWorkspace, id),
				UID:             "uid-1",
				OwnerReferences: []metav1.OwnerReference{owner},
			},
			Spec: api.WorkspaceSpec{
				WorkspaceID:    id,
				OrganizationID: "org-1",
				Type:           api.WorkspaceTypeGeneral,
			},
		}
	}
	shared := &api.Sandbox{
		ObjectMeta: metav1.ObjectMeta{Name: "shared", Namespace: org},
		Status:     api.SandboxStatus{InferenceReady: true},
	}
	staged := &api.Sandbox{
		ObjectMeta: metav1.ObjectMeta{
			Name:        "staged",
			Namespace:   org,
			Annotations: map[string]string{"agentz.accuknox.com/stage": "pending"},
		},
	}
	consumer := &api.Agent{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "helper",
			Namespace: api.ScopeNamespace(api.ResourceScopeWorkspace, "ws-1"),
		},
		Spec: api.AgentSpec{
			SandboxRef: api.ResourceReference{Scope: api.ResourceScopeOrganisation, Name: "shared"},
		},
	}
	scheme := kruntime.NewScheme()
	if err := api.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	kube := fake.NewClientBuilder().WithScheme(scheme).WithObjects(
		&api.Installation{
			ObjectMeta: metav1.ObjectMeta{Name: api.InstallationName},
			Spec: api.InstallationSpec{
				Identity: &api.InstallationIdentity{OrganizationID: "org-1", InstallationID: installation},
			},
		},
		tenant, workspace("ws-1"), workspace("ws-2"), shared, staged, consumer,
	).Build()
	server := &workspaces{client: kube, reader: kube}
	ref := func(id string) *pb.WorkspaceRef {
		return &pb.WorkspaceRef{
			OrganizationId: "org-1",
			WorkspaceId:    id,
			Uid:            "uid-1",
			InstallationId: installation,
		}
	}
	sel := func(id string, revision int64, names ...string) codes.Code {
		t.Helper()
		_, err := server.SelectInherited(t.Context(), &pb.SelectInheritedRequest{
			Workspace:  ref(id),
			Revision:   revision,
			Selections: []*pb.InheritedNames{{Kind: "Sandbox", Names: names}},
		})
		return status.Code(err)
	}
	selected := func(id string) []string {
		t.Helper()
		var ws api.Workspace
		err := kube.Get(t.Context(), client.ObjectKey{Name: api.ScopeNamespace(api.ResourceScopeWorkspace, id)}, &ws)
		if err != nil {
			t.Fatal(err)
		}
		return ws.Spec.SelectedOrganizationResources.Sandboxes
	}

	page, err := server.ListInherited(t.Context(), &pb.ListInheritedRequest{Workspace: ref("ws-1"), Kind: "Sandbox"})
	if err != nil {
		t.Fatal(err)
	}
	listed := len(page.Items) == 1 && page.Items[0].Name == "shared"
	if !listed || len(page.Items[0].Consumers) != 1 || page.Items[0].Consumers[0].Name != "helper" {
		t.Fatalf("selectable sandboxes = %v", page.Items)
	}
	var observed api.SandboxStatus
	err = json.Unmarshal(page.Items[0].StatusJson, &observed)
	if err != nil || !observed.InferenceReady {
		t.Fatalf("status = %s, %v", page.Items[0].StatusJson, err)
	}

	for _, id := range []string{"ws-1", "ws-2"} {
		code := sel(id, 1, "shared")
		if code != codes.OK || !slices.Equal(selected(id), []string{"shared"}) {
			t.Fatalf("select in %s = %v, applied %v", id, code, selected(id))
		}
	}
	for i, name := range []string{"staged", "hosted-only"} {
		if code := sel("ws-2", int64(2+i), "shared", name); code != codes.NotFound {
			t.Fatalf("selected %s: %v", name, code)
		}
	}
	if code := sel("ws-1", 2); code != codes.FailedPrecondition {
		t.Fatalf("deselected a sandbox an agent uses: %v", code)
	}
	if err := kube.Delete(t.Context(), consumer); err != nil {
		t.Fatal(err)
	}
	code := sel("ws-1", 2)
	if code != codes.FailedPrecondition || !slices.Equal(selected("ws-1"), []string{"shared"}) {
		t.Fatalf("a refused change was applied on retry: %v, %v", code, selected("ws-1"))
	}
	if code := sel("ws-2", 4); code != codes.OK || len(selected("ws-2")) != 0 {
		t.Fatalf("deselect = %v, applied %v", code, selected("ws-2"))
	}
	if code := sel("ws-2", 2, "shared"); code != codes.Aborted {
		t.Fatalf("a delayed selection was applied: %v", code)
	}
	if !slices.Equal(selected("ws-1"), []string{"shared"}) || len(selected("ws-2")) != 0 {
		t.Fatalf("selections = %v and %v", selected("ws-1"), selected("ws-2"))
	}

	foreign := ref("ws-1")
	foreign.InstallationId = "bb8d77a1-a4dd-4bf8-a205-abc47884d153"
	_, err = server.ListInherited(t.Context(), &pb.ListInheritedRequest{Workspace: foreign, Kind: "Sandbox"})
	if status.Code(err) != codes.PermissionDenied {
		t.Fatalf("another installation listed resources: %v", err)
	}
	obj, err := ReadyScope(t.Context(), kube, &pb.WorkspaceRef{OrganizationId: "org-1", InstallationId: installation})
	if err != nil || obj.GetName() != org {
		t.Fatalf("organization scope = %v, %v", obj, err)
	}
}
