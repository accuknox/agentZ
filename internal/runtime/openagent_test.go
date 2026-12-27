package runtime

import (
	"context"
	"errors"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/accuknox/agentz/internal/agentexec"
	api "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

type transportCase struct {
	name   string
	change func(*api.Agent, *corev1.Secret, *agentexec.Target)
	secret error
	want   error
}

// TestAgentTransportChecksAgentFirst reads the credential beside the agent. It
// must never be used for an agent that was replaced or is not ready.
func TestAgentTransportChecksAgentFirst(t *testing.T) {
	t.Parallel()
	missing := errors.New("no credential")
	cases := []transportCase{
		{name: "ready"},
		{
			name:   "replaced",
			secret: missing,
			want:   agentexec.ErrConflict,
			change: func(_ *api.Agent, _ *corev1.Secret, target *agentexec.Target) { target.AgentUID = "other" },
		},
		{
			name:   "asleep",
			secret: missing,
			want:   agentexec.ErrAsleep,
			change: func(a *api.Agent, _ *corev1.Secret, _ *agentexec.Target) { a.Status.Conditions = nil },
		},
		{name: "no credential", secret: missing, want: missing},
		{
			name:   "credential of another agent",
			want:   errAny,
			change: func(_ *api.Agent, s *corev1.Secret, _ *agentexec.Target) { s.OwnerReferences[0].UID = "other" },
		},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			agent := fileAgent()
			secret := &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{
					Namespace:       agent.Namespace,
					Name:            agent.Name + api.OpenCodeSecretSuffix,
					OwnerReferences: []metav1.OwnerReference{*metav1.NewControllerRef(agent, api.SchemeGroupVersion.WithKind("Agent"))},
				},
				Data: map[string][]byte{api.OpenCodePasswordKey: []byte("synthetic")},
			}
			target := agentexec.Target{
				Namespace: agent.Namespace,
				Agent:     agent.Name,
				AgentUID:  string(agent.UID),
			}
			if tt.change != nil {
				tt.change(agent, secret, &target)
			}
			f := newAgentFixture(t, 1, agent, secret)
			both, first := make(chan struct{}), make(chan struct{}, 1)
			first <- struct{}{}
			reader := interceptor.NewClient(f.client, interceptor.Funcs{
				Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
					select {
					case <-first:
					default:
						close(both)
					}
					select {
					case <-both:
					case <-ctx.Done():
						return ctx.Err()
					}
					if _, ok := obj.(*corev1.Secret); ok && tt.secret != nil {
						return tt.secret
					}
					return c.Get(ctx, key, obj, opts...)
				},
			})
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			transport, err := AgentTransport(ctx, reader, target)
			if tt.want == errAny {
				if err == nil || transport != nil {
					t.Fatal("used the credential of another agent")
				}
				return
			}
			if !errors.Is(err, tt.want) || (transport == nil) != (tt.want != nil) {
				t.Fatalf("transport %v, error %v, want %v", transport, err, tt.want)
			}
		})
	}
}

var errAny = errors.New("any error")
