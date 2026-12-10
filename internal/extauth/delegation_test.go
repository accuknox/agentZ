package extauth

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/accuknox/agentz/internal/mcp"
	"github.com/accuknox/agentz/internal/oauth"
	baoapi "github.com/openbao/openbao/api/v2"
	"golang.org/x/oauth2"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	agentgatewayv1alpha1 "github.com/agentgateway/agentgateway/controller/api/v1alpha1/agentgateway"
	authv3 "github.com/envoyproxy/go-control-plane/envoy/service/auth/v3"
	"google.golang.org/grpc/codes"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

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
									Method: "POST",
									Path:   path,
									Body:   `{"model":"model","messages":[]}`,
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
	oldRefresh := make(chan struct{})
	oldStarted := make(chan struct{})
	var release sync.Once
	defer release.Do(func() { close(oldRefresh) })
	var secretsMu sync.Mutex
	secrets := make(map[string]json.RawMessage)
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
	var oldToken, currentToken string
	var oldErr, currentErr error
	oldDone := make(chan struct{})
	go func() {
		oldToken, _, _, oldErr = service.resolveOAuthAccessToken(t.Context(), old)
		close(oldDone)
	}()
	select {
	case <-oldStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("old credential never reached the token endpoint")
	}
	currentDone := make(chan struct{})
	go func() {
		currentToken, _, _, currentErr = service.resolveOAuthAccessToken(t.Context(), current)
		close(currentDone)
	}()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	canceled := make(chan error, 1)
	go func() {
		_, _, _, err := service.resolveOAuthAccessToken(ctx, old)
		canceled <- err
	}()
	cancel()
	select {
	case <-currentDone:
	case <-time.After(5 * time.Second):
		t.Error("an unrelated credential waited for the blocked refresh")
	}
	select {
	case err := <-canceled:
		if err == nil {
			t.Error("canceled refresh waiter succeeded")
		}
	case <-time.After(5 * time.Second):
		t.Error("a canceled waiter remained blocked by the refresh")
	}
	release.Do(func() { close(oldRefresh) })
	select {
	case <-oldDone:
	case <-time.After(5 * time.Second):
		t.Fatal("old refresh did not finish after release")
	}
	select {
	case <-currentDone:
	case <-time.After(5 * time.Second):
		t.Fatal("current refresh did not finish after release")
	}
	if oldErr != nil || currentErr != nil {
		t.Fatalf("refresh errors: old=%v current=%v", oldErr, currentErr)
	}
	if oldToken != "old-access" || currentToken != "current-access" {
		t.Fatalf("credentials crossed resource revisions: old=%q current=%q", oldToken, currentToken)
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
	method, path, body, want string
	provider, model          string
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
	messagesOnly := provider.DeepCopy()
	messagesOnly.Name = "messages-only"
	messagesOnly.Spec = agentzv1alpha1.InferenceProviderSpec{
		Kind: agentzv1alpha1.InferenceProviderKindOpenAICompatible,
		OpenAICompatible: &agentzv1alpha1.CompatibleProviderConfig{
			Formats: []agentgatewayv1alpha1.ProviderFormatConfig{{Type: agentgatewayv1alpha1.ProviderFormatMessages}},
		},
	}
	realtime := messagesOnly.DeepCopy()
	realtime.Name = "realtime"
	realtime.Spec.OpenAICompatible.Formats = []agentgatewayv1alpha1.ProviderFormatConfig{{Type: agentgatewayv1alpha1.ProviderFormatRealtime}}
	service := &Service{
		namespace: "owner",
		kube:      fake.NewClientBuilder().WithScheme(scheme).WithObjects(provider, anthropic, gemini, vertex, bedrock, messagesOnly, realtime).Build(),
	}
	// Bodies starting with the boundary are sent as multipart forms.
	form := func(field string, values ...string) string {
		var body strings.Builder
		for _, value := range values {
			body.WriteString("--b\r\nContent-Disposition: form-data; name=\"" + field + "\"\r\n\r\n" + value + "\r\n")
		}
		body.WriteString("--b\r\nContent-Disposition: form-data; name=\"file\"; filename=\"a.wav\"\r\n\r\nRIFF\xff\r\n--b--\r\n")
		return body.String()
	}
	chat := `{"model":"model","messages":[]}`
	responses := `{"model":"model","store":false,"input":"hello"}`
	const endpoint, body = "inference endpoint is not delegated", "invalid delegated inference request"
	const unserved = "inference endpoint is not served by the provider"
	cases := []delegatedEndpointCase{
		{method: "POST", path: "/v1/chat/completions", body: chat},
		{method: "POST", path: "/v1/responses", body: responses},
		{method: "POST", path: "/v1/messages", body: chat},
		{method: "POST", path: "/v1/messages/count_tokens", body: chat},
		{method: "POST", path: "/v1/responses", body: chat, want: body},
		{
			method: "POST",
			path:   "/v1/chat/completions",
			body:   `{"model":"other","messages":[]}`,
			want:   body,
		},
		{method: "GET", path: "/v1/chat/completions", body: chat, want: endpoint},
		{
			method: "POST",
			path:   "/v1/embeddings",
			body:   `{"model":"model","input":["a"]}`,
		},
		{
			method: "POST",
			path:   "/v2/rerank",
			body:   `{"model":"model","query":"q","documents":["a"]}`,
		},
		{
			method: "POST",
			path:   "/v1/decisions",
			body:   `{"model":"model","input":"a","questions":[]}`,
		},
		{
			method: "POST",
			path:   "/v1/systemone",
			body:   `{"model":"model","state":"a","questions":{}}`,
		},
		{
			method: "POST",
			path:   "/v1/embeddings",
			body:   `{"model":"other","input":"a"}`,
			want:   body,
		},
		{
			method: "POST",
			path:   "/v1/rerank",
			body:   `{"query":"q","documents":["a"]}`,
			want:   body,
		},
		{method: "GET", path: "/v1/embeddings", body: chat, want: endpoint},
		{
			method:   "POST",
			path:     "/v1/embeddings",
			body:     `{"model":"model","input":"a"}`,
			want:     unserved,
			provider: "anthropic",
		},
		{
			method:   "POST",
			path:     "/v1/rerank",
			body:     `{"model":"model","query":"q","documents":["a"]}`,
			want:     unserved,
			provider: "gemini",
		},
		{
			method:   "POST",
			path:     "/v1/systemone",
			body:     `{"model":"model","state":"a","questions":{}}`,
			provider: "gemini",
		},
		{
			method:   "POST",
			path:     "/v1/decisions",
			body:     `{"model":"model","input":"a","questions":[]}`,
			want:     unserved,
			provider: "vertex",
		},
		{method: "POST", path: "/v1/messages", body: chat, provider: "gemini"},
		{method: "POST", path: "/v1/responses", body: responses, provider: "gemini"},
		{
			method:   "POST",
			path:     "/v1/messages/count_tokens",
			body:     chat,
			provider: "gemini",
		},
		{method: "POST", path: "/v1/messages", body: chat, provider: "vertex"},
		{method: "POST", path: "/v1/responses", body: responses, provider: "vertex"},
		{
			method:   "POST",
			path:     "/v1/messages/count_tokens",
			body:     chat,
			provider: "vertex",
		},
		{
			method:   "POST",
			path:     "/v1/embeddings",
			body:     `{"model":"model","input":"a"}`,
			provider: "bedrock",
		},
		{
			method:   "POST",
			path:     "/v1/embeddings",
			body:     `{"model":"model","input":"a"}`,
			want:     unserved,
			provider: "messages-only",
		},
		{method: "POST", path: "/v1/realtime", body: chat, want: endpoint},
		{method: "POST", path: "/v1/models", body: chat, want: endpoint},
		{
			method: "POST",
			path:   "/v1/fim/completions",
			body:   `{"model":"model","prompt":"def f(","suffix":"return 1","stream":true}`,
		},
		{
			method: "POST",
			path:   "/v1/completions",
			body:   `{"model":"model","prompt":"a"}`,
		},
		{
			method: "POST",
			path:   "/v1/responses/compact",
			body:   `{"model":"model","input":"hello"}`,
		},
		{
			method: "POST",
			path:   "/v1/images/generations",
			body:   `{"model":"model","prompt":"a cat"}`,
		},
		{
			method: "POST",
			path:   "/v1/images/variations",
			body:   `{"model":"model","image":"data:image/png;base64,AA=="}`,
		},
		{
			method: "POST",
			path:   "/v1/ocr",
			body:   `{"model":"model","document":{"type":"document_url","document_url":"https://example.com"}}`,
		},
		{
			method: "POST",
			path:   "/v1/fim/completions",
			body:   `{"model":"other","prompt":"a"}`,
			want:   body,
		},
		{
			method: "POST",
			path:   "/v1/ocr",
			body:   `{"model":"model","document":{"type":"file","file_id":"private"}}`,
			want:   body,
		},
		{
			method: "POST",
			path:   "/v1/responses/compact",
			body:   `{"model":"model","previous_response_id":"resp-private"}`,
			want:   body,
		},
		{
			method: "POST",
			path:   "/v1/chat/completions",
			body:   `{"model":"model","prompt":{"id":"stored"}}`,
			want:   body,
		},
		{method: "GET", path: "/v1/fim/completions", body: chat, want: endpoint},
		{method: "GET", path: "/v1/realtime?model=model", model: "upstream"},
		{method: "GET", path: "/v1/realtime?model=other", want: body},
		{method: "GET", path: "/v1/realtime?model=model&model=model", want: body},
		{method: "GET", path: "/v1/realtime", want: body},
		{method: "GET", path: "/v1/realtime?model=model", body: chat, want: body},
		{
			method:   "GET",
			path:     "/v1/realtime?model=model",
			want:     unserved,
			provider: "anthropic",
		},
		{
			method:   "POST",
			path:     "/v1/responses",
			body:     responses,
			want:     unserved,
			provider: "anthropic",
		},
		{
			method: "POST",
			path:   "/v1/audio/speech",
			body:   `{"model":"model","input":"hello","voice":"alloy"}`,
		},
		{method: "POST", path: "/v1/audio/transcriptions", body: form("model", "model")},
		{method: "POST", path: "/v1/audio/translations", body: form("model", "model")},
		{method: "POST", path: "/v1/images/edits", body: form("model", "model")},
		{method: "POST", path: "/v1/images/variations", body: form("model", "model")},
		{
			method: "POST",
			path:   "/v1/audio/transcriptions",
			body:   form("model", "other"),
			want:   body,
		},
		{
			method: "POST",
			path:   "/v1/audio/transcriptions",
			body:   form("model", "model", "other"),
			want:   body,
		},
		{
			method: "POST",
			path:   "/v1/audio/transcriptions",
			body:   strings.TrimSuffix(form("model", "model"), "--b--\r\n"),
			want:   body,
		},
		{
			method: "POST",
			path:   "/v1/images/generations",
			body:   form("model", "model"),
			want:   body,
		},
		{
			method:   "POST",
			path:     "/v1/models/model:streamGenerateContent",
			body:     `{"contents":[{"parts":[{"text":"hi"}]}]}`,
			provider: "gemini",
		},
		{
			method:   "POST",
			path:     "/v1/models/mo%64el:countTokens",
			body:     `{"contents":[]}`,
			provider: "gemini",
		},
		{
			method:   "POST",
			path:     "/v1/projects/p/locations/l/publishers/anthropic/models/model:rawPredict",
			body:     `{"messages":[]}`,
			provider: "vertex",
		},
		{
			method:   "POST",
			path:     "/model/model/converse-stream",
			body:     `{"messages":[]}`,
			provider: "bedrock",
		},
		{
			method:   "POST",
			path:     "/v1/models/other:generateContent",
			body:     `{"contents":[]}`,
			want:     body,
			provider: "gemini",
		},
		{
			method:   "POST",
			path:     "/model/other/invoke",
			body:     `{"messages":[]}`,
			want:     body,
			provider: "bedrock",
		},
		{
			method:   "POST",
			path:     "/v1/models/model:generateContent",
			body:     `{"cachedContent":"cachedContents/private"}`,
			want:     body,
			provider: "gemini",
		},
		{
			method:   "POST",
			path:     "/model/model/converse",
			body:     `{"messages":[{"content":[{"image":{"source":{"s3Location":{}}}}]}]}`,
			want:     body,
			provider: "bedrock",
		},
		{
			method:   "POST",
			path:     "/model/model/converse",
			body:     `{"messages":[]}`,
			want:     unserved,
			provider: "gemini",
		},
		{
			method: "POST",
			path:   "/v1/models/model:generateContent",
			body:   `{"contents":[]}`,
			want:   unserved,
		},
		{
			method:   "POST",
			path:     "/v1/models/:generateContent",
			body:     `{"contents":[]}`,
			want:     endpoint,
			provider: "gemini",
		},
		{
			method:   "POST",
			path:     "/v1/models/model:embedContent",
			body:     `{"contents":[]}`,
			want:     endpoint,
			provider: "gemini",
		},
		{
			method:   "GET",
			path:     "/model/model/converse",
			body:     `{"messages":[]}`,
			want:     endpoint,
			provider: "bedrock",
		},
		{
			method:   "POST",
			path:     "/v1/chat/completions",
			body:     chat,
			provider: "messages-only",
		},
		{method: "POST", path: "/v1/messages", body: chat, provider: "messages-only"},
		{
			method:   "POST",
			path:     "/v1/responses",
			body:     responses,
			want:     unserved,
			provider: "messages-only",
		},
		{
			method:   "GET",
			path:     "/v1/realtime?model=model",
			want:     unserved,
			provider: "messages-only",
		},
		{
			method:   "POST",
			path:     "/v1/fim/completions",
			body:     `{"model":"model","prompt":"a"}`,
			provider: "messages-only",
		},
		{
			method:   "GET",
			path:     "/v1/realtime?model=model",
			provider: "realtime",
			model:    "upstream",
		},
		{
			method:   "POST",
			path:     "/v1/chat/completions",
			body:     chat,
			want:     unserved,
			provider: "realtime",
		},
	}
	for _, test := range cases {
		t.Run(test.provider+" "+test.method+" "+test.path, func(t *testing.T) {
			contentType := "application/json"
			if strings.HasPrefix(test.body, "--b") {
				contentType = "multipart/form-data; boundary=b"
			}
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
					},
					Request: &authv3.AttributeContext_Request{
						Http: &authv3.AttributeContext_HttpRequest{
							Method:  test.method,
							Path:    test.path,
							Headers: map[string]string{"content-type": contentType},
							Body:    strings.ToValidUTF8(test.body, "\uFFFD"),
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
