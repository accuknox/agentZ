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
	"reflect"
	"strings"
	"testing"

	agentgatewayv1alpha1 "github.com/agentgateway/agentgateway/controller/api/v1alpha1/agentgateway"
	agentgatewayfake "github.com/agentgateway/agentgateway/controller/pkg/client/clientset/versioned/fake"
	ciliumv2 "github.com/cilium/cilium/pkg/k8s/apis/cilium.io/v2"
	"github.com/google/cel-go/cel"
	"github.com/google/cel-go/common/types"
	"github.com/google/cel-go/common/types/ref"
	"github.com/google/cel-go/ext"
	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	ctrlutil "sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	gwv1 "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/accuknox/agentz/internal/inference"
	"github.com/accuknox/agentz/internal/mcp"
	"github.com/accuknox/agentz/internal/networkpolicy"
	"github.com/accuknox/agentz/internal/sandboxutil"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

func TestReconcileMCPAgentRouteIdentity(t *testing.T) {
	t.Parallel()

	const (
		namespace   = "workspace"
		agentName   = "agent"
		sandboxName = "sandbox"
		wantPath    = "/mcp/agents/workspace/agent/sandboxes/sandbox"
	)
	scheme := runtime.NewScheme()
	adders := []func(*runtime.Scheme) error{
		corev1.AddToScheme,
		discoveryv1.AddToScheme,
		ciliumv2.AddToScheme,
		gwv1.Install,
		agentzv1alpha1.AddToScheme,
	}
	for _, add := range adders {
		if err := add(scheme); err != nil {
			t.Fatalf("add scheme: %v", err)
		}
	}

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
	k8sClient := fake.NewClientBuilder().
		WithScheme(scheme).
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
		WithIndex(
			&agentzv1alpha1.Agent{},
			sandboxutil.AgentBySandboxIndex,
			func(obj client.Object) []string {
				agt := obj.(*agentzv1alpha1.Agent)
				return []string{agt.Spec.SandboxRef.Name}
			},
		).
		Build()
	r := &Reconciler{
		Client:       k8sClient,
		Scheme:       scheme,
		AgentGateway: agentgatewayfake.NewSimpleClientset(),
		TraceBackend: TraceBackend{
			Mode:             TraceBackendModeService,
			ServiceName:      "observer",
			ServiceNamespace: "agentz-system",
			ServicePort:      4317,
		},
	}
	ctx := context.Background()
	if err := r.reconcileRoute(ctx, sandbox); err != nil {
		t.Fatalf("reconcileRoute() error = %v", err)
	}
	owners := []agentzv1alpha1.Sandbox{*sandbox}
	if err := r.reconcileGatewayNetworkPolicy(ctx, namespace, owners); err != nil {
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
	wantL7Path := "^/mcp/agents/workspace/agent/sandboxes/sandbox(/.*)?$"
	gotL7Path := policy.Spec.Ingress[0].ToPorts[0].Rules.HTTP[0].Path
	if gotL7Path != wantL7Path {
		t.Fatalf("MCP CiliumNetworkPolicy path = %q, want %q", gotL7Path, wantL7Path)
	}

	tracePolicy, err := r.AgentGateway.AgentgatewayAgentgateway().
		AgentgatewayPolicies(namespace).
		Get(ctx, tracePolicyName, metav1.GetOptions{})
	if err != nil {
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
	if err := r.reconcileRoute(ctx, sandbox); err != nil {
		t.Fatalf("reconcileRoute() after Agent deletion error = %v", err)
	}
	key = client.ObjectKey{Name: mcp.SandboxRouteName(sandboxName), Namespace: namespace}
	if err := k8sClient.Get(ctx, key, route); !apierrors.IsNotFound(err) {
		t.Fatalf("get MCP HTTPRoute after Agent deletion error = %v, want not found", err)
	}
}

type inferenceExtAuthCase struct {
	name        string
	provider    agentzv1alpha1.InferenceProviderSpec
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
			wantExtAuth: true,
		},
		{
			name: "API key provider",
			provider: agentzv1alpha1.InferenceProviderSpec{
				Kind:      agentzv1alpha1.InferenceProviderKindAnthropic,
				Anthropic: &agentzv1alpha1.AnthropicProviderConfig{},
			},
			wantExtAuth: false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			const (
				organizationID = "organization-id"
				workspaceID    = "workspace-id"
				providerName   = "provider"
			)
			organizationNamespace := agentzv1alpha1.ScopeNamespace(
				agentzv1alpha1.ResourceScopeOrganisation,
				organizationID,
			)
			workspaceNamespace := agentzv1alpha1.ScopeNamespace(
				agentzv1alpha1.ResourceScopeWorkspace,
				workspaceID,
			)

			scheme := runtime.NewScheme()
			adders := []func(*runtime.Scheme) error{
				corev1.AddToScheme,
				ciliumv2.AddToScheme,
				gwv1.Install,
				agentgatewayv1alpha1.Install,
				agentzv1alpha1.AddToScheme,
			}
			for _, add := range adders {
				if err := add(scheme); err != nil {
					t.Fatalf("add scheme: %v", err)
				}
			}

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
			}
			k8sClient := fake.NewClientBuilder().
				WithScheme(scheme).
				WithObjects(objects...).
				WithIndex(
					&agentzv1alpha1.Agent{},
					sandboxutil.AgentBySandboxIndex,
					func(obj client.Object) []string {
						agt := obj.(*agentzv1alpha1.Agent)
						return []string{agt.Spec.SandboxRef.Name}
					},
				).
				Build()
			r := &Reconciler{
				Client:       k8sClient,
				Scheme:       scheme,
				AgentGateway: agentgatewayfake.NewSimpleClientset(),
				TraceBackend: TraceBackend{
					Mode:             TraceBackendModeService,
					ServiceName:      "observer",
					ServiceNamespace: "agentz-system",
					ServicePort:      4317,
				},
			}
			err := r.reconcileInferenceGateway(context.Background(), workspaceNamespace)
			if err != nil {
				t.Fatalf("reconcileInferenceGateway() error = %v", err)
			}

			policy := &ciliumv2.CiliumNetworkPolicy{}
			key := client.ObjectKey{Name: inference.GatewayName, Namespace: workspaceNamespace}
			if err := k8sClient.Get(context.Background(), key, policy); err != nil {
				t.Fatalf("get inference CiliumNetworkPolicy: %v", err)
			}
			want := networkpolicy.ServiceEgress(
				organizationNamespace,
				mcp.ExtAuthServiceName,
				mcp.ExtAuthPort,
			)[0]
			var hasExtAuth bool
			for _, rule := range policy.Spec.Egress {
				if !reflect.DeepEqual(rule.ToServices, want.ToServices) {
					continue
				}
				hasExtAuth = true
			}
			if hasExtAuth != tt.wantExtAuth {
				t.Fatalf(
					"inference CiliumNetworkPolicy extAuth egress = %t, want %t",
					hasExtAuth,
					tt.wantExtAuth,
				)
			}
		})
	}
}

