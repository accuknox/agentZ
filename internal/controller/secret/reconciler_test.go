package secret

import (
	"errors"
	"net/http"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/accuknox/agentz/internal/custody"
	"github.com/accuknox/agentz/internal/custody/custodytest"
	secretstore "github.com/accuknox/agentz/internal/secret"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// TestReplacedRevisionOutlivesItsLastUse keeps a replaced value until the
// Agent's proxy reports using the new one, and removes both on deletion.
func TestReplacedRevisionOutlivesItsLastUse(t *testing.T) {
	t.Parallel()
	const (
		previous = "0193f0a0-0000-7000-8000-000000000001"
		next     = "0193f0a0-0000-7000-8000-000000000002"
	)
	bao, kv := custodytest.New(t)
	// The manager's policy does not let it read values.
	bao.Before = func(r *http.Request) error {
		if r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/data/") {
			return errors.New("permission denied")
		}
		return nil
	}
	scheme := runtime.NewScheme()
	if err := agentzv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	secret := &agentzv1alpha1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:       "secret-1",
			Namespace:  "ws",
			Generation: 2,
			Finalizers: []string{agentzv1alpha1.SecretFinalizer},
		},
		Spec: agentzv1alpha1.SecretSpec{
			AgentRef:            agentzv1alpha1.SecretAgentRef{Name: "researcher"},
			Key:                 "API_KEY",
			Revision:            next,
			SupersededRevisions: []string{previous},
		},
	}
	kube := fake.NewClientBuilder().WithScheme(scheme).WithObjects(secret).WithStatusSubresource(secret).Build()
	for revision, value := range map[string]string{previous: "old-marker", next: "new-marker"} {
		_, err := kv.Put(t.Context(), secretstore.SecretPath(secret, revision), map[string]any{
			"value":              value,
			custody.ReceiptField: `{"outcome":"accepted"}`,
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	reconciler := &SecretReconciler{
		Client:                 kube,
		Bao:                    bao.Client(t),
		OpenBaoSecretMountPath: custodytest.Mount,
		CustomerCluster:        true,
	}
	reconcile := func() {
		t.Helper()
		_, err := reconciler.Reconcile(t.Context(), ctrl.Request{NamespacedName: client.ObjectKeyFromObject(secret)})
		if err != nil {
			t.Fatal(err)
		}
		err = client.IgnoreNotFound(kube.Get(t.Context(), client.ObjectKeyFromObject(secret), secret))
		if err != nil {
			t.Fatal(err)
		}
	}

	reconcile()
	accepted := secret.Status.State == agentzv1alpha1.SecretStateAccepted
	if !accepted || !strings.Contains(bao.Dump(), "old-marker") {
		t.Fatalf("state %q before the agent switched; store:\n%s", secret.Status.State, bao.Dump())
	}

	secret.Status.State = agentzv1alpha1.SecretStateReady
	if err := kube.Status().Update(t.Context(), secret); err != nil {
		t.Fatal(err)
	}
	reconcile()
	if len(secret.Spec.SupersededRevisions) != 0 || strings.Contains(bao.Dump(), "old-marker") {
		t.Fatalf("the replaced value was kept: %v\n%s", secret.Spec.SupersededRevisions, bao.Dump())
	}
	if !strings.Contains(bao.Dump(), "new-marker") {
		t.Fatal("the current value was removed")
	}

	if err := kube.Delete(t.Context(), secret); err != nil {
		t.Fatal(err)
	}
	reconcile()
	dump := bao.Dump()
	if strings.Contains(dump, "marker") || strings.Count(dump, "retired_at") != 2 {
		t.Fatalf("after deletion, want only two receipts:\n%s", dump)
	}
}
