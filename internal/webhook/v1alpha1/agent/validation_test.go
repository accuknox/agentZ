package agent

import (
	"encoding/json"
	"errors"
	"strconv"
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
		{name: "equivalent units", size: "5120Mi"},
		{name: "decrease", size: "4Gi", reject: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			oldAgt := quotaAgent(workspaceNS, "agent")
			oldAgt.Spec.NixStoreSize = resource.MustParse("5Gi")
			newAgt := oldAgt.DeepCopy()
			newAgt.Spec.NixStoreSize = resource.MustParse(tt.size)

			validator := quotaValidator(t, agentzv1alpha1.TenantSpec{}, 0)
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

// TestMetadataUpdatePreservesStoredDefaults allows finalizer removal on older Agent specs.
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
	defaulter := &Defaulter{}
	if err := defaulter.Default(ctx, updated); err != nil {
		t.Fatal(err)
	}
	if !apiequality.Semantic.DeepEqual(old.Spec, updated.Spec) {
		t.Fatal("metadata update changed the stored spec")
	}
	validator := NewValidator(nil, resources.Tiers{})
	if _, err := validator.ValidateUpdate(ctx, old, updated); err != nil {
		t.Fatalf("finalizer removal: %v", err)
	}
}

func TestReservedAgentNames(t *testing.T) {
	t.Parallel()
	validator := quotaValidator(t, agentzv1alpha1.TenantSpec{}, 0)
	for _, name := range []string{"step-executor", "mcp-connection"} {
		_, err := validator.ValidateCreate(t.Context(), quotaAgent(workspaceNS, name))
		var status *apierrors.StatusError
		if !errors.As(err, &status) || !apierrors.IsInvalid(err) {
			t.Fatalf("ValidateCreate(%q) = %v, want Invalid", name, err)
		}
		if causes := status.ErrStatus.Details.Causes; len(causes) != 1 || causes[0].Field != "metadata.name" {
			t.Errorf("ValidateCreate(%q) causes = %v", name, causes)
		}
	}
}

// TestValidatorRejectsEnvReferences keeps Agent env literal. A reference
// could hand the Agent any Secret in its namespace.
func TestValidatorRejectsEnvReferences(t *testing.T) {
	t.Parallel()
	agt := quotaAgent(workspaceNS, "agent")
	agt.Spec.Env = []corev1.EnvVar{
		{Name: "PLAIN", Value: "ok"},
		{
			Name: "BUCKET",
			ValueFrom: &corev1.EnvVarSource{
				SecretKeyRef: &corev1.SecretKeySelector{
					LocalObjectReference: corev1.LocalObjectReference{Name: "immutable-skills-bucket"},
					Key:                  "secret-access-key",
				},
			},
		},
	}
	validator := quotaValidator(t, agentzv1alpha1.TenantSpec{}, 0)
	_, err := validator.ValidateCreate(t.Context(), agt)
	var status *apierrors.StatusError
	if !errors.As(err, &status) {
		t.Fatalf("ValidateCreate() = %v, want an Invalid error", err)
	}
	causes := status.ErrStatus.Details.Causes
	if len(causes) != 1 || causes[0].Field != "spec.env[1].valueFrom" {
		t.Fatalf("causes = %v, want spec.env[1].valueFrom rejected", causes)
	}
	agt.Spec.Env = agt.Spec.Env[:1]
	if _, err := validator.ValidateCreate(t.Context(), agt); err != nil {
		t.Fatalf("ValidateCreate() with literal env = %v", err)
	}
}

// TestValidatorRejectsPlatformEnv keeps the runtime search path under platform control.
func TestValidatorRejectsPlatformEnv(t *testing.T) {
	t.Parallel()
	agt := quotaAgent(workspaceNS, "agent")
	agt.Spec.Env = []corev1.EnvVar{
		{Name: "GITHUB_TOKEN", Value: "agentz:resolve:env:GITHUB_TOKEN"},
		{Name: "PATH", Value: "x"},
	}
	validator := quotaValidator(t, agentzv1alpha1.TenantSpec{}, 0)
	_, err := validator.ValidateCreate(t.Context(), agt)
	var status *apierrors.StatusError
	if !errors.As(err, &status) {
		t.Fatalf("ValidateCreate() = %v, want an Invalid error", err)
	}
	causes := status.ErrStatus.Details.Causes
	if len(causes) != 1 || causes[0].Field != "spec.env[1].name" {
		t.Fatalf("causes = %v, want spec.env[1].name rejected", causes)
	}
}

// TestValidatorRequiresLabelName keeps Agent names free of dots, so no Agent
// can take a step worker's ServiceAccount name and its token.
func TestValidatorRequiresLabelName(t *testing.T) {
	t.Parallel()
	validator := quotaValidator(t, agentzv1alpha1.TenantSpec{}, 0)
	names := []string{"x" + agentzv1alpha1.StepWorkerSuffix, "x" + agentzv1alpha1.ChatWorkerSuffix}
	for _, name := range names {
		_, err := validator.ValidateCreate(t.Context(), quotaAgent(workspaceNS, name))
		var status *apierrors.StatusError
		if !errors.As(err, &status) || status.ErrStatus.Details.Causes[0].Field != "metadata.name" {
			t.Fatalf("ValidateCreate(%q) = %v, want metadata.name rejected", name, err)
		}
	}
	_, err := validator.ValidateCreate(t.Context(), quotaAgent(workspaceNS, "x-chat-worker"))
	if err != nil {
		t.Fatalf("ValidateCreate(x-chat-worker) = %v", err)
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

// quotaValidator uses a Tenant with Agents spread over its Organisation and
// Workspace namespaces, and an Agent of another Tenant.
func quotaValidator(t *testing.T, tenant agentzv1alpha1.TenantSpec, agents int) *Validator {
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
		&agentzv1alpha1.Tenant{ObjectMeta: metav1.ObjectMeta{Name: orgNS}, Spec: tenant},
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: orgNS, Labels: orgLabels}},
		&corev1.Namespace{
			ObjectMeta: metav1.ObjectMeta{Name: workspaceNS, Labels: workspaceLabels},
		},
		&corev1.Namespace{
			ObjectMeta: metav1.ObjectMeta{Name: "ws-other", Labels: otherLabels},
		},
		&agentzv1alpha1.Workspace{
			ObjectMeta: metav1.ObjectMeta{Name: workspaceNS},
			Spec:       agentzv1alpha1.WorkspaceSpec{OrganizationID: "acme"},
		},
		&agentzv1alpha1.Sandbox{
			ObjectMeta: metav1.ObjectMeta{Name: "python", Namespace: workspaceNS},
		},
		quotaAgent("ws-other", "elsewhere"),
	}
	for i := range agents {
		namespace := workspaceNS
		if i == 0 {
			namespace = orgNS
		}
		name := "agent-" + strconv.Itoa(i)
		objects = append(objects, quotaAgent(namespace, name))
	}
	reader := fake.NewClientBuilder().WithScheme(scheme).WithObjects(objects...).Build()
	return NewValidator(reader, tiers)
}

