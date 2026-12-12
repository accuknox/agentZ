package v1alpha1

import (
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/accuknox/agentz/internal/resources"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// tierCase validates a Tenant's tier; field names the rejected field, or is
// empty when the tier is valid.
type tierCase struct {
	tier     agentzv1alpha1.Tier
	tierSpec *agentzv1alpha1.TierSpec
	field    string
}

type dashboardQuotaChange struct {
	name   string
	change func(*agentzv1alpha1.Tenant)
}

func TestValidatorRejectsDashboardQuotaRemovalAndDecrease(t *testing.T) {
	t.Parallel()

	oldTenant := newTenant()
	tests := []dashboardQuotaChange{
		{
			name: "removed",
			change: func(tenant *agentzv1alpha1.Tenant) {
				tenant.Spec.DashboardQuota = nil
			},
		},
		{
			name: "count",
			change: func(tenant *agentzv1alpha1.Tenant) {
				tenant.Spec.DashboardQuota.Query.ConcurrentRequests--
			},
		},
		{
			name: "quantity",
			change: func(tenant *agentzv1alpha1.Tenant) {
				tenant.Spec.DashboardQuota.Publish.RequestBytes = resource.MustParse("128Ki")
			},
		},
		{
			name: "duration",
			change: func(tenant *agentzv1alpha1.Tenant) {
				tenant.Spec.DashboardQuota.Query.Timeout.Duration--
			},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			updated := oldTenant.DeepCopy()
			test.change(updated)
			issues := validateDashboardQuota(oldTenant, updated)
			if len(issues) == 0 {
				t.Fatal("validateDashboardQuota() accepted a quota reduction")
			}
		})
	}
}

func TestValidatorRejectsNonPositiveDashboardQuota(t *testing.T) {
	t.Parallel()

	tenant := newTenant()
	tenant.Spec.DashboardQuota.Publish.TemporalRecordsPerDay = 0
	issues := validateDashboardQuota(nil, tenant)
	if len(issues) == 0 {
		t.Fatal("validateDashboardQuota() accepted a zero limit")
	}
}

func TestValidatorTier(t *testing.T) {
	t.Parallel()
	valid := &agentzv1alpha1.TierSpec{
		Agents: agentzv1alpha1.AgentTier{
			Count: 50,
			Request: agentzv1alpha1.ComputeResources{
				CPU:    resource.MustParse("100m"),
				Memory: resource.MustParse("1Gi"),
			},
			Limit: agentzv1alpha1.MemoryLimit{Memory: resource.MustParse("4Gi")},
		},
		Steps: agentzv1alpha1.StepTier{
			Quota: agentzv1alpha1.StepQuota{
				Resources: agentzv1alpha1.ComputeResources{
					CPU:    resource.MustParse("2"),
					Memory: resource.MustParse("4Gi"),
				},
				SubAgentSessions: 2,
				ScriptPods:       4,
			},
			Request: agentzv1alpha1.ComputeResources{
				CPU:    resource.MustParse("250m"),
				Memory: resource.MustParse("256Mi"),
			},
			Limit: agentzv1alpha1.MemoryLimit{Memory: resource.MustParse("1Gi")},
		},
	}
	noBrowser := valid.DeepCopy()
	noBrowser.Agents.Request.Memory = resource.MustParse("64Mi")
	pods := resources.TenantPods{
		Filesystem: corev1.ResourceRequirements{Requests: corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("16Mi")}},
		Browser:    corev1.ResourceRequirements{Requests: corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("128Mi")}},
		Init:       corev1.ResourceRequirements{Requests: corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("16Mi")}},
	}
	cases := map[string]tierCase{
		"catalog tier":            {tier: agentzv1alpha1.TierPro},
		"custom":                  {tier: agentzv1alpha1.TierCustom, tierSpec: valid},
		"tierSpec without custom": {tier: agentzv1alpha1.TierMax, tierSpec: valid, field: "spec.tierSpec"},
		"custom without tierSpec": {tier: agentzv1alpha1.TierCustom, field: "spec.tierSpec"},
		"no room for the browser": {
			tier:     agentzv1alpha1.TierCustom,
			tierSpec: noBrowser,
			field:    "spec.tierSpec.agents.request[memory]",
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			issues := validateTier(agentzv1alpha1.TenantSpec{Tier: tc.tier, TierSpec: tc.tierSpec}, pods)
			if tc.field == "" {
				if len(issues) != 0 {
					t.Fatalf("validateTier() = %v, want none", issues)
				}
				return
			}
			if len(issues) != 1 || issues[0].Field != tc.field {
				t.Fatalf("validateTier() = %v, want one issue on %s", issues, tc.field)
			}
		})
	}
}

func newTenant() *agentzv1alpha1.Tenant {
	return &agentzv1alpha1.Tenant{
		ObjectMeta: metav1.ObjectMeta{Name: "tenant"},
		Spec: agentzv1alpha1.TenantSpec{
			OrganizationID: "organization",
			DashboardQuota: &agentzv1alpha1.DashboardQuota{
				DashboardsPerAgent:  25,
				WidgetsPerDashboard: 24,
				Publish: agentzv1alpha1.DashboardPublishQuota{
					RequestBytes:              resource.MustParse("256Ki"),
					RecordsPerRequest:         100,
					RequestsPerMinutePerAgent: 30,
					AcceptedBytesPerDay:       resource.MustParse("64Mi"),
					TemporalRecordsPerDay:     50_000,
					RetainedTemporalRecords:   1_500_000,
					LatestBytesPerAgent:       resource.MustParse("64Mi"),
				},
				Query: agentzv1alpha1.DashboardQueryQuota{
					RequestsPerMinutePerUser: 30,
					ReturnedCellsPerHour:     5_000_000,
					ConcurrentRequests:       4,
					CellsPerRequest:          50_000,
					ResponseBytes:            resource.MustParse("2Mi"),
					PointsPerSeries:          500,
					Timeout:                  metav1.Duration{Duration: 5 * time.Second},
				},
			},
		},
	}
}
