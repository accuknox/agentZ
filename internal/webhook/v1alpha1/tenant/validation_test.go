package v1alpha1

import (
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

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
	valid := func() *agentzv1alpha1.TierSpec {
		return &agentzv1alpha1.TierSpec{Agents: agentzv1alpha1.AgentTier{
			Count:   50,
			Request: agentzv1alpha1.ComputeResources{CPU: resource.MustParse("100m"), Memory: resource.MustParse("1Gi")},
			Limit:   agentzv1alpha1.MemoryLimit{Memory: resource.MustParse("4Gi")},
		}}
	}
	cases := map[string]struct {
		tier     agentzv1alpha1.Tier
		tierSpec func() *agentzv1alpha1.TierSpec
		field    string
	}{
		"catalog tier":            {tier: agentzv1alpha1.TierPro},
		"custom":                  {tier: agentzv1alpha1.TierCustom, tierSpec: valid},
		"tierSpec without custom": {tier: agentzv1alpha1.TierMax, tierSpec: valid, field: "spec.tierSpec"},
		"custom without tierSpec": {tier: agentzv1alpha1.TierCustom, field: "spec.tierSpec"},
		"zero count": {
			tier: agentzv1alpha1.TierCustom,
			tierSpec: func() *agentzv1alpha1.TierSpec {
				spec := valid()
				spec.Agents.Count = 0
				return spec
			},
			field: "spec.tierSpec.agents.count",
		},
		"limit below request": {
			tier: agentzv1alpha1.TierCustom,
			tierSpec: func() *agentzv1alpha1.TierSpec {
				spec := valid()
				spec.Agents.Limit.Memory = resource.MustParse("512Mi")
				return spec
			},
			field: "spec.tierSpec.agents.limit.memory",
		},
		"no CPU request": {
			tier: agentzv1alpha1.TierCustom,
			tierSpec: func() *agentzv1alpha1.TierSpec {
				spec := valid()
				spec.Agents.Request.CPU = resource.Quantity{}
				return spec
			},
			field: "spec.tierSpec.agents.request.cpu",
		},
		"placement": {
			tier: agentzv1alpha1.TierCustom,
			tierSpec: func() *agentzv1alpha1.TierSpec {
				spec := valid()
				spec.Placement = agentzv1alpha1.Placement{
					NodeSelector: map[string]string{"pool": "acme"},
					Tolerations:  []corev1.Toleration{{Key: "pool", Operator: corev1.TolerationOpExists}},
				}
				return spec
			},
		},
		"tolerations without nodeSelector": {
			tier: agentzv1alpha1.TierCustom,
			tierSpec: func() *agentzv1alpha1.TierSpec {
				spec := valid()
				spec.Placement.Tolerations = []corev1.Toleration{{Key: "pool", Operator: corev1.TolerationOpExists}}
				return spec
			},
			field: "spec.tierSpec.placement.nodeSelector",
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			tenant := newTenant()
			tenant.Spec.Tier = tc.tier
			if tc.tierSpec != nil {
				tenant.Spec.TierSpec = tc.tierSpec()
			}
			issues := validateTier(tenant.Spec)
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