func TestReconcileDeletionFindsOrganisationSandboxAgentAcrossWorkspaces(t *testing.T) {
	t.Parallel()

	const (
		organizationID = "organization-id"
		workspaceID    = "workspace-id"
		sandboxName    = "shared-sandbox"
	)
	organizationNamespace := agentzv1alpha1.ScopeNamespace(
		agentzv1alpha1.ResourceScopeOrganisation,
		organizationID,
	)
	workspaceNamespace := agentzv1alpha1.ScopeNamespace(
		agentzv1alpha1.ResourceScopeWorkspace,
		workspaceID,
	)

	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatalf("AddToScheme(core) error = %v", err)
	}
	if err := agentzv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatalf("AddToScheme(agentz) error = %v", err)
	}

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
	k8sClient := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(objects...).
		WithIndex(
			&agentzv1alpha1.Agent{},
			sandboxutil.AgentBySandboxIndex,
			func(obj client.Object) []string {
				agt := obj.(*agentzv1alpha1.Agent)
				return []string{agt.Spec.SandboxRef.Name}
			},
		).
		Build()
	r := &Reconciler{Client: k8sClient, Scheme: scheme}
	referencing, err := r.referencingAgents(context.Background(), sandbox)
	if err != nil {
		t.Fatalf("referencingAgents() error = %v", err)
	}
	if len(referencing) != 1 || referencing[0].Namespace != workspaceNamespace {
		t.Fatalf(
			"referencingAgents() = %#v, want the Organisation Agent in %q",
			referencing,
			workspaceNamespace,
		)
	}

	_, err = r.Reconcile(
		context.Background(),
		ctrl.Request{
			NamespacedName: client.ObjectKeyFromObject(sandbox),
		},
	)
	if err == nil || !strings.Contains(err.Error(), `agent "organisation-agent"`) {
		t.Fatalf("Reconcile() error = %v, want Organisation Sandbox reference", err)
	}

	current := &agentzv1alpha1.Sandbox{}
	err = k8sClient.Get(
		context.Background(),
		client.ObjectKeyFromObject(sandbox),
		current,
	)
	if err != nil {
		t.Fatalf("Get(Sandbox) error = %v", err)
	}
	if !ctrlutil.ContainsFinalizer(current, mcp.SandboxFinalizer) {
		t.Fatal("Reconcile() removed the finalizer from a referenced Sandbox")
	}
}

