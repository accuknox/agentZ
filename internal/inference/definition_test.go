package inference

import (
	"bytes"
	"context"
	"errors"
	"io"
	"maps"
	"mime/multipart"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"testing"

	agentgatewayv1alpha1 "github.com/agentgateway/agentgateway/controller/api/v1alpha1/agentgateway"
	"github.com/andybalholm/brotli"
	"golang.org/x/oauth2"

	corev1 "k8s.io/api/core/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/accuknox/agentz/internal/networkpolicy"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

type validateProviderCase struct {
	name  string
	spec  agentzv1alpha1.InferenceProviderSpec
	valid bool
}

type providerOperationsCase struct {
	name       string
	spec       agentzv1alpha1.InferenceProviderSpec
	operations []Operation
}

func TestValidateProvider(t *testing.T) {
	t.Parallel()

	tests := []validateProviderCase{
		{
			name:  "valid openai",
			spec:  providerSpec(agentzv1alpha1.InferenceProviderKindOpenAI),
			valid: true,
		},
		{
			name: "Claude subscription rejects the Responses API",
			spec: func() agentzv1alpha1.InferenceProviderSpec {
				spec := providerSpec(agentzv1alpha1.InferenceProviderKindClaudeSubscription)
				spec.Models[0].API = new(agentzv1alpha1.InferenceModelAPIResponses)
				return spec
			}(),
		},
		{
			name: "embedding model without output limit or output media",
			spec: func() agentzv1alpha1.InferenceProviderSpec {
				spec := providerSpec(agentzv1alpha1.InferenceProviderKindOpenAI)
				spec.Models[0].Endpoints = []agentzv1alpha1.InferenceModelEndpoint{"/embeddings"}
				spec.Models[0].Limits.Output = 0
				spec.Models[0].Modalities.Output = nil
				return spec
			}(),
			valid: true,
		},
		{
			name: "chat model without output limit",
			spec: func() agentzv1alpha1.InferenceProviderSpec {
				spec := providerSpec(agentzv1alpha1.InferenceProviderKindOpenAI)
				spec.Models[0].Limits.Output = 0
				return spec
			}(),
		},
		{
			name: "model serving chat and embeddings without output media",
			spec: func() agentzv1alpha1.InferenceProviderSpec {
				spec := providerSpec(agentzv1alpha1.InferenceProviderKindOpenAI)
				spec.Models[0].Endpoints = []agentzv1alpha1.InferenceModelEndpoint{"/embeddings", "/responses"}
				spec.Models[0].Modalities.Output = nil
				return spec
			}(),
		},
		{
			name: "non-chat model output limit above context",
			spec: func() agentzv1alpha1.InferenceProviderSpec {
				spec := providerSpec(agentzv1alpha1.InferenceProviderKindOpenAI)
				spec.Models[0].Endpoints = []agentzv1alpha1.InferenceModelEndpoint{"/rerank"}
				spec.Models[0].Limits.Output = spec.Models[0].Limits.Context + 1
				return spec
			}(),
		},
		{
			name: "valid custom authorization header",
			spec: func() agentzv1alpha1.InferenceProviderSpec {
				spec := providerSpec(agentzv1alpha1.InferenceProviderKindOpenAICompatible)
				spec.OpenAICompatible.AuthMode = agentzv1alpha1.CompatibleProviderAuthModeAPIKey
				spec.OpenAICompatible.AuthHeader = "authorization"
				spec.OpenAICompatible.AuthPrefix = "Bearer "
				return spec
			}(),
			valid: true,
		},
		{
			name: "declared formats",
			spec: func() agentzv1alpha1.InferenceProviderSpec {
				spec := providerSpec(agentzv1alpha1.InferenceProviderKindAnthropicCompatible)
				spec.AnthropicCompatible.Formats = []agentgatewayv1alpha1.ProviderFormatConfig{
					{Type: agentgatewayv1alpha1.ProviderFormatMessages},
					{Type: agentgatewayv1alpha1.ProviderFormatEmbeddings, Path: "/v1/embeddings"},
				}
				return spec
			}(),
			valid: true,
		},
		{
			name: "duplicate format",
			spec: func() agentzv1alpha1.InferenceProviderSpec {
				spec := providerSpec(agentzv1alpha1.InferenceProviderKindAnthropicCompatible)
				spec.AnthropicCompatible.Formats = []agentgatewayv1alpha1.ProviderFormatConfig{
					{Type: agentgatewayv1alpha1.ProviderFormatMessages},
					{Type: agentgatewayv1alpha1.ProviderFormatMessages, Path: "/v1/messages"},
				}
				return spec
			}(),
		},
		{
			name:  "public HTTP without private access",
			spec:  providerSpec(agentzv1alpha1.InferenceProviderKindOpenAICompatible),
			valid: true,
		},
		{
			name: "custom credential header",
			spec: func() agentzv1alpha1.InferenceProviderSpec {
				spec := providerSpec(agentzv1alpha1.InferenceProviderKindOpenAICompatible)
				spec.OpenAICompatible.Headers = []agentzv1alpha1.InferenceProviderHeader{
					{Name: "x-api-key", Value: "not-secret"},
				}
				return spec
			}(),
		},
		{
			name: "custom forbidden authentication header",
			spec: func() agentzv1alpha1.InferenceProviderSpec {
				spec := providerSpec(agentzv1alpha1.InferenceProviderKindOpenAICompatible)
				spec.OpenAICompatible.AuthMode = agentzv1alpha1.CompatibleProviderAuthModeAPIKey
				spec.OpenAICompatible.AuthHeader = "host"
				return spec
			}(),
		},
		{
			name: "custom authentication settings without authentication",
			spec: func() agentzv1alpha1.InferenceProviderSpec {
				spec := providerSpec(agentzv1alpha1.InferenceProviderKindOpenAICompatible)
				spec.OpenAICompatible.AuthPrefix = "Bearer "
				return spec
			}(),
		},
		{
			name: "custom header value containing a line break",
			spec: func() agentzv1alpha1.InferenceProviderSpec {
				spec := providerSpec(agentzv1alpha1.InferenceProviderKindOpenAICompatible)
				spec.OpenAICompatible.Headers = []agentzv1alpha1.InferenceProviderHeader{
					{Name: "x-environment", Value: "safe\r\nforwarded: injected"},
				}
				return spec
			}(),
		},
		{
			name: "endpoint port outside valid range",
			spec: func() agentzv1alpha1.InferenceProviderSpec {
				spec := providerSpec(agentzv1alpha1.InferenceProviderKindOpenAICompatible)
				spec.OpenAICompatible.BaseURL = "http://203.0.113.8:65536/v1"
				return spec
			}(),
		},
		{
			name: "hosted cannot opt into private access",
			spec: func() agentzv1alpha1.InferenceProviderSpec {
				spec := providerSpec(agentzv1alpha1.InferenceProviderKindOpenAICompatible)
				spec.OpenAICompatible.AllowPrivateEndpoint = true
				return spec
			}(),
		},
		{
			name: "private endpoint without explicit exception",
			spec: func() agentzv1alpha1.InferenceProviderSpec {
				spec := providerSpec(agentzv1alpha1.InferenceProviderKindOpenAICompatible)
				spec.OpenAICompatible.BaseURL = "https://192.168.1.20/v1"
				return spec
			}(),
		},
		{
			name: "reserved base url override",
			spec: func() agentzv1alpha1.InferenceProviderSpec {
				spec := providerSpec(agentzv1alpha1.InferenceProviderKindOpenAI)
				spec.OpenAI.BaseURL = "https://kubernetes.default.svc/v1"
				return spec
			}(),
		},
		{
			name: "invalid bedrock region",
			spec: func() agentzv1alpha1.InferenceProviderSpec {
				spec := providerSpec(agentzv1alpha1.InferenceProviderKindBedrock)
				spec.Bedrock.Region = "us-east"
				return spec
			}(),
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			issues := ValidateProvider(test.spec)
			if test.valid && len(issues) > 0 {
				t.Fatalf("ValidateProvider() issues = %v", issues)
			}
			if !test.valid && len(issues) == 0 {
				t.Fatal("ValidateProvider() unexpectedly succeeded")
			}
		})
	}
}

