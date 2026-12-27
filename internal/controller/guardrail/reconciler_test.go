package guardrail

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	agw "github.com/agentgateway/agentgateway/controller/api/v1alpha1/agentgateway"
	eso "github.com/external-secrets/external-secrets/apis/externalsecrets/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/accuknox/agentz/internal/custody"
	"github.com/accuknox/agentz/internal/custody/custodytest"
	"github.com/accuknox/agentz/internal/guardrails"
	"github.com/accuknox/agentz/internal/networkpolicy"
	api "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

const (
	previous = "0193f0a0-0000-7000-8000-000000000001"
	current  = "0193f0a0-0000-7000-8000-000000000002"
	unused   = "0193f0a0-0000-7000-8000-000000000003"
)

func newReconciler(t *testing.T, connection *api.GuardrailConnection, objects ...client.Object) (*ConnectionReconciler, *custodytest.OpenBao) {
	t.Helper()
	scheme := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{api.AddToScheme, eso.AddToScheme, agw.Install, corev1.AddToScheme} {
		if err := add(scheme); err != nil {
			t.Fatal(err)
		}
	}
	kube := fake.NewClientBuilder().WithScheme(scheme).WithObjects(append(objects, connection)...).
		WithStatusSubresource(&api.GuardrailConnection{}, &api.GuardrailPolicy{}, &eso.ExternalSecret{}).Build()
	bao, kv := custodytest.New(t)
	// The manager's policy does not let it read values.
	bao.Before = func(r *http.Request) error {
		if r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/data/") {
			return errors.New("permission denied")
		}
		return nil
	}
	for _, revision := range []string{previous, current, unused} {
		path := api.GuardrailCredentialPrefix(connection.Namespace, connection.Name) + "/" + revision
		_, err := kv.Put(t.Context(), path, map[string]any{
			"token":              "marker-" + revision,
			custody.ReceiptField: `{"outcome":"accepted"}`,
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	return &ConnectionReconciler{
		Client:                 kube,
		StoreName:              "store",
		Bao:                    bao.Client(t),
		OpenBaoSecretMountPath: custodytest.Mount,
		CustomerCluster:        true,
		Destinations:           networkpolicy.Destinations{Private: true},
	}, bao
}

func rotatedConnection() *api.GuardrailConnection {
	connection := &api.GuardrailConnection{
		ObjectMeta: metav1.ObjectMeta{
			Name:       "detector",
			Namespace:  "org",
			UID:        "connection-uid",
			Generation: 2,
			Finalizers: []string{api.GuardrailConnectionFinalizer},
		},
		Spec: api.GuardrailConnectionSpec{
			DisplayName:          "Detector",
			Provider:             "Webhook",
			Endpoint:             "http://detector.policy.svc.cluster.local:8080",
			AllowPrivateEndpoint: true,
			SecretName:           "guardrail",
			CredentialRevision:   current,
		},
	}
	guardrails.Supersede(connection, previous)
	return connection
}

func reconcileOnce(t *testing.T, r *ConnectionReconciler, connection *api.GuardrailConnection) {
	t.Helper()
	key := client.ObjectKeyFromObject(connection)
	if _, err := r.Reconcile(t.Context(), ctrl.Request{NamespacedName: key}); err != nil {
		t.Fatal(err)
	}
	if err := client.IgnoreNotFound(r.Get(t.Context(), key, connection)); err != nil {
		t.Fatal(err)
	}
}

// TestReplacedCredentialOutlivesItsLastCopy keeps the previous credential until
// every namespace that uses the connection has the new one.
func TestReplacedCredentialOutlivesItsLastCopy(t *testing.T) {
	t.Parallel()
	connection := rotatedConnection()
	prefix := api.GuardrailCredentialPrefix("org", "detector") + "/"
	inherited := &eso.ExternalSecret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "guardrail",
			Namespace: "workspace",
			Labels:    map[string]string{guardrails.ConnectionUIDLabel: "connection-uid"},
		},
		Spec: eso.ExternalSecretSpec{
			DataFrom: []eso.ExternalSecretDataFromRemoteRef{
				{Extract: &eso.ExternalSecretDataRemoteRef{Key: prefix + previous}},
			},
		},
	}
	r, bao := newReconciler(t, connection, inherited)
	reconcileOnce(t, r, connection)
	if len(guardrails.Superseded(connection)) != 1 || !strings.Contains(bao.Dump(), "marker-"+previous) {
		t.Fatal("the previous credential was removed while a workspace still used it")
	}
	var copies eso.ExternalSecretList
	if err := r.List(t.Context(), &copies); err != nil || len(copies.Items) != 2 {
		t.Fatalf("%d copies, %v", len(copies.Items), err)
	}
	for i := range copies.Items {
		item := &copies.Items[i]
		if key := item.Spec.DataFrom[0].Extract.Key; key != prefix+current {
			t.Fatalf("copy in %s reads %s", item.Namespace, key)
		}
		item.Status.SyncedResourceVersion = fmt.Sprintf("%d-hash", item.Generation)
		item.Status.Conditions = []eso.ExternalSecretStatusCondition{{Type: eso.ExternalSecretReady, Status: corev1.ConditionTrue}}
		if err := r.Status().Update(t.Context(), item); err != nil {
			t.Fatal(err)
		}
	}
	reconcileOnce(t, r, connection)
	dump := bao.Dump()
	if len(guardrails.Superseded(connection)) != 0 || strings.Contains(dump, "marker-"+previous) {
		t.Fatalf("the previous credential was kept:\n%s", dump)
	}
	if !strings.Contains(dump, "marker-"+current) || connection.Status.State != "Ready" {
		t.Fatalf("state %q, store:\n%s", connection.Status.State, dump)
	}
}

