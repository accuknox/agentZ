/*
Copyright 2026 AccuKnox Inc.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package sandbox

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"log"
	"net/http/httptest"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	agentgatewayv1alpha1 "github.com/agentgateway/agentgateway/controller/api/v1alpha1/agentgateway"
	ciliumv2 "github.com/cilium/cilium/pkg/k8s/apis/cilium.io/v2"
	ciliumapi "github.com/cilium/cilium/pkg/policy/api"
	"github.com/google/cel-go/cel"
	"github.com/google/cel-go/common/types"
	"github.com/google/cel-go/common/types/ref"
	"github.com/google/cel-go/ext"
	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/registry"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/random"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	gwv1 "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/accuknox/agentz/internal/environment"
	"github.com/accuknox/agentz/internal/inference"
	"github.com/accuknox/agentz/internal/mcp"
	"github.com/accuknox/agentz/internal/networkpolicy"
	"github.com/accuknox/agentz/internal/sandboxutil"
	"github.com/accuknox/agentz/internal/scope"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// TestReconcileMCPAgentRouteIdentity admits only the Agent and its saved
// workflow workers to the Agent's own MCP route. Chat workers never reach MCP.
func TestReconcileMCPAgentRouteIdentity(t *testing.T) {
	t.Parallel()

	const (
		namespace   = "workspace"
		agentName   = "agent"
		sandboxName = "sandbox"
		wantPath    = "/mcp/agents/workspace/agent/sandboxes/sandbox"
	)
	scheme := newScheme()

	sandbox := &agentzv1alpha1.Sandbox{
		ObjectMeta: metav1.ObjectMeta{Name: sandboxName, Namespace: namespace},
	}
	agt := &agentzv1alpha1.Agent{
		ObjectMeta: metav1.ObjectMeta{Name: agentName, Namespace: namespace},
		Spec: agentzv1alpha1.AgentSpec{
			SandboxRef: agentzv1alpha1.ResourceReference{
				Scope: agentzv1alpha1.ResourceScopeWorkspace,
				Name:  sandboxName,
			},
		},
	}
	k8sClient := fake.NewClientBuilder().WithScheme(scheme).
		WithObjects(
			&corev1.Namespace{
				ObjectMeta: metav1.ObjectMeta{
					Name: namespace,
					Labels: map[string]string{
						agentzv1alpha1.WorkspaceNameLabel: namespace,
					},
				},
			},
			sandbox,
			agt,
		).
		WithIndex(&agentzv1alpha1.Agent{}, sandboxutil.AgentBySandboxIndex, agentSandbox).
		Build()
	r := &Reconciler{
		Client: k8sClient,
		Scheme: scheme,
		TraceBackend: TraceBackend{
			Mode:             TraceBackendModeService,
			ServiceName:      "observer",
			ServiceNamespace: "agentz-system",
			ServicePort:      4317,
		},
	}
	ctx := t.Context()
	reader := scope.Snapshot(k8sClient)
	if err := r.reconcileRoute(ctx, reader, sandbox); err != nil {
		t.Fatalf("reconcileRoute() error = %v", err)
	}
	owners := []agentzv1alpha1.Sandbox{*sandbox}
	if err := r.reconcileGatewayNetworkPolicy(ctx, reader, namespace, owners); err != nil {
		t.Fatalf("reconcileGatewayNetworkPolicy() error = %v", err)
	}
	if err := r.reconcileTracePolicy(ctx, namespace, owners); err != nil {
		t.Fatalf("reconcileTracePolicy() error = %v", err)
	}

	route := &gwv1.HTTPRoute{}
	key := client.ObjectKey{Name: mcp.SandboxRouteName(sandboxName), Namespace: namespace}
	if err := k8sClient.Get(ctx, key, route); err != nil {
		t.Fatalf("get MCP HTTPRoute: %v", err)
	}
	if len(route.Spec.Rules) != 1 || len(route.Spec.Rules[0].Matches) != 1 {
		t.Fatalf("MCP HTTPRoute matches = %#v, want one agent match", route.Spec.Rules)
	}
	gotPath := route.Spec.Rules[0].Matches[0].Path.Value
	if gotPath == nil || *gotPath != wantPath {
		t.Fatalf("MCP HTTPRoute path = %v, want %q", gotPath, wantPath)
	}

	policy := &ciliumv2.CiliumNetworkPolicy{}
	key = client.ObjectKey{Name: mcp.GatewayName, Namespace: namespace}
	if err := k8sClient.Get(ctx, key, policy); err != nil {
		t.Fatalf("get MCP CiliumNetworkPolicy: %v", err)
	}
	// Cilium matches the path rule against the path and query string.
	gotL7Path := regexp.MustCompile(policy.Spec.Ingress[0].ToPorts[0].Rules.HTTP[0].Path)
	admits := map[string]bool{
		"/mcp/agents/workspace/agent/sandboxes/sandbox":                      true,
		"/mcp/agents/workspace/agent/sandboxes/sandbox?codemode=false":       true,
		"/mcp/agents/workspace/agent/sandboxes/sandbox/sse":                  true,
		"/mcp/agents/workspace/agent/sandboxes/sandbox2":                     false,
		"/mcp/agents/workspace/agent/sandboxes/sandbox2?codemode=false":      false,
		"/mcp/agents/workspace/other/sandboxes/sandbox?x=/sandboxes/sandbox": false,
	}
	for path, want := range admits {
		if gotL7Path.MatchString(path) != want {
			t.Errorf("MCP CiliumNetworkPolicy path %q admits %q = %v, want %v", gotL7Path, path, !want, want)
		}
	}
	sources := policy.Spec.Ingress[0].FromEndpoints
	saved := networkpolicy.AgentPods(namespace, agentName, agentName+agentzv1alpha1.StepWorkerSuffix)
	chat := networkpolicy.AgentPods(namespace, agentName, agentName+agentzv1alpha1.ChatWorkerSuffix)
	admitsSaved := slices.ContainsFunc(sources, selects(saved))
	admitsChat := slices.ContainsFunc(sources, selects(chat))
	if !admitsSaved || admitsChat {
		t.Fatalf("MCP CiliumNetworkPolicy sources = %v, want saved workflow workers but no chat workers", sources)
	}

	tracePolicy := &agentgatewayv1alpha1.AgentgatewayPolicy{}
	key = client.ObjectKey{Name: tracePolicyName, Namespace: namespace}
	if err := k8sClient.Get(ctx, key, tracePolicy); err != nil {
		t.Fatalf("get MCP trace policy: %v", err)
	}
	attrs := map[agentgatewayv1alpha1.ShortString]agentgatewayv1alpha1.CELExpression{}
	for _, attr := range tracePolicy.Spec.Frontend.Tracing.Attributes.Add {
		attrs[attr.Name] = attr.Expression
	}
	wantTenant := agentgatewayv1alpha1.CELExpression(`request.path.split("/")[3]`)
	wantAgent := agentgatewayv1alpha1.CELExpression(`request.path.split("/")[4]`)
	if attrs["agentz.tenant_namespace"] != wantTenant {
		t.Fatalf("tenant trace attribute = %q, want %q", attrs["agentz.tenant_namespace"], wantTenant)
	}
	if attrs["agentz.agent_name"] != wantAgent {
		t.Fatalf("agent trace attribute = %q, want %q", attrs["agentz.agent_name"], wantAgent)
	}

	if err := k8sClient.Delete(ctx, agt); err != nil {
		t.Fatalf("delete Agent: %v", err)
	}
	if err := r.reconcileRoute(ctx, scope.Snapshot(k8sClient), sandbox); err != nil {
		t.Fatalf("reconcileRoute() after Agent deletion error = %v", err)
	}
	key = client.ObjectKey{Name: mcp.SandboxRouteName(sandboxName), Namespace: namespace}
	if err := k8sClient.Get(ctx, key, route); !apierrors.IsNotFound(err) {
		t.Fatalf("get MCP HTTPRoute after Agent deletion error = %v, want not found", err)
	}
}

func sortedEgressRules(t *testing.T, rules []ciliumapi.EgressRule) []string {
	t.Helper()
	result := make([]string, 0, len(rules))
	for _, rule := range rules {
		raw, err := json.Marshal(rule)
		if err != nil {
			t.Fatal(err)
		}
		result = append(result, string(raw))
	}
	slices.Sort(result)
	return result
}

type inferenceExtAuthCase struct {
	name        string
	provider    agentzv1alpha1.InferenceProviderSpec
	wantHost    string
	wantExtAuth bool
}

func TestReconcileInferenceGatewayExtAuthEgress(t *testing.T) {
	t.Parallel()

	tests := []inferenceExtAuthCase{
		{
			name: "subscription provider",
			provider: agentzv1alpha1.InferenceProviderSpec{
				Kind: agentzv1alpha1.InferenceProviderKindOpenAICodex,
			},
			wantHost:    "chatgpt.com",
			wantExtAuth: true,
		},
		{
			name: "API key provider",
			provider: agentzv1alpha1.InferenceProviderSpec{
				Kind:      agentzv1alpha1.InferenceProviderKindAnthropic,
				Anthropic: &agentzv1alpha1.AnthropicProviderConfig{},
			},
			wantHost: "api.anthropic.com",
		},
		{
			name: "stored in-cluster compatible endpoint",
			provider: agentzv1alpha1.InferenceProviderSpec{
				Kind: agentzv1alpha1.InferenceProviderKindOpenAICompatible,
				OpenAICompatible: &agentzv1alpha1.CompatibleProviderConfig{
					BaseURL:              "http://openbao.openbao.svc.cluster.local:8200",
					AuthMode:             agentzv1alpha1.CompatibleProviderAuthModeNone,
					AllowPrivateEndpoint: true,
				},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			const (
				organizationID = "organization-id"
				workspaceID    = "workspace-id"
				providerName   = "provider"
			)
			organizationNamespace := agentzv1alpha1.ScopeNamespace(agentzv1alpha1.ResourceScopeOrganisation, organizationID)
			workspaceNamespace := agentzv1alpha1.ScopeNamespace(agentzv1alpha1.ResourceScopeWorkspace, workspaceID)

			scheme := newScheme()

			objects := []client.Object{
				&corev1.Namespace{
					ObjectMeta: metav1.ObjectMeta{
						Name: workspaceNamespace,
						Labels: map[string]string{
							agentzv1alpha1.WorkspaceNameLabel:        workspaceNamespace,
							agentzv1alpha1.TenantOrganizationIDLabel: organizationNamespace,
						},
					},
				},
				&agentzv1alpha1.Workspace{
					ObjectMeta: metav1.ObjectMeta{Name: workspaceNamespace},
					Spec: agentzv1alpha1.WorkspaceSpec{
						WorkspaceID:    workspaceID,
						OrganizationID: organizationID,
						SelectedOrganizationResources: agentzv1alpha1.SelectedOrganizationResources{
							InferenceProviders: []string{providerName},
						},
					},
				},
				&agentzv1alpha1.Sandbox{
					ObjectMeta: metav1.ObjectMeta{
						Name:      "debug",
						Namespace: workspaceNamespace,
					},
					Spec: agentzv1alpha1.SandboxSpec{
						Inference: agentzv1alpha1.SandboxInference{
							Models: []agentzv1alpha1.InferenceModelRef{{
								Scope:    agentzv1alpha1.ResourceScopeOrganisation,
								Provider: providerName,
								Model:    "model",
							}},
						},
					},
				},
				&agentzv1alpha1.InferenceProvider{
					ObjectMeta: metav1.ObjectMeta{
						Name:      providerName,
						Namespace: organizationNamespace,
					},
					Spec: tt.provider,
				},
				&agentzv1alpha1.Tenant{
					ObjectMeta: metav1.ObjectMeta{Name: organizationNamespace},
				},
				&agentzv1alpha1.Agent{
					ObjectMeta: metav1.ObjectMeta{Name: "helper", Namespace: workspaceNamespace},
					Spec: agentzv1alpha1.AgentSpec{
						SandboxRef: agentzv1alpha1.ResourceReference{
							Scope: agentzv1alpha1.ResourceScopeWorkspace,
							Name:  "debug",
						},
					},
				},
			}
			k8sClient := fake.NewClientBuilder().WithScheme(scheme).WithObjects(objects...).
				WithIndex(&agentzv1alpha1.Agent{}, sandboxutil.AgentBySandboxIndex, agentSandbox).
				Build()
			r := &Reconciler{
				Client: k8sClient,
				Scheme: scheme,
				TraceBackend: TraceBackend{
					Mode:             TraceBackendModeService,
					ServiceName:      "observer",
					ServiceNamespace: "agentz-system",
					ServicePort:      4317,
				},
			}
			err := r.reconcileInferenceGateway(t.Context(), scope.Snapshot(k8sClient), workspaceNamespace)
			if err != nil {
				t.Fatalf("reconcileInferenceGateway() error = %v", err)
			}

			policy := &ciliumv2.CiliumNetworkPolicy{}
			key := client.ObjectKey{Name: inference.GatewayName, Namespace: workspaceNamespace}
			if err := k8sClient.Get(t.Context(), key, policy); err != nil {
				t.Fatalf("get inference CiliumNetworkPolicy: %v", err)
			}
			admitted := len(policy.Spec.Ingress) == 1
			for _, account := range []string{"helper.worker", "helper.chat-worker"} {
				worker := networkpolicy.AgentPods(workspaceNamespace, "helper", account)
				admitted = admitted && slices.ContainsFunc(policy.Spec.Ingress[0].FromEndpoints, selects(worker))
			}
			if !admitted {
				t.Fatalf("inference CiliumNetworkPolicy ingress = %v, want saved and chat workers admitted", policy.Spec.Ingress)
			}
			want := slices.Concat(
				[]ciliumapi.EgressRule{networkpolicy.NamespaceEgress()},
				networkpolicy.ServiceEgress("agentgateway-system", "agentgateway", 9978),
				networkpolicy.ServiceEgress("agentz-system", "observer", 4317),
				networkpolicy.ServiceEgress(workspaceNamespace, "extauth", 18081),
			)
			if tt.wantHost != "" {
				want = append(want, networkpolicy.ExternalEgress([]networkpolicy.Target{{Host: tt.wantHost, Port: 443}})...)
			}
			if tt.wantExtAuth {
				want = append(want, networkpolicy.ServiceEgress(organizationNamespace, "extauth", 18081)...)
			}
			gotRules, wantRules := sortedEgressRules(t, policy.Spec.Egress), sortedEgressRules(t, want)
			if !slices.Equal(gotRules, wantRules) {
				t.Fatalf("inference gateway egress:\n%s\nwant:\n%s", strings.Join(gotRules, "\n"), strings.Join(wantRules, "\n"))
			}
			wantDeny := networkpolicy.Destinations{}.InferenceEgressDeny()
			if !reflect.DeepEqual(policy.Spec.EgressDeny, wantDeny) {
				t.Fatalf("unexpected hosted inference egress deny rules: %+v", policy.Spec.EgressDeny)
			}
		})
	}
}

// TestReconcileInferenceGatewaySharesReferenceReads keeps scope identity and
// InferencePool reads constant as owners and Agents repeat references, and
// leaves the network policy untouched on retry.
func TestReconcileInferenceGatewaySharesReferenceReads(t *testing.T) {
	t.Parallel()

	const (
		organizationID = "organization-id"
		workspaceID    = "workspace-id"
		providerName   = "provider"
		poolName       = "pool"
	)
	org := agentzv1alpha1.ResourceScopeOrganisation
	ws := agentzv1alpha1.ResourceScopeWorkspace
	organizationNamespace := agentzv1alpha1.ScopeNamespace(org, organizationID)
	workspaceNamespace := agentzv1alpha1.ScopeNamespace(ws, workspaceID)
	modelA := agentzv1alpha1.InferenceModelRef{
		Scope:    org,
		Provider: providerName,
		Model:    "model-a",
	}
	modelB := modelA
	modelB.Model = "model-b"
	models := []agentzv1alpha1.InferenceModelRef{
		modelA,
		modelB,
		{Scope: ws, Provider: agentzv1alpha1.InferencePoolProvider, Model: poolName},
	}
	spec := agentzv1alpha1.SandboxSpec{
		Inference: agentzv1alpha1.SandboxInference{Models: models},
	}
	sandboxes := []string{"first", "second"}
	scheme := newScheme()
	builder := fake.NewClientBuilder().WithScheme(scheme).WithObjects(
		&corev1.Namespace{
			ObjectMeta: metav1.ObjectMeta{
				Name: workspaceNamespace,
				Labels: map[string]string{
					agentzv1alpha1.WorkspaceNameLabel:        workspaceNamespace,
					agentzv1alpha1.TenantOrganizationIDLabel: organizationNamespace,
				},
			},
		},
		&agentzv1alpha1.Workspace{
			ObjectMeta: metav1.ObjectMeta{Name: workspaceNamespace},
			Spec: agentzv1alpha1.WorkspaceSpec{
				WorkspaceID:    workspaceID,
				OrganizationID: organizationID,
				SelectedOrganizationResources: agentzv1alpha1.SelectedOrganizationResources{
					Sandboxes:          sandboxes,
					InferenceProviders: []string{providerName},
				},
			},
		},
		&agentzv1alpha1.Tenant{
			ObjectMeta: metav1.ObjectMeta{Name: organizationNamespace},
		},
		&agentzv1alpha1.InferenceProvider{
			ObjectMeta: metav1.ObjectMeta{Name: providerName, Namespace: organizationNamespace},
			Spec: agentzv1alpha1.InferenceProviderSpec{
				Kind:      agentzv1alpha1.InferenceProviderKindAnthropic,
				Anthropic: &agentzv1alpha1.AnthropicProviderConfig{},
			},
		},
		&agentzv1alpha1.InferencePool{
			ObjectMeta: metav1.ObjectMeta{Name: poolName, Namespace: workspaceNamespace},
			Spec: agentzv1alpha1.InferencePoolSpec{
				Members: []agentzv1alpha1.InferencePoolMember{
					agentzv1alpha1.InferencePoolMember(modelA),
					agentzv1alpha1.InferencePoolMember(modelB),
				},
			},
		},
	)
	refScopes := []agentzv1alpha1.ResourceScope{ws, org}
	for _, name := range sandboxes {
		builder.WithObjects(&agentzv1alpha1.Sandbox{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: workspaceNamespace},
			Spec:       spec,
		})
		for _, refScope := range refScopes {
			builder.WithObjects(&agentzv1alpha1.Agent{
				ObjectMeta: metav1.ObjectMeta{
					Name:      name + "-" + strings.ToLower(string(refScope)),
					Namespace: workspaceNamespace,
				},
				Spec: agentzv1alpha1.AgentSpec{
					SandboxRef: agentzv1alpha1.ResourceReference{Scope: refScope, Name: name},
				},
			})
		}
	}
	reads := map[string]int{}
	k8sClient := builder.
		WithIndex(&agentzv1alpha1.Agent{}, sandboxutil.AgentBySandboxIndex, agentSandbox).
		WithInterceptorFuncs(interceptor.Funcs{
			Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
				switch obj.(type) {
				case *corev1.Namespace, *agentzv1alpha1.Workspace, *agentzv1alpha1.InferencePool:
					reads[reflect.TypeOf(obj).Elem().Name()]++
				}
				return c.Get(ctx, key, obj, opts...)
			},
		}).
		Build()
	r := &Reconciler{
		Client: k8sClient,
		Scheme: scheme,
		TraceBackend: TraceBackend{
			Mode:             TraceBackendModeService,
			ServiceName:      "observer",
			ServiceNamespace: "agentz-system",
			ServicePort:      4317,
		},
	}
	ctx := t.Context()
	key := client.ObjectKey{Name: inference.GatewayName, Namespace: workspaceNamespace}
	var previous *ciliumv2.CiliumNetworkPolicy
	for attempt := range 2 {
		clear(reads)
		err := r.reconcileInferenceGateway(ctx, scope.Snapshot(k8sClient), workspaceNamespace)
		if err != nil {
			t.Fatalf("reconcileInferenceGateway() attempt %d error = %v", attempt, err)
		}
		if reads["Namespace"] > 2 || reads["Workspace"] > 2 || reads["InferencePool"] != 1 {
			t.Fatalf("attempt %d reference reads = %v, want at most two identity reads per kind and one pool read", attempt, reads)
		}
		policy := &ciliumv2.CiliumNetworkPolicy{}
		if err := k8sClient.Get(ctx, key, policy); err != nil {
			t.Fatalf("get inference CiliumNetworkPolicy: %v", err)
		}
		if previous != nil && (policy.ResourceVersion != previous.ResourceVersion || !reflect.DeepEqual(policy.Spec, previous.Spec)) {
			t.Fatalf("retry rewrote inference CiliumNetworkPolicy: resourceVersion %s -> %s",
				previous.ResourceVersion, policy.ResourceVersion)
		}
		previous = policy
	}
	if len(previous.Spec.Ingress) != len(sandboxes) {
		t.Fatalf("got %d ingress rules, want one per workspace Agent", len(previous.Spec.Ingress))
	}
	for i, name := range sandboxes {
		agent := name + "-workspace"
		rule := previous.Spec.Ingress[i]
		worker := networkpolicy.AgentPods(workspaceNamespace, agent, agent+".worker")
		prefix := "^/agents/" + workspaceNamespace + "/" + agent + "/sandboxes/" + name + "/"
		fromWorker := slices.ContainsFunc(rule.FromEndpoints, selects(worker))
		if !fromWorker || len(rule.ToPorts) != 1 || rule.ToPorts[0].Rules == nil {
			t.Fatalf("ingress for %s = %v, want its own worker and HTTP rules", agent, rule)
		}
		http := rule.ToPorts[0].Rules.HTTP
		if len(http) != 2 || http[0].Path != prefix+"providers/[^/]+/.*$" || http[1].Path != prefix+"pools/[^/]+/.*$" {
			t.Fatalf("ingress for %s = %v, want provider and pool paths for %s", agent, http, name)
		}
	}
	got := sortedEgressRules(t, previous.Spec.Egress)
	providerEgress := networkpolicy.ExternalEgress([]networkpolicy.Target{{Host: "api.anthropic.com", Port: 443}})
	for _, rule := range sortedEgressRules(t, providerEgress) {
		if !slices.Contains(got, rule) {
			t.Fatalf("inference gateway egress:\n%s\nmissing provider rule %s", strings.Join(got, "\n"), rule)
		}
	}
}

// TestReconcileDeletionFindsOrganisationSandboxAgentAcrossWorkspaces keeps an
// Organisation Sandbox that an Agent in one of its Workspaces references.
func TestReconcileDeletionFindsOrganisationSandboxAgentAcrossWorkspaces(t *testing.T) {
	t.Parallel()

	const (
		organizationID = "organization-id"
		workspaceID    = "workspace-id"
		sandboxName    = "shared-sandbox"
	)
	organizationNamespace := agentzv1alpha1.ScopeNamespace(agentzv1alpha1.ResourceScopeOrganisation, organizationID)
	workspaceNamespace := agentzv1alpha1.ScopeNamespace(agentzv1alpha1.ResourceScopeWorkspace, workspaceID)

	scheme := newScheme()

	now := metav1.Now()
	sandbox := &agentzv1alpha1.Sandbox{
		ObjectMeta: metav1.ObjectMeta{
			Name:              sandboxName,
			Namespace:         organizationNamespace,
			DeletionTimestamp: &now,
			Finalizers:        []string{mcp.SandboxFinalizer},
		},
	}
	objects := []client.Object{
		sandbox,
		&corev1.Namespace{
			ObjectMeta: metav1.ObjectMeta{
				Name: organizationNamespace,
				Labels: map[string]string{
					agentzv1alpha1.TenantNameLabel: organizationNamespace,
				},
			},
		},
		&corev1.Namespace{
			ObjectMeta: metav1.ObjectMeta{
				Name: workspaceNamespace,
				Labels: map[string]string{
					agentzv1alpha1.WorkspaceNameLabel:        workspaceNamespace,
					agentzv1alpha1.TenantOrganizationIDLabel: organizationNamespace,
				},
			},
		},
		&agentzv1alpha1.Workspace{
			ObjectMeta: metav1.ObjectMeta{Name: workspaceNamespace},
			Spec: agentzv1alpha1.WorkspaceSpec{
				WorkspaceID:    workspaceID,
				OrganizationID: organizationID,
				SelectedOrganizationResources: agentzv1alpha1.SelectedOrganizationResources{
					Sandboxes: []string{sandboxName},
				},
			},
		},
		&agentzv1alpha1.Agent{
			ObjectMeta: metav1.ObjectMeta{Name: "organisation-agent", Namespace: workspaceNamespace},
			Spec: agentzv1alpha1.AgentSpec{
				SandboxRef: agentzv1alpha1.ResourceReference{
					Scope: agentzv1alpha1.ResourceScopeOrganisation,
					Name:  sandboxName,
				},
			},
		},
		&agentzv1alpha1.Agent{
			ObjectMeta: metav1.ObjectMeta{Name: "workspace-agent", Namespace: workspaceNamespace},
			Spec: agentzv1alpha1.AgentSpec{
				SandboxRef: agentzv1alpha1.ResourceReference{
					Scope: agentzv1alpha1.ResourceScopeWorkspace,
					Name:  sandboxName,
				},
			},
		},
	}
	k8sClient := fake.NewClientBuilder().WithScheme(scheme).WithObjects(objects...).
		WithIndex(&agentzv1alpha1.Agent{}, sandboxutil.AgentBySandboxIndex, agentSandbox).
		Build()
	r := &Reconciler{Client: k8sClient, Scheme: scheme}
	referencing, err := referencingAgents(t.Context(), scope.Snapshot(k8sClient), sandbox)
	if err != nil {
		t.Fatalf("referencingAgents() error = %v", err)
	}
	if len(referencing) != 1 || referencing[0].Name != "organisation-agent" {
		t.Fatalf("referencingAgents() = %#v, want only the Organisation Agent", referencing)
	}

	_, err = r.Reconcile(t.Context(), ctrl.Request{NamespacedName: client.ObjectKeyFromObject(sandbox)})
	if err == nil {
		t.Fatal("Reconcile() deleted a Sandbox an Organisation Agent references")
	}

	current := &agentzv1alpha1.Sandbox{}
	err = k8sClient.Get(t.Context(), client.ObjectKeyFromObject(sandbox), current)
	if err != nil {
		t.Fatalf("Get(Sandbox) error = %v", err)
	}
	if !controllerutil.ContainsFinalizer(current, mcp.SandboxFinalizer) {
		t.Fatal("Reconcile() removed the finalizer from a referenced Sandbox")
	}
}

// newScheme registers every API the Sandbox controller reads or writes.
func newScheme() *runtime.Scheme {
	scheme := runtime.NewScheme()
	utilruntime.Must(corev1.AddToScheme(scheme))
	utilruntime.Must(batchv1.AddToScheme(scheme))
	utilruntime.Must(ciliumv2.AddToScheme(scheme))
	utilruntime.Must(gwv1.Install(scheme))
	utilruntime.Must(agentgatewayv1alpha1.Install(scheme))
	utilruntime.Must(agentzv1alpha1.AddToScheme(scheme))
	return scheme
}

// agentSandbox indexes an Agent by its Sandbox's name, as the manager does.
func agentSandbox(obj client.Object) []string {
	return []string{obj.(*agentzv1alpha1.Agent).Spec.SandboxRef.Name}
}

// selects matches a policy's endpoint selector as the API server stores it.
func selects(want ciliumapi.EndpointSelector) func(ciliumapi.EndpointSelector) bool {
	wantJSON, _ := json.Marshal(want)
	return func(got ciliumapi.EndpointSelector) bool {
		gotJSON, _ := json.Marshal(got)
		return string(gotJSON) == string(wantJSON)
	}
}

const (
	environmentNamespace = "agentz-system"
	builderImage         = "builder:test"
)

// environmentTest reconciles Sandboxes against a fake cluster with Ready amd64
// and arm64 nodes, a NotReady s390x node and an in-memory registry.
type environmentTest struct {
	t      *testing.T
	client client.Client
	r      *Reconciler
	repo   name.Repository
}

func newEnvironmentTest(t *testing.T) *environmentTest {
	t.Helper()
	server := httptest.NewServer(registry.New(registry.Logger(log.New(io.Discard, "", 0))))
	t.Cleanup(server.Close)
	repo, err := name.NewRepository(strings.TrimPrefix(server.URL, "http://")+"/agentz/environments", name.Insecure)
	if err != nil {
		t.Fatalf("NewRepository() error = %v", err)
	}

	scheme := newScheme()
	ready := map[string]corev1.ConditionStatus{
		"amd64": corev1.ConditionTrue,
		"arm64": corev1.ConditionTrue,
		"s390x": corev1.ConditionFalse,
	}
	objects := make([]client.Object, 0, len(ready))
	for arch, status := range ready {
		objects = append(objects, &corev1.Node{
			ObjectMeta: metav1.ObjectMeta{
				Name:   "node-" + arch,
				Labels: map[string]string{corev1.LabelArchStable: arch},
			},
			Status: corev1.NodeStatus{
				Conditions: []corev1.NodeCondition{{Type: corev1.NodeReady, Status: status}},
			},
		})
	}
	// The API server stamps creation times, which order queued builds.
	created := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	k8sClient := fake.NewClientBuilder().WithScheme(scheme).WithObjects(objects...).
		WithStatusSubresource(&agentzv1alpha1.Sandbox{}, &batchv1.Job{}).
		WithIndex(&agentzv1alpha1.Agent{}, sandboxutil.AgentBySandboxIndex, agentSandbox).
		WithInterceptorFuncs(interceptor.Funcs{
			Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
				created = created.Add(time.Second)
				obj.SetCreationTimestamp(metav1.NewTime(created))
				return c.Create(ctx, obj, opts...)
			},
		}).
		Build()
	e := &environmentTest{t: t, client: k8sClient, repo: repo}
	e.start()
	return e
}

// start replaces the reconciler, as a restarted manager would. Only the
// cluster and the registry carry over.
func (e *environmentTest) start() {
	e.t.Helper()
	environments, err := environment.New(e.t.Context(), e.client, e.client, environment.Config{
		Namespace:             environmentNamespace,
		Repository:            e.repo.String(),
		Insecure:              true,
		BuilderImage:          builderImage,
		BuilderServiceAccount: "builder",
		NixCacheEndpoint:      "https://cache.nixos.org",
		DefaultPackages:       DefaultPackages,
	})
	if err != nil {
		e.t.Fatalf("environment.New() error = %v", err)
	}
	e.r = &Reconciler{
		Client:       e.client,
		Scheme:       e.client.Scheme(),
		Environments: environments,
	}
}

// sandbox creates and reconciles an Organisation Sandbox with packages.
func (e *environmentTest) sandbox(namespace string, packages ...string) *agentzv1alpha1.Sandbox {
	e.t.Helper()
	tenant := []client.Object{
		&corev1.Namespace{
			ObjectMeta: metav1.ObjectMeta{
				Name:   namespace,
				Labels: map[string]string{agentzv1alpha1.TenantNameLabel: namespace},
			},
		},
		&agentzv1alpha1.Tenant{ObjectMeta: metav1.ObjectMeta{Name: namespace}},
	}
	for _, obj := range tenant {
		if err := e.client.Create(e.t.Context(), obj); err != nil {
			e.t.Fatalf("create %T: %v", obj, err)
		}
	}
	sandbox := &agentzv1alpha1.Sandbox{
		ObjectMeta: metav1.ObjectMeta{Name: "sandbox", Namespace: namespace},
		Spec:       agentzv1alpha1.SandboxSpec{Packages: DefaultPackagesForWebhook(packages)},
	}
	if err := e.client.Create(e.t.Context(), sandbox); err != nil {
		e.t.Fatalf("create Sandbox: %v", err)
	}
	return e.reconcile(sandbox)
}

func (e *environmentTest) reconcile(sandbox *agentzv1alpha1.Sandbox) *agentzv1alpha1.Sandbox {
	e.t.Helper()
	ctx := e.t.Context()
	_, err := e.r.Reconcile(ctx, ctrl.Request{NamespacedName: client.ObjectKeyFromObject(sandbox)})
	if err != nil {
		e.t.Fatalf("Reconcile() error = %v", err)
	}
	current := &agentzv1alpha1.Sandbox{}
	if err := e.client.Get(ctx, client.ObjectKeyFromObject(sandbox), current); err != nil {
		e.t.Fatalf("get Sandbox: %v", err)
	}
	return current
}

func (e *environmentTest) jobs() []batchv1.Job {
	e.t.Helper()
	jobs := &batchv1.JobList{}
	err := e.client.List(e.t.Context(), jobs, client.InNamespace(environmentNamespace))
	if err != nil {
		e.t.Fatalf("list Jobs: %v", err)
	}
	return jobs.Items
}

func (e *environmentTest) job(name string) *batchv1.Job {
	e.t.Helper()
	job := &batchv1.Job{}
	err := e.client.Get(e.t.Context(), client.ObjectKey{Namespace: environmentNamespace, Name: name}, job)
	if err != nil {
		e.t.Fatalf("get Job %s: %v", name, err)
	}
	return job
}

// finish completes the build Job, pushing its image first when it succeeds.
func (e *environmentTest) finish(name string, condition batchv1.JobConditionType) {
	e.t.Helper()
	if condition == batchv1.JobComplete {
		image, err := random.Image(64, 1)
		if err != nil {
			e.t.Fatalf("random.Image() error = %v", err)
		}
		if err := remote.Write(e.repo.Tag(name), image); err != nil {
			e.t.Fatalf("push %s: %v", name, err)
		}
	}
	job := e.job(name)
	job.Status.Conditions = append(job.Status.Conditions, batchv1.JobCondition{
		Type:   condition,
		Status: corev1.ConditionTrue,
	})
	if err := e.client.Status().Update(e.t.Context(), job); err != nil {
		e.t.Fatalf("update Job %s status: %v", name, err)
	}
}

// running lists the started, unfinished build Jobs.
func running(jobs []batchv1.Job) []string {
	var names []string
	for _, job := range jobs {
		if !*job.Spec.Suspend && len(job.Status.Conditions) == 0 {
			names = append(names, job.Name)
		}
	}
	return names
}

// TestEnvironmentReadyFromExistingTag uses a published environment without a build.
func TestEnvironmentReadyFromExistingTag(t *testing.T) {
	t.Parallel()
	e := newEnvironmentTest(t)

	packages := DefaultPackagesForWebhook([]string{"ripgrep"})
	sum := sha256.Sum256([]byte(strings.Join(append([]string{builderImage}, packages...), "\n")))
	hash := hex.EncodeToString(sum[:])[:32]
	index := mutate.AppendManifests(empty.Index)
	for _, arch := range []string{"amd64", "arm64"} {
		image, err := random.Image(64, 1)
		if err != nil {
			t.Fatalf("random.Image() error = %v", err)
		}
		index = mutate.AppendManifests(index, mutate.IndexAddendum{
			Add:        image,
			Descriptor: v1.Descriptor{Platform: &v1.Platform{OS: "linux", Architecture: arch}},
		})
	}
	if err := remote.WriteIndex(e.repo.Tag("env-"+hash), index); err != nil {
		t.Fatalf("push index: %v", err)
	}
	digest, err := index.Digest()
	if err != nil {
		t.Fatalf("index digest: %v", err)
	}

	sandbox := e.sandbox("tenant", "ripgrep")

	if sandbox.Status.Environment.Hash != hash {
		t.Fatalf("environment hash = %q, want %q", sandbox.Status.Environment.Hash, hash)
	}
	if want := e.repo.Digest(digest.String()).String(); sandbox.Status.Environment.Image != want {
		t.Fatalf("environment image = %q, want %q", sandbox.Status.Environment.Image, want)
	}
	ready := apimeta.FindStatusCondition(sandbox.Status.Conditions, agentzv1alpha1.SandboxConditionEnvironmentReady)
	if ready == nil || ready.Status != metav1.ConditionTrue {
		t.Fatalf("EnvironmentReady = %v, want True", ready)
	}
	if jobs := e.jobs(); len(jobs) != 0 {
		t.Fatalf("build Jobs = %d, want none", len(jobs))
	}
}

// TestEnvironmentBuildsPerArchitecture builds once per Ready node
// architecture and publishes the multi-arch index when every build succeeds.
func TestEnvironmentBuildsPerArchitecture(t *testing.T) {
	t.Parallel()
	e := newEnvironmentTest(t)

	sandbox := e.sandbox("tenant", "ripgrep")

	hash := sandbox.Status.Environment.Hash
	if len(hash) != 32 {
		t.Fatalf("environment hash = %q, want 32 hex characters", hash)
	}
	ready := apimeta.FindStatusCondition(sandbox.Status.Conditions, agentzv1alpha1.SandboxConditionEnvironmentReady)
	pending := ready != nil && ready.Status == metav1.ConditionFalse
	if !pending || ready.Reason != agentzv1alpha1.SandboxReasonEnvironmentBuilding {
		t.Fatalf("EnvironmentReady = %v, want False/Building", ready)
	}
	jobs := e.jobs()
	if len(jobs) != 2 {
		t.Fatalf("build Jobs = %d, want one per Ready architecture", len(jobs))
	}
	for _, arch := range []string{"amd64", "arm64"} {
		job := e.job("env-" + hash + "-" + arch)
		if got := job.Spec.Template.Spec.NodeSelector[corev1.LabelArchStable]; got != arch {
			t.Errorf("%s nodeSelector arch = %q, want %q", job.Name, got, arch)
		}
		if *job.Spec.Suspend {
			t.Errorf("%s is queued, want running", job.Name)
		}
	}

	e.finish("env-"+hash+"-amd64", batchv1.JobComplete)
	sandbox = e.reconcile(sandbox)
	if sandbox.Status.Environment.Image != "" {
		t.Fatalf("environment image = %q before every architecture is built", sandbox.Status.Environment.Image)
	}

	e.finish("env-"+hash+"-arm64", batchv1.JobComplete)
	sandbox = e.reconcile(sandbox)

	index, err := remote.Index(e.repo.Tag("env-" + hash))
	if err != nil {
		t.Fatalf("get index: %v", err)
	}
	manifest, err := index.IndexManifest()
	if err != nil {
		t.Fatalf("read index: %v", err)
	}
	platforms := make([]string, 0, len(manifest.Manifests))
	for _, desc := range manifest.Manifests {
		platforms = append(platforms, desc.Platform.String())
	}
	if want := []string{"linux/amd64", "linux/arm64"}; !slices.Equal(platforms, want) {
		t.Fatalf("index platforms = %v, want %v", platforms, want)
	}
	digest, err := index.Digest()
	if err != nil {
		t.Fatalf("index digest: %v", err)
	}
	if want := e.repo.Digest(digest.String()).String(); sandbox.Status.Environment.Image != want {
		t.Fatalf("environment image = %q, want %q", sandbox.Status.Environment.Image, want)
	}
	ready = apimeta.FindStatusCondition(sandbox.Status.Conditions, agentzv1alpha1.SandboxConditionEnvironmentReady)
	if ready == nil || ready.Status != metav1.ConditionTrue {
		t.Fatalf("EnvironmentReady = %v, want True", ready)
	}
}

// TestEnvironmentBuildsNewArchitecture builds a ready environment for an
// architecture whose first node becomes Ready and republishes the index.
func TestEnvironmentBuildsNewArchitecture(t *testing.T) {
	t.Parallel()
	e := newEnvironmentTest(t)

	sandbox := e.sandbox("tenant", "ripgrep")
	hash := sandbox.Status.Environment.Hash
	e.finish("env-"+hash+"-amd64", batchv1.JobComplete)
	e.finish("env-"+hash+"-arm64", batchv1.JobComplete)
	sandbox = e.reconcile(sandbox)
	before := sandbox.Status.Environment.Image
	if before == "" {
		t.Fatal("environment image is empty after every architecture is built")
	}

	node := &corev1.Node{}
	err := e.client.Get(t.Context(), client.ObjectKey{Name: "node-s390x"}, node)
	if err != nil {
		t.Fatalf("get Node: %v", err)
	}
	node.Status.Conditions = []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionTrue}}
	if err := e.client.Status().Update(t.Context(), node); err != nil {
		t.Fatalf("update Node status: %v", err)
	}

	sandbox = e.reconcile(sandbox)
	if *e.job("env-" + hash + "-s390x").Spec.Suspend {
		t.Fatal("s390x build is queued, want running")
	}
	if sandbox.Status.Environment.Image != "" {
		t.Fatalf("environment image = %q while the s390x build runs", sandbox.Status.Environment.Image)
	}

	e.finish("env-"+hash+"-s390x", batchv1.JobComplete)
	sandbox = e.reconcile(sandbox)
	index, err := remote.Index(e.repo.Tag("env-" + hash))
	if err != nil {
		t.Fatalf("get index: %v", err)
	}
	manifest, err := index.IndexManifest()
	if err != nil {
		t.Fatalf("read index: %v", err)
	}
	if len(manifest.Manifests) != 3 {
		t.Fatalf("index manifests = %d, want 3", len(manifest.Manifests))
	}
	if after := sandbox.Status.Environment.Image; after == "" || after == before {
		t.Fatalf("environment image = %q, want a new index digest other than %q", after, before)
	}
}

// TestEnvironmentSharedAcrossSandboxes builds identical package lists once,
// whatever their order or tenant.
func TestEnvironmentSharedAcrossSandboxes(t *testing.T) {
	t.Parallel()
	e := newEnvironmentTest(t)

	first := e.sandbox("tenant-a", "ripgrep", "jq")
	second := e.sandbox("tenant-b", "ripgrep")

	if first.Status.Environment.Hash != second.Status.Environment.Hash {
		t.Fatalf("environment hashes = %q and %q, want one", first.Status.Environment.Hash, second.Status.Environment.Hash)
	}
	if jobs := e.jobs(); len(jobs) != 2 {
		t.Fatalf("build Jobs = %d, want one per architecture", len(jobs))
	}
}

// TestEnvironmentBuildsQueue runs at most two builds and starts queued builds
// oldest first.
func TestEnvironmentBuildsQueue(t *testing.T) {
	t.Parallel()
	e := newEnvironmentTest(t)

	first := e.sandbox("tenant-a", "ripgrep")
	second := e.sandbox("tenant-b", "fd")
	e.sandbox("tenant-c", "bat")

	if jobs := e.jobs(); len(jobs) != 6 {
		t.Fatalf("build Jobs = %d, want 6", len(jobs))
	}
	firstHash := first.Status.Environment.Hash
	want := []string{"env-" + firstHash + "-amd64", "env-" + firstHash + "-arm64"}
	if got := running(e.jobs()); !slices.Equal(got, want) {
		t.Fatalf("running builds = %v, want the oldest %v", got, want)
	}

	e.finish("env-"+firstHash+"-amd64", batchv1.JobFailed)
	e.reconcile(first)
	secondHash := second.Status.Environment.Hash
	want = []string{"env-" + firstHash + "-arm64", "env-" + secondHash + "-amd64"}
	slices.Sort(want)
	if got := running(e.jobs()); !slices.Equal(got, want) {
		t.Fatalf("running builds = %v, want %v", got, want)
	}
}

// TestEnvironmentBuildSurvivesRestart picks up running builds after the manager
// restarts. It neither repeats them nor starts queued builds beside them.
func TestEnvironmentBuildSurvivesRestart(t *testing.T) {
	t.Parallel()
	e := newEnvironmentTest(t)

	building := e.sandbox("tenant-a", "ripgrep")
	queued := e.sandbox("tenant-b", "fd")
	before := e.jobs()

	e.start()
	building = e.reconcile(building)
	e.reconcile(queued)

	if after := e.jobs(); !reflect.DeepEqual(after, before) {
		t.Fatalf("build Jobs after restart = %v, want %v", after, before)
	}
	ready := apimeta.FindStatusCondition(building.Status.Conditions, agentzv1alpha1.SandboxConditionEnvironmentReady)
	if ready == nil || ready.Reason != agentzv1alpha1.SandboxReasonEnvironmentBuilding {
		t.Fatalf("EnvironmentReady after restart = %v, want Building", ready)
	}

	hash := building.Status.Environment.Hash
	e.finish("env-"+hash+"-amd64", batchv1.JobComplete)
	e.finish("env-"+hash+"-arm64", batchv1.JobComplete)
	building = e.reconcile(building)
	ready = apimeta.FindStatusCondition(building.Status.Conditions, agentzv1alpha1.SandboxConditionEnvironmentReady)
	image := building.Status.Environment.Image
	if ready == nil || ready.Status != metav1.ConditionTrue || image == "" {
		t.Fatalf("EnvironmentReady = %v with image %q, want True", ready, image)
	}
}

// TestEnvironmentBuildFailure reports the build error from the termination
// message of the build pod.
func TestEnvironmentBuildFailure(t *testing.T) {
	t.Parallel()
	e := newEnvironmentTest(t)
	const message = "attribute 'nosuchpackage' missing"

	sandbox := e.sandbox("tenant", "nosuchpackage")
	name := "env-" + sandbox.Status.Environment.Hash + "-arm64"
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name + "-x",
			Namespace: environmentNamespace,
			Labels:    map[string]string{batchv1.JobNameLabel: name},
		},
		Status: corev1.PodStatus{
			ContainerStatuses: []corev1.ContainerStatus{{
				Name: "build",
				State: corev1.ContainerState{
					Terminated: &corev1.ContainerStateTerminated{
						ExitCode: 1,
						Message:  message + "\n",
					},
				},
			}},
		},
	}
	if err := e.client.Create(e.t.Context(), pod); err != nil {
		t.Fatalf("create build pod: %v", err)
	}
	e.finish(name, batchv1.JobFailed)

	sandbox = e.reconcile(sandbox)

	ready := apimeta.FindStatusCondition(sandbox.Status.Conditions, agentzv1alpha1.SandboxConditionEnvironmentReady)
	failed := ready != nil && ready.Status == metav1.ConditionFalse &&
		ready.Reason == agentzv1alpha1.SandboxReasonEnvironmentBuildFailed
	if !failed || ready.Message != message {
		t.Fatalf("EnvironmentReady = %v, want False/BuildFailed with %q", ready, message)
	}
	if sandbox.Status.Environment.Image != "" {
		t.Fatalf("environment image = %q, want none", sandbox.Status.Environment.Image)
	}
}

// TestEnsureAgentgatewayParametersPlacesProxies places both proxies by the
// Tenant's tier, turns off their admin listener, and keeps the delegation env.
func TestEnsureAgentgatewayParametersPlacesProxies(t *testing.T) {
	t.Parallel()

	namespace := agentzv1alpha1.ScopeNamespace(agentzv1alpha1.ResourceScopeOrganisation, "a")
	delegationEnv := corev1.EnvVar{Name: "OTEL_BSP_MAX_EXPORT_BATCH_SIZE", Value: "1"}
	placement := agentzv1alpha1.Placement{
		NodeSelector: map[string]string{"pool": "acme"},
		Tolerations:  []corev1.Toleration{{Key: "dedicated", Operator: corev1.TolerationOpExists}},
	}
	tenant := &agentzv1alpha1.Tenant{
		ObjectMeta: metav1.ObjectMeta{Name: namespace},
		Spec: agentzv1alpha1.TenantSpec{
			Tier:     agentzv1alpha1.TierCustom,
			TierSpec: &agentzv1alpha1.TierSpec{Placement: placement},
		},
	}
	scheme := newScheme()
	orgNamespace := &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{
			Name:   namespace,
			Labels: map[string]string{agentzv1alpha1.TenantNameLabel: namespace},
		},
	}
	k8sClient := fake.NewClientBuilder().WithScheme(scheme).WithObjects(orgNamespace, tenant).Build()
	r := &Reconciler{Client: k8sClient}
	ctx := t.Context()
	existing := &agentgatewayv1alpha1.AgentgatewayParameters{
		ObjectMeta: metav1.ObjectMeta{Name: mcp.AgentgatewayParametersName, Namespace: namespace},
	}
	existing.Spec.Env = []corev1.EnvVar{
		{Name: "ADMIN_ADDR", Value: "on"},
		delegationEnv,
		{Name: "ADMIN_ADDR", Value: "on"},
	}
	if err := r.Create(ctx, existing); err != nil {
		t.Fatal(err)
	}
	assertProxies := func(overlay string) {
		t.Helper()
		for _, name := range []string{inference.ParametersName, mcp.AgentgatewayParametersName} {
			if err := r.ensureAgentgatewayParameters(ctx, namespace, name); err != nil {
				t.Fatalf("ensureAgentgatewayParameters(%s) error = %v", name, err)
			}
			got := &agentgatewayv1alpha1.AgentgatewayParameters{}
			err := r.Get(ctx, client.ObjectKey{Namespace: namespace, Name: name}, got)
			if err != nil {
				t.Fatal(err)
			}
			var gotOverlay string
			if got.Spec.Deployment != nil {
				gotOverlay = string(got.Spec.Deployment.Spec.Raw)
			}
			if gotOverlay != overlay {
				t.Fatalf("%s deployment overlay = %s, want %s", name, gotOverlay, overlay)
			}
			if !slices.Contains(got.Spec.Env, corev1.EnvVar{Name: "ADMIN_ADDR", Value: "off"}) {
				t.Fatalf("%s env = %+v, want the admin listener off", name, got.Spec.Env)
			}
		}
	}

	assertProxies(`{"template":{"spec":{"nodeSelector":{"pool":"acme"},"tolerations":[{"key":"dedicated","operator":"Exists"}]}}}`)
	tenant.Spec.TierSpec.Placement = agentzv1alpha1.Placement{}
	if err := k8sClient.Update(ctx, tenant); err != nil {
		t.Fatal(err)
	}
	assertProxies("")

	got := &agentgatewayv1alpha1.AgentgatewayParameters{}
	err := r.Get(ctx, client.ObjectKeyFromObject(existing), got)
	if err != nil {
		t.Fatal(err)
	}
	wantEnv := []corev1.EnvVar{{Name: "ADMIN_ADDR", Value: "off"}, delegationEnv}
	if !reflect.DeepEqual(got.Spec.Env, wantEnv) {
		t.Fatalf("delegation env = %+v, want %+v", got.Spec.Env, wantEnv)
	}
}

// TestInferenceTracingCallerIdentity evaluates trace identity where the route
// rewrote a forwarded path and where a policy denied the request first.
func TestInferenceTracingCallerIdentity(t *testing.T) {
	env, err := cel.NewEnv(
		cel.Variable("request", cel.MapType(cel.StringType, cel.DynType)),
		cel.Variable("metadata", cel.MapType(cel.StringType, cel.DynType)),
		ext.Strings(),
		cel.Function("default", cel.Overload(
			"default_dyn",
			[]*cel.Type{cel.DynType, cel.DynType},
			cel.DynType,
			cel.OverloadIsNonStrict(),
			cel.BinaryBinding(func(value, fallback ref.Val) ref.Val {
				if types.IsUnknownOrError(value) {
					return fallback
				}
				return value
			}),
		)),
	)
	if err != nil {
		t.Fatal(err)
	}
	original := inference.AgentRoutePath("workspace", "billy", inference.SandboxProviderPath("shared", "provider")) + "/completions"
	attributes := map[agentgatewayv1alpha1.ShortString]agentgatewayv1alpha1.CELExpression{}
	for _, attribute := range (&Reconciler{}).inferenceTracing("workspace").Attributes.Add {
		attributes[attribute.Name] = attribute.Expression
	}
	activations := map[string]map[string]any{
		"forwarded": {
			"request":  map[string]any{"path": "/v1/completions"},
			"metadata": map[string]any{inference.RequestPathMetadata: original},
		},
		"denied": {
			"request":  map[string]any{"path": original},
			"metadata": map[string]any{},
		},
	}
	identity := map[agentgatewayv1alpha1.ShortString]string{
		"agentz.tenant_namespace": "workspace",
		"agentz.agent_name":       "billy",
		"agentz.sandbox_name":     "shared",
	}
	for name, activation := range activations {
		for attribute, want := range identity {
			ast, issues := env.Compile(string(attributes[attribute]))
			if issues.Err() != nil {
				t.Fatal(issues.Err())
			}
			program, err := env.Program(ast)
			if err != nil {
				t.Fatal(err)
			}
			got, _, err := program.Eval(activation)
			if err != nil || got != types.String(want) {
				t.Fatalf("%s %s = %v, %v, want %s", name, attribute, got, err, want)
			}
		}
	}
}