// TestInferenceTracingCallerIdentity evaluates trace identity where the route
// rewrote a forwarded path and where a policy denied the request first.
func TestInferenceTracingCallerIdentity(t *testing.T) {
	env, err := cel.NewEnv(
		cel.Variable("request", cel.MapType(cel.StringType, cel.DynType)),
		cel.Variable("metadata", cel.MapType(cel.StringType, cel.DynType)),
		ext.Strings(),
		cel.Function("default", cel.Overload("default_dyn", []*cel.Type{cel.DynType, cel.DynType}, cel.DynType,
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
				t.Fatalf("%s %s = %v, %v; want %s", name, attribute, got, err, want)
			}
		}
	}
}

func TestEnsureAgentgatewayParametersSizesAndPlacesProxies(t *testing.T) {
	t.Parallel()

	namespace := agentzv1alpha1.ScopeNamespace(agentzv1alpha1.ResourceScopeOrganisation, "a")
	delegationEnv := []corev1.EnvVar{{Name: "OTEL_BSP_MAX_EXPORT_BATCH_SIZE", Value: "1"}}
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
	scheme := runtime.NewScheme()
	utilruntime.Must(corev1.AddToScheme(scheme))
	utilruntime.Must(agentzv1alpha1.AddToScheme(scheme))
	orgNamespace := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{
		Name:   namespace,
		Labels: map[string]string{agentzv1alpha1.TenantNameLabel: namespace},
	}}
	k8sClient := fake.NewClientBuilder().WithScheme(scheme).WithObjects(orgNamespace, tenant).Build()
	proxy := corev1.ResourceRequirements{
		Requests: corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("16Mi")},
		Limits:   corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("128Mi")},
	}
	r := &Reconciler{Client: k8sClient, AgentGateway: agentgatewayfake.NewSimpleClientset(), ProxyResources: proxy}
	ctx := t.Context()
	parameters := r.AgentGateway.AgentgatewayAgentgateway().AgentgatewayParameters(namespace)
	existing := &agentgatewayv1alpha1.AgentgatewayParameters{
		ObjectMeta: metav1.ObjectMeta{Name: mcp.AgentgatewayParametersName, Namespace: namespace},
	}
	existing.Spec.Env = delegationEnv
	// The fake clientset files seeded objects under a guessed plural resource, so seed through the client.
	if _, err := parameters.Create(ctx, existing, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	assertProxies := func(overlay string) {
		t.Helper()
		for _, name := range []string{inference.ParametersName, mcp.AgentgatewayParametersName} {
			if err := r.ensureAgentgatewayParameters(ctx, namespace, name); err != nil {
				t.Fatalf("ensureAgentgatewayParameters(%s) error = %v", name, err)
			}
			got, err := parameters.Get(ctx, name, metav1.GetOptions{})
			if err != nil {
				t.Fatal(err)
			}
			if !equality.Semantic.DeepEqual(got.Spec.Resources, &proxy) {
				t.Fatalf("%s resources = %+v, want %+v", name, got.Spec.Resources, proxy)
			}
			var gotOverlay string
			if got.Spec.Deployment != nil {
				gotOverlay = string(got.Spec.Deployment.Spec.Raw)
			}
			if gotOverlay != overlay {
				t.Fatalf("%s deployment overlay = %s, want %s", name, gotOverlay, overlay)
			}
		}
	}

	assertProxies(`{"template":{"spec":{"nodeSelector":{"pool":"acme"},"tolerations":[{"key":"dedicated","operator":"Exists"}]}}}`)
	tenant.Spec.TierSpec.Placement = agentzv1alpha1.Placement{}
	if err := k8sClient.Update(ctx, tenant); err != nil {
		t.Fatal(err)
	}
	assertProxies("")

	got, err := parameters.Get(ctx, mcp.AgentgatewayParametersName, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got.Spec.Env, delegationEnv) {
		t.Fatalf("delegation env = %+v, want %+v", got.Spec.Env, delegationEnv)
	}
}
