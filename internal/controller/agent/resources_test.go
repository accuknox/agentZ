package agent

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	wfv1 "github.com/argoproj/argo-workflows/v4/pkg/apis/workflow/v1alpha1"
	ciliumv2 "github.com/cilium/cilium/pkg/k8s/apis/cilium.io/v2"
	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	coordinationv1 "k8s.io/api/coordination/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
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

const tenantName = "org-test"

var tenantPods = resources.TenantPods{
	Sinjector:  requirements("5m", "32Mi", "128Mi"),
	SkillsJob:  requirements("10m", "32Mi", "256Mi"),
	Filesystem: requirements("", "16Mi", "64Mi"),
	Browser:    requirements("", "128Mi", "1Gi"),
	Init:       requirements("", "8Mi", "48Mi"),
}

var tiers = resources.Tiers{
	Free: tierSpec(2, "10m", "256Mi", "1Gi", "agentz-agent-free"),
}

// podSizingCase sizes an Agent pod from the free tier or a valid override.
type podSizingCase struct {
	override corev1.ResourceRequirements
	browser  bool
	pod      corev1.ResourceRequirements
}

// refusedPodCase reconciles a Deployment whose pod create the API server
// refuses.
type refusedPodCase struct {
	deployment string
	reconcile  func(*Reconciler, *agentzv1alpha1.Agent, agentzv1alpha1.TierSpec) error
}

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

func testAgent(spec agentzv1alpha1.AgentSpec) *agentzv1alpha1.Agent {
	return &agentzv1alpha1.Agent{
		ObjectMeta: metav1.ObjectMeta{Name: "agent", Namespace: tenantName, UID: "agent-uid"},
		Spec:       spec,
	}
}

// newTestReconciler seeds a Tenant's namespace and objs into a fake cluster.
func newTestReconciler(t *testing.T, tenant agentzv1alpha1.TenantSpec, objs ...client.Object) *Reconciler {
	t.Helper()
	scheme := runtime.NewScheme()
	utilruntime.Must(corev1.AddToScheme(scheme))
	utilruntime.Must(appsv1.AddToScheme(scheme))
	utilruntime.Must(batchv1.AddToScheme(scheme))
	utilruntime.Must(rbacv1.AddToScheme(scheme))
	utilruntime.Must(coordinationv1.AddToScheme(scheme))
	utilruntime.Must(ciliumv2.AddToScheme(scheme))
	utilruntime.Must(agentzv1alpha1.AddToScheme(scheme))
	utilruntime.Must(wfv1.AddToScheme(scheme))
	namespace := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{
		Name: tenantName,
		Labels: map[string]string{
			agentzv1alpha1.TenantNameLabel:           tenantName,
			agentzv1alpha1.TenantOrganizationIDLabel: tenantName,
		},
	}}
	tenantObj := &agentzv1alpha1.Tenant{ObjectMeta: metav1.ObjectMeta{Name: tenantName}, Spec: tenant}
	c := fake.NewClientBuilder().
		WithScheme(scheme).
		WithStatusSubresource(&agentzv1alpha1.Agent{}).
		WithIndex(&agentzv1alpha1.WorkflowRun{}, runningRunAgentIndex, runningRunAgent).
		WithObjects(append(objs, namespace, tenantObj)...).
		Build()
	return &Reconciler{
		Client:    c,
		APIReader: c,
		Scheme:    scheme,
		Config: RuntimeConfig{
			AgentDefaultImage: "agent:test",
			BrowserImage:      "browser:test",
			ControllerImage:   "controller:test",
			TenantPods:        tenantPods,
			Tiers:             tiers,
			SkillStore: skill.Config{
				Endpoint:        "https://s3.test",
				Region:          "test",
				Bucket:          "skills",
				AccessKeyID:     "id",
				SecretAccessKey: "secret",
			},
		},
	}
}