// TestDeletedConnectionLeavesOnlyReceipts also removes a credential that was
// stored but never used.
func TestDeletedConnectionLeavesOnlyReceipts(t *testing.T) {
	t.Parallel()
	connection := rotatedConnection()
	r, bao := newReconciler(t, connection)
	reconcileOnce(t, r, connection)
	if err := r.Delete(t.Context(), connection); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		reconcileOnce(t, r, connection)
	}
	dump := bao.Dump()
	if strings.Contains(dump, "marker") || strings.Count(dump, "retired_at") != 3 {
		t.Fatalf("after deletion, want only three receipts:\n%s", dump)
	}
	err := r.Get(t.Context(), client.ObjectKeyFromObject(connection), connection)
	if client.IgnoreNotFound(err) != nil || err == nil {
		t.Fatalf("the connection still exists: %v", err)
	}
}

func TestConnectionStatusExplainsWhatIsMissing(t *testing.T) {
	t.Parallel()
	waiting := rotatedConnection()
	waiting.Spec = api.GuardrailConnectionSpec{DisplayName: "Detector", Provider: "OpenAI"}
	r, _ := newReconciler(t, waiting)
	reconcileOnce(t, r, waiting)
	if waiting.Status.State != "Pending" || waiting.Status.Message != "Waiting for credentials." {
		t.Fatalf("status = %+v", waiting.Status)
	}
	private := rotatedConnection()
	r, _ = newReconciler(t, private)
	r.Destinations = networkpolicy.Destinations{}
	reconcileOnce(t, r, private)
	if private.Status.State != "Error" {
		t.Fatal("Hosted accepted a private detector")
	}
}

// staged turns obj into a creation that was never activated.
func staged[T client.Object](obj T, age time.Duration) T {
	obj.SetAnnotations(map[string]string{"agentz.accuknox.com/stage": "operation.digest"})
	obj.SetCreationTimestamp(metav1.NewTime(time.Now().Add(-age)))
	return obj
}

func TestAbandonedPolicyIsCollected(t *testing.T) {
	t.Parallel()
	policy := func(name string) *api.GuardrailPolicy {
		return &api.GuardrailPolicy{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "org"}}
	}
	live := staged(policy("live"), time.Hour)
	live.Annotations = nil
	connections, _ := newReconciler(t, rotatedConnection(),
		staged(policy("saving"), time.Minute), staged(policy("abandoned"), time.Hour), live)
	r := &PolicyReconciler{Client: connections.Client}
	for name, kept := range map[string]bool{"saving": true, "abandoned": false, "live": true} {
		key := client.ObjectKey{Namespace: "org", Name: name}
		result, err := r.Reconcile(t.Context(), ctrl.Request{NamespacedName: key})
		if err != nil {
			t.Fatal(err)
		}
		err = r.Get(t.Context(), key, &api.GuardrailPolicy{})
		if client.IgnoreNotFound(err) != nil || (err == nil) != kept || (result.RequeueAfter > 0) != kept {
			t.Errorf("%s: %v, requeued after %s, want kept %v", name, err, result.RequeueAfter, kept)
		}
	}
}

// TestAbandonedHostedConnectionIsCollected keeps the credential that another
// creation stored while it waited for the name.
func TestAbandonedHostedConnectionIsCollected(t *testing.T) {
	t.Parallel()
	connection := staged(rotatedConnection(), time.Hour)
	r, bao := newReconciler(t, connection)
	r.CustomerCluster = false
	for range 2 {
		reconcileOnce(t, r, connection)
	}
	err := r.Get(t.Context(), client.ObjectKeyFromObject(connection), connection)
	if client.IgnoreNotFound(err) != nil || err == nil {
		t.Fatalf("the abandoned connection still exists: %v", err)
	}
	dump := bao.Dump()
	if strings.Contains(dump, "marker-"+current) || !strings.Contains(dump, "marker-"+unused) {
		t.Fatalf("want only the abandoned credential removed:\n%s", dump)
	}
}

func TestConnectionWaitsForItsEncryptedCredential(t *testing.T) {
	t.Parallel()
	connection := staged(rotatedConnection(), 72*time.Hour)
	connection.Spec.CredentialRevision = ""
	r, bao := newReconciler(t, connection)
	reconcileOnce(t, r, connection)
	if !connection.DeletionTimestamp.IsZero() || !strings.Contains(bao.Dump(), "marker-"+current) {
		t.Fatalf("a connection awaiting its credential was collected: %+v", connection.ObjectMeta)
	}
}
