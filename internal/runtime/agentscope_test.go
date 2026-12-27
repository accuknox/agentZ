package runtime

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/accuknox/agentz/internal/runtime/configuration"
	pb "github.com/accuknox/agentz/internal/runtime/runtimepb"
	api "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

func scopedAgent(namespace string) *api.Agent {
	return &api.Agent{
		ObjectMeta: metav1.ObjectMeta{
			Namespace:   namespace,
			Name:        "helper",
			UID:         "agent",
			Annotations: map[string]string{configuration.ResourceID: "resource"},
		},
	}
}

func scopedRef() *pb.AgentRef {
	return &pb.AgentRef{
		Scope:      agentScope("one"),
		Name:       "helper",
		Uid:        "agent",
		ResourceId: "resource",
	}
}

func TestBoundAgentReadsBesideItsScope(t *testing.T) {
	t.Parallel()
	f := newAgentFixture(t, 1, scopedAgent(api.ScopeNamespace(api.ResourceScopeWorkspace, "one")))
	var arrived atomic.Int32
	all := make(chan struct{})
	reader := interceptor.NewClient(f.client, interceptor.Funcs{
		Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
			if arrived.Add(1) == 4 {
				close(all)
			}
			select {
			case <-all:
				return c.Get(ctx, key, obj, opts...)
			case <-ctx.Done():
				return ctx.Err()
			}
		},
	})
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if _, err := BoundAgent(ctx, reader, scopedRef()); err != nil {
		t.Fatalf("a read waited for another: %v", err)
	}
	if got := arrived.Load(); got != 4 {
		t.Fatalf("%d reads", got)
	}
}

type scopeCase struct {
	name   string
	change func(*pb.AgentRef)
	fail   error
	code   codes.Code
}

// The agent is read before its scope is verified, so a refused scope must hide
// whether the agent exists.
func TestBoundAgentJudgesScopeFirst(t *testing.T) {
	t.Parallel()
	failed := errors.New("agent")
	cases := []scopeCase{
		{name: "bound", code: codes.OK},
		{
			name: "foreign installation",
			code: codes.PermissionDenied,
			change: func(r *pb.AgentRef) {
				r.Scope.InstallationId, r.Scope.Workspace.InstallationId = "another", "another"
			},
		},
		{
			name: "foreign installation, unreadable agent",
			fail: failed,
			code: codes.PermissionDenied,
			change: func(r *pb.AgentRef) {
				r.Scope.InstallationId, r.Scope.Workspace.InstallationId = "another", "another"
			},
		},
		{
			name:   "replaced workspace",
			code:   codes.Unavailable,
			change: func(r *pb.AgentRef) { r.Scope.Workspace.Uid = "old" },
		},
		{
			name:   "other workspace",
			code:   codes.NotFound,
			change: func(r *pb.AgentRef) { r.Scope = agentScope("two") },
		},
		{name: "unreadable agent", fail: failed, code: codes.Unknown},
		{
			name:   "replaced agent",
			code:   codes.NotFound,
			change: func(r *pb.AgentRef) { r.Uid = "old" },
		},
		{
			name:   "no identity",
			code:   codes.InvalidArgument,
			change: func(r *pb.AgentRef) { r.Uid = "" },
		},
		{
			name: "no identity in a foreign installation",
			code: codes.PermissionDenied,
			change: func(r *pb.AgentRef) {
				r.Uid, r.Scope.InstallationId, r.Scope.Workspace.InstallationId = "", "another", "another"
			},
		},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newAgentFixture(t, 1, scopedAgent(api.ScopeNamespace(api.ResourceScopeWorkspace, "one")))
			reader := interceptor.NewClient(f.client, interceptor.Funcs{
				Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
					if _, ok := obj.(*api.Agent); ok && tt.fail != nil {
						return tt.fail
					}
					return c.Get(ctx, key, obj, opts...)
				},
			})
			ref := scopedRef()
			if tt.change != nil {
				tt.change(ref)
			}
			agent, err := BoundAgent(t.Context(), reader, ref)
			if status.Code(err) != tt.code || (agent == nil) != (err != nil) {
				t.Fatalf("agent %v, error %v, want %v", agent, err, tt.code)
			}
		})
	}
}

// Hosted agents live in the namespace the gateway resolved.
func TestBoundAgentUsesHostedNamespace(t *testing.T) {
	t.Parallel()
	f := newAgentFixture(t, 1, scopedAgent("tenant-hosted"))
	target := hostedTarget(configuration.Target{Reader: f.client}, "tenant-hosted", metav1.OwnerReference{})
	ref := scopedRef()
	ref.Scope.InstallationId, ref.Scope.Workspace.InstallationId = "", ""
	agent, err := target.boundAgent(t.Context(), ref)
	if err != nil || agent.Namespace != "tenant-hosted" {
		t.Fatalf("agent %v, error %v", agent, err)
	}
}
