package runtime

import (
	"context"
	"errors"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	api "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

func TestReadyWorkspaceReadsTogether(t *testing.T) {
	t.Parallel()
	f := newAgentFixture(t, 1)
	var arrived atomic.Int32
	all := make(chan struct{})
	reader := interceptor.NewClient(f.client, interceptor.Funcs{
		Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
			if arrived.Add(1) == 3 {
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
	if _, err := ReadyWorkspace(ctx, reader, agentScope("one").Workspace); err != nil {
		t.Fatalf("a read waited for another: %v", err)
	}
}

type workspaceCase struct {
	name    string
	failed  []error
	foreign bool
	want    error
	code    codes.Code
}

// Reads that finish in any order must still refuse for the same reason.
func TestReadyWorkspaceKeepsErrorPrecedence(t *testing.T) {
	t.Parallel()
	installation, tenant, workspace := errors.New("installation"), errors.New("tenant"), errors.New("workspace")
	cases := []workspaceCase{
		{
			name:   "installation first",
			failed: []error{installation, tenant, workspace},
			want:   installation,
		},
		{
			name:    "foreign installation",
			failed:  []error{tenant, workspace},
			foreign: true,
			code:    codes.PermissionDenied,
		},
		{
			name:   "tenant before workspace",
			failed: []error{tenant, workspace},
			want:   tenant,
		},
		{name: "workspace", failed: []error{workspace}, want: workspace},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newAgentFixture(t, 1)
			reader := interceptor.NewClient(f.client, interceptor.Funcs{
				Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
					var kind error
					switch obj.(type) {
					case *api.Installation:
						kind = installation
					case *api.Tenant:
						kind = tenant
					case *api.Workspace:
						kind = workspace
					}
					if slices.Contains(tt.failed, kind) {
						return kind
					}
					return c.Get(ctx, key, obj, opts...)
				},
			})
			ref := agentScope("one").Workspace
			if tt.foreign {
				ref.InstallationId = "another"
			}
			_, err := ReadyWorkspace(t.Context(), reader, ref)
			if tt.want != nil && !errors.Is(err, tt.want) || tt.want == nil && status.Code(err) != tt.code {
				t.Fatalf("refused with %v", err)
			}
		})
	}
}
