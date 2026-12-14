package scope

import (
	"context"
	"sync/atomic"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	api "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

type countingReader struct {
	client.Reader
	calls atomic.Int64
}

func (r *countingReader) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	r.calls.Add(1)
	return r.Reader.Get(ctx, key, obj, opts...)
}

func BenchmarkSelectedNamespace(b *testing.B) {
	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		b.Fatal(err)
	}
	if err := api.AddToScheme(scheme); err != nil {
		b.Fatal(err)
	}
	org := api.ScopeNamespace(api.ResourceScopeOrganisation, "org")
	ns := api.ScopeNamespace(api.ResourceScopeWorkspace, "workspace")
	workspace := &api.Workspace{
		ObjectMeta: metav1.ObjectMeta{Name: ns},
		Spec:       api.WorkspaceSpec{OrganizationID: "org", WorkspaceID: "workspace"},
	}
	workspace.Spec.SelectedOrganizationResources.InferenceProviders = []string{"codex"}
	namespace := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{
		Name: ns,
		Labels: map[string]string{
			api.WorkspaceNameLabel:        ns,
			api.TenantOrganizationIDLabel: org,
		},
	}}
	kube := fake.NewClientBuilder().WithScheme(scheme).WithObjects(namespace, workspace).Build()
	reader := &countingReader{Reader: kube}
	selection := Selection{
		Scope: api.ResourceScopeOrganisation,
		Kind:  api.OrganizationResourceKindInferenceProvider,
		Name:  "codex",
	}
	ctx := b.Context()
	for b.Loop() {
		got, err := SelectedNamespace(ctx, reader, ns, selection)
		if err != nil || got != org {
			b.Fatalf("namespace = %q, want %q, err = %v", got, org, err)
		}
	}
	b.ReportMetric(float64(reader.calls.Load())/float64(b.N), "k8s-calls/op")
}