func freeTier(t *testing.T, r *Reconciler) agentzv1alpha1.TierSpec {
	t.Helper()
	tier, err := r.Config.Tiers.ForNamespace(t.Context(), r.Client, tenantName)
	if err != nil {
		t.Fatal(err)
	}
	return tier
}

// TestAgentPodsKubernetesAccepts sizes Agent pods from their tier or a valid
// override and checks them against Kubernetes's pod-level resource rules: the
// pod's requests cover what its other containers request, and no container's
// limit exceeds the pod's.
func TestAgentPodsKubernetesAccepts(t *testing.T) {
	t.Parallel()
	cases := map[string]podSizingCase{
		"tier": {
			browser: true,
			pod:     requirements("10m", "256Mi", "1Gi"),
		},
		"override": {
			override: requirements("500m", "800Mi", "800Mi"),
			browser:  true,
			pod:      requirements("500m", "800Mi", "800Mi"),
		},
		"smallest override": {
			override: requirements("1m", "16Mi", "16Mi"),
			pod:      requirements("1m", "16Mi", "16Mi"),
		},
		"smallest override with browser": {
			override: requirements("1m", "144Mi", "144Mi"),
			browser:  true,
			pod:      requirements("1m", "144Mi", "144Mi"),
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if len(tc.override.Requests) > 0 {
				errs := resources.ValidateRequirements(tc.override, nil)
				errs = append(errs, tenantPods.ValidateAgentPodRequests(tc.override.Requests, tc.browser, nil)...)
				if len(errs) > 0 {
					t.Fatal(errs)
				}
			}
			r := newTestReconciler(t, agentzv1alpha1.TenantSpec{Tier: agentzv1alpha1.TierFree})
			agt := testAgent(agentzv1alpha1.AgentSpec{
				Resources: tc.override,
				Browser:   agentzv1alpha1.BrowserConfig{Enabled: tc.browser},
			})
			_, err := r.reconcileDeployment(t.Context(), agt, freeTier(t, r), 1, "hash", sandboxConfig{Environment: testEnvironment})
			if err != nil {
				t.Fatal(err)
			}
			dep := &appsv1.Deployment{}
			if err := r.Get(t.Context(), client.ObjectKeyFromObject(agt), dep); err != nil {
				t.Fatal(err)
			}
			pod := dep.Spec.Template.Spec
			if !equality.Semantic.DeepEqual(*pod.Resources, tc.pod) {
				t.Fatalf("pod resources = %+v, want %+v", pod.Resources, tc.pod)
			}

			for _, name := range []corev1.ResourceName{corev1.ResourceCPU, corev1.ResourceMemory} {
				var running, initMax resource.Quantity
				for _, container := range pod.Containers {
					running.Add(container.Resources.Requests[name])
				}
				for _, container := range pod.InitContainers {
					if request := container.Resources.Requests[name]; request.Cmp(initMax) > 0 {
						initMax = request
					}
				}
				request := pod.Resources.Requests[name]
				if request.Cmp(running) < 0 || request.Cmp(initMax) < 0 {
					t.Errorf("pod %s request %s, want at least %s and %s", name, request.String(), running.String(), initMax.String())
				}
			}
			podLimit := pod.Resources.Limits[corev1.ResourceMemory]
			for _, container := range slices.Concat(pod.InitContainers, pod.Containers) {
				if container.Name == "agent" {
					if len(container.Resources.Requests)+len(container.Resources.Limits) > 0 {
						t.Errorf("agent resources = %+v, want them on the pod", container.Resources)
					}
					continue
				}
				limit, ok := container.Resources.Limits[corev1.ResourceMemory]
				if !ok || limit.Cmp(podLimit) > 0 {
					t.Errorf("%s memory limit %s, want one within the pod's %s", container.Name, limit.String(), podLimit.String())
				}
			}
		})
	}
}