// TestValidatorEnforcesTierAgentCount counts Agents across the Organisation's workspaces.
func TestValidatorEnforcesTierAgentCount(t *testing.T) {
	t.Parallel()
	custom := &agentzv1alpha1.TierSpec{Agents: agentzv1alpha1.AgentTier{Count: 4}}
	cases := map[string]agentCountCase{
		"defaults to free": {agents: 2},
		"pro below count": {
			tenant: agentzv1alpha1.TenantSpec{Tier: agentzv1alpha1.TierPro},
			agents: 2,
			allow:  true,
		},
		"custom within count": {
			tenant: agentzv1alpha1.TenantSpec{Tier: agentzv1alpha1.TierCustom, TierSpec: custom},
			agents: 3,
			allow:  true,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			validator := quotaValidator(t, tc.tenant, tc.agents)
			_, err := validator.ValidateCreate(t.Context(), quotaAgent(workspaceNS, "new"))
			if tc.allow {
				if err != nil {
					t.Fatalf("ValidateCreate(): %v", err)
				}
				return
			}
			quotaDenied := apierrors.IsForbidden(err) && apierrors.HasStatusCause(err, agentzv1alpha1.AgentQuotaExceededCause)
			if !quotaDenied {
				t.Fatalf("ValidateCreate() = %v, want Forbidden with %s", err, agentzv1alpha1.AgentQuotaExceededCause)
			}
		})
	}
}