// TestInferenceEndpointAccess keeps transport settings independent of network access.
func TestInferenceEndpointAccess(t *testing.T) {
	t.Parallel()
	hosted := networkpolicy.Destinations{}
	worker := networkpolicy.Destinations{Private: true}
	spec := providerSpec(agentzv1alpha1.InferenceProviderKindOpenAI)
	cfg := spec.OpenAI
	cfg.BaseURL = "http://100.64.0.1:11434/v1"
	if issues := ValidateProviderOnTarget(spec, worker); len(issues) == 0 {
		t.Fatal("worker accepted a private IP without permission")
	}
	cfg.AllowPrivateEndpoint = true
	if issues := ValidateProviderOnTarget(spec, hosted); len(issues) == 0 {
		t.Fatal("hosted accepted a private IP")
	}
	if issues := ValidateProviderOnTarget(spec, worker); len(issues) > 0 {
		t.Fatal(issues)
	}

	cfg.AllowPrivateEndpoint = false
	cfg.BaseURL = "https://llm.example.com/v1"
	cfg.SkipTLSVerify = true
	if issues := ValidateProvider(spec); len(issues) > 0 {
		t.Fatal(issues)
	}
	provider := &agentzv1alpha1.InferenceProvider{Spec: spec}
	target, err := RenderProviderTarget(provider, "model")
	if err != nil {
		t.Fatal(err)
	}
	if tls := target.Policies.TLS; tls == nil || tls.InsecureSkipVerify == nil {
		t.Fatal("TLS override ignored")
	}
}

func TestPrivateEndpointNeverReachesPlatformOrMetadata(t *testing.T) {
	t.Parallel()
	worker := networkpolicy.Destinations{
		Private:             true,
		ProtectedNamespaces: []string{"openbao", "cnpg-system", "ws-04ce"},
	}
	baseURLs := []string{
		"http://openbao.openbao.svc.cluster.local:8200",
		"http://169.254.169.254/v1",
		"http://agentz-rw.cnpg-system.svc.cluster.local:5432",
		"https://kubernetes.default.svc.cluster.local",
		"https://kubernetes.default.svc",
		"http://release-lead.ws-04ce.svc.cluster.local:4096",
		"http://inference:8080",
		"http://[fe80::1]/v1",
		"http://[fd00:ec2::254]/v1",
		"http://localhost:11434/v1",
		"http://0.0.0.0:8080/v1",
	}
	for _, baseURL := range baseURLs {
		spec := providerSpec(agentzv1alpha1.InferenceProviderKindOpenAICompatible)
		spec.OpenAICompatible.BaseURL = baseURL
		spec.OpenAICompatible.AllowPrivateEndpoint = true
		if issues := ValidateProviderOnTarget(spec, worker); len(issues) == 0 {
			t.Errorf("ValidateProvider(%s) unexpectedly succeeded", baseURL)
		}
	}
}

func TestCredentials(t *testing.T) {
	t.Parallel()

	openAI := providerSpec(agentzv1alpha1.InferenceProviderKindOpenAI)
	if _, err := CredentialsForCreate(openAI, CredentialValues{}); err == nil {
		t.Fatal("CredentialsForCreate() unexpectedly accepted a blank API key")
	}

	bedrock := providerSpec(agentzv1alpha1.InferenceProviderKindBedrock)
	_, _, err := CredentialsForUpdate(bedrock, CredentialValues{AccessKey: "new"})
	if err == nil {
		t.Fatal("CredentialsForUpdate() unexpectedly accepted partial AWS credentials")
	}
	record, changed, err := CredentialsForUpdate(bedrock, CredentialValues{AccessKey: "access", SecretKey: "secret"})
	if err != nil || !changed {
		t.Fatalf("CredentialsForUpdate() error = %v, changed = %t", err, changed)
	}
	if _, exists := record[credentialSessionToken]; exists {
		t.Fatal("CredentialsForUpdate() materialized an empty AWS session token")
	}

	record, changed, err = CredentialsForUpdate(openAI, CredentialValues{})
	if err != nil {
		t.Fatalf("CredentialsForUpdate() error = %v", err)
	}
	if changed || record != nil {
		t.Fatalf("CredentialsForUpdate() = %#v, %t, want nil, false", record, changed)
	}

	bedrock.Bedrock.AuthMode = agentzv1alpha1.BedrockAuthModeBearerToken
	record, changed, err = CredentialsForUpdate(bedrock, CredentialValues{BearerToken: "token"})
	if err != nil || !changed || record[credentialBearerToken] != "token" {
		t.Fatalf("CredentialsForUpdate() = %#v, %t, %v", record, changed, err)
	}
	_, _, err = CredentialsForUpdate(bedrock, CredentialValues{AccessKey: "access", SecretKey: "secret"})
	if err == nil {
		t.Fatal("CredentialsForUpdate() accepted access keys in bearer-token mode")
	}
}

func TestRenderProviderTargetVertexModelNames(t *testing.T) {
	t.Parallel()

	provider := &agentzv1alpha1.InferenceProvider{
		ObjectMeta: metav1.ObjectMeta{Name: "vertex", Namespace: "default"},
		Spec:       providerSpec(agentzv1alpha1.InferenceProviderKindVertexAI),
	}
	provider.Spec.Models[0].ID = "gemini-2.5-flash"
	provider.Spec.Models = append(provider.Spec.Models, agentzv1alpha1.InferenceModel{ID: "claude-haiku-4-5@20251001"})

	direct, err := RenderProviderTarget(provider, "")
	if err != nil {
		t.Fatalf("RenderProviderTarget() direct error = %v", err)
	}
	auth := direct.Policies.Auth
	if auth == nil || auth.GCP == nil || auth.GCP.SecretRef == nil {
		t.Fatalf("RenderProviderTarget() auth = %#v", direct.Policies.Auth)
	}
	ref := auth.GCP.SecretRef
	if ref.Name != "vertex" || ref.Key != nil {
		t.Fatalf("RenderProviderTarget() auth = %#v", direct.Policies.Auth)
	}
	got := direct.Policies.AI.ModelAliases["gemini-2.5-flash"]
	if got != "google/gemini-2.5-flash" {
		t.Fatalf("RenderProviderTarget() direct alias = %q, want google/gemini-2.5-flash", got)
	}
	if _, ok := direct.Policies.AI.ModelAliases["claude-haiku-4-5@20251001"]; ok {
		t.Fatal("RenderProviderTarget() aliases the native Vertex Claude model")
	}

	pool, err := RenderProviderTarget(provider, "gemini-2.5-flash")
	if err != nil {
		t.Fatalf("RenderProviderTarget() pool error = %v", err)
	}
	if pool.LLM.VertexAI.Model == nil {
		t.Fatal("RenderProviderTarget() pool model is nil")
	}
	if *pool.LLM.VertexAI.Model != "google/gemini-2.5-flash" {
		t.Fatalf("RenderProviderTarget() pool model = %v, want google/gemini-2.5-flash", pool.LLM.VertexAI.Model)
	}

	pool, err = RenderProviderTarget(provider, "claude-haiku-4-5@20251001")
	if err != nil {
		t.Fatalf("RenderProviderTarget() Claude pool error = %v", err)
	}
	if pool.LLM.VertexAI.Model == nil {
		t.Fatal("RenderProviderTarget() Claude pool model is nil")
	}
	if *pool.LLM.VertexAI.Model != "claude-haiku-4-5@20251001" {
		t.Fatalf("RenderProviderTarget() Claude pool model = %v, want claude-haiku-4-5@20251001", pool.LLM.VertexAI.Model)
	}
}

