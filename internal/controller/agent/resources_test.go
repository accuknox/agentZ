package agent

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierr "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/accuknox/agentz/internal/resources"
	"github.com/accuknox/agentz/internal/skill"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

func requirements(cpu, request, limit string) corev1.ResourceRequirements {
	r := corev1.ResourceRequirements{
		Requests: corev1.ResourceList{corev1.ResourceMemory: resource.MustParse(request)},
		Limits:   corev1.ResourceList{corev1.ResourceMemory: resource.MustParse(limit)},
	}
	if cpu != "" {
		r.Requests[corev1.ResourceCPU] = resource.MustParse(cpu)
	}
	return r
}

var tenantPods = resources.TenantPods{
	Sinjector:  requirements("5m", "32Mi", "128Mi"),
	NixJob:     requirements("100m", "256Mi", "2Gi"),
	Filesystem: requirements("", "16Mi", "64Mi"),
	Browser:    requirements("", "128Mi", "1Gi"),
	Init:       requirements("", "8Mi", "48Mi"),
}

func tierSpec(count int32, cpu, request, limit, priorityClass string) agentzv1alpha1.TierSpec {
	return agentzv1alpha1.TierSpec{Agents: agentzv1alpha1.AgentTier{
		Count:             count,
		Request:           agentzv1alpha1.ComputeResources{CPU: resource.MustParse(cpu), Memory: resource.MustParse(request)},
		Limit:             agentzv1alpha1.MemoryLimit{Memory: resource.MustParse(limit)},
		PriorityClassName: priorityClass,
	}}
}

var tiers = resources.Tiers{
	Free: tierSpec(2, "10m", "256Mi", "1Gi", "agentz-agent-free"),
	Pro:  tierSpec(10, "25m", "512Mi", "2Gi", "agentz-agent-paid"),
	Max:  tierSpec(25, "100m", "1Gi", "4Gi", "agentz-agent-paid"),
}

const tenantName = "org-test"

func newSizingReconciler(t *testing.T, tenant agentzv1alpha1.TenantSpec) (*Reconciler, client.Client) {
	t.Helper()
	scheme := runtime.NewScheme()
	utilruntime.Must(corev1.AddToScheme(scheme))
	utilruntime.Must(appsv1.AddToScheme(scheme))
	utilruntime.Must(batchv1.AddToScheme(scheme))
	utilruntime.Must(agentzv1alpha1.AddToScheme(scheme))
	c := fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(&agentzv1alpha1.Agent{}).WithObjects(
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{
			Name: tenantName,
			Labels: map[string]string{
				agentzv1alpha1.TenantNameLabel:           tenantName,
				agentzv1alpha1.TenantOrganizationIDLabel: tenantName,
			},
		}},
		&agentzv1alpha1.Tenant{ObjectMeta: metav1.ObjectMeta{Name: tenantName}, Spec: tenant},
	).Build()
	return &Reconciler{
		Client: c,
		Scheme: scheme,
		Config: RuntimeConfig{
			AgentDefaultImage: "agent:test",
			BrowserImage:      "browser:test",
			ControllerImage:   "controller:test",
			TenantPods:        tenantPods,
			Tiers:             tiers,
		},
	}, c
}

func sizingAgent(spec agentzv1alpha1.AgentSpec) *agentzv1alpha1.Agent {
	return &agentzv1alpha1.Agent{
		ObjectMeta: metav1.ObjectMeta{Name: "agent", Namespace: tenantName, UID: "agent-uid"},
		Spec:       spec,
	}
}

func assertResources(t *testing.T, containers []corev1.Container, want map[string]corev1.ResourceRequirements) {
	t.Helper()
	if len(containers) != len(want) {
		t.Fatalf("got %d containers, want %d", len(containers), len(want))
	}
	for _, container := range containers {
		if !equality.Semantic.DeepEqual(container.Resources, want[container.Name]) {
			t.Errorf("%s resources = %+v, want %+v", container.Name, container.Resources, want[container.Name])
		}
	}
}

