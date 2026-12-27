package extauth

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	authv3 "github.com/envoyproxy/go-control-plane/envoy/service/auth/v3"
	baoapi "github.com/openbao/openbao/api/v2"
	"golang.org/x/oauth2"
	"google.golang.org/grpc/codes"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/accuknox/agentz/internal/inference"
	"github.com/accuknox/agentz/internal/mcp"
	"github.com/accuknox/agentz/internal/oauth"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

type ownerRevisionCase struct {
	name, uid, generation, namespace string
	path                             string
	want                             codes.Code
}

func TestDelegationCredentialsRequireProjectedResourceRevision(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := agentzv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	metadata := metav1.ObjectMeta{
		Name:       "selected",
		Namespace:  "owner",
		UID:        "original",
		Generation: 2,
	}
	provider := &agentzv1alpha1.InferenceProvider{
		ObjectMeta: metadata,
		Spec: agentzv1alpha1.InferenceProviderSpec{
			Kind: agentzv1alpha1.InferenceProviderKindOpenAI,
		},
	}
	connection := &agentzv1alpha1.MCPConnection{ObjectMeta: metadata}
	service := &Service{
		namespace: "owner",
		kube:      fake.NewClientBuilder().WithScheme(scheme).WithObjects(provider, connection).Build(),
	}
	t.Run("stale cache cannot authorize a deleted provider", func(t *testing.T) {
		server := &delegationServer{
			Service: &Service{
				namespace:  service.namespace,
				kube:       service.kube,
				liveReader: fake.NewClientBuilder().WithScheme(scheme).Build(),
			},
		}
		check := &authv3.CheckRequest{
			Attributes: &authv3.AttributeContext{
				ContextExtensions: map[string]string{
					"agentz.operation":  "inference",
					"agentz.namespace":  "owner",
					"agentz.name":       "selected",
					"agentz.uid":        "original",
					"agentz.generation": "2",
					"agentz.target":     "model",
				},
				Request: &authv3.AttributeContext_Request{
					Http: &authv3.AttributeContext_HttpRequest{
						Method:  "POST",
						Path:    "/v1/chat/completions",
						Headers: map[string]string{inference.DelegatedTargetHeader: "model"},
					},
				},
			},
		}
		result, err := server.Check(t.Context(), check)
		if err != nil || result.GetStatus().GetCode() != int32(codes.Unavailable) || result.GetOkResponse() != nil {
			t.Fatalf("stale provider accepted: %v, %v", result, err)
		}
	})
	operations := []string{"inference", "mcp"}
	for _, operation := range operations {
		t.Run(operation, func(t *testing.T) {
			cases := []ownerRevisionCase{
				{
					name:       "current",
					uid:        "original",
					generation: strconv.FormatInt(metadata.Generation, 10),
					want:       codes.OK,
				},
				{name: "stale spec", uid: "original", generation: "1", want: codes.Unavailable},
				{name: "missing revision", uid: "original", want: codes.Unavailable},
				{
					name:       "wrong owner",
					uid:        "original",
					generation: "2",
					namespace:  "foreign",
					want:       codes.PermissionDenied,
				},
				{
					name:       "replaced resource",
					uid:        "replacement",
					generation: "2",
					want:       codes.Unavailable,
				},
			}
			if operation == "inference" {
				cases = append(cases,
					ownerRevisionCase{
						name:       "Messages beta query",
						uid:        "original",
						generation: "2",
						path:       "/v1/messages?beta=true",
						want:       codes.OK,
					},
					ownerRevisionCase{
						name:       "query cannot select an endpoint",
						uid:        "original",
						generation: "2",
						path:       "/v1/unsupported?path=/messages",
						want:       codes.PermissionDenied,
					},
				)
			}
			for _, test := range cases {
				t.Run(test.name, func(t *testing.T) {
					owner := "owner"
					if test.namespace != "" {
						owner = test.namespace
					}
					path := cmp.Or(test.path, "/v1/chat/completions")
					request := &authv3.CheckRequest{
						Attributes: &authv3.AttributeContext{
							ContextExtensions: map[string]string{
								"agentz.operation":  operation,
								"agentz.namespace":  owner,
								"agentz.name":       "selected",
								"agentz.uid":        test.uid,
								"agentz.generation": test.generation,
								"agentz.target":     "model",
							},
							Request: &authv3.AttributeContext_Request{
								Http: &authv3.AttributeContext_HttpRequest{
									Method:  "POST",
									Path:    path,
									Headers: map[string]string{inference.DelegatedTargetHeader: "model"},
								},
							},
						},
					}
					ordinary, err := service.Check(t.Context(), request)
					if err != nil {
						t.Fatal(err)
					}
					unexpectedResponse := ordinary.GetStatus().GetCode() != int32(codes.PermissionDenied) ||
						ordinary.GetOkResponse() != nil
					if unexpectedResponse {
						t.Fatal("ordinary authorization listener admitted delegated credential access")
					}

					response, err := (&delegationServer{Service: service}).Check(t.Context(), request)
					if err != nil {
						t.Fatal(err)
					}
					if response.GetStatus().GetCode() != int32(test.want) {
						t.Fatalf("status %v, want %v", response.GetStatus(), test.want)
					}
					if test.want != codes.OK && response.GetOkResponse() != nil {
						t.Fatal("stale resource returned credential injection")
					}
				})
			}
		})
	}
}

