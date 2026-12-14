package scope

import (
	"slices"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	api "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

var (
	testOrg       = api.ScopeNamespace(api.ResourceScopeOrganisation, "org")
	testOtherOrg  = api.ScopeNamespace(api.ResourceScopeOrganisation, "other-org")
	testWorkspace = api.ScopeNamespace(api.ResourceScopeWorkspace, "workspace")
)

type namespaceCase struct {
	name    string
	objects []client.Object
	current string
	scope   api.ResourceScope
	want    string
}

func namespace(name string, labels map[string]string) *corev1.Namespace {
	return &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: name, Labels: labels}}
}

func workspaceNamespace(name, org string) *corev1.Namespace {
	return namespace(name, map[string]string{
		api.WorkspaceNameLabel:        name,
		api.TenantOrganizationIDLabel: org,
	})
}

func workspace(name string, providers ...string) *api.Workspace {
	ws := &api.Workspace{
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Spec:       api.WorkspaceSpec{OrganizationID: "org", WorkspaceID: name},
	}
	ws.Spec.SelectedOrganizationResources.InferenceProviders = providers
	return ws
}

func newReader(t *testing.T, objects ...client.Object) *countingReader {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := api.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	kube := fake.NewClientBuilder().WithScheme(scheme).WithObjects(objects...).Build()
	return &countingReader{Reader: kube}
}

func TestNamespace(t *testing.T) {
	t.Parallel()
	orgNamespace := namespace(testOrg, map[string]string{api.TenantNameLabel: testOrg})
	tests := []namespaceCase{
		{
			name:    "workspace resource stays in its workspace",
			objects: []client.Object{workspaceNamespace(testWorkspace, testOrg)},
			current: testWorkspace,
			scope:   api.ResourceScopeWorkspace,
			want:    testWorkspace,
		},
		{
			name:    "organisation resource resolves to the workspace's verified organisation",
			objects: []client.Object{workspaceNamespace(testWorkspace, testOrg), workspace(testWorkspace)},
			current: testWorkspace,
			scope:   api.ResourceScopeOrganisation,
			want:    testOrg,
		},
		{
			name:    "organisation resource stays in its organisation",
			objects: []client.Object{orgNamespace.DeepCopy()},
			current: testOrg,
			scope:   api.ResourceScopeOrganisation,
			want:    testOrg,
		},
		{
			name:    "organisation namespaces cannot reach workspace resources",
			objects: []client.Object{orgNamespace.DeepCopy()},
			current: testOrg,
			scope:   api.ResourceScopeWorkspace,
		},
		{
			name:    "namespace without scope identity",
			objects: []client.Object{namespace(testWorkspace, nil)},
			current: testWorkspace,
			scope:   api.ResourceScopeWorkspace,
		},
		{
			name:    "organisation label naming another tenant",
			objects: []client.Object{namespace(testOrg, map[string]string{api.TenantNameLabel: testOtherOrg})},
			current: testOrg,
			scope:   api.ResourceScopeOrganisation,
		},
		{
			name:    "workspace label naming another namespace",
			objects: []client.Object{namespace(testWorkspace, map[string]string{api.WorkspaceNameLabel: "ws-other"})},
			current: testWorkspace,
			scope:   api.ResourceScopeWorkspace,
		},
		{
			name:    "workspace namespace labelled for another organisation",
			objects: []client.Object{workspaceNamespace(testWorkspace, testOtherOrg), workspace(testWorkspace)},
			current: testWorkspace,
			scope:   api.ResourceScopeOrganisation,
		},
		{
			name:    "workspace object missing",
			objects: []client.Object{workspaceNamespace(testWorkspace, testOrg)},
			current: testWorkspace,
			scope:   api.ResourceScopeOrganisation,
		},
		{
			name:    "namespace missing",
			current: testWorkspace,
			scope:   api.ResourceScopeWorkspace,
		},
		{
			name:    "unknown scope",
			objects: []client.Object{workspaceNamespace(testWorkspace, testOrg), workspace(testWorkspace)},
			current: testWorkspace,
			scope:   "Cluster",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := Namespace(t.Context(), newReader(t, tt.objects...), tt.current, tt.scope)
			if tt.want == "" {
				if err == nil {
					t.Fatalf("Namespace() = %q, want an error", got)
				}
				return
			}
			if err != nil || got != tt.want {
				t.Fatalf("Namespace() = %q, %v; want %q", got, err, tt.want)
			}
		})
	}
}