func TestSinjectorAndPackageJobUseTenantPodSizing(t *testing.T) {
	t.Parallel()
	r, c := newSizingReconciler(t, agentzv1alpha1.TenantSpec{})
	agt := sizingAgent(agentzv1alpha1.AgentSpec{})
	if err := r.reconcileSinjectorDeployment(t.Context(), agt, tiers.Free, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := r.reconcilePackageJob(t.Context(), agt, sandboxConfig{Packages: []string{"git"}}, agentzv1alpha1.Placement{}); err != nil {
		t.Fatal(err)
	}

	sinjector := &appsv1.Deployment{}
	if err := c.Get(t.Context(), client.ObjectKey{Namespace: agt.Namespace, Name: sinjectorName(agt)}, sinjector); err != nil {
		t.Fatal(err)
	}
	assertResources(t, sinjector.Spec.Template.Spec.Containers, map[string]corev1.ResourceRequirements{
		"sinjector": tenantPods.Sinjector,
	})

	job := &batchv1.Job{}
	if err := c.Get(t.Context(), client.ObjectKey{Namespace: agt.Namespace, Name: packageJobName(agt)}, job); err != nil {
		t.Fatal(err)
	}
	pod := job.Spec.Template.Spec
	assertResources(t, append(pod.InitContainers, pod.Containers...), map[string]corev1.ResourceRequirements{
		immutableSkillsInitName: tenantPods.NixJob,
		"nix-prepare":           tenantPods.NixJob,
	})
}

func podResources(cpu, request, limit string) *corev1.ResourceRequirements {
	return &corev1.ResourceRequirements{
		Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse(cpu), corev1.ResourceMemory: resource.MustParse(request)},
		Limits:   corev1.ResourceList{corev1.ResourceMemory: resource.MustParse(limit)},
	}
}

func reconcileAgentPod(t *testing.T, r *Reconciler, c client.Client, agt *agentzv1alpha1.Agent) corev1.PodSpec {
	t.Helper()
	tier, err := r.Config.Tiers.ForNamespace(t.Context(), c, agt.Namespace)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.reconcileDeployment(t.Context(), agt, tier, 1, "hash", sandboxConfig{Packages: []string{"git"}}); err != nil {
		t.Fatal(err)
	}
	deployment := &appsv1.Deployment{}
	if err := c.Get(t.Context(), client.ObjectKeyFromObject(agt), deployment); err != nil {
		t.Fatal(err)
	}
	return deployment.Spec.Template.Spec
}

func TestAgentPodResourcesFollowTier(t *testing.T) {
	t.Parallel()
	custom := tierSpec(50, "200m", "2Gi", "8Gi", "")
	cases := map[string]struct {
		tenant     agentzv1alpha1.TenantSpec
		override   corev1.ResourceRequirements
		pod        *corev1.ResourceRequirements
		browserMax string
	}{
		"free":   {tenant: agentzv1alpha1.TenantSpec{Tier: agentzv1alpha1.TierFree}, pod: podResources("10m", "256Mi", "1Gi"), browserMax: "1Gi"},
		"pro":    {tenant: agentzv1alpha1.TenantSpec{Tier: agentzv1alpha1.TierPro}, pod: podResources("25m", "512Mi", "2Gi"), browserMax: "1Gi"},
		"max":    {tenant: agentzv1alpha1.TenantSpec{Tier: agentzv1alpha1.TierMax}, pod: podResources("100m", "1Gi", "4Gi"), browserMax: "1Gi"},
		"custom": {tenant: agentzv1alpha1.TenantSpec{Tier: agentzv1alpha1.TierCustom, TierSpec: &custom}, pod: podResources("200m", "2Gi", "8Gi"), browserMax: "1Gi"},
		"override": {
			tenant:     agentzv1alpha1.TenantSpec{Tier: agentzv1alpha1.TierMax},
			override:   *podResources("500m", "800Mi", "800Mi"),
			pod:        podResources("500m", "800Mi", "800Mi"),
			browserMax: "800Mi",
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, c := newSizingReconciler(t, tc.tenant)
			pod := reconcileAgentPod(t, r, c, sizingAgent(agentzv1alpha1.AgentSpec{
				Resources: tc.override,
				Browser:   agentzv1alpha1.BrowserConfig{Enabled: true},
			}))
			if !equality.Semantic.DeepEqual(pod.Resources, tc.pod) {
				t.Fatalf("pod resources = %+v, want %+v", pod.Resources, tc.pod)
			}
			browser := tenantPods.Browser.DeepCopy()
			browser.Limits[corev1.ResourceMemory] = resource.MustParse(tc.browserMax)
			assertResources(t, pod.InitContainers, map[string]corev1.ResourceRequirements{
				homeInitName:       tenantPods.Init,
				"nix-store-init":   tenantPods.Init,
				"nix-runtime-init": tenantPods.Init,
				"browser-profile":  tenantPods.Init,
			})
			assertResources(t, pod.Containers, map[string]corev1.ResourceRequirements{
				"agent":                 {},
				filesystemContainerName: tenantPods.Filesystem,
				"browser":               *browser,
			})
		})
	}
}