func TestRefusedPodCreateDegradesAgent(t *testing.T) {
	t.Parallel()
	const refusal = `pods "agent-7c9f" is forbidden: no PriorityClass with name agentz-agent-free was found`
	cases := map[string]refusedPodCase{
		"agent": {
			deployment: "agent",
			reconcile: func(r *Reconciler, agt *agentzv1alpha1.Agent, tier agentzv1alpha1.TierSpec) error {
				_, err := r.reconcileDeployment(t.Context(), agt, tier, 1, "hash", sandboxConfig{Environment: testEnvironment})
				return err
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
			agt := testAgent(agentzv1alpha1.AgentSpec{})
			refused := &appsv1.Deployment{
				ObjectMeta: metav1.ObjectMeta{Name: tc.deployment, Namespace: agt.Namespace},
				Status: appsv1.DeploymentStatus{Conditions: []appsv1.DeploymentCondition{{
					Type:    appsv1.DeploymentReplicaFailure,
					Status:  corev1.ConditionTrue,
					Reason:  "FailedCreate",
					Message: refusal,
				}}},
			}
			r := newTestReconciler(t, agentzv1alpha1.TenantSpec{Tier: agentzv1alpha1.TierFree}, agt, refused)

			err := tc.reconcile(r, agt, freeTier(t, r))
			if !errors.Is(err, errPodCreateFailed) {
				t.Fatalf("reconcile error = %v, want %v", err, errPodCreateFailed)
			}
			if err := r.setDegradedStatus(t.Context(), client.ObjectKeyFromObject(agt), agt.Generation, err); err != nil {
				t.Fatal(err)
			}
			if err := r.Get(t.Context(), client.ObjectKeyFromObject(agt), agt); err != nil {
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

// TestSkillsJobHashCoversPlacement replaces a skills Job, whose pod template
// is immutable, when its placement changes, and keeps the Jobs of Tenants
// without placement.
func TestSkillsJobHashCoversPlacement(t *testing.T) {
	t.Parallel()
	unplaced := skillsJobHash(skill.Config{}, nil, agentzv1alpha1.Placement{})
	before := `{"s3Endpoint":"","region":"","bucket":"","skills":null}`
	if want := fmt.Sprintf("%x", sha256.Sum256([]byte(before))); unplaced != want {
		t.Fatalf("hash without placement = %s, want the hash Jobs had before placement existed (%s)", unplaced, want)
	}
	placement := agentzv1alpha1.Placement{NodeSelector: map[string]string{"pool": "acme"}}
	if skillsJobHash(skill.Config{}, nil, placement) == unplaced {
		t.Fatal("a placement change keeps the skills Job")
	}
}

// TestOpenCodeServerCredential runs every Agent behind a stable password that
// only reaches OpenCode through its Secret.
func TestOpenCodeServerCredential(t *testing.T) {
	t.Parallel()
	scheme := runtime.NewScheme()
	utilruntime.Must(corev1.AddToScheme(scheme))
	utilruntime.Must(appsv1.AddToScheme(scheme))
	utilruntime.Must(agentzv1alpha1.AddToScheme(scheme))
	agt := &agentzv1alpha1.Agent{
		ObjectMeta: metav1.ObjectMeta{Name: "helper", Namespace: "tenant", UID: "agent-uid"},
		Spec: agentzv1alpha1.AgentSpec{
			Image: "agent:test",
			Env: []corev1.EnvVar{
				{Name: "OPENCODE_PASSWORD", Value: "chosen-by-user"},
				{Name: "OPENCODE_DB", Value: "opencode-dev.db"},
			},
		},
	}
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(agt).Build()
	r := &Reconciler{Client: c, Scheme: scheme}

	if err := r.reconcileOpenCodeSecret(t.Context(), agt); err != nil {
		t.Fatal(err)
	}
	secret := &corev1.Secret{}
	key := client.ObjectKey{
		Namespace: agt.Namespace,
		Name:      agt.Name + agentzv1alpha1.OpenCodeSecretSuffix,
	}
	if err := c.Get(t.Context(), key, secret); err != nil {
		t.Fatal(err)
	}
	password := string(secret.Data[agentzv1alpha1.OpenCodePasswordKey])
	if len(password) < 26 {
		t.Fatalf("password has %d characters, want at least 26", len(password))
	}
	if !metav1.IsControlledBy(secret, agt) {
		t.Fatal("Secret is not controlled by its Agent")
	}
	if err := r.reconcileOpenCodeSecret(t.Context(), agt); err != nil {
		t.Fatal(err)
	}
	if err := c.Get(t.Context(), key, secret); err != nil {
		t.Fatal(err)
	}
	if string(secret.Data[agentzv1alpha1.OpenCodePasswordKey]) != password {
		t.Fatal("reconcile rotated the password under a running pod")
	}
	var service map[string]string
	err := json.Unmarshal(secret.Data[opencodeServiceKey], &service)
	if err != nil || service["password"] != password {
		t.Fatalf("service config %q does not hold the password: %v", secret.Data[opencodeServiceKey], err)
	}

	_, err = r.reconcileDeployment(t.Context(), agt, agentzv1alpha1.TierSpec{}, 1, "hash", sandboxConfig{Environment: testEnvironment})
	if err != nil {
		t.Fatal(err)
	}
	deployment := &appsv1.Deployment{}
	if err := c.Get(t.Context(), client.ObjectKeyFromObject(agt), deployment); err != nil {
		t.Fatal(err)
	}
	opencode := deployment.Spec.Template.Spec.Containers[0]
	if !slices.Contains(opencode.Args, "--service") {
		t.Fatalf("args = %v, want OpenCode to run as a service, which recovers interrupted work on start", opencode.Args)
	}
	env := map[string]corev1.EnvVar{}
	for _, item := range opencode.Env {
		if _, ok := env[item.Name]; ok {
			t.Fatalf("%s is set twice", item.Name)
		}
		env[item.Name] = item
	}
	if got := env["OPENCODE_DB"].Value; got != "opencode.db" {
		t.Fatalf("OPENCODE_DB = %q, want opencode.db", got)
	}
	ref := env["OPENCODE_PASSWORD"]
	if ref.Value != "" || ref.ValueFrom == nil || ref.ValueFrom.SecretKeyRef == nil {
		t.Fatalf("OPENCODE_PASSWORD = %+v, want a Secret reference", ref)
	}
	secretRef := ref.ValueFrom.SecretKeyRef
	if secretRef.Name != key.Name || secretRef.Key != agentzv1alpha1.OpenCodePasswordKey {
		t.Fatalf("OPENCODE_PASSWORD references %+v, want %s/%s", secretRef, key.Name, agentzv1alpha1.OpenCodePasswordKey)
	}
	if _, ok := env["OPENCODE_ENABLE_TELEMETRY"]; ok {
		t.Fatal("OPENCODE_ENABLE_TELEMETRY is set, but any value enables the otel plugin")
	}
	for _, arg := range append(opencode.Command, opencode.Args...) {
		if strings.Contains(arg, password) {
			t.Fatal("password appears in the container command line")
		}
	}
}

// TestOpenCodeSecretRefusesForeignSecret keeps a pre-planted Secret from
// choosing an Agent's password.
func TestOpenCodeSecretRefusesForeignSecret(t *testing.T) {
	t.Parallel()
	scheme := runtime.NewScheme()
	utilruntime.Must(corev1.AddToScheme(scheme))
	utilruntime.Must(agentzv1alpha1.AddToScheme(scheme))
	agt := &agentzv1alpha1.Agent{
		ObjectMeta: metav1.ObjectMeta{Name: "helper", Namespace: "tenant", UID: "agent-uid"},
	}
	planted := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      agt.Name + agentzv1alpha1.OpenCodeSecretSuffix,
			Namespace: agt.Namespace,
		},
		Data: map[string][]byte{agentzv1alpha1.OpenCodePasswordKey: []byte("known")},
	}
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(agt, planted).Build()
	r := &Reconciler{Client: c, Scheme: scheme}
	if err := r.reconcileOpenCodeSecret(t.Context(), agt); err == nil {
		t.Fatal("adopted a Secret that the Agent does not control")
	}
}
