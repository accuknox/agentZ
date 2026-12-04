package resources

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"sigs.k8s.io/controller-runtime/pkg/event"

	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

const valid = `
tiers:
  free:
    agents: {count: 2, request: {cpu: 10m, memory: 256Mi}, limit: {memory: 1Gi}, priorityClassName: agentz-agent-free, idleTimeout: 30m}
  pro:
    agents: {count: 10, request: {cpu: 25m, memory: 512Mi}, limit: {memory: 2Gi}, priorityClassName: agentz-agent-paid, idleTimeout: 2h}
  max:
    agents: {count: 25, request: {cpu: 100m, memory: 1Gi}, limit: {memory: 4Gi}, priorityClassName: agentz-agent-paid}
tenantPods:
  sinjector: {requests: {cpu: 5m, memory: 32Mi}, limits: {memory: 128Mi}}
  extauth: {requests: {cpu: 5m, memory: 32Mi}, limits: {memory: 128Mi}}
  proxy: {requests: {cpu: 5m, memory: 16Mi}, limits: {memory: 128Mi}}
  nixJob: {requests: {cpu: 100m, memory: 256Mi}, limits: {memory: 2Gi}}
  workflowTrigger: {requests: {cpu: 5m, memory: 16Mi}, limits: {memory: 64Mi}}
  filesystem: {requests: {memory: 16Mi}, limits: {memory: 64Mi}}
  browser: {requests: {memory: 128Mi}, limits: {memory: 1Gi}}
  init: {requests: {memory: 16Mi}, limits: {memory: 64Mi}}
`

func write(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "resources.yaml")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// rejectCase is a resources.yaml that Load must reject with an error
// containing want.
type rejectCase struct {
	content string
	want    string
}

// tenantUpdate changes a Tenant and says whether TierChanged must pass it.
type tenantUpdate struct {
	update func(*agentzv1alpha1.Tenant)
	want   bool
}

func TestLoad(t *testing.T) {
	t.Parallel()
	if _, err := Load(write(t, valid)); err != nil {
		t.Fatal(err)
	}
}

func TestLoadRejects(t *testing.T) {
	t.Parallel()
	cases := map[string]rejectCase{
		"unknown pod": {
			content: valid + "  sinjecter: {}\n",
			want:    `unknown field "sinjecter"`,
		},
		"unknown top-level field": {
			content: valid + "tenantPod: {}\n",
			want:    `unknown field "tenantPod"`,
		},
		"missing pod": {
			content: strings.Replace(valid, "  init:", "  #init:", 1),
			want:    "tenantPods.init.requests[memory]: Required value",
		},
		"request above limit": {
			content: strings.Replace(valid, "memory: 256Mi}, limits: {memory: 2Gi", "memory: 4Gi}, limits: {memory: 2Gi", 1),
			want:    "tenantPods.nixJob.requests[memory]: Invalid value: \"4Gi\": must not exceed the memory limit",
		},
		"CPU limit": {
			content: strings.Replace(valid, "limits: {memory: 1Gi}", "limits: {cpu: 1, memory: 1Gi}", 1),
			want:    "tenantPods.browser.limits[cpu]: Forbidden",
		},
		"missing tier": {
			content: strings.Replace(valid, "  max:\n", "  max: {}\n  #", 1),
			want:    "tiers.max.agents.count: Invalid value: 0: must be at least 1",
		},
		"tier without CPU request": {
			content: strings.Replace(valid, "request: {cpu: 25m, memory: 512Mi}", "request: {memory: 512Mi}", 1),
			want:    "tiers.pro.agents.request.cpu: Invalid value",
		},
		"tier limit below request": {
			content: strings.Replace(valid, "limit: {memory: 1Gi}, priorityClassName: agentz-agent-free", "limit: {memory: 128Mi}", 1),
			want:    "tiers.free.agents.limit.memory: Invalid value",
		},
		"tier CPU limit": {
			content: strings.Replace(valid, "limit: {memory: 4Gi}", "limit: {cpu: 1, memory: 4Gi}", 1),
			want:    `unknown field "cpu"`,
		},
		"tier tolerations without nodeSelector": {
			content: strings.Replace(valid, "  pro:\n", "    placement: {tolerations: [{key: pool, operator: Exists}]}\n  pro:\n", 1),
			want:    "tiers.free.placement.nodeSelector: Required value",
		},
		"empty": {
			content: "",
			want:    "tenantPods.sinjector.requests[memory]: Required value",
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := Load(write(t, tc.content))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Load() error = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestTiersFor(t *testing.T) {
	t.Parallel()
	tiers := Tiers{
		Free: agentzv1alpha1.TierSpec{Agents: agentzv1alpha1.AgentTier{Count: 2}},
		Pro:  agentzv1alpha1.TierSpec{Agents: agentzv1alpha1.AgentTier{Count: 10}},
		Max:  agentzv1alpha1.TierSpec{Agents: agentzv1alpha1.AgentTier{Count: 25}},
	}
	custom := agentzv1alpha1.TierSpec{Agents: agentzv1alpha1.AgentTier{Count: 50}}
	counts := map[agentzv1alpha1.Tier]int32{
		"":                        2,
		agentzv1alpha1.TierFree:   2,
		agentzv1alpha1.TierPro:    10,
		agentzv1alpha1.TierMax:    25,
		agentzv1alpha1.TierCustom: 50,
	}
	for tier, want := range counts {
		tenant := &agentzv1alpha1.Tenant{Spec: agentzv1alpha1.TenantSpec{Tier: tier, TierSpec: &custom}}
		got, err := tiers.For(tenant)
		if err != nil {
			t.Fatalf("For(%q): %v", tier, err)
		}
		if got.Agents.Count != want {
			t.Errorf("For(%q) count = %d, want %d", tier, got.Agents.Count, want)
		}
	}
	customWithoutSpec := &agentzv1alpha1.Tenant{Spec: agentzv1alpha1.TenantSpec{Tier: agentzv1alpha1.TierCustom}}
	if _, err := tiers.For(customWithoutSpec); err == nil {
		t.Fatal("For() resolved a custom tier without a tierSpec")
	}
}

func TestTierChanged(t *testing.T) {
	t.Parallel()
	placed := agentzv1alpha1.TierSpec{Placement: agentzv1alpha1.Placement{NodeSelector: map[string]string{"pool": "acme"}}}
	cases := map[string]tenantUpdate{
		"tier":      {update: func(t *agentzv1alpha1.Tenant) { t.Spec.Tier = agentzv1alpha1.TierPro }, want: true},
		"tierSpec":  {update: func(t *agentzv1alpha1.Tenant) { t.Spec.TierSpec = &placed }, want: true},
		"other":     {update: func(t *agentzv1alpha1.Tenant) { t.Spec.AllowClaudeSubscription = true }},
		"status":    {update: func(t *agentzv1alpha1.Tenant) { t.Status.Namespace = "org-a" }},
		"unchanged": {update: func(*agentzv1alpha1.Tenant) {}},
	}
	for name, tc := range cases {
		old := &agentzv1alpha1.Tenant{Spec: agentzv1alpha1.TenantSpec{Tier: agentzv1alpha1.TierFree}}
		updated := old.DeepCopy()
		tc.update(updated)
		if got := TierChanged.Update(event.UpdateEvent{ObjectOld: old, ObjectNew: updated}); got != tc.want {
			t.Errorf("%s: TierChanged = %v, want %v", name, got, tc.want)
		}
	}
}