func TestAgentPodFollowsTierChange(t *testing.T) {
	t.Parallel()
	r, c := newSizingReconciler(t, agentzv1alpha1.TenantSpec{Tier: agentzv1alpha1.TierFree})
	agt := sizingAgent(agentzv1alpha1.AgentSpec{})
	reconcileAgentPod(t, r, c, agt)

	var tenant agentzv1alpha1.Tenant
	if err := c.Get(t.Context(), client.ObjectKey{Name: tenantName}, &tenant); err != nil {
		t.Fatal(err)
	}
	tenant.Spec.Tier = agentzv1alpha1.TierMax
	if err := c.Update(t.Context(), &tenant); err != nil {
		t.Fatal(err)
	}
	r.Config.Tiers.Max = tierSpec(25, "150m", "1536Mi", "6Gi", "agentz-agent-paid")

	pod := reconcileAgentPod(t, r, c, agt)
	if want := podResources("150m", "1536Mi", "6Gi"); !equality.Semantic.DeepEqual(pod.Resources, want) {
		t.Fatalf("pod resources after tier change = %+v, want %+v", pod.Resources, want)
	}
}

func TestAgentAndSinjectorPodsCarryTierPriorityClass(t *testing.T) {
	t.Parallel()
	unclassed := tierSpec(1, "10m", "256Mi", "1Gi", "")
	cases := map[string]struct {
		tenant agentzv1alpha1.TenantSpec
		class  string
	}{
		"free":  {tenant: agentzv1alpha1.TenantSpec{Tier: agentzv1alpha1.TierFree}, class: "agentz-agent-free"},
		"max":   {tenant: agentzv1alpha1.TenantSpec{Tier: agentzv1alpha1.TierMax}, class: "agentz-agent-paid"},
		"empty": {tenant: agentzv1alpha1.TenantSpec{Tier: agentzv1alpha1.TierCustom, TierSpec: &unclassed}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, c := newSizingReconciler(t, tc.tenant)
			agt := sizingAgent(agentzv1alpha1.AgentSpec{})
			pod := reconcileAgentPod(t, r, c, agt)
			if pod.PriorityClassName != tc.class {
				t.Errorf("agent priorityClassName = %q, want %q", pod.PriorityClassName, tc.class)
			}

			tier, err := r.Config.Tiers.ForNamespace(t.Context(), c, agt.Namespace)
			if err != nil {
				t.Fatal(err)
			}
			if err := r.reconcileSinjectorDeployment(t.Context(), agt, tier, 1); err != nil {
				t.Fatal(err)
			}
			sinjector := &appsv1.Deployment{}
			if err := c.Get(t.Context(), client.ObjectKey{Namespace: agt.Namespace, Name: sinjectorName(agt)}, sinjector); err != nil {
				t.Fatal(err)
			}
			if got := sinjector.Spec.Template.Spec.PriorityClassName; got != tc.class {
				t.Errorf("sinjector priorityClassName = %q, want %q", got, tc.class)
			}
		})
	}
}