type credentialTransport func(*http.Request) (*http.Response, error)

func (f credentialTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func TestOAuthRefreshKeepsConcurrentConnectionCredentialsSeparate(t *testing.T) {
	synctest.Test(t, testConcurrentRefresh)
}

func testConcurrentRefresh(t *testing.T) {
	oldRefresh := make(chan struct{})
	oldStarted := make(chan struct{})
	var secretsMu sync.Mutex
	secrets := make(map[string]json.RawMessage)
	var unavailable bool
	transport := credentialTransport(func(r *http.Request) (*http.Response, error) {
		var payload any
		switch r.URL.Host {
		case "bao.invalid":
			path := strings.TrimPrefix(r.URL.Path, "/v1/secrets/data/")
			secretsMu.Lock()
			defer secretsMu.Unlock()
			if r.Method == http.MethodPut {
				var update map[string]json.RawMessage
				if err := json.NewDecoder(r.Body).Decode(&update); err != nil {
					return nil, err
				}
				secrets[path] = update["data"]
			}
			if secrets[path] == nil {
				record := mcp.OAuthSecretRecord{
					Record: oauth.Record{
						ClientID: path,
						Token: &oauth2.Token{
							AccessToken:  "expired",
							RefreshToken: path,
							Expiry:       time.Unix(1, 0),
						},
					},
				}
				data, err := json.Marshal(record)
				if err != nil {
					return nil, err
				}
				secrets[path], err = json.Marshal(map[string]string{"credentials": string(data)})
				if err != nil {
					return nil, err
				}
			}
			payload = baoapi.Secret{Data: map[string]any{"data": secrets[path]}}
		case "8.8.8.8":
			if err := r.ParseForm(); err != nil {
				return nil, err
			}
			identity := r.Form.Get("refresh_token")
			if identity == "old" {
				close(oldStarted)
				<-oldRefresh
			}
			if unavailable {
				payload = map[string]any{"error": "temporarily_unavailable"}
				break
			}
			payload = map[string]any{
				"access_token": identity + "-access",
				"token_type":   "Bearer",
				"expires_in":   30,
			}
		default:
			return nil, fmt.Errorf("unexpected request: %s", r.URL)
		}
		data, err := json.Marshal(payload)
		if err != nil {
			return nil, err
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": {"application/json"}},
			Body:       io.NopCloser(bytes.NewReader(data)),
		}, nil
	})
	bao, err := baoapi.NewClient(&baoapi.Config{
		Address:    "http://bao.invalid",
		HttpClient: &http.Client{Transport: transport},
	})
	if err != nil {
		t.Fatal(err)
	}
	service := &Service{kv: bao.KVv2("secrets"), http: &http.Client{Transport: transport}}
	old := &agentzv1alpha1.MCPConnection{
		ObjectMeta: metav1.ObjectMeta{
			Name:       "selected",
			Namespace:  "owner",
			UID:        "original",
			Generation: 1,
		},
		Spec: agentzv1alpha1.MCPConnectionSpec{
			Auth: &agentzv1alpha1.MCPConnectionAuth{
				OAuth: &agentzv1alpha1.MCPConnectionOAuthAuth{
					TokenEndpoint: "https://8.8.8.8/token",
					SecretRef:     &agentzv1alpha1.MCPConnectionSecretRef{Path: "old", Key: "credentials"},
				},
			},
		},
	}
	current := old.DeepCopy()
	current.Generation++
	current.Spec.Auth.OAuth.SecretRef.Path = "current"
	var oldToken string
	var oldErr error
	go func() {
		oldToken, _, _, oldErr = service.resolveOAuthAccessToken(t.Context(), old)
	}()
	<-oldStarted
	currentToken, _, refresh, currentErr := service.resolveOAuthAccessToken(t.Context(), current)
	ctx, cancel := context.WithCancel(t.Context())
	var waiterErr error
	go func() {
		_, _, _, waiterErr = service.resolveOAuthAccessToken(ctx, old)
	}()
	synctest.Wait()
	if waiterErr != nil {
		t.Errorf("waiter failed before cancellation: %v", waiterErr)
	}
	cancel()
	synctest.Wait()
	if !errors.Is(waiterErr, context.Canceled) {
		t.Errorf("blocked refresh waiter returned %v, want cancellation", waiterErr)
	}
	close(oldRefresh)
	synctest.Wait()
	if oldErr != nil || currentErr != nil {
		t.Fatalf("refresh errors: old=%v current=%v", oldErr, currentErr)
	}
	if oldToken != "old-access" || currentToken != "current-access" {
		t.Fatalf("credentials crossed resource revisions: old=%q current=%q", oldToken, currentToken)
	}
	if !refresh.attempted || !refresh.succeeded {
		t.Fatalf("successful renewal reported %+v", refresh)
	}
	unavailable = true
	token, _, refresh, err := service.resolveOAuthAccessToken(t.Context(), current)
	if err != nil || token != currentToken || !refresh.attempted || refresh.succeeded {
		t.Fatalf("using previous token reported %+v, %v", refresh, err)
	}
}

type probeRevisionCase struct {
	name       string
	uid        types.UID
	generation int64
	probeTime  time.Time
	updated    bool
}

func TestMCPProbeCatalogRequiresCurrentResourceRevision(t *testing.T) {
	cases := []probeRevisionCase{
		{
			name:       "current",
			uid:        "original",
			generation: 2,
			probeTime:  time.Unix(3, 0),
			updated:    true,
		},
		{
			name:       "replaced connection",
			uid:        "replacement",
			generation: 2,
			probeTime:  time.Unix(3, 0),
		},
		{
			name:       "changed endpoint",
			uid:        "original",
			generation: 1,
			probeTime:  time.Unix(3, 0),
		},
		{
			name:       "older result",
			uid:        "original",
			generation: 2,
			probeTime:  time.Unix(1, 0),
		},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			scheme := runtime.NewScheme()
			if err := agentzv1alpha1.AddToScheme(scheme); err != nil {
				t.Fatal(err)
			}
			current := &agentzv1alpha1.MCPConnection{
				ObjectMeta: metav1.ObjectMeta{
					Name:       "selected",
					Namespace:  "owner",
					UID:        "original",
					Generation: 2,
				},
				Status: agentzv1alpha1.MCPConnectionStatus{
					Tools:         []agentzv1alpha1.MCPConnectionTool{{Name: "current"}},
					LastProbeTime: new(metav1.NewTime(time.Unix(2, 0))),
				},
			}
			service := &Service{
				kube: fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(current).WithObjects(current).Build(),
			}
			probed := current.DeepCopy()
			probed.UID, probed.Generation = test.uid, test.generation
			outcome := mcpProbeOutcome{
				healthy:       true,
				reason:        mcp.ReasonReady,
				lastProbeTime: metav1.NewTime(test.probeTime),
				tools:         []agentzv1alpha1.MCPConnectionTool{{Name: "probed"}},
			}
			if err := service.writeMCPProbeStatus(t.Context(), probed, outcome); err != nil {
				t.Fatal(err)
			}
			err := service.kube.Get(t.Context(), client.ObjectKeyFromObject(current), current)
			if err != nil {
				t.Fatal(err)
			}
			want := "current"
			if test.updated {
				want = "probed"
			}
			if len(current.Status.Tools) != 1 || current.Status.Tools[0].Name != want {
				t.Fatalf("catalog = %v, want %q", current.Status.Tools, want)
			}
		})
	}
}

