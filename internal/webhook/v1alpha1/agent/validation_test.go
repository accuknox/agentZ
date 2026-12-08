package agent

import (
	"encoding/json"
	"errors"
	"testing"

	admissionv1 "k8s.io/api/admission/v1"
	corev1 "k8s.io/api/core/v1"
	apiequality "k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	"github.com/accuknox/agentz/internal/resources"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

type nixStoreResizeCase struct {
	name   string
	size   string
	reject bool
}

// TestValidatorNixStoreResize checks that PVC sizes can only grow.
func TestValidatorNixStoreResize(t *testing.T) {
	t.Parallel()

	tests := []nixStoreResizeCase{
		{name: "increase", size: "20Gi"},
		{name: "unchanged", size: "5Gi"},
		{name: "equivalent units", size: "5120Mi"},
		{name: "decrease", size: "4Gi", reject: true},
		{name: "clear", size: "0", reject: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			oldAgt := &agentzv1alpha1.Agent{
				ObjectMeta: metav1.ObjectMeta{Name: "agent"},
				Spec: agentzv1alpha1.AgentSpec{
					SandboxRef: agentzv1alpha1.ResourceReference{
						Scope: agentzv1alpha1.ResourceScopeOrganisation,
						Name:  "python",
					},
					NixStoreSize: resource.MustParse("5Gi"),
				},
			}
			newAgt := oldAgt.DeepCopy()
			newAgt.Spec.NixStoreSize = resource.MustParse(tt.size)

			validator := NewValidator(nil, resources.Tiers{}, resources.TenantPods{})
			_, err := validator.ValidateUpdate(t.Context(), oldAgt, newAgt)
			if !tt.reject {
				if err != nil {
					t.Fatalf("ValidateUpdate(): %v", err)
				}
				return
			}
			var status *apierrors.StatusError
			if !errors.As(err, &status) || !apierrors.IsInvalid(err) {
				t.Fatalf("ValidateUpdate() = %v, want Invalid error", err)
			}
			causes := status.ErrStatus.Details.Causes
			if len(causes) != 1 || causes[0].Field != "spec.nixStoreSize" {
				t.Fatalf("unexpected validation causes: %v", causes)
			}
		})
	}
}

func TestMetadataUpdatePreservesStoredDefaults(t *testing.T) {
	t.Parallel()
	old := &agentzv1alpha1.Agent{}
	old.Finalizers = []string{"agentz.accuknox.com/agent-protection"}
	raw, err := json.Marshal(old)
	if err != nil {
		t.Fatal(err)
	}
	updated := old.DeepCopy()
	updated.Finalizers = nil
	ctx := admission.NewContextWithRequest(t.Context(), admission.Request{
		AdmissionRequest: admissionv1.AdmissionRequest{
			Operation: admissionv1.Update,
			OldObject: runtime.RawExtension{Raw: raw},
		},
	})
	defaulter := NewDefaulter("agent:latest")
	if err := defaulter.Default(ctx, updated); err != nil {
		t.Fatal(err)
	}
	if !apiequality.Semantic.DeepEqual(old.Spec, updated.Spec) {
		t.Fatal("metadata update changed the stored spec")
	}
	validator := NewValidator(nil, resources.Tiers{}, resources.TenantPods{})
	if _, err := validator.ValidateUpdate(ctx, old, updated); err != nil {
		t.Fatalf("finalizer removal: %v", err)
	}
}

const workspaceNS = "ws-test"

var (
	orgNS = agentzv1alpha1.ScopeNamespace(agentzv1alpha1.ResourceScopeOrganisation, "acme")
	tiers = resources.Tiers{
		Free: agentzv1alpha1.TierSpec{Agents: agentzv1alpha1.AgentTier{Count: 2}},
		Pro:  agentzv1alpha1.TierSpec{Agents: agentzv1alpha1.AgentTier{Count: 3}},
	}
)

