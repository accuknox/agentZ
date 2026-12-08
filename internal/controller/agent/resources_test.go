package agent

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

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
		Count: count,
		Request: agentzv1alpha1.ComputeResources{
			CPU:    resource.MustParse(cpu),
			Memory: resource.MustParse(request),
		},
		Limit:             agentzv1alpha1.MemoryLimit{Memory: resource.MustParse(limit)},
		PriorityClassName: priorityClass,
	}}
}

var tiers = resources.Tiers{
	Free: tierSpec(2, "10m", "256Mi", "1Gi", "agentz-agent-free"),
}

const tenantName = "org-test"

// podSizingCase sizes an Agent pod from the free tier or an override, and
// caps the browser's memory limit at browserMax.
type podSizingCase struct {
	override   corev1.ResourceRequirements
	pod        *corev1.ResourceRequirements
	browserMax string
}

// refusedPodCase reconciles a Deployment whose pod create the API server
// refuses.
type refusedPodCase struct {
	deployment string
	reconcile  func(*Reconciler, *agentzv1alpha1.Agent, agentzv1alpha1.TierSpec) error
}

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
		&agentzv1alpha1.Tenant{
			ObjectMeta: metav1.ObjectMeta{Name: tenantName},
			Spec:       tenant,
		},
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

func podResources(cpu, request, limit string) *corev1.ResourceRequirements {
	return &corev1.ResourceRequirements{
		Requests: corev1.ResourceList{
			corev1.ResourceCPU:    resource.MustParse(cpu),
			corev1.ResourceMemory: resource.MustParse(request),
		},
		Limits: corev1.ResourceList{corev1.ResourceMemory: resource.MustParse(limit)},
	}
}

func reconcileAgentPod(t *testing.T, r *Reconciler, c client.Client, agt *agentzv1alpha1.Agent) corev1.PodSpec {
	t.Helper()
	tier, err := r.Config.Tiers.ForNamespace(t.Context(), c, agt.Namespace)
	if err != nil {
		t.Fatal(err)
	}
	envCfg := sandboxConfig{Packages: []string{"git"}}
	if err := r.reconcileDeployment(t.Context(), agt, tier, 1, "hash", envCfg); err != nil {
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
	cases := map[string]podSizingCase{
		"tier": {pod: podResources("10m", "256Mi", "1Gi"), browserMax: "1Gi"},
		"override": {
			override:   *podResources("500m", "800Mi", "800Mi"),
			pod:        podResources("500m", "800Mi", "800Mi"),
			browserMax: "800Mi",
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, c := newSizingReconciler(t, agentzv1alpha1.TenantSpec{Tier: agentzv1alpha1.TierFree})
			pod := reconcileAgentPod(t, r, c, sizingAgent(agentzv1alpha1.AgentSpec{
				Resources: tc.override,
				Browser:   agentzv1alpha1.BrowserConfig{Enabled: true},
			}))
			if !equality.Semantic.DeepEqual(pod.Resources, tc.pod) {
				t.Fatalf("pod resources = %+v, want %+v", pod.Resources, tc.pod)
			}
			browser := tenantPods.Browser.DeepCopy()
			browser.Limits[corev1.ResourceMemory] = resource.MustParse(tc.browserMax)
			want := map[string]corev1.ResourceRequirements{
				"agent":                 {},
				filesystemContainerName: tenantPods.Filesystem,
				"browser":               *browser,
			}
			for _, container := range pod.Containers {
				if !equality.Semantic.DeepEqual(container.Resources, want[container.Name]) {
					t.Errorf("%s resources = %+v, want %+v", container.Name, container.Resources, want[container.Name])
				}
			}
		})
	}
}

