package gateway

import (
	"context"
	"slices"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// TestPatchScopedResourceReadsPastTheCache keeps a lagging cache from failing
// every retry of an edit with a conflict.
func TestPatchScopedResourceReadsPastTheCache(t *testing.T) {
	t.Parallel()
	scheme := runtime.NewScheme()
	if err := agentzv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	live := fake.NewClientBuilder().WithScheme(scheme).WithObjects(&agentzv1alpha1.Sandbox{
		ObjectMeta: metav1.ObjectMeta{Name: "sandbox", Namespace: testWorkspaceNS},
	}).Build()
	stale := &agentzv1alpha1.Sandbox{}
	key := ctrlclient.ObjectKey{Name: "sandbox", Namespace: testWorkspaceNS}
	if err := live.Get(t.Context(), key, stale); err != nil {
		t.Fatal(err)
	}
	edited := stale.DeepCopy()
	edited.Spec.AllowedHosts = []string{"a.example.com"}
	if err := live.Update(t.Context(), edited); err != nil {
		t.Fatal(err)
	}
	cached := interceptor.NewClient(live, interceptor.Funcs{
		Get: func(_ context.Context, _ ctrlclient.WithWatch, _ ctrlclient.ObjectKey, obj ctrlclient.Object, _ ...ctrlclient.GetOption) error {
			stale.DeepCopyInto(obj.(*agentzv1alpha1.Sandbox))
			return nil
		},
	})
	kube := &kubeClients{client: cached, live: live}

	access := resourceAccess{namespace: testWorkspaceNS}
	updated, err := patchScopedResource(t.Context(), kube, access, "sandbox", func(sandbox *agentzv1alpha1.Sandbox) {
		sandbox.Spec.AllowedHosts = append(sandbox.Spec.AllowedHosts, "b.example.com")
	})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(updated.Spec.AllowedHosts, []string{"a.example.com", "b.example.com"}) {
		t.Fatalf("allowed hosts = %v", updated.Spec.AllowedHosts)
	}
}