// agentCountCase creates an Agent in a Tenant that already has agents.
type agentCountCase struct {
	tenant agentzv1alpha1.TenantSpec
	agents int
	allow  bool
}

// resourceOverrideCase creates an Agent with resources; field names the
// first rejected field, or is empty when the Agent is allowed.
type resourceOverrideCase struct {
	resources corev1.ResourceRequirements
	browser   bool
	field     string
}

func quotaAgent(namespace, name string) *agentzv1alpha1.Agent {
	return &agentzv1alpha1.Agent{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace},
		Spec: agentzv1alpha1.AgentSpec{
			SandboxRef: agentzv1alpha1.ResourceReference{
				Scope: agentzv1alpha1.ResourceScopeWorkspace,
				Name:  "python",
			},
		},
	}
}

// quotaClient holds a Tenant with Agents spread over its Organisation and
// Workspace namespaces, and an Agent of another Tenant.
func quotaClient(t *testing.T, tenant agentzv1alpha1.TenantSpec, agents int) client.Client {
	t.Helper()
	scheme := runtime.NewScheme()
	utilruntime.Must(corev1.AddToScheme(scheme))
	utilruntime.Must(agentzv1alpha1.AddToScheme(scheme))
	orgLabels := map[string]string{
		agentzv1alpha1.TenantNameLabel:           orgNS,
		agentzv1alpha1.TenantOrganizationIDLabel: orgNS,
	}
	workspaceLabels := map[string]string{
		agentzv1alpha1.WorkspaceNameLabel:        workspaceNS,
		agentzv1alpha1.TenantOrganizationIDLabel: orgNS,
	}
	otherLabels := map[string]string{
		agentzv1alpha1.WorkspaceNameLabel:        "ws-other",
		agentzv1alpha1.TenantOrganizationIDLabel: "org-other",
	}
	objects := []client.Object{
		&agentzv1alpha1.Tenant{
			ObjectMeta: metav1.ObjectMeta{Name: orgNS},
			Spec:       tenant,
		},
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: orgNS, Labels: orgLabels}},
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: workspaceNS, Labels: workspaceLabels}},
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "ws-other", Labels: otherLabels}},
		&agentzv1alpha1.Workspace{
			ObjectMeta: metav1.ObjectMeta{Name: workspaceNS},
			Spec:       agentzv1alpha1.WorkspaceSpec{OrganizationID: "acme"},
		},
		&agentzv1alpha1.Sandbox{ObjectMeta: metav1.ObjectMeta{Name: "python", Namespace: workspaceNS}},
		quotaAgent("ws-other", "elsewhere"),
	}
	for i := range agents {
		namespace := workspaceNS
		if i == 0 {
			namespace = orgNS
		}
		objects = append(objects, quotaAgent(namespace, "agent-"+string(rune('a'+i))))
	}
	return fake.NewClientBuilder().WithScheme(scheme).WithObjects(objects...).Build()
}

func TestValidatorEnforcesTierAgentCount(t *testing.T) {
	t.Parallel()
	custom := &agentzv1alpha1.TierSpec{Agents: agentzv1alpha1.AgentTier{Count: 4}}
	cases := map[string]agentCountCase{
		"free below count": {
			tenant: agentzv1alpha1.TenantSpec{Tier: agentzv1alpha1.TierFree},
			agents: 1,
			allow:  true,
		},
		"free at count": {tenant: agentzv1alpha1.TenantSpec{Tier: agentzv1alpha1.TierFree}, agents: 2},
		"pro below count": {
			tenant: agentzv1alpha1.TenantSpec{Tier: agentzv1alpha1.TierPro},
			agents: 2,
			allow:  true,
		},
		"downgraded to free": {tenant: agentzv1alpha1.TenantSpec{Tier: agentzv1alpha1.TierFree}, agents: 3},
		"defaults to free":   {agents: 2},
		"custom within count": {
			tenant: agentzv1alpha1.TenantSpec{Tier: agentzv1alpha1.TierCustom, TierSpec: custom},
			agents: 3,
			allow:  true,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := quotaClient(t, tc.tenant, tc.agents)
			_, err := NewValidator(c, tiers, resources.TenantPods{}).ValidateCreate(t.Context(), quotaAgent(workspaceNS, "new"))
			if tc.allow {
				if err != nil {
					t.Fatalf("ValidateCreate(): %v", err)
				}
				return
			}
			if !apierrors.IsForbidden(err) || !apierrors.HasStatusCause(err, agentzv1alpha1.AgentQuotaExceededCause) {
				t.Fatalf("ValidateCreate() = %v, want Forbidden with %s", err, agentzv1alpha1.AgentQuotaExceededCause)
			}
		})
	}
}