// TestAgentPodsKubernetesAccepts builds Agent pods whose sizing passes
// validation and checks them against Kubernetes's pod-level resource rules:
// the pod's requests cover what its other containers request, and no
// container's limit exceeds the pod's.
func TestAgentPodsKubernetesAccepts(t *testing.T) {
	t.Parallel()
	smallest := func(browser bool) corev1.ResourceRequirements {
		requests := corev1.ResourceList{
			corev1.ResourceCPU:    resource.MustParse("1m"),
			corev1.ResourceMemory: resource.MustParse("16Mi"),
		}
		if browser {
			requests[corev1.ResourceMemory] = resource.MustParse("144Mi")
		}
		limits := corev1.ResourceList{corev1.ResourceMemory: requests[corev1.ResourceMemory]}
		return corev1.ResourceRequirements{Requests: requests, Limits: limits}
	}
	for _, browser := range []bool{false, true} {
		overrides := map[string]corev1.ResourceRequirements{
			"tier":              {},
			"smallest override": smallest(browser),
		}
		for name, override := range overrides {
			t.Run(fmt.Sprintf("%s, browser %t", name, browser), func(t *testing.T) {
				t.Parallel()
				errs := resources.ValidateRequirements(override, nil)
				if len(override.Requests) > 0 && len(errs) > 0 {
					t.Fatal(errs)
				}
				if errs := tenantPods.ValidateAgentPodRequests(override.Requests, browser, nil); len(errs) > 0 {
					t.Fatal(errs)
				}
				r, c := newSizingReconciler(t, agentzv1alpha1.TenantSpec{Tier: agentzv1alpha1.TierFree})
				pod := reconcileAgentPod(t, r, c, sizingAgent(agentzv1alpha1.AgentSpec{
					Resources: override,
					Browser:   agentzv1alpha1.BrowserConfig{Enabled: browser},
				}))
				for _, resourceName := range []corev1.ResourceName{corev1.ResourceCPU, corev1.ResourceMemory} {
					var running, initMax resource.Quantity
					for _, container := range pod.Containers {
						running.Add(container.Resources.Requests[resourceName])
					}
					for _, container := range pod.InitContainers {
						if request := container.Resources.Requests[resourceName]; request.Cmp(initMax) > 0 {
							initMax = request
						}
					}
					request, ok := pod.Resources.Requests[resourceName]
					if ok && (request.Cmp(running) < 0 || request.Cmp(initMax) < 0) {
						t.Errorf("pod %s request %s, want at least %s and %s",
							resourceName, request.String(), running.String(), initMax.String())
					}
					podLimit, ok := pod.Resources.Limits[resourceName]
					if !ok {
						continue
					}
					for _, container := range slices.Concat(pod.InitContainers, pod.Containers) {
						if limit, ok := container.Resources.Limits[resourceName]; ok && limit.Cmp(podLimit) > 0 {
							t.Errorf("%s %s limit %s above the pod's %s", container.Name, resourceName, limit.String(), podLimit.String())
						}
					}
				}
			})
		}
	}
}

func TestRefusedPodCreateDegradesAgent(t *testing.T) {
	t.Parallel()
	const refusal = `pods "agent-7c9f" is forbidden: no PriorityClass with name agentz-agent-free was found`
	cases := map[string]refusedPodCase{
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
			err = r.setDegradedStatus(t.Context(), client.ObjectKeyFromObject(agt), agt.Generation, err)
			if err != nil {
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

// TestPackageJobHashCoversPlacement replaces a package Job, whose pod
// template is immutable, when its placement changes, and keeps the Jobs of
// Tenants without placement.
func TestPackageJobHashCoversPlacement(t *testing.T) {
	t.Parallel()
	envCfg := sandboxConfig{Packages: []string{"git"}}
	unplaced, err := packageJobHash("init:test", "", skill.Config{}, envCfg, agentzv1alpha1.Placement{})
	if err != nil {
		t.Fatal(err)
	}
	before := `{"image":"init:test","nixCacheEndpoint":"","s3Endpoint":"","region":"","bucket":"","packages":["git"],"skills":null}`
	if want := fmt.Sprintf("%x", sha256.Sum256([]byte(before))); unplaced != want {
		t.Fatalf("hash without placement = %s, want the hash Jobs had before placement existed (%s)", unplaced, want)
	}
	placement := agentzv1alpha1.Placement{NodeSelector: map[string]string{"pool": "acme"}}
	placed, err := packageJobHash("init:test", "", skill.Config{}, envCfg, placement)
	if err != nil {
		t.Fatal(err)
	}
	if placed == unplaced {
		t.Fatal("a placement change keeps the package Job")
	}
}
