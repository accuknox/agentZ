package extauth

import (
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	corev3 "github.com/envoyproxy/go-control-plane/envoy/config/core/v3"
	authv3 "github.com/envoyproxy/go-control-plane/envoy/service/auth/v3"
	typev3 "github.com/envoyproxy/go-control-plane/envoy/type/v3"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/accuknox/agentz/internal/custody/custodytest"
	"github.com/accuknox/agentz/internal/mcp"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

func mcpKube(t *testing.T, objects ...client.Object) client.Client {
	t.Helper()
	scheme := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{corev1.AddToScheme, agentzv1alpha1.AddToScheme} {
		if err := add(scheme); err != nil {
			t.Fatal(err)
		}
	}
	return fake.NewClientBuilder().WithScheme(scheme).WithObjects(objects...).
		WithStatusSubresource(&agentzv1alpha1.MCPConnection{}).Build()
}

// TestReplacedConnectionGetsNoCredential sends a request over a route rendered
// for a deleted connection. Another connection now has its name and a new
// credential, which the old server must not receive.
func TestReplacedConnectionGetsNoCredential(t *testing.T) {
	t.Parallel()
	const ns = "workspace"
	conn := &agentzv1alpha1.MCPConnection{
		ObjectMeta: metav1.ObjectMeta{Name: "tracker", Namespace: ns, UID: "replacement"},
		Spec: agentzv1alpha1.MCPConnectionSpec{
			Endpoint: agentzv1alpha1.MCPConnectionEndpoint{URL: "https://new.example.com/mcp"},
			Auth: &agentzv1alpha1.MCPConnectionAuth{
				Bearer: &agentzv1alpha1.MCPConnectionBearerAuth{},
			},
		},
	}
	mcp.UseRevision(conn, "revision")
	_, kv := custodytest.New(t)
	record, err := json.Marshal(mcp.BearerSecretRecord{Token: "synthetic-token"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := kv.Put(t.Context(), mcp.RevisionPath(conn, "revision"), map[string]any{mcp.SecretRecordKey: string(record)}); err != nil {
		t.Fatal(err)
	}
	service := &Service{
		namespace: ns,
		kv:        kv,
		kube: mcpKube(t, conn,
			&corev1.Namespace{
				ObjectMeta: metav1.ObjectMeta{
					Name:   ns,
					Labels: map[string]string{agentzv1alpha1.WorkspaceNameLabel: ns},
				},
			},
			&agentzv1alpha1.Sandbox{
				ObjectMeta: metav1.ObjectMeta{Name: "sandbox", Namespace: ns},
				Spec: agentzv1alpha1.SandboxSpec{
					MCPConnectionRefs: []agentzv1alpha1.MCPConnectionRef{{
						ResourceReference: agentzv1alpha1.ResourceReference{
							Scope: agentzv1alpha1.ResourceScopeWorkspace,
							Name:  "tracker",
						},
					}},
				},
			},
		),
	}
	check := func(uid string) *authv3.CheckResponse {
		t.Helper()
		response, err := service.Check(t.Context(), &authv3.CheckRequest{
			Attributes: &authv3.AttributeContext{
				ContextExtensions: map[string]string{
					contextNamespaceKey:           ns,
					contextSandboxKey:             "sandbox",
					contextConnectionKey:          "tracker",
					contextConnectionNamespaceKey: ns,
					contextConnectionUIDKey:       uid,
				},
				Source: &authv3.AttributeContext_Peer{
					Address: &corev3.Address{
						Address: &corev3.Address_SocketAddress{
							SocketAddress: &corev3.SocketAddress{Address: "10.0.0.1"},
						},
					},
				},
				Request: &authv3.AttributeContext_Request{
					Http: &authv3.AttributeContext_HttpRequest{Method: "POST"},
				},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		return response
	}

	for _, uid := range []string{"original", ""} {
		response := check(uid)
		if response.GetOkResponse() != nil {
			t.Fatalf("a route rendered for %q received the credential", uid)
		}
		got := response.GetDeniedResponse().GetStatus().GetCode()
		if got != typev3.StatusCode_ServiceUnavailable {
			t.Errorf("status for %q = %v, want a retryable 503", uid, got)
		}
	}
	headers := check("replacement").GetOkResponse().GetHeaders()
	if len(headers) != 1 || headers[0].GetHeader().GetValue() != "synthetic-token" {
		t.Fatalf("headers for the current route = %v", headers)
	}
}

// TestFailedDiscoveryKeepsKnownTools reports a server that is down without
// claiming that it has no tools.
func TestFailedDiscoveryKeepsKnownTools(t *testing.T) {
	t.Parallel()
	conn := &agentzv1alpha1.MCPConnection{
		ObjectMeta: metav1.ObjectMeta{Name: "tracker", Namespace: "workspace", UID: "uid"},
	}
	service := &Service{namespace: "workspace", kube: mcpKube(t, conn)}
	tools := []agentzv1alpha1.MCPConnectionTool{{Name: "search"}, {Name: "create"}}
	started := time.Now().Add(-time.Minute)
	outcomes := []mcpProbeOutcome{
		{healthy: true, reason: mcp.ReasonReady, message: "probe healthy", tools: tools},
		{
			reason:  mcp.ReasonConnectionUnreachable,
			message: "MCP initialize request failed",
		},
	}
	for i, outcome := range outcomes {
		outcome.lastProbeTime = metav1.NewTime(started.Add(time.Duration(i) * time.Second))
		if err := service.writeMCPProbeStatus(t.Context(), conn, outcome); err != nil {
			t.Fatal(err)
		}
		got := &agentzv1alpha1.MCPConnection{}
		if err := service.kube.Get(t.Context(), client.ObjectKeyFromObject(conn), got); err != nil {
			t.Fatal(err)
		}
		if got.Status.ToolCatalogReady != outcome.healthy || !slices.Equal(got.Status.Tools, tools) {
			t.Fatalf("after %s: ready %v, tools %v", outcome.reason, got.Status.ToolCatalogReady, got.Status.Tools)
		}
	}
}

// TestUntrustedServerIsExplained tells an owner that the certificate is the
// problem, which private servers often have.
func TestUntrustedServerIsExplained(t *testing.T) {
	t.Parallel()
	server := httptest.NewUnstartedServer(http.NotFoundHandler())
	server.Config.ErrorLog = log.New(io.Discard, "", 0)
	server.StartTLS()
	t.Cleanup(server.Close)
	client := &http.Client{Transport: &http.Transport{}}
	_, err := client.Get(server.URL)
	if err == nil {
		t.Fatal("an untrusted certificate was accepted")
	}
	reason, message := classifyProbeError(fmt.Errorf("connect: %w", err), 0, "summary")
	if reason != mcp.ReasonConnectionUnreachable || !strings.Contains(message, "certificate") {
		t.Fatalf("untrusted certificate = %s, %q", reason, message)
	}
}