// TestValidatorRequiresBoundedResourceOverride requires a memory limit for the shared pod.
func TestValidatorRequiresBoundedResourceOverride(t *testing.T) {
	t.Parallel()
	validator := quotaValidator(t, agentzv1alpha1.TenantSpec{}, 0)
	agt := quotaAgent(workspaceNS, "new")
	agt.Spec.Browser.Enabled = true
	agt.Spec.Resources.Requests = corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("128Mi")}
	_, err := validator.ValidateCreate(t.Context(), agt)
	var status *apierrors.StatusError
	if !errors.As(err, &status) || !apierrors.IsInvalid(err) {
		t.Fatalf("ValidateCreate() = %v, want Invalid", err)
	}
	causes := status.ErrStatus.Details.Causes
	if len(causes) != 1 || causes[0].Field != "spec.resources.limits[memory]" {
		t.Fatalf("unexpected validation causes: %v", causes)
	}

	agt.Spec.Resources.Limits = corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("1Gi")}
	if _, err := validator.ValidateCreate(t.Context(), agt); err != nil {
		t.Fatalf("bounded resources shared with browser: %v", err)
	}
}

// TestValidatorRejectsStoredCPULimitOnSpecUpdate applies current policy even to inherited limits.
func TestValidatorRejectsStoredCPULimitOnSpecUpdate(t *testing.T) {
	t.Parallel()
	stored := quotaAgent(workspaceNS, "agent")
	stored.Spec.Resources = corev1.ResourceRequirements{
		Requests: corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("800Mi")},
		Limits: corev1.ResourceList{
			corev1.ResourceMemory: resource.MustParse("800Mi"),
			corev1.ResourceCPU:    resource.MustParse("500m"),
		},
	}
	validator := quotaValidator(t, agentzv1alpha1.TenantSpec{}, 0)
	edited := stored.DeepCopy()
	edited.Spec.Instruction = "updated"
	_, err := validator.ValidateUpdate(t.Context(), stored, edited)
	var status *apierrors.StatusError
	if !errors.As(err, &status) || !apierrors.IsInvalid(err) {
		t.Fatalf("ValidateUpdate() with unchanged CPU limit = %v, want Invalid", err)
	}
	causes := status.ErrStatus.Details.Causes
	if len(causes) != 1 || causes[0].Field != "spec.resources.limits[cpu]" {
		t.Fatalf("causes = %v, want spec.resources.limits[cpu]", causes)
	}
}

// TestValidatorRequiresInstructionToOverrideBase keeps an override from
// leaving the agent with no behavioral instructions at all.
func TestValidatorRequiresInstructionToOverrideBase(t *testing.T) {
	t.Parallel()
	validator := quotaValidator(t, agentzv1alpha1.TenantSpec{}, 0)
	agt := quotaAgent(workspaceNS, "new")
	agt.Spec.OverrideBaseInstructions = true
	agt.Spec.Instruction = " \n"
	_, err := validator.ValidateCreate(t.Context(), agt)
	var status *apierrors.StatusError
	if !errors.As(err, &status) || !apierrors.IsInvalid(err) {
		t.Fatalf("ValidateCreate() = %v, want Invalid", err)
	}
	causes := status.ErrStatus.Details.Causes
	if len(causes) != 1 || causes[0].Field != "spec.instruction" {
		t.Fatalf("causes = %v, want spec.instruction", causes)
	}
	agt.Spec.Instruction = "Answer in French."
	if _, err := validator.ValidateCreate(t.Context(), agt); err != nil {
		t.Fatalf("ValidateCreate() with instructions = %v", err)
	}
}