type delegatedEndpointCase struct {
	method   string
	path     string
	target   string
	want     string
	provider string
	model    string
}

func TestDelegationAdmitsOnlyDelegatedInferenceEndpoints(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := agentzv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	provider := &agentzv1alpha1.InferenceProvider{
		ObjectMeta: metav1.ObjectMeta{
			Name:       "selected",
			Namespace:  "owner",
			UID:        "original",
			Generation: 2,
		},
		Spec: agentzv1alpha1.InferenceProviderSpec{
			Kind: agentzv1alpha1.InferenceProviderKindOpenAI,
		},
	}
	anthropic := provider.DeepCopy()
	anthropic.Name = "anthropic"
	anthropic.Spec.Kind = agentzv1alpha1.InferenceProviderKindAnthropic
	gemini := provider.DeepCopy()
	gemini.Name = "gemini"
	gemini.Spec.Kind = agentzv1alpha1.InferenceProviderKindGemini
	vertex := provider.DeepCopy()
	vertex.Name = "vertex"
	vertex.Spec.Kind = agentzv1alpha1.InferenceProviderKindVertexAI
	bedrock := provider.DeepCopy()
	bedrock.Name = "bedrock"
	bedrock.Spec.Kind = agentzv1alpha1.InferenceProviderKindBedrock
	service := &Service{
		namespace: "owner",
		kube:      fake.NewClientBuilder().WithScheme(scheme).WithObjects(provider, anthropic, gemini, vertex, bedrock).Build(),
	}
	const endpoint, target = "inference endpoint is not delegated", "invalid delegated inference request"
	const unserved = "inference endpoint is not served by the provider"
	cases := []delegatedEndpointCase{
		{method: "POST", path: "/v1/chat/completions"},
		{method: "POST", path: "/delegations/grant/models/1/chat/completions"},
		{
			method: "POST",
			path:   "/delegations/grant/models/10/chat/completions",
			want:   endpoint,
		},
		{
			method:   "POST",
			path:     "/private/models/model:countTokens",
			provider: "gemini",
			want:     endpoint,
		},
		{method: "POST", path: "/v1/chat/completions", target: "other", want: target},
		{method: "POST", path: "/v1/messages/count_tokens"},
		{method: "POST", path: "/v1/fim/completions"},
		{method: "POST", path: "/v1/responses/compact"},
		{method: "POST", path: "/v2/rerank"},
		{method: "GET", path: "/v1/chat/completions", want: endpoint},
		{method: "POST", path: "/v1/realtime", want: endpoint},
		{method: "POST", path: "/v1/models", want: endpoint},
		{method: "POST", path: "/private/v1/chat/completions", want: endpoint},
		{method: "POST", path: "/v1/embeddings", want: unserved, provider: "anthropic"},
		{method: "GET", path: "/v1/realtime?model=model", model: "upstream"},
		{method: "GET", path: "/v1/realtime?model=other", want: target},
		{method: "GET", path: "/v1/realtime?model=model&model=model", want: target},
		{
			method:   "GET",
			path:     "/v1/realtime?model=model",
			want:     unserved,
			provider: "anthropic",
		},
		{method: "POST", path: "/v1/audio/transcriptions"},
		{
			method:   "POST",
			path:     "/v1/models/model:streamGenerateContent",
			provider: "gemini",
		},
		{
			method:   "POST",
			path:     "/v1/models/mo%64el:countTokens",
			provider: "gemini",
		},
		{
			method:   "POST",
			path:     "/v1/projects/p/locations/l/publishers/anthropic/models/model:rawPredict",
			provider: "vertex",
		},
		{
			method:   "POST",
			path:     "/model/model/converse-stream",
			provider: "bedrock",
		},
		{
			method:   "POST",
			path:     "/v1/models/other:generateContent",
			want:     target,
			provider: "gemini",
		},
		{
			method:   "POST",
			path:     "/model/model/converse",
			want:     unserved,
			provider: "gemini",
		},
		{
			method:   "POST",
			path:     "/v1/models/:generateContent",
			want:     endpoint,
			provider: "gemini",
		},
		{
			method:   "POST",
			path:     "/v1/models/model:embedContent",
			want:     endpoint,
			provider: "gemini",
		},
		{
			method:   "GET",
			path:     "/model/model/converse",
			want:     endpoint,
			provider: "bedrock",
		},
	}
	for _, test := range cases {
		t.Run(test.provider+" "+test.method+" "+test.path, func(t *testing.T) {
			response, err := (&delegationServer{Service: service}).Check(t.Context(), &authv3.CheckRequest{
				Attributes: &authv3.AttributeContext{
					ContextExtensions: map[string]string{
						"agentz.operation":  "inference",
						"agentz.namespace":  "owner",
						"agentz.name":       cmp.Or(test.provider, "selected"),
						"agentz.uid":        "original",
						"agentz.generation": "2",
						"agentz.target":     "model",
						"agentz.model":      "upstream",
						"agentz.route":      "/delegations/grant/models/1",
					},
					Request: &authv3.AttributeContext_Request{
						Http: &authv3.AttributeContext_HttpRequest{
							Method:  test.method,
							Path:    test.path,
							Headers: map[string]string{inference.DelegatedTargetHeader: cmp.Or(test.target, "model")},
						},
					},
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			status := response.GetStatus()
			if test.want == "" && status.GetCode() != int32(codes.OK) {
				t.Fatalf("status %v, want OK", status)
			}
			if test.want != "" && (status.GetCode() != int32(codes.PermissionDenied) || status.GetMessage() != test.want) {
				t.Fatalf("status %v, want %q", status, test.want)
			}
			if test.want == "" && !slices.Contains(response.GetOkResponse().GetHeadersToRemove(), inference.DelegatedTargetHeader) {
				t.Fatal("delegation target header leaked to provider")
			}
			pinned := ""
			for _, parameter := range response.GetOkResponse().GetQueryParametersToSet() {
				pinned += parameter.GetKey() + "=" + parameter.GetValue()
			}
			want := ""
			if test.model != "" {
				want = "model=" + test.model
			}
			if pinned != want {
				t.Fatalf("pinned query %q, want %q", pinned, want)
			}
		})
	}
}

func TestInferenceSelectionRevokedBeforeWatchUpdate(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := agentzv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	org := agentzv1alpha1.ScopeNamespace(agentzv1alpha1.ResourceScopeOrganisation, "org")
	ns := agentzv1alpha1.ScopeNamespace(agentzv1alpha1.ResourceScopeWorkspace, "workspace")
	namespace := &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{
			Name: ns,
			Labels: map[string]string{
				agentzv1alpha1.WorkspaceNameLabel:        ns,
				agentzv1alpha1.TenantOrganizationIDLabel: org,
			},
		},
	}
	workspace := &agentzv1alpha1.Workspace{ObjectMeta: metav1.ObjectMeta{Name: ns}}
	workspace.Spec.OrganizationID = "org"
	workspace.Spec.SelectedOrganizationResources.InferenceProviders = []string{"provider"}
	sandbox := &agentzv1alpha1.Sandbox{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "sandbox"},
	}
	sandbox.Spec.Inference.Models = []agentzv1alpha1.InferenceModelRef{{
		Provider: "provider",
		Scope:    agentzv1alpha1.ResourceScopeOrganisation,
	}}
	kube := fake.NewClientBuilder().WithScheme(scheme).WithObjects(namespace, workspace, sandbox).Build()
	service := Service{kube: kube}
	check := func() error {
		return service.authorizeInferenceTarget(t.Context(), org, ns, sandbox.Name, "provider", "")
	}
	if err := check(); err != nil {
		t.Fatal(err)
	}
	revoked := workspace.DeepCopy()
	revoked.Spec.SelectedOrganizationResources.InferenceProviders = nil
	service.liveReader = fake.NewClientBuilder().WithScheme(scheme).WithObjects(namespace, revoked, sandbox).Build()
	if check() == nil {
		t.Fatal("cached selection authorized a revoked provider")
	}
}
