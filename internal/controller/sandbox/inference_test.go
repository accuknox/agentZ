package sandbox

import (
	"context"
	"errors"
	"slices"
	"testing"

	agentgateway "github.com/agentgateway/agentgateway/controller/api/v1alpha1/agentgateway"
	ciliumv2 "github.com/cilium/cilium/pkg/k8s/apis/cilium.io/v2"
	ciliumapi "github.com/cilium/cilium/pkg/policy/api"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	gwv1 "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/accuknox/agentz/internal/inference"
	"github.com/accuknox/agentz/internal/networkpolicy"
	"github.com/accuknox/agentz/internal/scope"
	api "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// TestReconcileInferenceSelectionRevoked checks that revoking one provider removes
// its direct and pooled routes while other sandboxes keep their access.
func TestReconcileInferenceSelectionRevoked(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	e := newEnvironmentTest(t)
	e.r.TraceBackend = TraceBackend{
		Mode:             TraceBackendModeService,
		ServiceNamespace: "agentz-system",
		ServiceName:      "observer",
		ServicePort:      4317,
	}
	org := api.ScopeNamespace(api.ResourceScopeOrganisation, "org")
	ns := api.ScopeNamespace(api.ResourceScopeWorkspace, "ws")
	ws := &api.Workspace{
		ObjectMeta: metav1.ObjectMeta{Name: ns},
		Spec: api.WorkspaceSpec{
			OrganizationID: "org",
			WorkspaceID:    "ws",
			SelectedOrganizationResources: api.SelectedOrganizationResources{
				InferenceProviders: []string{"codex", "claude", "openai"},
			},
		},
	}
	create := func(objects ...client.Object) {
		t.Helper()
		for _, obj := range objects {
			if err := e.client.Create(ctx, obj); err != nil {
				t.Fatalf("create %T: %v", obj, err)
			}
		}
	}
	create(ws,
		&corev1.Namespace{
			ObjectMeta: metav1.ObjectMeta{
				Name: ns,
				Labels: map[string]string{
					api.WorkspaceNameLabel:        ns,
					api.TenantOrganizationIDLabel: org,
				},
			},
		},
		&api.Tenant{ObjectMeta: metav1.ObjectMeta{Name: org}},
		&api.InferenceProvider{
			ObjectMeta: metav1.ObjectMeta{Namespace: org, Name: "codex"},
			Spec: api.InferenceProviderSpec{
				Kind:   api.InferenceProviderKindOpenAICodex,
				Models: []api.InferenceModel{{ID: "gpt"}},
			},
		},
		&api.InferenceProvider{
			ObjectMeta: metav1.ObjectMeta{Namespace: org, Name: "openai"},
			Spec: api.InferenceProviderSpec{
				Kind:   api.InferenceProviderKindOpenAI,
				OpenAI: &api.OpenAIProviderConfig{},
				Models: []api.InferenceModel{{ID: "gpt"}},
			},
		},
		&api.InferenceProvider{
			ObjectMeta: metav1.ObjectMeta{Namespace: org, Name: "claude"},
			Spec: api.InferenceProviderSpec{
				Kind:      api.InferenceProviderKindAnthropic,
				Anthropic: &api.AnthropicProviderConfig{},
				Models:    []api.InferenceModel{{ID: "sonnet"}},
			},
		},
	)
	sandbox := func(name string, refs ...api.InferenceModelRef) *api.Sandbox {
		t.Helper()
		sb := &api.Sandbox{
			ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name},
			Spec: api.SandboxSpec{
				Inference: api.SandboxInference{Models: refs, DefaultModel: refs[0]},
			},
		}
		agent := &api.Agent{
			ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name},
			Spec: api.AgentSpec{
				SandboxRef: api.ResourceReference{Scope: api.ResourceScopeWorkspace, Name: name},
			},
		}
		create(sb, agent)
		return e.reconcile(sb)
	}
	codex := api.InferenceModelRef{
		Scope:    api.ResourceScopeOrganisation,
		Provider: "codex",
		Model:    "gpt",
	}
	claude := api.InferenceModelRef{
		Scope:    api.ResourceScopeOrganisation,
		Provider: "claude",
		Model:    "sonnet",
	}
	create(&api.InferencePool{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "shared"},
		Spec: api.InferencePoolSpec{
			Members: []api.InferencePoolMember{
				api.InferencePoolMember(codex),
				{Scope: api.ResourceScopeOrganisation, Provider: "openai", Model: "gpt"},
			},
		},
		Status: api.InferencePoolStatus{State: api.InferencePoolStateReady},
	})
	shared := api.InferenceModelRef{
		Scope:    api.ResourceScopeWorkspace,
		Provider: api.InferencePoolProvider,
		Model:    "shared",
	}
	pooled := sandbox("pooled", shared)
	mixed := sandbox("mixed", codex, claude)
	neighbor := sandbox("neighbor", claude)

	check := func(key client.ObjectKey, obj client.Object, want bool) {
		t.Helper()
		err := e.client.Get(ctx, key, obj)
		if (want && err != nil) || (!want && !apierrors.IsNotFound(err)) {
			t.Fatalf("get %T %s = %v, want present = %t", obj, key, err, want)
		}
	}
	route := func(name, provider string, want bool) {
		t.Helper()
		key := client.ObjectKey{
			Namespace: ns,
			Name:      inference.SandboxProviderRuntimeName(name, provider),
		}
		check(key, &gwv1.HTTPRoute{}, want)
		check(key, &agentgateway.AgentgatewayPolicy{}, want)
	}
	runtime := func(name, provider string, want bool) {
		t.Helper()
		route(name, provider, want)
		grant := client.ObjectKey{
			Namespace: org,
			Name:      inference.SandboxProviderRuntimeName(ns+"-"+name, provider),
		}
		check(grant, &gwv1.ReferenceGrant{}, want)
	}
	egress := func(selected bool) string {
		t.Helper()
		policy := &ciliumv2.CiliumNetworkPolicy{}
		check(client.ObjectKey{Namespace: ns, Name: inference.GatewayName}, policy, true)
		want := slices.Concat(
			[]ciliumapi.EgressRule{networkpolicy.NamespaceEgress()},
			networkpolicy.ServiceEgress("agentgateway-system", "agentgateway", 9978),
			networkpolicy.ServiceEgress("agentz-system", "observer", 4317),
			networkpolicy.ServiceEgress(ns, "extauth", 18081),
		)
		hosts := []networkpolicy.Target{{Host: "api.anthropic.com", Port: 443}}
		if selected {
			hosts = append(hosts,
				networkpolicy.Target{Host: "chatgpt.com", Port: 443},
				networkpolicy.Target{Host: "api.openai.com", Port: 443},
			)
			want = append(want, networkpolicy.ServiceEgress(org, "extauth", 18081)...)
		}
		want = append(want, networkpolicy.ExternalEgress(hosts)...)
		got := sortedEgressRules(t, policy.Spec.Egress)
		if expected := sortedEgressRules(t, want); !slices.Equal(got, expected) {
			t.Fatalf("gateway egress = %v, want %v", got, expected)
		}
		return policy.ResourceVersion
	}
	runtime("mixed", "codex", true)
	route("pooled", "pool-shared", true)
	egress(true)

	failedRead := interceptor.NewClient(e.client.(client.WithWatch), interceptor.Funcs{
		Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
			if _, ok := obj.(*api.InferenceProvider); ok && key.Name == "claude" {
				return context.DeadlineExceeded
			}
			return c.Get(ctx, key, obj, opts...)
		},
	})
	e.r.Client = failedRead
	_, err := e.r.Reconcile(ctx, ctrl.Request{NamespacedName: client.ObjectKeyFromObject(mixed)})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("provider read error = %v, want deadline exceeded", err)
	}
	e.r.Client = e.client
	runtime("mixed", "codex", true)
	runtime("mixed", "claude", true)
	egress(true)

	check(client.ObjectKeyFromObject(mixed), mixed, true)
	mixed.Status.InferenceReady = true
	if err := e.client.Status().Update(ctx, mixed); err != nil {
		t.Fatal(err)
	}
	ws.Spec.SelectedOrganizationResources.InferenceProviders = []string{"claude", "openai"}
	if err := e.client.Update(ctx, ws); err != nil {
		t.Fatal(err)
	}
	// Losing another provider must not preserve a confirmed revocation.
	e.r.Client = failedRead
	_, err = e.r.Reconcile(ctx, ctrl.Request{NamespacedName: client.ObjectKeyFromObject(mixed)})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("provider read during revocation = %v, want deadline exceeded", err)
	}
	e.r.Client = e.client
	runtime("mixed", "codex", false)
	runtime("mixed", "claude", true)

	// The MCP failure must not mask the revoked inference status.
	check(client.ObjectKeyFromObject(pooled), pooled, true)
	pooled.Spec.MCPConnectionRefs = []api.MCPConnectionRef{{
		ResourceReference: api.ResourceReference{Scope: api.ResourceScopeOrganisation, Name: "unselected"},
	}}
	if err := e.client.Update(ctx, pooled); err != nil {
		t.Fatal(err)
	}
	pooled.Status.InferenceReady = true
	if err := e.client.Status().Update(ctx, pooled); err != nil {
		t.Fatal(err)
	}
	_, err = e.r.Reconcile(ctx, ctrl.Request{NamespacedName: client.ObjectKeyFromObject(pooled)})
	if !errors.Is(err, scope.ErrNotSelected) {
		t.Fatalf("reconcile with unavailable MCP connection = %v", err)
	}
	check(client.ObjectKeyFromObject(pooled), pooled, true)
	if pooled.Status.InferenceReady {
		t.Fatal("MCP failure left revoked pool ready")
	}
	pooled.Spec.MCPConnectionRefs = nil
	if err := e.client.Update(ctx, pooled); err != nil {
		t.Fatal(err)
	}

	requests := e.r.sandboxesForWorkspace(ctx, ws)
	var version string
	for range 2 {
		for _, sb := range []*api.Sandbox{mixed, pooled} {
			req := ctrl.Request{NamespacedName: client.ObjectKeyFromObject(sb)}
			if !slices.Contains(requests, req) {
				t.Fatalf("Workspace change missed %v", req)
			}
			if e.reconcile(sb).Status.InferenceReady {
				t.Fatalf("%s still reports inference ready", sb.Name)
			}
		}
		route("pooled", "pool-shared", false)
		runtime("mixed", "codex", false)
		runtime("mixed", "claude", true)
		got := egress(false)
		neighbor = e.reconcile(neighbor)
		runtime("neighbor", "claude", true)
		if version != "" && got != version {
			t.Fatalf("retry rewrote policy %s -> %s", version, got)
		}
		version = got
	}

	neighbor.Spec.Inference = api.SandboxInference{}
	if err := e.client.Update(ctx, neighbor); err != nil {
		t.Fatal(err)
	}
	neighbor = e.reconcile(neighbor)
	runtime("neighbor", "claude", false)
	runtime("mixed", "claude", true)

	neighborAgent := &api.Agent{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: neighbor.Name}}
	if err := e.client.Delete(ctx, neighborAgent); err != nil {
		t.Fatal(err)
	}
	if err := e.client.Delete(ctx, neighbor); err != nil {
		t.Fatal(err)
	}
	key := client.ObjectKeyFromObject(neighbor)
	if _, err := e.r.Reconcile(ctx, ctrl.Request{NamespacedName: key}); err != nil {
		t.Fatalf("finalize neighbor: %v", err)
	}
	check(key, &api.Sandbox{}, false)

	ws.Spec.SelectedOrganizationResources.InferenceProviders = []string{"codex", "claude", "openai"}
	if err := e.client.Update(ctx, ws); err != nil {
		t.Fatal(err)
	}
	e.reconcile(mixed)
	e.reconcile(pooled)
	runtime("mixed", "codex", true)
	route("pooled", "pool-shared", true)
	egress(true)
}
