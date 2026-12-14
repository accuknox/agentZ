package gateway

import (
	"context"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// agentUpdateFixture leaves an Agent as UpdateAgent would after its Kubernetes
// write: generation 2 holds the "updated" instruction. Like the API server, the
// client refuses requests whose context is done.
func agentUpdateFixture(t *testing.T) (*Service, *agentzv1alpha1.Agent, *agentzv1alpha1.Agent) {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := agentzv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	before := &agentzv1alpha1.Agent{
		ObjectMeta: metav1.ObjectMeta{Name: "coder", Namespace: testWorkspaceNS, Generation: 1},
		Spec:       agentzv1alpha1.AgentSpec{Instruction: "before"},
	}
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(before.DeepCopy()).
		WithStatusSubresource(&agentzv1alpha1.Agent{}).
		WithInterceptorFuncs(interceptor.Funcs{
			Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
				if err := ctx.Err(); err != nil {
					return err
				}
				return c.Get(ctx, key, obj, opts...)
			},
			Update: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.UpdateOption) error {
				if err := ctx.Err(); err != nil {
					return err
				}
				return c.Update(ctx, obj, opts...)
			},
		}).Build()

	updated := &agentzv1alpha1.Agent{}
	if err := c.Get(t.Context(), client.ObjectKeyFromObject(before), updated); err != nil {
		t.Fatal(err)
	}
	before = updated.DeepCopy()
	updated.Generation = 2
	updated.Spec.Instruction = "updated"
	if err := c.Update(t.Context(), updated); err != nil {
		t.Fatal(err)
	}
	return &Service{kube: kubeClients{client: c}}, before, updated
}

func getAgent(t *testing.T, s *Service, key client.ObjectKey) *agentzv1alpha1.Agent {
	t.Helper()
	agt := &agentzv1alpha1.Agent{}
	if err := s.kube.client.Get(t.Context(), key, agt); err != nil {
		t.Fatal(err)
	}
	return agt
}

func TestRestoreAgentSpecOutlivesRequest(t *testing.T) {
	t.Parallel()
	s, before, updated := agentUpdateFixture(t)
	key := client.ObjectKeyFromObject(updated)

	status := getAgent(t, s, key)
	status.Status.URL = "http://coder"
	if err := s.kube.client.Status().Update(t.Context(), status); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	s.restoreAgentSpec(ctx, before, updated)

	got := getAgent(t, s, key)
	if got.Spec.Instruction != "before" {
		t.Fatalf("instruction = %q, want the pre-update spec restored", got.Spec.Instruction)
	}
	if got.Status.URL != "http://coder" {
		t.Fatalf("status URL = %q, want the controller's status kept", got.Status.URL)
	}
}

func TestRestoreAgentSpecKeepsConcurrentWriter(t *testing.T) {
	t.Parallel()
	s, before, updated := agentUpdateFixture(t)
	key := client.ObjectKeyFromObject(updated)

	other := getAgent(t, s, key)
	other.Generation = 3
	other.Spec.Instruction = "other writer"
	if err := s.kube.client.Update(t.Context(), other); err != nil {
		t.Fatal(err)
	}

	s.restoreAgentSpec(t.Context(), before, updated)

	if got := getAgent(t, s, key); got.Spec.Instruction != "other writer" {
		t.Fatalf("instruction = %q, want the concurrent writer's spec kept", got.Spec.Instruction)
	}
}
