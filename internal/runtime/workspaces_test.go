package runtime

import (
	"context"
	"errors"
	"slices"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	api "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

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
			refused := status.Code(err) == tt.code
			if tt.want != nil {
				refused = errors.Is(err, tt.want)
			}
			if !refused {
				t.Fatalf("refused with %v", err)
			}
		})
	}
}