// TestValidateModelRemoval checks local and inherited references without exposing
// resource names from other workspaces or repeating lookups for each model.
func TestValidateModelRemoval(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	org, ws := agentzv1alpha1.ResourceScopeOrganisation, agentzv1alpha1.ResourceScopeWorkspace
	orgNS := agentzv1alpha1.ScopeNamespace(org, "org")
	otherNS := agentzv1alpha1.ScopeNamespace(org, "other")
	wsNS := agentzv1alpha1.ScopeNamespace(ws, "ws")
	workspace := &agentzv1alpha1.Workspace{
		ObjectMeta: metav1.ObjectMeta{Name: wsNS},
		Spec:       agentzv1alpha1.WorkspaceSpec{OrganizationID: "org", WorkspaceID: "ws"},
	}
	workspace.Spec.SelectedOrganizationResources.InferenceProviders = []string{"shared"}
	namespace := &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{
			Name: wsNS,
			Labels: map[string]string{
				agentzv1alpha1.WorkspaceNameLabel:        wsNS,
				agentzv1alpha1.TenantOrganizationIDLabel: orgNS,
			},
		},
	}
	organization := &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{
			Name:   orgNS,
			Labels: map[string]string{agentzv1alpha1.TenantNameLabel: orgNS},
		},
	}
	other := &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{
			Name:   otherNS,
			Labels: map[string]string{agentzv1alpha1.TenantNameLabel: otherNS},
		},
	}

	pool := &agentzv1alpha1.InferencePool{
		ObjectMeta: metav1.ObjectMeta{Name: "pool", Namespace: wsNS},
	}
	pool.Spec.Members = []agentzv1alpha1.InferencePoolMember{
		{Scope: org, Provider: "shared", Model: "inherited-pool"},
		{Scope: ws, Provider: "shared", Model: "local-pool"},
	}
	sandbox := &agentzv1alpha1.Sandbox{
		ObjectMeta: metav1.ObjectMeta{Name: "sandbox", Namespace: wsNS},
	}
	sandbox.Spec.Inference.Models = []agentzv1alpha1.InferenceModelRef{
		{Scope: org, Provider: "shared", Model: "inherited-direct"},
		{Scope: ws, Provider: "shared", Model: "local-direct"},
		{Scope: ws, Provider: "shared", Model: "local-pool"},
		{Scope: ws, Provider: "other", Model: "inherited-direct"},
	}
	stale := &agentzv1alpha1.Sandbox{
		ObjectMeta: metav1.ObjectMeta{Name: "stale", Namespace: "gone"},
	}
	stale.Spec.Inference.Models = []agentzv1alpha1.InferenceModelRef{
		{Scope: org, Provider: "shared", Model: "local-pool"},
		{Scope: org, Provider: "shared", Model: "local-direct"},
	}

	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := agentzv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	builder := fake.NewClientBuilder().WithScheme(scheme).WithObjects(organization, other, namespace, workspace, pool, sandbox, stale)
	if err := IndexPools(ctx, builderIndexer{builder}); err != nil {
		t.Fatal(err)
	}
	if err := IndexSandboxes(ctx, builderIndexer{builder}); err != nil {
		t.Fatal(err)
	}
	var lists, gets int
	var workspaceErr error
	reader := builder.WithInterceptorFuncs(interceptor.Funcs{
		List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
			lists++
			return c.List(ctx, list, opts...)
		},
		Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
			gets++
			if _, ok := obj.(*agentzv1alpha1.Workspace); ok && workspaceErr != nil {
				return workspaceErr
			}
			return c.Get(ctx, key, obj, opts...)
		},
	}).Build()
	check := func(ns string, maxGets int, messages ...string) {
		t.Helper()
		lists, gets = 0, 0
		current := &agentzv1alpha1.InferenceProvider{
			ObjectMeta: metav1.ObjectMeta{Name: "shared", Namespace: ns},
		}
		current.Spec.Models = []agentzv1alpha1.InferenceModel{
			{ID: "keep"},
			{ID: "inherited-pool"},
			{ID: "inherited-direct"},
			{ID: "local-pool"},
			{ID: "local-direct"},
		}
		desired := current.DeepCopy()
		desired.Spec.Models = desired.Spec.Models[:1]
		issues, err := ValidateModelRemoval(ctx, reader, current, desired)
		want := make([]Issue, len(messages))
		for i, message := range messages {
			want[i] = Issue{Field: "models", Message: message}
		}
		if err != nil || !slices.Equal(issues, want) {
			t.Errorf("removal in %s = %v, %v, want %v", ns, issues, err, want)
		}
		if lists != 2 || gets > maxGets {
			t.Errorf("removal in %s did %d lists, %d gets, want two lists and at most %d identity reads", ns, lists, gets, maxGets)
		}
	}
	check(wsNS, 2,
		`model "local-pool" is referenced by pools [pool]`,
		`model "local-direct" is referenced by sandboxes [sandbox]`,
	)
	check(orgNS, 4,
		`model "inherited-pool" is referenced by a workspace`,
		`model "inherited-direct" is referenced by a workspace`,
	)
	check(otherNS, 4)

	provider := &agentzv1alpha1.InferenceProvider{
		ObjectMeta: metav1.ObjectMeta{Name: "shared", Namespace: orgNS},
	}
	provider.Spec.Models = []agentzv1alpha1.InferenceModel{{ID: "inherited-direct"}}
	desired := provider.DeepCopy()
	desired.Spec.Models = nil
	workspaceErr = context.DeadlineExceeded
	_, err := ValidateModelRemoval(ctx, reader, provider, desired)
	if !errors.Is(err, workspaceErr) {
		t.Errorf("workspace lookup failure = %v, want %v", err, workspaceErr)
	}
	workspaceErr = nil
	workspace.Spec.SelectedOrganizationResources.InferenceProviders = nil
	if err := reader.Update(ctx, workspace); err != nil {
		t.Fatal(err)
	}
	check(orgNS, 4)
}

// builderIndexer registers production field indexes on a fake client.
type builderIndexer struct {
	*fake.ClientBuilder
}

// IndexField adds one index to the fake client.
func (b builderIndexer) IndexField(_ context.Context, obj client.Object, field string, extract client.IndexerFunc) error {
	b.WithIndex(obj, field, extract)
	return nil
}