func TestRefusedPodCreateDegradesAgent(t *testing.T) {
	t.Parallel()
	const refusal = `pods "agent-7c9f" is forbidden: no PriorityClass with name agentz-agent-free was found`
	cases := map[string]struct {
		deployment string
		reconcile  func(*Reconciler, *agentzv1alpha1.Agent, agentzv1alpha1.TierSpec) error
	}{
		"agent": {
			deployment: "agent",
			reconcile: func(r *Reconciler, agt *agentzv1alpha1.Agent, tier agentzv1alpha1.TierSpec) error {
				return r.reconcileDeployment(t.Context(), agt, tier, 1, "hash", sandboxConfig{})
			},
		},
		"sinjector": {
			deployment: "agent-sinjector",
			reconcile: func(r *Reconciler, agt *agentzv1alpha1.Agent, tier agentzv1alpha1.TierSpec) error {
				if err := r.reconcileSinjectorDeployment(t.Context(), agt, tier, 1); err != nil {
					return err
				}
				_, err := r.sinjectorReady(t.Context(), agt)
				return err
			},
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, c := newSizingReconciler(t, agentzv1alpha1.TenantSpec{Tier: agentzv1alpha1.TierFree})
			agt := sizingAgent(agentzv1alpha1.AgentSpec{})
			refused := &appsv1.Deployment{
				ObjectMeta: metav1.ObjectMeta{Name: tc.deployment, Namespace: agt.Namespace},
				Status: appsv1.DeploymentStatus{Conditions: []appsv1.DeploymentCondition{{
					Type:    appsv1.DeploymentReplicaFailure,
					Status:  corev1.ConditionTrue,
					Reason:  "FailedCreate",
					Message: refusal,
				}}},
			}
			for _, obj := range []client.Object{agt, refused} {
				if err := c.Create(t.Context(), obj); err != nil {
					t.Fatal(err)
				}
			}

			tier, err := r.Config.Tiers.ForNamespace(t.Context(), c, agt.Namespace)
			if err != nil {
				t.Fatal(err)
			}
			err = tc.reconcile(r, agt, tier)
			if !errors.Is(err, errPodCreateFailed) {
				t.Fatalf("reconcile error = %v, want %v", err, errPodCreateFailed)
			}
			if err := r.setDegradedStatus(t.Context(), client.ObjectKeyFromObject(agt), agt.Generation, err); err != nil {
				t.Fatal(err)
			}

			if err := c.Get(t.Context(), client.ObjectKeyFromObject(agt), agt); err != nil {
				t.Fatal(err)
			}
			degraded := meta.FindStatusCondition(agt.Status.Conditions, agentzv1alpha1.ConditionTypeDegraded.String())
			if degraded == nil || degraded.Status != metav1.ConditionTrue || degraded.Reason != agentzv1alpha1.ReasonPodCreateFailed {
				t.Fatalf("Degraded condition = %+v, want True with reason %s", degraded, agentzv1alpha1.ReasonPodCreateFailed)
			}
			for _, want := range []string{tc.deployment, `priorityClassName "agentz-agent-free"`, refusal} {
				if !strings.Contains(degraded.Message, want) {
					t.Errorf("Degraded message %q does not contain %q", degraded.Message, want)
				}
			}
		})
	}
}

func TestTenantChangeEnqueuesItsAgents(t *testing.T) {
	t.Parallel()
	r, c := newSizingReconciler(t, agentzv1alpha1.TenantSpec{})
	objects := []client.Object{
		sizingAgent(agentzv1alpha1.AgentSpec{}),
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{
			Name:   "ws-test",
			Labels: map[string]string{agentzv1alpha1.TenantOrganizationIDLabel: tenantName},
		}},
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{
			Name:   "ws-other",
			Labels: map[string]string{agentzv1alpha1.TenantOrganizationIDLabel: "org-other"},
		}},
		&agentzv1alpha1.Agent{ObjectMeta: metav1.ObjectMeta{Name: "a", Namespace: "ws-test"}},
		&agentzv1alpha1.Agent{ObjectMeta: metav1.ObjectMeta{Name: "b", Namespace: "ws-other"}},
	}
	for _, obj := range objects {
		if err := c.Create(t.Context(), obj); err != nil {
			t.Fatal(err)
		}
	}

	tenant := &agentzv1alpha1.Tenant{ObjectMeta: metav1.ObjectMeta{Name: tenantName}}
	got := r.agentsForTenant(t.Context(), tenant)
	want := []reconcile.Request{
		{NamespacedName: types.NamespacedName{Namespace: tenantName, Name: "agent"}},
		{NamespacedName: types.NamespacedName{Namespace: "ws-test", Name: "a"}},
	}
	slices.SortFunc(got, func(a, b reconcile.Request) int { return strings.Compare(a.String(), b.String()) })
	if !slices.Equal(got, want) {
		t.Fatalf("agentsForTenant() = %v, want %v", got, want)
	}
}