func TestSelectedNamespace(t *testing.T) {
	t.Parallel()
	reader := newReader(t, workspaceNamespace(testWorkspace, testOrg), workspace(testWorkspace, "codex"))
	selection := func(scope api.ResourceScope, name string) Selection {
		return Selection{
			Scope: scope,
			Kind:  api.OrganizationResourceKindInferenceProvider,
			Name:  name,
		}
	}

	got, err := SelectedNamespace(t.Context(), reader, testWorkspace, selection(api.ResourceScopeOrganisation, "codex"))
	if err != nil || got != testOrg {
		t.Fatalf("selected = %q, %v; want %q", got, err, testOrg)
	}
	got, err = SelectedNamespace(t.Context(), reader, testWorkspace, selection(api.ResourceScopeOrganisation, "claude"))
	if err == nil {
		t.Fatalf("unselected = %q, want an error", got)
	}
	got, err = SelectedNamespace(t.Context(), reader, testWorkspace, selection(api.ResourceScopeWorkspace, "claude"))
	if err != nil || got != testWorkspace {
		t.Fatalf("workspace-local = %q, %v; want %q", got, err, testWorkspace)
	}
}

func TestSnapshotSharesIdentityReads(t *testing.T) {
	t.Parallel()
	reader := newReader(t, workspaceNamespace(testWorkspace, testOrg), workspace(testWorkspace, "codex"))
	selection := Selection{
		Scope: api.ResourceScopeOrganisation,
		Kind:  api.OrganizationResourceKindInferenceProvider,
		Name:  "codex",
	}

	for range 2 {
		if _, err := SelectedNamespace(t.Context(), reader, testWorkspace, selection); err != nil {
			t.Fatal(err)
		}
	}
	if calls := reader.calls.Load(); calls != 4 {
		t.Fatalf("uncached reads = %d, want 4", calls)
	}

	reader.calls.Store(0)
	snapshot := Snapshot(reader)
	if Snapshot(snapshot) != snapshot {
		t.Fatal("Snapshot wrapped an existing snapshot")
	}
	for range 3 {
		if _, err := SelectedNamespace(t.Context(), snapshot, testWorkspace, selection); err != nil {
			t.Fatal(err)
		}
	}
	if calls := reader.calls.Load(); calls != 2 {
		t.Fatalf("snapshot reads = %d, want one per identity", calls)
	}
}

func TestTenantAgentsStayInTenant(t *testing.T) {
	t.Parallel()
	otherWorkspace := api.ScopeNamespace(api.ResourceScopeWorkspace, "other-workspace")
	agent := func(namespace, name string) *api.Agent {
		return &api.Agent{ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name}}
	}
	reader := newReader(t,
		namespace(testOrg, map[string]string{
			api.TenantNameLabel:           testOrg,
			api.TenantOrganizationIDLabel: testOrg,
		}),
		workspaceNamespace(testWorkspace, testOrg),
		workspaceNamespace(otherWorkspace, testOtherOrg),
		agent(testOrg, "org-agent"), agent(testWorkspace, "workspace-agent"), agent(otherWorkspace, "foreign-agent"),
	)

	namespaces, err := TenantNamespaces(t.Context(), reader, testOrg)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{testOrg, testWorkspace}
	slices.Sort(namespaces)
	slices.Sort(want)
	if !slices.Equal(namespaces, want) {
		t.Fatalf("namespaces = %v, want %v", namespaces, want)
	}

	agents, err := TenantAgents(t.Context(), reader, testOrg)
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(agents))
	for _, agt := range agents {
		names = append(names, agt.Name)
	}
	slices.Sort(names)
	if want := []string{"org-agent", "workspace-agent"}; !slices.Equal(names, want) {
		t.Fatalf("agents = %v, want %v", names, want)
	}
}