func providerSpec(providerKind agentzv1alpha1.InferenceProviderKind) agentzv1alpha1.InferenceProviderSpec {
	spec := agentzv1alpha1.InferenceProviderSpec{
		DisplayName: "Provider",
		Kind:        providerKind,
		Models: []agentzv1alpha1.InferenceModel{{
			ID:           "model",
			DisplayName:  "Model",
			Capabilities: agentzv1alpha1.InferenceModelCapabilities{ToolCall: true},
			Modalities: agentzv1alpha1.InferenceModelModalities{
				Input:  []agentzv1alpha1.InferenceModelModality{agentzv1alpha1.InferenceModelModalityText},
				Output: []agentzv1alpha1.InferenceModelModality{agentzv1alpha1.InferenceModelModalityText},
			},
			Limits: agentzv1alpha1.InferenceModelLimits{Context: 128000, Output: 4096},
		}},
	}

	switch providerKind {
	case agentzv1alpha1.InferenceProviderKindOpenAI:
		spec.CatalogProvider = "openai"
		spec.OpenAI = &agentzv1alpha1.OpenAIProviderConfig{}
	case agentzv1alpha1.InferenceProviderKindAnthropic:
		spec.CatalogProvider = "anthropic"
		spec.Anthropic = &agentzv1alpha1.AnthropicProviderConfig{}
	case agentzv1alpha1.InferenceProviderKindClaudeSubscription:
		spec.CatalogProvider = "anthropic"
		spec.Models[0].API = new(agentzv1alpha1.InferenceModelAPIMessages)
	case agentzv1alpha1.InferenceProviderKindGemini:
		spec.CatalogProvider = "google"
		spec.Gemini = &agentzv1alpha1.GeminiProviderConfig{}
	case agentzv1alpha1.InferenceProviderKindVertexAI:
		spec.CatalogProvider = "google-vertex"
		spec.VertexAI = &agentzv1alpha1.VertexAIProviderConfig{Project: "project", Region: "us-central1"}
	case agentzv1alpha1.InferenceProviderKindBedrock:
		spec.CatalogProvider = "amazon-bedrock"
		spec.Bedrock = &agentzv1alpha1.BedrockProviderConfig{
			Region:   "us-east-1",
			AuthMode: agentzv1alpha1.BedrockAuthModeAccessKey,
		}
	case agentzv1alpha1.InferenceProviderKindOpenAICompatible:
		spec.CatalogProvider = "custom"
		spec.OpenAICompatible = &agentzv1alpha1.CompatibleProviderConfig{
			BaseURL:  "http://203.0.113.8:18080/v1",
			AuthMode: agentzv1alpha1.CompatibleProviderAuthModeNone,
		}
	case agentzv1alpha1.InferenceProviderKindAnthropicCompatible:
		spec.CatalogProvider = "custom"
		spec.AnthropicCompatible = &agentzv1alpha1.CompatibleProviderConfig{
			BaseURL:  "https://api.example.com/v1",
			AuthMode: agentzv1alpha1.CompatibleProviderAuthModeNone,
		}
	}
	for i := range spec.Models {
		spec.Models[i].Catalog = &agentzv1alpha1.InferenceModelCatalog{Provider: spec.CatalogProvider}
	}
	return spec
}

type delegationInferenceCase struct {
	name, body string
	responses  bool
	allowed    bool
}

func TestDelegatedCodexRequiresResponsesStreaming(t *testing.T) {
	cases := []delegationInferenceCase{
		{
			name: "chat completions",
			body: `{"model":"selected","store":false,"stream":true}`,
		},
		{
			name:      "non-streaming responses",
			body:      `{"model":"selected","store":false,"instructions":"Be helpful","stream":false}`,
			responses: true,
		},
		{
			name:      "inline instructions from stock Codex",
			body:      `{"model":"selected","store":false,"stream":true,"input":[{"type":"message","role":"developer","content":[{"type":"input_text","text":"Be helpful"}]}]}`,
			responses: true,
			allowed:   true,
		},
		{
			name:      "case sensitive stream",
			body:      `{"model":"selected","store":false,"instructions":"Be helpful","stream":false,"STREAM":true}`,
			responses: true,
		},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			operation := ChatCompletions
			if test.responses {
				operation = Responses
			}
			input, err := validateDelegatedRequest([]byte(test.body), operation)
			if err != nil {
				t.Fatal(err)
			}
			err = input.ValidateProvider(providerSpec(agentzv1alpha1.InferenceProviderKindOpenAICodex))
			if (err == nil) != test.allowed {
				t.Fatalf("allowed %v, want %v: %v", err == nil, test.allowed, err)
			}
			err = input.ValidateProvider(providerSpec(agentzv1alpha1.InferenceProviderKindOpenAI))
			if err != nil {
				t.Fatalf("Codex constraints applied to an API-key provider: %v", err)
			}
		})
	}
}

func TestDelegatedInferenceRejectsProviderResourceBypasses(t *testing.T) {
	cases := []delegationInferenceCase{
		{
			"chat",
			`{"model":"selected","messages":[{"role":"user","content":"hi"}]}`,
			false,
			true,
		},
		{"responses", `{"model":"selected","store":false,"input":"hi"}`, true, true},
		{
			"explicit previous message",
			`{"model":"selected","store":false,"input":[{"type":"message","id":"msg-inline","role":"assistant","content":[{"type":"output_text","text":"hi"}]}]}`,
			true,
			true,
		},
		{
			"implicit item reference",
			`{"model":"selected","store":false,"input":[{"id":"msg-private"}]}`,
			true,
			false,
		},
		{
			"case sensitive implicit reference",
			`{"model":"selected","store":false,"input":[{"id":"msg-private","ID":""}]}`,
			true,
			false,
		},
		{
			"inline audio",
			`{"model":"selected","messages":[{"role":"user","content":[{"type":"input_audio","input_audio":{"data":"YQ==","format":"wav"}}]}],"audio":{"voice":"alloy","format":"wav"}}`,
			false,
			true,
		},
		{
			"hosted chat search",
			`{"model":"selected","web_search_options":{}}`,
			false,
			false,
		},
		{
			"case sensitive hosted search",
			`{"model":"selected","web_search_options":{},"WEB_SEARCH_OPTIONS":null}`,
			false,
			false,
		},
		{
			"stored chat audio",
			`{"model":"selected","messages":[{"role":"assistant","audio":{"id":"audio-private"}}]}`,
			false,
			false,
		},
		{
			"case sensitive stored audio",
			`{"model":"selected","messages":[{"role":"assistant","audio":{"id":"audio-private"},"AUDIO":null}]}`,
			false,
			false,
		},
		{
			"inline function file",
			`{"model":"selected","store":false,"input":[{"type":"function_call_output","call_id":"call","output":[{"type":"input_file","file_data":"data:application/pdf;base64,YQ=="}]}]}`,
			true,
			true,
		},
		{
			"case sensitive store",
			`{"model":"selected","store":true,"STORE":false}`,
			false,
			false,
		},
		{
			"case sensitive background",
			`{"model":"selected","store":false,"background":true,"BACKGROUND":false}`,
			true,
			false,
		},
		{
			"duplicate store",
			`{"model":"selected","store":true,"store":false}`,
			false,
			false,
		},
		{
			"escaped duplicate store",
			`{"model":"selected","store":true,"\u0073tore":false}`,
			false,
			false,
		},
		{
			"case sensitive hosted tool",
			`{"model":"selected","tools":[{"type":"file_search","TYPE":"function"}]}`,
			false,
			false,
		},
		{
			"chat unrelated input",
			`{"model":"selected","messages":[{"content":[{"type":"file","file":{"file_id":"file-private"}}]}],"input":[]}`,
			false,
			false,
		},
		{
			"case sensitive message content",
			`{"model":"selected","messages":[{"content":[{"file":{"file_id":"file-private","FILE_ID":""}}],"CONTENT":"ignored"}]}`,
			false,
			false,
		},
		{
			"duplicate nested file",
			`{"model":"selected","messages":[{"content":[{"file":{"file_id":"file-private","file_id":""}}]}]}`,
			false,
			false,
		},
		{
			"duplicate response content",
			`{"model":"selected","store":false,"input":[{"content":[{"file_id":"file-private"}],"content":[]}]}`,
			true,
			false,
		},
		{
			"response function file",
			`{"model":"selected","store":false,"input":[{"type":"function_call_output","call_id":"call","output":[{"type":"input_file","file_id":"file-private"}]}]}`,
			true,
			false,
		},
		{
			"response function image",
			`{"model":"selected","store":false,"input":[{"type":"function_call_output","call_id":"call","output":[{"type":"input_image","file_id":"file-private"}]}]}`,
			true,
			false,
		},
		{
			"response screenshot",
			`{"model":"selected","store":false,"input":[{"type":"computer_call_output","output":{"type":"computer_screenshot","file_id":"file-private"}}]}`,
			true,
			false,
		},
		{
			"case sensitive reference",
			`{"model":"selected","store":false,"input":[{"type":"item_reference","TYPE":"message","id":"msg-private"}]}`,
			true,
			false,
		},
		{
			"duplicate response input",
			`{"model":"selected","store":false,"input":[{"type":"item_reference","id":"msg-private"}],"input":[]}`,
			true,
			false,
		},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			operation := ChatCompletions
			if test.responses {
				operation = Responses
			}
			input, err := validateDelegatedRequest([]byte(test.body), operation)
			if (err == nil) != test.allowed {
				t.Fatalf("allowed %v, want %v: %v", err == nil, test.allowed, err)
			}
			if test.allowed && input.Model != "selected" {
				t.Fatalf("model %q", input.Model)
			}
		})
	}
}