func TestValidatorKeepsAgentsAboveCountAfterDowngrade(t *testing.T) {
	t.Parallel()
	c := quotaClient(t, agentzv1alpha1.TenantSpec{Tier: agentzv1alpha1.TierFree}, 3)
	old := quotaAgent(workspaceNS, "agent-c")
	updated := old.DeepCopy()
	updated.Spec.Instruction = "keep working"
	validator := NewValidator(c, tiers, resources.TenantPods{})
	if _, err := validator.ValidateUpdate(t.Context(), old, updated); err != nil {
		t.Fatalf("ValidateUpdate() over count: %v", err)
	}
}

func TestValidatorRequiresBoundedResourceOverride(t *testing.T) {
	t.Parallel()
	memory := corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("1Gi")}
	request := func(memory string) corev1.ResourceList {
		return corev1.ResourceList{corev1.ResourceMemory: resource.MustParse(memory)}
	}
	pods := resources.TenantPods{
		Filesystem: corev1.ResourceRequirements{Requests: request("16Mi")},
		Browser:    corev1.ResourceRequirements{Requests: request("128Mi")},
		Init:       corev1.ResourceRequirements{Requests: request("32Mi")},
	}
	cases := map[string]resourceOverrideCase{
		"none":     {},
		"override": {resources: corev1.ResourceRequirements{Requests: memory, Limits: memory}},
		"claim only": {
			resources: corev1.ResourceRequirements{Claims: []corev1.ResourceClaim{{Name: "gpu"}}},
			field:     "spec.resources.requests[memory]",
		},
		"request only": {
			resources: corev1.ResourceRequirements{Requests: memory},
			field:     "spec.resources.limits[memory]",
		},
		"no room for an init container": {
			resources: corev1.ResourceRequirements{Requests: request("24Mi"), Limits: memory},
			field:     "spec.resources.requests[memory]",
		},
		"no room for the browser": {
			resources: corev1.ResourceRequirements{Requests: request("128Mi"), Limits: memory},
			browser:   true,
			field:     "spec.resources.requests[memory]",
		},
		"room for the browser": {
			resources: corev1.ResourceRequirements{Requests: request("144Mi"), Limits: memory},
			browser:   true,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			agt := quotaAgent(workspaceNS, "new")
			agt.Spec.Resources = tc.resources
			agt.Spec.Browser.Enabled = tc.browser
			_, err := NewValidator(quotaClient(t, agentzv1alpha1.TenantSpec{}, 0), tiers, pods).ValidateCreate(t.Context(), agt)
			if tc.field == "" {
				if err != nil {
					t.Fatalf("ValidateCreate(): %v", err)
				}
				return
			}
			var status *apierrors.StatusError
			if !errors.As(err, &status) || !apierrors.IsInvalid(err) {
				t.Fatalf("ValidateCreate() = %v, want Invalid", err)
			}
			causes := status.ErrStatus.Details.Causes
			if len(causes) == 0 || causes[0].Field != tc.field {
				t.Fatalf("causes = %v, want first on %s", causes, tc.field)
			}
		})
	}
}
