package agent

import (
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/accuknox/agentz/internal/resources"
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

func newSizingReconciler(t *testing.T) (*Reconciler, client.Client) {
	t.Helper()
	scheme := runtime.NewScheme()
	utilruntime.Must(corev1.AddToScheme(scheme))
	utilruntime.Must(appsv1.AddToScheme(scheme))
	utilruntime.Must(batchv1.AddToScheme(scheme))
	utilruntime.Must(agentzv1alpha1.AddToScheme(scheme))
	c := fake.NewClientBuilder().WithScheme(scheme).Build()
	return &Reconciler{
		Client: c,
		Scheme: scheme,
		Config: RuntimeConfig{
			AgentDefaultImage: "agent:test",
			BrowserImage:      "browser:test",
			ControllerImage:   "controller:test",
			TenantPods:        tenantPods,
		},
	}, c
}

func sizingAgent(spec agentzv1alpha1.AgentSpec) *agentzv1alpha1.Agent {
	return &agentzv1alpha1.Agent{
		ObjectMeta: metav1.ObjectMeta{Name: "agent", Namespace: "workspace", UID: "agent-uid"},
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
	r, c := newSizingReconciler(t)
	agt := sizingAgent(agentzv1alpha1.AgentSpec{})
	if err := r.reconcileSinjectorDeployment(t.Context(), agt); err != nil {
		t.Fatal(err)
	}
	if _, err := r.reconcilePackageJob(t.Context(), agt, sandboxConfig{Packages: []string{"git"}}); err != nil {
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

func TestAgentPodContainersFitPodResources(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		agent      corev1.ResourceRequirements
		pod        *corev1.ResourceRequirements
		browserMax string
	}{
		"best effort": {browserMax: "1Gi"},
		"guaranteed": {
			agent: corev1.ResourceRequirements{
				Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("500m"), corev1.ResourceMemory: resource.MustParse("800Mi")},
				Limits:   corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("500m"), corev1.ResourceMemory: resource.MustParse("800Mi")},
			},
			pod: &corev1.ResourceRequirements{
				Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("500m"), corev1.ResourceMemory: resource.MustParse("800Mi")},
				Limits:   corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("500m"), corev1.ResourceMemory: resource.MustParse("800Mi")},
			},
			browserMax: "800Mi",
		},
		// Without an explicit pod request, Kubernetes would schedule this
		// Agent by its sidecars' requests alone.
		"limit only": {
			agent: corev1.ResourceRequirements{
				Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("100m")},
				Limits:   corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("2Gi")},
			},
			pod: &corev1.ResourceRequirements{
				Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("100m"), corev1.ResourceMemory: resource.MustParse("2Gi")},
				Limits:   corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("2Gi")},
			},
			browserMax: "1Gi",
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, c := newSizingReconciler(t)
			agt := sizingAgent(agentzv1alpha1.AgentSpec{
				Resources: tc.agent,
				Browser:   agentzv1alpha1.BrowserConfig{Enabled: true},
			})
			envCfg := sandboxConfig{Packages: []string{"git"}}
			if err := r.reconcileDeployment(t.Context(), agt, "hash", envCfg, true); err != nil {
				t.Fatal(err)
			}
			deployment := &appsv1.Deployment{}
			if err := c.Get(t.Context(), client.ObjectKeyFromObject(agt), deployment); err != nil {
				t.Fatal(err)
			}
			pod := deployment.Spec.Template.Spec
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