func TestDelegatedMessagesRejectsProviderResourceBypasses(t *testing.T) {
	t.Parallel()
	cases := []delegationInferenceCase{
		{
			"text",
			`{"model":"selected","messages":[{"role":"user","content":"hi"}]}`,
			false,
			true,
		},
		{
			"inline image",
			`{"model":"selected","messages":[{"content":[{"type":"image","source":{"type":"base64","data":"YQ==","media_type":"image/png"}}]}]}`,
			false,
			true,
		},
		{
			"client tool",
			`{"model":"selected","tools":[{"name":"read","input_schema":{"type":"object"}}]}`,
			false,
			true,
		},
		{
			"stored thread",
			`{"model":"selected","thread":{"type":"continue","previous_message_id":"private"}}`,
			false,
			false,
		},
		{
			"inline local tool",
			`{"model":"selected","messages":[{"role":"system","content":[{"type":"tool_addition","tool":{"type":"tool_definition","definition":{"name":"Read","input_schema":{"type":"object"}}}}]}]}`,
			false,
			true,
		},
		{
			"inline hosted tool",
			`{"model":"selected","messages":[{"role":"system","content":[{"type":"tool_addition","tool":{"type":"tool_definition","definition":{"type":"web_search_20250305"}}}]}]}`,
			false,
			false,
		},
		{
			"tool search with a deferred local tool",
			`{"model":"selected","tools":[{"type":"tool_search_tool_bm25_20251119"},{"name":"Read","defer_loading":true,"input_schema":{"type":"object"}}]}`,
			false,
			true,
		},
		{
			"tool search cannot defer hosted tools",
			`{"model":"selected","tools":[{"type":"tool_search_tool_regex_20251119"},{"type":"web_search_20250305","defer_loading":true}]}`,
			false,
			false,
		},
		{"container", `{"model":"selected","container":"private"}`, false, false},
		{
			"hosted MCP",
			`{"model":"selected","mcp_servers":[{"url":"https://example.com"}]}`,
			false,
			false,
		},
		{
			"hosted tool",
			`{"model":"selected","tools":[{"type":"web_search_20250305"}]}`,
			false,
			false,
		},
		{"duplicate model", `{"model":"private","model":"selected"}`, false, false},
		{
			"file source",
			`{"model":"selected","messages":[{"content":[{"type":"image","source":{"type":"file","file_id":"file-private"}}]}]}`,
			false,
			false,
		},
		{
			"container upload",
			`{"model":"selected","messages":[{"content":[{"type":"container_upload","file_id":"file-private"}]}]}`,
			false,
			false,
		},
		{
			"tool result file",
			`{"model":"selected","messages":[{"content":[{"type":"tool_result","content":[{"type":"image","source":{"type":"file","file_id":"file-private"}}]}]}]}`,
			false,
			false,
		},
		{
			"document source file",
			`{"model":"selected","messages":[{"content":[{"type":"document","source":{"type":"content","content":[{"type":"image","source":{"type":"file","file_id":"file-private"}}]}}]}]}`,
			false,
			false,
		},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			input, err := validateDelegatedMessages([]byte(test.body), Messages)
			if (err == nil) != test.allowed {
				t.Fatalf("allowed %v, want %v: %v", err == nil, test.allowed, err)
			}
			if test.allowed && input.Model != "selected" {
				t.Fatalf("model %q", input.Model)
			}
		})
	}
}

