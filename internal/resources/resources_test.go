package resources

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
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

func TestLoad(t *testing.T) {
	t.Parallel()
	cfg, err := Load(write(t, valid))
	if err != nil {
		t.Fatal(err)
	}
	got := cfg.TenantPods.NixJob.Limits.Memory()
	if !got.Equal(resource.MustParse("2Gi")) {
		t.Fatalf("nix Job memory limit = %s, want 2Gi", got)
	}
	if got := cfg.Tiers.Pro.Agents.IdleTimeout.Duration; got != 2*time.Hour {
		t.Fatalf("pro idle timeout = %s, want 2h", got)
	}
	if got := cfg.Tiers.Max.Agents.IdleTimeout.Duration; got != 0 {
		t.Fatalf("max idle timeout = %s, want always on", got)
	}
}

func TestLoadRejects(t *testing.T) {
	t.Parallel()
	cases := map[string]struct{ content, want string }{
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
			content: strings.Replace(valid, "limit: {memory: 1Gi}, priorityClassName: agentz-agent-free", "limit: {memory: 128Mi}, priorityClassName: agentz-agent-free", 1),
			want:    "tiers.free.agents.limit.memory: Invalid value",
		},
		"tier CPU limit": {
			content: strings.Replace(valid, "limit: {memory: 4Gi}", "limit: {cpu: 1, memory: 4Gi}", 1),
			want:    `unknown field "cpu"`,
		},
		"tier tolerations without nodeSelector": {
			content: strings.Replace(valid, "idleTimeout: 30m}\n", "idleTimeout: 30m}\n    placement: {tolerations: [{key: pool, operator: Exists}]}\n", 1),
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
	if _, err := Load(filepath.Join(t.TempDir(), "missing.yaml")); err == nil {
		t.Fatal("Load() accepted a missing file")
	}
}

func TestTiersFor(t *testing.T) {
	t.Parallel()
	tier := func(count int32) agentzv1alpha1.TierSpec {
		return agentzv1alpha1.TierSpec{Agents: agentzv1alpha1.AgentTier{Count: count}}
	}
	tiers := Tiers{Free: tier(2), Pro: tier(10), Max: tier(25)}
	custom := tier(50)
	cases := map[agentzv1alpha1.Tier]struct {
		tierSpec *agentzv1alpha1.TierSpec
		want     int32
	}{
		"":                        {want: 2},
		agentzv1alpha1.TierFree:   {want: 2},
		agentzv1alpha1.TierPro:    {want: 10},
		agentzv1alpha1.TierMax:    {want: 25},
		agentzv1alpha1.TierCustom: {tierSpec: &custom, want: 50},
	}
	for name, tc := range cases {
		tenant := &agentzv1alpha1.Tenant{
			ObjectMeta: metav1.ObjectMeta{Name: "org-a"},
			Spec:       agentzv1alpha1.TenantSpec{Tier: name, TierSpec: tc.tierSpec},
		}
		got, err := tiers.For(tenant)
		if err != nil {
			t.Fatalf("For(%q): %v", name, err)
		}
		if got.Agents.Count != tc.want {
			t.Errorf("For(%q) count = %d, want %d", name, got.Agents.Count, tc.want)
		}
	}
	customWithoutSpec := &agentzv1alpha1.Tenant{Spec: agentzv1alpha1.TenantSpec{Tier: agentzv1alpha1.TierCustom}}
	if _, err := tiers.For(customWithoutSpec); err == nil {
		t.Fatal("For() resolved a custom tier without a tierSpec")
	}
}

func TestTiersForNamespace(t *testing.T) {
	t.Parallel()
	org := agentzv1alpha1.ScopeNamespace(agentzv1alpha1.ResourceScopeOrganisation, "a")
	ws := agentzv1alpha1.ScopeNamespace(agentzv1alpha1.ResourceScopeWorkspace, "a")
	custom := agentzv1alpha1.TierSpec{
		Agents:    agentzv1alpha1.AgentTier{Count: 50},
		Placement: agentzv1alpha1.Placement{NodeSelector: map[string]string{"pool": "acme"}},
	}
	scheme := runtime.NewScheme()
	utilruntime.Must(corev1.AddToScheme(scheme))
	utilruntime.Must(agentzv1alpha1.AddToScheme(scheme))
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{
			Name:   org,
			Labels: map[string]string{agentzv1alpha1.TenantNameLabel: org},
		}},
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{
			Name: ws,
			Labels: map[string]string{
				agentzv1alpha1.WorkspaceNameLabel:        ws,
				agentzv1alpha1.TenantOrganizationIDLabel: org,
			},
		}},
		&agentzv1alpha1.Workspace{
			ObjectMeta: metav1.ObjectMeta{Name: ws},
			Spec:       agentzv1alpha1.WorkspaceSpec{OrganizationID: "a"},
		},
		&agentzv1alpha1.Tenant{
			ObjectMeta: metav1.ObjectMeta{Name: org},
			Spec:       agentzv1alpha1.TenantSpec{Tier: agentzv1alpha1.TierCustom, TierSpec: &custom},
		},
	).Build()
	for _, namespace := range []string{org, ws} {
		got, err := (Tiers{}).ForNamespace(t.Context(), c, namespace)
		if err != nil {
			t.Fatalf("ForNamespace(%s): %v", namespace, err)
		}
		if got.Placement.NodeSelector["pool"] != "acme" {
			t.Errorf("ForNamespace(%s) = %+v, want the custom tier", namespace, got)
		}
	}
	if _, err := (Tiers{}).ForNamespace(t.Context(), c, "default"); err == nil {
		t.Fatal("ForNamespace() resolved a namespace no Tenant owns")
	}
}

func TestTierChanged(t *testing.T) {
	t.Parallel()
	placed := agentzv1alpha1.TierSpec{Placement: agentzv1alpha1.Placement{NodeSelector: map[string]string{"pool": "acme"}}}
	cases := map[string]struct {
		update func(*agentzv1alpha1.Tenant)
		want   bool
	}{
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
