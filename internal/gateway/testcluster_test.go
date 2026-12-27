package gateway

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"
	baoapi "github.com/openbao/openbao/api/v2"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
	authenticationv1 "k8s.io/api/authentication/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	kruntime "k8s.io/apimachinery/pkg/runtime"
	kubefake "k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/accuknox/agentz/internal/link"
	workerruntime "github.com/accuknox/agentz/internal/runtime"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// testClusters runs each installation's real runtime over an in-memory link.
type testClusters map[uuid.UUID]*testCluster

type testCluster struct {
	grpc.ClientConnInterface
	kube ctrlclient.Client
	// offline drops requests, and loseReply only the next answer.
	offline, loseReply bool
	// loseReplyTo loses the next answer of one method.
	loseReplyTo string
	// loseRequestTo loses the next request of one method before it arrives.
	loseRequestTo string
}

func (c testClusters) Conn(id uuid.UUID) grpc.ClientConnInterface {
	if cluster := c[id]; cluster != nil {
		return cluster
	}
	return &testCluster{offline: true}
}

func (testClusters) Recheck(context.Context, ...uuid.UUID) {}

func (testClusters) Serve(context.Context, link.Identity, net.Listener, net.Listener) error {
	return nil
}

func (c *testCluster) NewStream(ctx context.Context, desc *grpc.StreamDesc, method string, opts ...grpc.CallOption) (grpc.ClientStream, error) {
	if c.offline {
		return nil, status.Error(codes.Unavailable, "This cluster is not connected")
	}
	return c.ClientConnInterface.NewStream(ctx, desc, method, opts...)
}

func (c *testCluster) Invoke(ctx context.Context, method string, args, reply any, opts ...grpc.CallOption) error {
	if c.offline {
		return status.Error(codes.Unavailable, "This cluster is not connected")
	}
	if c.loseRequestTo != "" && strings.HasSuffix(method, "/"+c.loseRequestTo) {
		c.loseRequestTo = ""
		return status.Error(codes.Unavailable, "The connection to this cluster was lost")
	}
	err := c.ClientConnInterface.Invoke(ctx, method, args, reply, opts...)
	if c.loseReply && strings.HasSuffix(method, "/SelectInherited") {
		c.loseReply = false
		return status.Error(codes.Unavailable, "The connection to this cluster was lost")
	}
	if c.loseReplyTo != "" && strings.HasSuffix(method, "/"+c.loseReplyTo) {
		c.loseReplyTo = ""
		return status.Error(codes.Unavailable, "The connection to this cluster was lost")
	}
	return err
}

func newTestCluster(t *testing.T, organizationID string, installation uuid.UUID, objects ...ctrlclient.Object) *testCluster {
	t.Helper()
	return newTestClusterWithInterceptors(t, organizationID, installation, interceptor.Funcs{}, objects...)
}

// newTestClusterWithInterceptors lets a test stand in for what the API server does.
func newTestClusterWithInterceptors(t *testing.T, organizationID string, installation uuid.UUID, interceptors interceptor.Funcs, objects ...ctrlclient.Object) *testCluster {
	t.Helper()
	return newTestClusterWithOpenBao(t, organizationID, installation, nil, interceptors, objects...)
}

// newTestClusterWithOpenBao also stores encrypted credentials.
func newTestClusterWithOpenBao(t *testing.T, organizationID string, installation uuid.UUID, openBao *baoapi.KVv2, interceptors interceptor.Funcs, objects ...ctrlclient.Object) *testCluster {
	t.Helper()
	return newTestClusterWithConfig(t, organizationID, installation, workerruntime.Config{OpenBao: openBao}, interceptors, objects...)
}

func newTestClusterWithConfig(t *testing.T, organizationID string, installation uuid.UUID, cfg workerruntime.Config, interceptors interceptor.Funcs, objects ...ctrlclient.Object) *testCluster {
	t.Helper()
	scheme := kruntime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := agentzv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	org := agentzv1alpha1.ScopeNamespace(agentzv1alpha1.ResourceScopeOrganisation, organizationID)
	tenant := &agentzv1alpha1.Tenant{
		ObjectMeta: metav1.ObjectMeta{Name: org, UID: "tenant"},
		Spec:       agentzv1alpha1.TenantSpec{OrganizationID: organizationID},
	}
	for _, obj := range objects {
		if ws, ok := obj.(*agentzv1alpha1.Workspace); ok {
			ws.OwnerReferences = []metav1.OwnerReference{*metav1.NewControllerRef(
				tenant, agentzv1alpha1.SchemeGroupVersion.WithKind("Tenant"),
			)}
		}
	}
	kube := fake.NewClientBuilder().WithScheme(scheme).WithInterceptorFuncs(interceptors).
		WithStatusSubresource(
			&agentzv1alpha1.Installation{}, &agentzv1alpha1.WorkflowRun{},
		).WithObjects(append(objects, tenant, &agentzv1alpha1.Installation{
		ObjectMeta: metav1.ObjectMeta{Name: agentzv1alpha1.InstallationName},
		Spec: agentzv1alpha1.InstallationSpec{
			Identity: &agentzv1alpha1.InstallationIdentity{
				OrganizationID: organizationID,
				InstallationID: installation.String(),
			},
		},
	})...).Build()
	reviews := kubefake.NewClientset()
	reviews.PrependReactor("create", "tokenreviews", func(k8stesting.Action) (bool, kruntime.Object, error) {
		return true, &authenticationv1.TokenReview{
			Status: authenticationv1.TokenReviewStatus{
				Authenticated: true,
				Audiences:     []string{"runtime"},
				User:          authenticationv1.UserInfo{Username: "connector"},
			},
		}, nil
	})
	cfg.Client, cfg.APIReader, cfg.Kube, cfg.Audience, cfg.Caller = kube, kube, reviews, "runtime", "connector"
	server := workerruntime.NewServer(t.Context(), cfg)
	listener := bufconn.Listen(1 << 20)
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(server.Stop)
	token := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(token, []byte("token"), 0o600); err != nil {
		t.Fatal(err)
	}
	conn, err := workerruntime.Dial("passthrough:///runtime", token,
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return listener.DialContext(ctx) }))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return &testCluster{ClientConnInterface: conn, kube: kube}
}