func TestDelegatedResponsesClientTools(t *testing.T) {
	t.Parallel()
	body := []byte(
		`{"model":"selected","store":false,"stream":true,"instructions":"Code","tools":[{"type":"namespace","name":"local","tools":[{"type":"custom","name":"patch"},{"type":"function","name":"read"}]}]}`,
	)
	input, err := validateDelegatedRequest(body, Responses)
	if err != nil {
		t.Fatal(err)
	}
	err = input.ValidateProvider(providerSpec(agentzv1alpha1.InferenceProviderKindOpenAI))
	if err != nil {
		t.Fatal(err)
	}
	err = input.ValidateProvider(providerSpec(agentzv1alpha1.InferenceProviderKindOpenAICompatible))
	if err == nil {
		t.Fatal("accepted custom tools for Responses to Chat conversion")
	}
	if _, err := validateDelegatedRequest(body, ChatCompletions); err == nil {
		t.Fatal("accepted Responses tools in Chat Completions")
	}

	searches := map[string]string{
		"client search":                  `{"model":"selected","store":false,"tools":[{"type":"tool_search","execution":"client"}],"input":[{"type":"tool_search_output","execution":"client","tools":[{"type":"function","name":"read"}]}]}`,
		"Copilot deferred MCP namespace": `{"model":"selected","store":false,"tools":[{"type":"namespace","name":"agentz","tools":[{"type":"function","name":"read","defer_loading":true}]},{"type":"tool_search"}]}`,
		"server search history":          `{"model":"selected","store":false,"tools":[{"type":"tool_search","execution":"server"}],"input":[{"type":"tool_search_output","execution":"server","tools":[{"type":"namespace","name":"agentz","tools":[{"type":"function","name":"read"}]}]}]}`,
	}
	for name, body := range searches {
		t.Run(name, func(t *testing.T) {
			input, err := validateDelegatedRequest([]byte(body), Responses)
			if err != nil {
				t.Fatal(err)
			}
			err = input.ValidateProvider(providerSpec(agentzv1alpha1.InferenceProviderKindOpenAI))
			if err != nil {
				t.Fatal(err)
			}
			err = input.ValidateProvider(providerSpec(agentzv1alpha1.InferenceProviderKindOpenAICompatible))
			if err == nil {
				t.Fatal("accepted tool search for Responses to Chat conversion")
			}
		})
	}
	forbidden := []string{
		`{"model":"selected","store":false,"tools":[{"type":"tool_search","execution":"unknown"}]}`,
		`{"model":"selected","store":false,"input":[{"type":"tool_search_output","execution":"client","tools":[{"type":"file_search"}]}]}`,
		`{"model":"selected","store":false,"input":[{"type":"tool_search_output","execution":"server","tools":[{"type":"namespace","name":"agentz","tools":[{"type":"file_search"}]}]}]}`,
		`{"model":"selected","store":false,"tools":[{"type":"tool_search"},{"type":"namespace","name":"agentz","tools":[{"type":"mcp","server_url":"https://example.com"}]}]}`,
	}
	for _, body := range forbidden {
		if _, err := validateDelegatedRequest([]byte(body), Responses); err == nil {
			t.Fatal("accepted invalid discovery or provider account tools")
		}
	}
	hosted := []byte(`{"model":"selected","store":false,"tools":[{"type":"namespace","name":"local","tools":[{"type":"file_search"}]}]}`)
	if _, err := validateDelegatedRequest(hosted, Responses); err == nil {
		t.Fatal("accepted hosted tools hidden inside a namespace")
	}
	file := []byte(
		`{"model":"selected","store":false,"input":[{"type":"custom_tool_call_output","output":[{"type":"input_file","file_id":"private"}]}]}`,
	)
	if _, err := validateDelegatedRequest(file, Responses); err == nil {
		t.Fatal("accepted a stored file in custom tool output")
	}
}

type oauthResponse struct {
	body     []byte
	encoding string
}

func (response oauthResponse) RoundTrip(_ *http.Request) (*http.Response, error) {
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Encoding": {response.encoding}},
		Body:       io.NopCloser(bytes.NewReader(response.body)),
	}, nil
}

// TestClaudeRefreshBounds checks both encoded and decoded response size limits.
func TestClaudeRefreshBounds(t *testing.T) {
	record := SubscriptionRecord{
		Kind:  agentzv1alpha1.InferenceProviderKindClaudeSubscription,
		Token: &oauth2.Token{RefreshToken: "original"},
	}
	var compressed bytes.Buffer
	writer := brotli.NewWriter(&compressed)
	_, err := io.WriteString(writer, `{"access_token":"renewed","refresh_token":"rotated","expires_in":3600}`)
	if err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Transport: oauthResponse{body: compressed.Bytes(), encoding: "br"}}
	updated, err := refreshSubscription(t.Context(), client, record)
	if err != nil {
		t.Fatal(err)
	}
	if updated.Token.AccessToken != "renewed" || updated.Token.RefreshToken != "rotated" {
		t.Fatal("compressed response did not rotate both tokens")
	}

	oversized := bytes.Repeat([]byte("x"), (1<<20)+1)
	client.Transport = oauthResponse{body: oversized}
	if _, err := refreshSubscription(t.Context(), client, record); err == nil {
		t.Fatal("unbounded OAuth response accepted")
	}

	compressed.Reset()
	writer.Reset(&compressed)
	if _, err := writer.Write(oversized); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	client.Transport = oauthResponse{body: compressed.Bytes(), encoding: "br"}
	if _, err := refreshSubscription(t.Context(), client, record); err == nil {
		t.Fatal("unbounded decompressed OAuth response accepted")
	}
}

type poolRoutesCase struct {
	members []*agentzv1alpha1.InferenceProvider
	routes  map[string]agentgatewayv1alpha1.RouteType
}

// TestBackendRoutes pins that typed routes always render, so agentgateway
// refuses an unsupported conversion instead of parsing it as chat, while
// forwarded routes render only for operations every member allows.
func TestBackendRoutes(t *testing.T) {
	t.Parallel()

	typed := map[string]agentgatewayv1alpha1.RouteType{
		"/chat/completions":      agentgatewayv1alpha1.RouteTypeCompletions,
		"/embeddings":            agentgatewayv1alpha1.RouteTypeEmbeddings,
		"/rerank":                agentgatewayv1alpha1.RouteTypeRerank,
		"/decisions":             agentgatewayv1alpha1.RouteTypeDecisions,
		"/systemone":             agentgatewayv1alpha1.RouteTypeSystemOne,
		"/messages":              agentgatewayv1alpha1.RouteTypeMessages,
		"/messages/count_tokens": agentgatewayv1alpha1.RouteTypeAnthropicTokenCount,
		"/models":                agentgatewayv1alpha1.RouteTypeModels,
		"/realtime":              agentgatewayv1alpha1.RouteTypeRealtime,
		"/responses":             agentgatewayv1alpha1.RouteTypeResponses,
		":generateContent":       agentgatewayv1alpha1.RouteTypeGenerateContent,
		":streamGenerateContent": agentgatewayv1alpha1.RouteTypeGenerateContent,
		":countTokens":           agentgatewayv1alpha1.RouteTypeGeminiCountTokens,
	}
	detect := func(routes map[string]agentgatewayv1alpha1.RouteType, suffixes ...string) map[string]agentgatewayv1alpha1.RouteType {
		routes = maps.Clone(routes)
		for _, suffix := range suffixes {
			routes[suffix] = agentgatewayv1alpha1.RouteTypeDetect
		}
		return routes
	}
	forwarded := detect(typed,
		"/fim/completions", "/completions", "/responses/compact", "/images/generations", "/images/edits", "/images/variations",
		"/ocr", "/audio/transcriptions", "/audio/translations", "/audio/speech",
	)
	openAI := poolProvider("openai", agentzv1alpha1.InferenceProviderKindOpenAI)
	codex := poolProvider("codex", agentzv1alpha1.InferenceProviderKindOpenAICodex)
	bedrock := poolProvider("bedrock", agentzv1alpha1.InferenceProviderKindBedrock)
	cases := []poolRoutesCase{
		{members: []*agentzv1alpha1.InferenceProvider{codex}, routes: typed},
		{
			members: []*agentzv1alpha1.InferenceProvider{openAI, bedrock},
			routes:  forwarded,
		},
		{members: []*agentzv1alpha1.InferenceProvider{openAI, codex}, routes: typed},
	}
	pool := &agentzv1alpha1.InferencePool{
		ObjectMeta: metav1.ObjectMeta{Name: "pool", Namespace: "default"},
	}
	for _, test := range cases {
		if len(test.members) == 1 {
			target, err := RenderProviderTarget(test.members[0], "")
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(target.Policies.AI.Routes, test.routes) {
				t.Errorf("%s routes = %v, want %v", test.members[0].Name, target.Policies.AI.Routes, test.routes)
			}
			continue
		}
		var definition PoolDefinition
		for _, provider := range test.members {
			definition.Members = append(definition.Members, ResolvedPoolMember{
				Ref:      agentzv1alpha1.InferencePoolMember{Provider: provider.Name, Model: "model"},
				Provider: provider,
			})
		}
		backend, err := RenderPoolBackend(pool, definition)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(backend.Spec.Policies.AI.Routes, test.routes) {
			t.Errorf("%s pool routes = %v, want %v", test.members[1].Name, backend.Spec.Policies.AI.Routes, test.routes)
		}
	}
}

