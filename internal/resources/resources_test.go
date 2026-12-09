package resources

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"sigs.k8s.io/controller-runtime/pkg/event"

	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

const maxTier = `  max:
    agents: {count: 25, request: {cpu: 100m, memory: 1Gi}, limit: {memory: 4Gi}, priorityClassName: agentz-agent-paid}
    steps: {quota: {resources: {cpu: "16", memory: 32Gi}, subAgentSessions: 16, scriptPods: 32}, request: {cpu: "1", memory: 1Gi}, limit: {memory: 4Gi}, priorityClassName: agentz-step}
`

const valid = `
tiers:
  free:
    agents: {count: 2, request: {cpu: 10m, memory: 256Mi}, limit: {memory: 1Gi}, priorityClassName: agentz-agent-free, idleTimeout: 30m}
    steps: {quota: {resources: {cpu: "1", memory: 2Gi}, subAgentSessions: 1, scriptPods: 2}, request: {cpu: 250m, memory: 256Mi}, limit: {memory: 1Gi}, priorityClassName: agentz-step}
  pro:
    agents: {count: 10, request: {cpu: 25m, memory: 512Mi}, limit: {memory: 2Gi}, priorityClassName: agentz-agent-paid, idleTimeout: 2h}
    steps: {quota: {resources: {cpu: "4", memory: 8Gi}, subAgentSessions: 4, scriptPods: 8}, request: {cpu: 500m, memory: 512Mi}, limit: {memory: 2Gi}, priorityClassName: agentz-step}
` + maxTier + `tenantPods:
  sinjector: {requests: {cpu: 5m, memory: 32Mi}, limits: {memory: 128Mi}}
  extauth: {requests: {cpu: 5m, memory: 32Mi}, limits: {memory: 128Mi}}
  proxy: {requests: {cpu: 5m, memory: 16Mi}, limits: {memory: 128Mi}}
  skillsJob: {requests: {cpu: 10m, memory: 32Mi}, limits: {memory: 256Mi}}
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

func TestLoadRejects(t *testing.T) {
	t.Parallel()
	cases := map[string]rejectCase{
		"unknown pod": {
			content: valid + "  sinjecter: {}\n",
			want:    `unknown field "sinjecter"`,
		},
		"missing pod": {
			content: strings.Replace(valid, "  init:", "  #init:", 1),
			want:    "tenantPods.init.requests[memory]: Required value",
		},
		"request above limit": {
			content: strings.Replace(valid, "memory: 32Mi}, limits: {memory: 256Mi", "memory: 4Gi}, limits: {memory: 256Mi", 1),
			want:    "tenantPods.skillsJob.requests[memory]: Invalid value: \"4Gi\": must not exceed the memory limit",
		},
		"CPU limit": {
			content: strings.Replace(valid, "limits: {memory: 1Gi}", "limits: {cpu: 1, memory: 1Gi}", 1),
			want:    "tenantPods.browser.limits[cpu]: Forbidden",
		},
		"missing tier": {
			content: strings.Replace(valid, maxTier, "", 1),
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
		"tier idle timeout too short": {
			content: strings.Replace(valid, "idleTimeout: 30m", "idleTimeout: 1m", 1),
			want:    "tiers.free.agents.idleTimeout: Invalid value",
		},
		"step without CPU request": {
			content: strings.Replace(valid, "request: {cpu: 500m, memory: 512Mi}", "request: {memory: 512Mi}", 1),
			want:    "tiers.pro.steps.request.cpu: Invalid value",
		},
		"step limit below request": {
			content: strings.Replace(
				valid,
				"request: {cpu: 250m, memory: 256Mi}, limit: {memory: 1Gi}",
				"request: {cpu: 250m, memory: 256Mi}, limit: {memory: 128Mi}",
				1,
			),
			want: "tiers.free.steps.limit.memory: Invalid value",
		},
		"negative step pods": {
			content: strings.Replace(valid, "scriptPods: 2", "scriptPods: -1", 1),
			want:    "tiers.free.steps.quota.scriptPods: Invalid value: -1: must not be negative",
		},
		"step request beyond the quota": {
			content: strings.Replace(valid, `resources: {cpu: "1", memory: 2Gi}`, `resources: {cpu: 100m, memory: 2Gi}`, 1),
			want:    `tiers.free.steps.quota.resources.cpu: Invalid value: "100m": must be at least 250m`,
		},
		"step quota without room for the init container": {
			content: strings.NewReplacer(
				"memory: 2Gi}, subAgentSessions", "memory: 8Mi}, subAgentSessions",
				"{cpu: 250m, memory: 256Mi}", "{cpu: 250m, memory: 1Mi}",
			).Replace(valid),
			want: `tiers.free.steps.quota.resources.memory: Invalid value: "8Mi": must be at least 16Mi`,
		},
		"tier tolerations without nodeSelector": {
			content: strings.Replace(valid, "  pro:\n", "    placement: {tolerations: [{key: pool, operator: Exists}]}\n  pro:\n", 1),
			want:    "tiers.free.placement.nodeSelector: Required value",
		},
		"tier without room for the browser": {
			content: strings.Replace(valid, "request: {cpu: 10m, memory: 256Mi}", "request: {cpu: 10m, memory: 128Mi}", 1),
			want:    `tiers.free.agents.request[memory]: Invalid value: "128Mi": must be at least 144Mi`,
		},
		"tier without room for an init container": {
			content: strings.Replace(valid, "init: {requests: {memory: 16Mi}", "init: {requests: {cpu: 50m, memory: 16Mi}", 1),
			want:    `tiers.free.agents.request[cpu]: Invalid value: "10m": must be at least 50m`,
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

func TestTierChanged(t *testing.T) {
	t.Parallel()
	placed := agentzv1alpha1.TierSpec{Placement: agentzv1alpha1.Placement{NodeSelector: map[string]string{"pool": "acme"}}}
	cases := map[string]tenantUpdate{
		"tier": {
			update: func(t *agentzv1alpha1.Tenant) { t.Spec.Tier = agentzv1alpha1.TierPro },
			want:   true,
		},
		"tierSpec": {
			update: func(t *agentzv1alpha1.Tenant) { t.Spec.TierSpec = &placed },
			want:   true,
		},
		"other": {update: func(t *agentzv1alpha1.Tenant) { t.Spec.AllowClaudeSubscription = true }},
	}
	for name, tc := range cases {
		old := &agentzv1alpha1.Tenant{Spec: agentzv1alpha1.TenantSpec{Tier: agentzv1alpha1.TierFree}}
		updated := old.DeepCopy()
		tc.update(updated)
		got := TierChanged.Update(event.UpdateEvent{ObjectOld: old, ObjectNew: updated})
		if got != tc.want {
			t.Errorf("%s: TierChanged = %v, want %v", name, got, tc.want)
		}
	}
}
