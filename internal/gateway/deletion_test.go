package gateway

import (
	"context"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

func TestAgentDeletionWaitsForFinalizersAndProtectsReplacements(t *testing.T) {
	t.Parallel()
	scheme := runtime.NewScheme()
	if err := agentzv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	agent := &agentzv1alpha1.Agent{
		ObjectMeta: metav1.ObjectMeta{Name: "coder", Namespace: "ws", UID: "original"},
	}
	secret := &agentzv1alpha1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:       "key",
			Namespace:  "ws",
			UID:        "secret",
			Finalizers: []string{agentzv1alpha1.SecretFinalizer},
		},
		Spec: agentzv1alpha1.SecretSpec{AgentRef: agentzv1alpha1.SecretAgentRef{Name: "coder"}},
	}
	other := secret.DeepCopy()
	other.Namespace, other.UID = "other", "unrelated"

	var deleted []types.UID
	cluster := fake.NewClientBuilder().WithScheme(scheme).WithObjects(agent, secret, other).
		WithInterceptorFuncs(interceptor.Funcs{
			Delete: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.DeleteOption) error {
				o := (&client.DeleteOptions{}).ApplyOptions(opts)
				if o.Preconditions == nil || o.Preconditions.UID == nil || *o.Preconditions.UID != obj.GetUID() {
					t.Fatalf("delete %T without a matching UID precondition", obj)
				}
				if _, ok := obj.(*agentzv1alpha1.Agent); ok {
					if o.PropagationPolicy == nil || *o.PropagationPolicy != metav1.DeletePropagationForeground {
						t.Fatal("agent deletion must wait for its workflows")
					}
				}
				deleted = append(deleted, obj.GetUID())
				return c.Delete(ctx, obj, opts...)
			},
		}).Build()
	s := &Service{kube: kubeClients{client: cluster}}
	for _, uid := range []types.UID{"old", ""} {
		if _, err := s.deleteAgentResources(ctx, "ws", "coder", uid); err == nil {
			t.Fatalf("accepted stale deletion with UID %q", uid)
		}
	}
	if len(deleted) != 0 {
		t.Fatalf("stale worker deleted %v", deleted)
	}

	for range 2 {
		pending, err := s.deleteAgentResources(ctx, "ws", "coder", agent.UID)
		if err != nil || !pending {
			t.Fatalf("secret finalizer still present: pending=%v, err=%v", pending, err)
		}
	}
	if len(deleted) != 2 || deleted[0] != agent.UID || deleted[1] != secret.UID {
		t.Fatalf("unexpected deletes: %v", deleted)
	}
	if err := cluster.Get(ctx, client.ObjectKeyFromObject(secret), secret); err != nil {
		t.Fatal(err)
	}
	secret.Finalizers = nil
	if err := cluster.Update(ctx, secret); err != nil {
		t.Fatal(err)
	}
	pending, err := s.deleteAgentResources(ctx, "ws", "coder", agent.UID)
	if err != nil || pending {
		t.Fatalf("after finalization: pending=%v, err=%v", pending, err)
	}
}