func TestPinnedTargetsOverrideForwardedModel(t *testing.T) {
	t.Parallel()

	provider := poolProvider("openai", agentzv1alpha1.InferenceProviderKindOpenAI)
	pinned, err := RenderProviderTarget(provider, "model")
	if err != nil {
		t.Fatal(err)
	}
	want := []agentgatewayv1alpha1.FieldDefault{{Field: "model", Value: apiextensionsv1.JSON{Raw: []byte(`"model"`)}}}
	if !reflect.DeepEqual(pinned.Policies.AI.Overrides, want) {
		t.Errorf("pinned overrides = %v, want %v", pinned.Policies.AI.Overrides, want)
	}
	unpinned, err := RenderProviderTarget(provider, "")
	if err != nil {
		t.Fatal(err)
	}
	if unpinned.Policies.AI.Overrides != nil {
		t.Errorf("unpinned target overrides the caller's model: %v", unpinned.Policies.AI.Overrides)
	}
	vertex := poolProvider("vertex", agentzv1alpha1.InferenceProviderKindVertexAI)
	vertex.Spec.Models[0].ID = "gemini-2.5-flash"
	pinned, err = RenderProviderTarget(vertex, "gemini-2.5-flash")
	if err != nil {
		t.Fatal(err)
	}
	got := pinned.Policies.AI.Overrides
	if len(got) != 1 || string(got[0].Value.Raw) != `"google/gemini-2.5-flash"` {
		t.Fatalf("Vertex pinned overrides = %v, want the qualified upstream model", got)
	}
}

func TestDelegatedProviderOperations(t *testing.T) {
	t.Parallel()

	forwarded := []Operation{
		FIMCompletions, Completions, ResponsesCompact, ImageGenerations, ImageEdits, ImageVariations,
		OCR, AudioTranscriptions, AudioTranslations, AudioSpeech,
	}
	chat := []Operation{ChatCompletions, Responses, Messages, AnthropicTokenCount}
	anthropic := []Operation{ChatCompletions, Messages, AnthropicTokenCount}
	kind := func(kind agentzv1alpha1.InferenceProviderKind) agentzv1alpha1.InferenceProviderSpec {
		return agentzv1alpha1.InferenceProviderSpec{Kind: kind}
	}
	declaring := func(kind agentzv1alpha1.InferenceProviderKind, types ...agentgatewayv1alpha1.ProviderFormat) agentzv1alpha1.InferenceProviderSpec {
		spec := providerSpec(kind)
		config := spec.OpenAICompatible
		if kind == agentzv1alpha1.InferenceProviderKindAnthropicCompatible {
			config = spec.AnthropicCompatible
		}
		for _, format := range types {
			config.Formats = append(config.Formats, agentgatewayv1alpha1.ProviderFormatConfig{Type: format})
		}
		return spec
	}
	openAICompatible := agentzv1alpha1.InferenceProviderKindOpenAICompatible
	anthropicCompatible := agentzv1alpha1.InferenceProviderKindAnthropicCompatible
	cases := []providerOperationsCase{
		{
			name:       "Claude subscription",
			spec:       kind(agentzv1alpha1.InferenceProviderKindClaudeSubscription),
			operations: []Operation{Messages, AnthropicTokenCount},
		},
		{
			name:       "Codex",
			spec:       kind(agentzv1alpha1.InferenceProviderKindOpenAICodex),
			operations: []Operation{Responses},
		},
		{
			name: "Unknown",
			spec: kind("Unknown"),
		},
		{
			name:       "OpenAI-compatible",
			spec:       declaring(openAICompatible),
			operations: slices.Concat(chat, forwarded),
		},
		{
			name:       "Anthropic-compatible",
			spec:       declaring(anthropicCompatible),
			operations: slices.Concat(anthropic, forwarded),
		},
		{
			name:       "Completions",
			spec:       declaring(anthropicCompatible, agentgatewayv1alpha1.ProviderFormatCompletions),
			operations: slices.Concat(chat, forwarded),
		},
		{
			name:       "Messages",
			spec:       declaring(openAICompatible, agentgatewayv1alpha1.ProviderFormatMessages),
			operations: slices.Concat(anthropic, forwarded),
		},
		{
			name: "Messages and Responses",
			spec: declaring(
				openAICompatible,
				agentgatewayv1alpha1.ProviderFormatMessages,
				agentgatewayv1alpha1.ProviderFormatResponses,
			),
			operations: slices.Concat(chat, forwarded),
		},
		{
			name:       "Embeddings",
			spec:       declaring(openAICompatible, agentgatewayv1alpha1.ProviderFormatEmbeddings),
			operations: slices.Concat([]Operation{AnthropicTokenCount, Embeddings}, forwarded),
		},
	}
	body := []byte(`{"model":"model","store":false,"stream":true}`)
	every := slices.Concat(DelegatedOperations, ModelPathOperations)
	for _, operation := range every {
		query, payload := url.Values(nil), body
		if operation == Realtime {
			query, payload = url.Values{"model": {"model"}}, nil
		}
		input, err := ValidateDelegated(ModelPath{Operation: operation}, query, "application/json", payload)
		if err != nil {
			t.Fatal(err)
		}
		for _, test := range cases {
			err := input.ValidateProvider(test.spec)
			allowed := slices.Contains(test.operations, operation)
			if (err == nil) != allowed {
				t.Errorf("%s %s allowed = %v, want %v", test.name, operation, err == nil, allowed)
			}
		}
	}
}

type delegatedBodyCase struct {
	name      string
	operation Operation
	body      string
	allowed   bool
}

func TestDelegatedModelPathRequests(t *testing.T) {
	t.Parallel()

	cases := []delegatedBodyCase{
		{
			name:      "Gemini generation",
			operation: StreamGenerateContent,
			body:      `{"contents":[{"role":"user","parts":[{"text":"hi"},{"inlineData":{"mimeType":"image/png","data":"AA=="}}]}],"generationConfig":{"maxOutputTokens":8}}`,
			allowed:   true,
		},
		{
			name:      "Gemini client tools",
			operation: GenerateContent,
			body:      `{"contents":[{"parts":[{"text":"hi"}]}],"tools":[{"functionDeclarations":[{"name":"f"}]},{"function_declarations":[]}]}`,
			allowed:   true,
		},
		{
			name:      "Gemini hosted search",
			operation: GenerateContent,
			body:      `{"contents":[],"tools":[{"googleSearch":{}}]}`,
		},
		{
			name:      "Gemini owner RAG",
			operation: StreamGenerateContent,
			body:      `{"contents":[],"tools":[{"retrieval":{"vertexRagStore":{}}}]}`,
		},
		{
			name:      "Gemini uploaded file",
			operation: GenerateContent,
			body:      `{"contents":[{"parts":[{"file_data":{"file_uri":"gs://owner/private"}}]}]}`,
		},
		{
			name:      "Gemini cached content",
			operation: GeminiCountTokens,
			body:      `{"generateContentRequest":{"cachedContent":"cachedContents/private"}}`,
		},
		{
			name:      "Vertex Codestral FIM",
			operation: RawPredict,
			body:      `{"model":"codestral-2501","prompt":"def f(","suffix":"return 1"}`,
			allowed:   true,
		},
		{
			name:      "Bedrock bucket",
			operation: BedrockConverse,
			body:      `{"messages":[{"role":"user","content":[{"document":{"source":{"s3Location":{"uri":"s3://owner/private"}}}}]}]}`,
		},
		{
			name:      "nested duplicate",
			operation: BedrockInvokeStream,
			body:      `{"messages":[{"role":"user","role":"assistant"}]}`,
		},
		{name: "array body", operation: GenerateContent, body: `[{"contents":[]}]`},
		{
			name:      "trailing value",
			operation: GenerateContent,
			body:      `{"contents":[]}{"cachedContent":"private"}`,
		},
		{name: "not JSON", operation: BedrockInvoke, body: `{"messages":`},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			input, err := ValidateDelegated(ModelPath{Operation: test.operation, Model: "path"}, nil, "application/json", []byte(test.body))
			if (err == nil) != test.allowed {
				t.Fatalf("allowed %v, want %v: %v", err == nil, test.allowed, err)
			}
			if err == nil && input.Model != "path" {
				t.Fatalf("model = %q, want the path model", input.Model)
			}
		})
	}
}

