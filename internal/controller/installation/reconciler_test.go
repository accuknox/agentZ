package installation

import (
	"context"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	"k8s.io/apimachinery/pkg/util/validation/field"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

const organizationID = "org-1"

var (
	installationKey = client.ObjectKey{Name: agentzv1alpha1.InstallationName}
	tenantKey       = client.ObjectKey{
		Name: agentzv1alpha1.ScopeNamespace(agentzv1alpha1.ResourceScopeOrganisation, organizationID),
	}
)

func tier(agents int32, stepCPU string) agentzv1alpha1.TierSpec {
	return agentzv1alpha1.TierSpec{
		Agents: agentzv1alpha1.AgentTier{Count: agents},
		Steps: agentzv1alpha1.StepTier{
			Quota: agentzv1alpha1.StepQuota{
				Resources: agentzv1alpha1.ComputeResources{CPU: resource.MustParse(stepCPU)},
			},
		},
	}
}

func joined(spec agentzv1alpha1.TierSpec) *agentzv1alpha1.Installation {
	return &agentzv1alpha1.Installation{
		ObjectMeta: metav1.ObjectMeta{Name: agentzv1alpha1.InstallationName},
		Spec: agentzv1alpha1.InstallationSpec{
			Identity: &agentzv1alpha1.InstallationIdentity{
				OrganizationID: organizationID,
				InstallationID: "installation-1",
			},
			Tier: spec,
		},
	}
}

func newClient(funcs interceptor.Funcs, objects ...client.Object) client.Client {
	scheme := runtime.NewScheme()
	utilruntime.Must(agentzv1alpha1.AddToScheme(scheme))
	return fake.NewClientBuilder().WithScheme(scheme).WithInterceptorFuncs(funcs).
		WithStatusSubresource(&agentzv1alpha1.Installation{}).WithObjects(objects...).Build()
}

// reconcileReason returns the reason the Installation reports afterwards.
func reconcileReason(t *testing.T, c client.Client) string {
	t.Helper()

	r := &Reconciler{Client: c}
	if _, err := r.Reconcile(t.Context(), ctrl.Request{NamespacedName: installationKey}); err != nil {
		t.Fatal(err)
	}
	var installation agentzv1alpha1.Installation
	if err := c.Get(t.Context(), installationKey, &installation); err != nil {
		t.Fatal(err)
	}
	if len(installation.Status.Conditions) != 1 {
		t.Fatalf("conditions = %v, want one", installation.Status.Conditions)
	}
	return installation.Status.Conditions[0].Reason
}

func wantTenant(t *testing.T, c client.Client, agents int32, stepCPU string) {
	t.Helper()

	var tenant agentzv1alpha1.Tenant
	if err := c.Get(t.Context(), tenantKey, &tenant); err != nil {
		t.Fatal(err)
	}
	if tenant.Spec.OrganizationID != organizationID || tenant.Spec.Tier != agentzv1alpha1.TierCustom {
		t.Fatalf("tenant = %+v, want the custom tier of %s", tenant.Spec, organizationID)
	}
	got := tenant.Spec.TierSpec
	cpu := resource.MustParse(stepCPU)
	if got.Agents.Count != agents || got.Steps.Quota.Resources.CPU.Cmp(cpu) != 0 {
		t.Fatalf("tier = %d agents and %s step CPU, want %d and %s",
			got.Agents.Count, got.Steps.Quota.Resources.CPU.String(), agents, stepCPU)
	}
}

// TestTierFollowsInstallation raises the agent limit and shrinks the step pool.
func TestTierFollowsInstallation(t *testing.T) {
	t.Parallel()

	c := newClient(interceptor.Funcs{}, joined(tier(2, "4")))
	if reason := reconcileReason(t, c); reason != agentzv1alpha1.InstallationReasonApplied {
		t.Fatalf("reason = %s", reason)
	}
	wantTenant(t, c, 2, "4")

	var installation agentzv1alpha1.Installation
	if err := c.Get(t.Context(), installationKey, &installation); err != nil {
		t.Fatal(err)
	}
	installation.Spec.Tier = tier(3, "2")
	if err := c.Update(t.Context(), &installation); err != nil {
		t.Fatal(err)
	}
	if reason := reconcileReason(t, c); reason != agentzv1alpha1.InstallationReasonApplied {
		t.Fatalf("reason = %s", reason)
	}
	wantTenant(t, c, 3, "2")
}

// TestRecreatedInstallationKeepsAgentLimit keeps the limit when the
// Installation, and with it the API server's check, was deleted.
func TestRecreatedInstallationKeepsAgentLimit(t *testing.T) {
	t.Parallel()

	c := newClient(interceptor.Funcs{}, joined(tier(5, "4")))
	reconcileReason(t, c)
	var tenant agentzv1alpha1.Tenant
	if err := c.Get(t.Context(), tenantKey, &tenant); err != nil {
		t.Fatal(err)
	}
	tenant.Spec.AllowClaudeSubscription = true
	if err := c.Update(t.Context(), &tenant); err != nil {
		t.Fatal(err)
	}
	if err := c.Delete(t.Context(), joined(tier(5, "4"))); err != nil {
		t.Fatal(err)
	}
	if err := c.Create(t.Context(), joined(tier(2, "2"))); err != nil {
		t.Fatal(err)
	}
	if reason := reconcileReason(t, c); reason != agentzv1alpha1.InstallationReasonAgentLimitReduced {
		t.Fatalf("reason = %s, want %s", reason, agentzv1alpha1.InstallationReasonAgentLimitReduced)
	}
	wantTenant(t, c, 5, "4")
	err := c.Get(t.Context(), tenantKey, &tenant)
	if err != nil || tenant.Spec.AllowClaudeSubscription {
		t.Fatalf("rejected tier retained the old installation's Claude subscription consent: %v", err)
	}
}

// TestUnjoinedClusterHasNoTenant waits for the cluster's identity.
func TestUnjoinedClusterHasNoTenant(t *testing.T) {
	t.Parallel()

	installation := joined(tier(2, "4"))
	installation.Spec.Identity = nil
	c := newClient(interceptor.Funcs{}, installation)
	if reason := reconcileReason(t, c); reason != agentzv1alpha1.InstallationReasonNotJoined {
		t.Fatalf("reason = %s, want %s", reason, agentzv1alpha1.InstallationReasonNotJoined)
	}
	var tenants agentzv1alpha1.TenantList
	if err := c.List(t.Context(), &tenants); err != nil {
		t.Fatal(err)
	}
	if len(tenants.Items) != 0 {
		t.Fatalf("tenants = %v, want none", tenants.Items)
	}
}

// TestRejectedTierIsReported shows the administrator why a tier is not in use.
func TestRejectedTierIsReported(t *testing.T) {
	t.Parallel()

	reject := func(_ context.Context, _ client.WithWatch, obj client.Object, _ ...client.CreateOption) error {
		path := field.NewPath("spec", "tierSpec", "agents", "request", "cpu")
		return apierrors.NewInvalid(agentzv1alpha1.SchemeGroupVersion.WithKind("Tenant").GroupKind(), obj.GetName(),
			field.ErrorList{field.Invalid(path, "0", "must be positive")})
	}
	c := newClient(interceptor.Funcs{Create: reject}, joined(tier(2, "4")))
	if reason := reconcileReason(t, c); reason != agentzv1alpha1.InstallationReasonRejected {
		t.Fatalf("reason = %s, want %s", reason, agentzv1alpha1.InstallationReasonRejected)
	}
}
