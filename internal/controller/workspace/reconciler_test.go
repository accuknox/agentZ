package workspace

import (
	"maps"
	"testing"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// TestRegistryPullSecret copies the registry pull Secret into the Workspace
// namespace, follows its changes and removes the copy once unconfigured.
func TestRegistryPullSecret(t *testing.T) {
	t.Parallel()
	scheme := runtime.NewScheme()
	utilruntime.Must(corev1.AddToScheme(scheme))
	utilruntime.Must(agentzv1alpha1.AddToScheme(scheme))
	workspace := &agentzv1alpha1.Workspace{
		ObjectMeta: metav1.ObjectMeta{Name: "ws-1", UID: "ws-uid"},
	}
	source := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "registry-pull", Namespace: "agentz-system"},
		Type:       corev1.SecretTypeDockerConfigJson,
		Data:       map[string][]byte{corev1.DockerConfigJsonKey: []byte(`{"auths":{"registry.test":{"auth":"cmVhZDpvbmU="}}}`)},
	}
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(workspace, source).Build()
	r := &Reconciler{Client: c, Direct: c, Scheme: scheme, RegistryPullSecret: client.ObjectKeyFromObject(source)}
	key := client.ObjectKey{Namespace: "ws-1", Name: agentzv1alpha1.WorkspaceRegistryPullSecretName}
	reconcile := func() {
		t.Helper()
		if err := r.reconcileRegistryPullSecret(t.Context(), workspace, map[string]string{"managed": "true"}); err != nil {
			t.Fatal(err)
		}
	}
	expectCopy := func() {
		t.Helper()
		pull := &corev1.Secret{}
		if err := c.Get(t.Context(), key, pull); err != nil {
			t.Fatal(err)
		}
		copied := pull.Type == source.Type && maps.EqualFunc(pull.Data, source.Data, func(a, b []byte) bool { return string(a) == string(b) })
		if !copied || !metav1.IsControlledBy(pull, workspace) {
			t.Fatalf("pull Secret = %+v, want a Workspace-owned copy of %+v", pull, source)
		}
	}

	reconcile()
	reconcile()
	expectCopy()

	source.Data[corev1.DockerConfigJsonKey] = []byte(`{"auths":{"registry.test":{"auth":"cmVhZDp0d28="}}}`)
	if err := c.Update(t.Context(), source); err != nil {
		t.Fatal(err)
	}
	reconcile()
	expectCopy()

	r.RegistryPullSecret = client.ObjectKey{}
	reconcile()
	reconcile()
	if err := c.Get(t.Context(), key, &corev1.Secret{}); !apierrors.IsNotFound(err) {
		t.Fatalf("get pull Secret after unconfiguring = %v, want NotFound", err)
	}
}