func TestDelegatedJSONRequests(t *testing.T) {
	t.Parallel()

	cases := []delegatedBodyCase{
		{
			name:      "streamed FIM",
			operation: FIMCompletions,
			body:      `{"model":"m","prompt":"def f(","suffix":"return 1","stream":true}`,
			allowed:   true,
		},
		{
			name:      "OCR document URL",
			operation: OCR,
			body:      `{"model":"m","document":{"type":"document_url","document_url":"https://example.com/a.pdf"}}`,
			allowed:   true,
		},
		{
			name:      "OCR stored file",
			operation: OCR,
			body:      `{"model":"m","document":{"type":"file","file_id":"private"}}`,
		},
		{
			name:      "compaction without store",
			operation: ResponsesCompact,
			body:      `{"model":"m","input":[{"type":"message","role":"user","content":"hi"}]}`,
			allowed:   true,
		},
		{
			name:      "compaction of a stored response",
			operation: ResponsesCompact,
			body:      `{"model":"m","previous_response_id":"resp-private"}`,
		},
		{
			name:      "compaction of stored items",
			operation: ResponsesCompact,
			body:      `{"model":"m","input":[{"type":"item_reference","id":"msg-private"}]}`,
		},
		{
			name:      "embeddings without a model",
			operation: Embeddings,
			body:      `{"input":"a"}`,
		},
		{
			name:      "rerank with two models",
			operation: Rerank,
			body:      `{"model":"m","query":"q","documents":[],"model":"other"}`,
		},
		{
			name:      "case sensitive model",
			operation: Completions,
			body:      `{"model":"m","MODEL":"other"}`,
			allowed:   true,
		},
		{
			name:      "not JSON",
			operation: ImageGenerations,
			body:      "--boundary\r\nContent-Disposition: form-data; name=\"model\"\r\n\r\nm",
		},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			input, err := ValidateDelegated(ModelPath{Operation: test.operation}, nil, "application/json", []byte(test.body))
			if (err == nil) != test.allowed {
				t.Fatalf("allowed %v, want %v: %v", err == nil, test.allowed, err)
			}
			if test.allowed && input.Model != "m" {
				t.Fatalf("model %q, want m", input.Model)
			}
		})
	}
}

type delegatedFormCase struct {
	name        string
	operation   Operation
	contentType string
	body        string
	allowed     bool
}

func TestDelegatedFormRequests(t *testing.T) {
	t.Parallel()

	var upload bytes.Buffer
	form := multipart.NewWriter(&upload)
	file, err := form.CreateFormFile("file", "speech.wav")
	if err != nil {
		t.Fatal(err)
	}
	_, err = file.Write([]byte("RIFF\x00\xff\r\n--not-the-boundary\r\nname=\"model\""))
	if err != nil {
		t.Fatal(err)
	}
	if err := form.WriteField("model", "m"); err != nil {
		t.Fatal(err)
	}
	if err := form.WriteField("response_format", "verbose_json"); err != nil {
		t.Fatal(err)
	}
	if err := form.Close(); err != nil {
		t.Fatal(err)
	}

	field := func(name, value string) string {
		return "--b\r\nContent-Disposition: form-data; name=\"" + name + "\"\r\n\r\n" + value + "\r\n"
	}
	model, image := field("model", "m"), field("image", "\x89PNG")
	cases := []delegatedFormCase{
		{
			name:        "transcription upload",
			operation:   AudioTranscriptions,
			contentType: form.FormDataContentType(),
			body:        upload.String(),
			allowed:     true,
		},
		{
			name:        "image edit",
			operation:   ImageEdits,
			contentType: "Multipart/Form-Data; boundary=b",
			body:        image + model + "--b--\r\n",
			allowed:     true,
		},
		{
			name:        "missing model",
			operation:   AudioTranscriptions,
			contentType: "multipart/form-data; boundary=b",
			body:        image + "--b--\r\n",
		},
		{
			name:        "empty model",
			operation:   AudioTranscriptions,
			contentType: "multipart/form-data; boundary=b",
			body:        field("model", "") + "--b--\r\n",
		},
		{
			name:        "duplicate model",
			operation:   AudioTranscriptions,
			contentType: "multipart/form-data; boundary=b",
			body:        model + field("model", "other") + "--b--\r\n",
		},
		{
			name:        "model outside form-data",
			operation:   AudioTranscriptions,
			contentType: "multipart/form-data; boundary=b",
			body:        model + "--b\r\nContent-Disposition: attachment; name=model\r\n\r\nother\r\n--b--\r\n",
		},
		{
			name:        "truncated after model",
			operation:   AudioTranscriptions,
			contentType: "multipart/form-data; boundary=b",
			body:        model + image,
		},
		{
			name:        "missing boundary",
			operation:   AudioTranscriptions,
			contentType: "multipart/form-data",
			body:        model + "--b--\r\n",
		},
		{
			name:        "invalid content type",
			operation:   AudioTranscriptions,
			contentType: "multipart/form-data; boundary",
			body:        model + "--b--\r\n",
		},
		{
			name:        "other multipart",
			operation:   AudioTranscriptions,
			contentType: "multipart/mixed; boundary=b",
			body:        model + "--b--\r\n",
		},
		{
			name:        "form for a JSON operation",
			operation:   ImageGenerations,
			contentType: "multipart/form-data; boundary=b",
			body:        model + "--b--\r\n",
		},
		{
			name:        "JSON image edit",
			operation:   ImageEdits,
			contentType: "application/json",
			body:        `{"model":"m","images":[{"image_url":"https://example.com/a.png"}]}`,
			allowed:     true,
		},
		{
			name:      "JSON without a content type",
			operation: ImageVariations,
			body:      `{"model":"m"}`,
			allowed:   true,
		},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			input, err := ValidateDelegated(ModelPath{Operation: test.operation}, nil, test.contentType, []byte(test.body))
			if (err == nil) != test.allowed {
				t.Fatalf("allowed %v, want %v: %v", err == nil, test.allowed, err)
			}
			if test.allowed && input.Model != "m" {
				t.Fatalf("model %q, want m", input.Model)
			}
		})
	}
}
