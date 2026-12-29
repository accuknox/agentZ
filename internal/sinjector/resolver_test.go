package sinjector

import (
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/accuknox/agentz/internal/custody"
	"github.com/accuknox/agentz/internal/custody/custodytest"
	secretstore "github.com/accuknox/agentz/internal/secret"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// TestResolveUsesOnlyTheActiveRevision covers a reserved secret, a rotation
// and a deletion whose cleanup has not finished.
func TestResolveUsesOnlyTheActiveRevision(t *testing.T) {
	t.Parallel()
	_, kv := custodytest.New(t)
	scheme := runtime.NewScheme()
	if err := agentzv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	secret := &agentzv1alpha1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:       "secret-1",
			Namespace:  "ws",
			UID:        "uid",
			Finalizers: []string{agentzv1alpha1.SecretFinalizer},
		},
		Spec: agentzv1alpha1.SecretSpec{
			AgentRef: agentzv1alpha1.SecretAgentRef{Name: "researcher"},
			Key:      "API_KEY",
			Type:     agentzv1alpha1.SecretTypeStatic,
		},
	}
	kube := fake.NewClientBuilder().WithScheme(scheme).WithObjects(secret).WithStatusSubresource(secret).Build()
	for _, revision := range []string{"first", "second"} {
		data, err := secretstore.RecordData(secretstore.StaticRecord{
			Type:  agentzv1alpha1.SecretTypeStatic,
			Hosts: []string{"api.example.com"},
			Value: revision,
		})
		if err != nil {
			t.Fatal(err)
		}
		data[custody.ReceiptField] = `{"outcome":"accepted"}`
		_, err = kv.Put(t.Context(), secretstore.SecretPath(secret, revision), data)
		if err != nil {
			t.Fatal(err)
		}
	}
	resolver := &resolver{
		kv:         kv,
		namespace:  "ws",
		agentName:  "researcher",
		k8sClient:  kube,
		secrets:    kube,
		probeTimes: map[string]time.Time{},
	}

	if _, err := resolver.resolve(t.Context(), "API_KEY"); err == nil {
		t.Fatal("a secret without a revision was injected")
	}
	for _, revision := range []string{"first", "second"} {
		stale := secret.DeepCopy()
		if err := kube.Get(t.Context(), client.ObjectKeyFromObject(secret), secret); err != nil {
			t.Fatal(err)
		}
		secret.Spec.Revision = revision
		if err := kube.Update(t.Context(), secret); err != nil {
			t.Fatal(err)
		}
		// A probe that started before the switch must not vouch for it.
		err := resolver.writeSecretStatus(t.Context(), stale, readySecretStatus(nil, nil))
		if err != nil {
			t.Fatal(err)
		}
		if err := kube.Get(t.Context(), client.ObjectKeyFromObject(secret), secret); err != nil {
			t.Fatal(err)
		}
		ready := secret.Status.State == agentzv1alpha1.SecretStateReady
		if ready && secret.Status.RuntimeRef.Path == secretstore.SecretPath(secret, revision) {
			t.Fatalf("an earlier probe marked revision %q ready", revision)
		}
		got, err := resolver.resolve(t.Context(), "API_KEY")
		if err != nil || got.value != revision {
			t.Fatalf("resolve = %q, %v, want %q", got.value, err, revision)
		}
		if err := resolver.probeSecret(t.Context(), secret); err != nil {
			t.Fatal(err)
		}
	}
	if err := kube.Delete(t.Context(), secret); err != nil {
		t.Fatal(err)
	}
	if _, err := resolver.resolve(t.Context(), "API_KEY"); err == nil {
		t.Fatal("a secret was injected after its removal started")
	}
}