func TestTierPlacementLandsOnAgentPods(t *testing.T) {
	t.Parallel()
	placement := agentzv1alpha1.Placement{
		NodeSelector: map[string]string{"pool": "acme"},
		Tolerations: []corev1.Toleration{{
			Key: "dedicated", Operator: corev1.TolerationOpEqual, Value: "acme", Effect: corev1.TaintEffectNoSchedule,
		}},
	}
	custom := tierSpec(5, "10m", "256Mi", "1Gi", "")
	custom.Placement = placement
	r, c := newSizingReconciler(t, agentzv1alpha1.TenantSpec{Tier: agentzv1alpha1.TierCustom, TierSpec: &custom})
	agt := sizingAgent(agentzv1alpha1.AgentSpec{})
	envCfg := sandboxConfig{Packages: []string{"git"}}

	reconcile := func() map[string]corev1.PodSpec {
		t.Helper()
		tier, err := r.Config.Tiers.ForNamespace(t.Context(), c, agt.Namespace)
		if err != nil {
			t.Fatal(err)
		}
		if err := r.reconcileDeployment(t.Context(), agt, tier, 1, "hash", envCfg); err != nil {
			t.Fatal(err)
		}
		if err := r.reconcileSinjectorDeployment(t.Context(), agt, tier, 1); err != nil {
			t.Fatal(err)
		}
		if _, err := r.reconcilePackageJob(t.Context(), agt, envCfg, tier.Placement); err != nil {
			t.Fatal(err)
		}
		pods := map[string]corev1.PodSpec{}
		for _, name := range []string{agt.Name, sinjectorName(agt)} {
			deployment := &appsv1.Deployment{}
			if err := c.Get(t.Context(), client.ObjectKey{Namespace: agt.Namespace, Name: name}, deployment); err != nil {
				t.Fatal(err)
			}
			pods[name] = deployment.Spec.Template.Spec
		}
		job := &batchv1.Job{}
		err = c.Get(t.Context(), client.ObjectKey{Namespace: agt.Namespace, Name: packageJobName(agt)}, job)
		if apierr.IsNotFound(err) {
			return pods
		}
		if err != nil {
			t.Fatal(err)
		}
		pods[job.Name] = job.Spec.Template.Spec
		return pods
	}
	assertPlacement := func(pods map[string]corev1.PodSpec, want agentzv1alpha1.Placement) {
		t.Helper()
		for name, pod := range pods {
			if !equality.Semantic.DeepEqual(pod.NodeSelector, want.NodeSelector) || !equality.Semantic.DeepEqual(pod.Tolerations, want.Tolerations) {
				t.Errorf("%s placement = %v %v, want %v %v", name, pod.NodeSelector, pod.Tolerations, want.NodeSelector, want.Tolerations)
			}
		}
	}

	pods := reconcile()
	if len(pods) != 3 {
		t.Fatalf("got pods %v, want Agent, sinjector and package Job", slices.Collect(maps.Keys(pods)))
	}
	assertPlacement(pods, placement)

	var tenant agentzv1alpha1.Tenant
	if err := c.Get(t.Context(), client.ObjectKey{Name: tenantName}, &tenant); err != nil {
		t.Fatal(err)
	}
	tenant.Spec.TierSpec.Placement = agentzv1alpha1.Placement{}
	if err := c.Update(t.Context(), &tenant); err != nil {
		t.Fatal(err)
	}
	pods = reconcile()
	if _, ok := pods[packageJobName(agt)]; ok {
		t.Fatal("a placement change kept the package Job instead of replacing it")
	}
	assertPlacement(pods, agentzv1alpha1.Placement{})
	pods = reconcile()
	if _, ok := pods[packageJobName(agt)]; !ok {
		t.Fatal("package Job was not recreated")
	}
	assertPlacement(pods, agentzv1alpha1.Placement{})
}

func TestPackageJobHashIgnoresEmptyPlacement(t *testing.T) {
	t.Parallel()
	got, err := packageJobHash("init:test", "", skill.Config{}, sandboxConfig{Packages: []string{"git"}}, agentzv1alpha1.Placement{})
	if err != nil {
		t.Fatal(err)
	}
	before := `{"image":"init:test","nixCacheEndpoint":"","s3Endpoint":"","region":"","bucket":"","packages":["git"],"skills":null}`
	if want := fmt.Sprintf("%x", sha256.Sum256([]byte(before))); got != want {
		t.Fatalf("hash without placement = %s, want the hash Jobs had before placement existed (%s)", got, want)
	}
}
