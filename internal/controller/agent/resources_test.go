package agent

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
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
	"k8s.io/apimachinery/pkg/types"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/accuknox/agentz/internal/resources"
	"github.com/accuknox/agentz/internal/skill"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

const tenantName = "org-test"

var tenantPods = resources.TenantPods{
	Sinjector: requirements("5m", "32Mi", "128Mi"),
	SkillsJob: requirements("10m", "32Mi", "256Mi"),
	Init:      requirements("", "8Mi", "48Mi"),
}

var tiers = resources.Tiers{
	Free: tierSpec(2, "150m", "512Mi", "2Gi", "agentz-agent-free"),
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
	return agentzv1alpha1.TierSpec{
		Agents: agentzv1alpha1.AgentTier{
			Count: count,
			Request: agentzv1alpha1.ComputeResources{
				CPU:    resource.MustParse(cpu),
				Memory: resource.MustParse(request),
			},
			Limit:             agentzv1alpha1.MemoryLimit{Memory: resource.MustParse(limit)},
			PriorityClassName: priorityClass,
		},
	}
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
	namespace := &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{
			Name: tenantName,
			Labels: map[string]string{
				agentzv1alpha1.TenantNameLabel:           tenantName,
				agentzv1alpha1.TenantOrganizationIDLabel: tenantName,
			},
		},
	}
	tenantObj := &agentzv1alpha1.Tenant{
		ObjectMeta: metav1.ObjectMeta{Name: tenantName},
		Spec:       tenant,
	}
	ca := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "sinjector", Namespace: tenantName},
	}
	objs = append(objs, namespace, tenantObj, ca)
	c := fake.NewClientBuilder().
		WithScheme(scheme).
		WithStatusSubresource(&agentzv1alpha1.Agent{}).
		WithIndex(&agentzv1alpha1.WorkflowRun{}, runningRunAgentIndex, runningRunAgent).
		WithIndex(&agentzv1alpha1.StepRun{}, activeStepsAgentIndex, activeStepsAgent).
		WithObjects(objs...).
		WithInterceptorFuncs(interceptor.Funcs{Create: bindClaims}).
		Build()
	return &Reconciler{
		Client:    c,
		APIReader: c,
		Scheme:    scheme,
		Config: RuntimeConfig{
			SinjectorCASecretName: ca.Name,
			AgentDefaultImage:     "agent:test",
			BrowserImage:          "browser:test",
			ControllerImage:       "controller:test",
			TenantPods:            tenantPods,
			Tiers:                 tiers,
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

// bindClaims gives each new claim an empty volume, as a provisioner does.
func bindClaims(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
	claim, ok := obj.(*corev1.PersistentVolumeClaim)
	if ok && claim.Spec.VolumeName == "" {
		volume := &corev1.PersistentVolume{
			ObjectMeta: metav1.ObjectMeta{Name: "pvc-" + rand.Text(), UID: types.UID(rand.Text())},
		}
		if err := c.Create(ctx, volume); err != nil {
			return err
		}
		claim.Spec.VolumeName = volume.Name
		claim.Status.Phase = corev1.ClaimBound
	}
	return c.Create(ctx, obj, opts...)
}

func freeTier(t *testing.T, r *Reconciler) agentzv1alpha1.TierSpec {
	t.Helper()
	tier, err := r.Config.Tiers.ForNamespace(t.Context(), r.Client, tenantName)
	if err != nil {
		t.Fatal(err)
	}
	return tier
}

// TestAgentContainersSharePodResources guards the shared budget when optional containers are enabled.
func TestAgentContainersSharePodResources(t *testing.T) {
	t.Parallel()
	cases := map[string]podSizingCase{
		"tier": {pod: requirements("150m", "512Mi", "2Gi")},
		"tier with browser": {
			browser: true,
			pod:     requirements("150m", "512Mi", "2Gi"),
		},
		"override with browser": {
			override: requirements("1m", "64Mi", "128Mi"),
			browser:  true,
			pod:      requirements("1m", "64Mi", "128Mi"),
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := &Reconciler{Config: RuntimeConfig{TenantPods: tenantPods}}
			agt := testAgent(agentzv1alpha1.AgentSpec{
				Resources: tc.override,
				Browser:   agentzv1alpha1.BrowserConfig{Enabled: tc.browser},
			})
			dep := r.buildDeployment(agt, tiers.Free, 1, "hash", sandboxConfig{}, testEnvironment)
			pod := dep.Spec.Template.Spec
			if pod.Resources == nil || !equality.Semantic.DeepEqual(*pod.Resources, tc.pod) {
				t.Fatalf("pod resources = %+v, want %+v", pod.Resources, tc.pod)
			}

			hasBrowser := false
			for _, container := range slices.Concat(pod.InitContainers, pod.Containers) {
				if container.Name == "browser" {
					hasBrowser = true
				}
				if len(container.Resources.Requests)+len(container.Resources.Limits) > 0 {
					t.Errorf("%s resources = %+v, want them on the pod", container.Name, container.Resources)
				}
			}
			if hasBrowser != tc.browser {
				t.Errorf("browser present = %t, want %t", hasBrowser, tc.browser)
			}
		})
	}
}

// TestLoginTokenReachesOnlyBrowserAndProxy keeps the Agent from reading website
// logins. It shares the browser's network, so only the token stops it.
func TestLoginTokenReachesOnlyBrowserAndProxy(t *testing.T) {
	t.Parallel()
	r := newTestReconciler(t, agentzv1alpha1.TenantSpec{})
	holders := func(spec corev1.PodSpec) []string {
		var names []string
		for _, volume := range spec.Volumes {
			if volume.Secret == nil || volume.Secret.SecretName != "agent"+agentzv1alpha1.BrowserSecretSuffix {
				continue
			}
			carries := func(item corev1.KeyToPath) bool { return item.Key == agentzv1alpha1.BrowserLoginTokenKey }
			if len(volume.Secret.Items) > 0 && !slices.ContainsFunc(volume.Secret.Items, carries) {
				continue
			}
			for _, c := range slices.Concat(spec.InitContainers, spec.Containers) {
				mounted := slices.ContainsFunc(c.VolumeMounts, func(m corev1.VolumeMount) bool {
					return m.Name == volume.Name
				})
				if mounted {
					names = append(names, c.Name)
				}
			}
		}
		return names
	}
	for _, enabled := range []bool{false, true} {
		agt := testAgent(agentzv1alpha1.AgentSpec{
			Browser: agentzv1alpha1.BrowserConfig{Enabled: enabled},
		})
		pod := r.buildDeployment(agt, tiers.Free, 1, "hash", sandboxConfig{}, testEnvironment).Spec.Template.Spec
		proxy := r.buildSinjectorDeployment(agt, tiers.Free, 1, nil, nil).Spec.Template.Spec
		var wantPod, wantProxy []string
		if enabled {
			wantPod, wantProxy = []string{"browser"}, []string{"sinjector"}
		}
		if got := holders(pod); !slices.Equal(got, wantPod) {
			t.Errorf("browser %t: agent pod containers with the token = %v, want %v", enabled, got, wantPod)
		}
		if got := holders(proxy); !slices.Equal(got, wantProxy) {
			t.Errorf("browser %t: proxy containers with the token = %v, want %v", enabled, got, wantProxy)
		}
		var served string
		for _, env := range proxy.Containers[0].Env {
			if env.Name == "AGENTZ_LOGIN_HOST" {
				served = env.Value
			}
		}
		if (served != "") != enabled {
			t.Errorf("browser %t: proxy serves logins as %q", enabled, served)
		}
		for _, container := range pod.Containers {
			for _, env := range container.Env {
				if env.Name == "LOGINS_URL" && env.Value != "https://"+served+":4097" {
					t.Errorf("browser connects to %q, but the proxy serves %q", env.Value, served)
				}
			}
		}
	}
}

// TestRefusedPodCreateDegradesAgent reports pods Kubernetes refuses to create.
func TestRefusedPodCreateDegradesAgent(t *testing.T) {
	t.Parallel()
	const refusal = `pods "agent-7c9f" is forbidden: no PriorityClass with name agentz-agent-free was found`
	cases := map[string]refusedPodCase{
		"agent": {
			deployment: "agent",
			reconcile: func(r *Reconciler, agt *agentzv1alpha1.Agent, tier agentzv1alpha1.TierSpec) error {
				_, err := r.reconcileDeployment(t.Context(), agt, tier, 1, true, "hash", sandboxConfig{Environment: testEnvironment})
				return err
			},
		},
		"sinjector": {
			deployment: "agent-sinjector",
			reconcile: func(r *Reconciler, agt *agentzv1alpha1.Agent, tier agentzv1alpha1.TierSpec) error {
				err := r.reconcileSinjectorDeployment(t.Context(), agt, tier, 1, nil, nil)
				if err != nil {
					return err
				}
				_, err = r.sinjectorReady(t.Context(), agt)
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
				Status: appsv1.DeploymentStatus{
					Conditions: []appsv1.DeploymentCondition{{
						Type:    appsv1.DeploymentReplicaFailure,
						Status:  corev1.ConditionTrue,
						Reason:  "FailedCreate",
						Message: refusal,
					}},
				},
			}
			r := newTestReconciler(t, agentzv1alpha1.TenantSpec{Tier: agentzv1alpha1.TierFree}, agt, refused)

			err := tc.reconcile(r, agt, freeTier(t, r))
			if !errors.Is(err, errPodCreateFailed) {
				t.Fatalf("reconcile error = %v, want %v", err, errPodCreateFailed)
			}
			statusErr := r.setDegradedStatus(t.Context(), client.ObjectKeyFromObject(agt), agt.Generation, err)
			if statusErr != nil {
				t.Fatal(statusErr)
			}
			if err := r.Get(t.Context(), client.ObjectKeyFromObject(agt), agt); err != nil {
				t.Fatal(err)
			}
			degraded := meta.FindStatusCondition(agt.Status.Conditions, agentzv1alpha1.ConditionTypeDegraded.String())
			podCreateFailed := degraded != nil && degraded.Reason == agentzv1alpha1.ReasonPodCreateFailed
			if !podCreateFailed || degraded.Status != metav1.ConditionTrue {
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

// TestCARotationRollsAgentAndSinjector keeps both ends of the connection on the same CA.
func TestCARotationRollsAgentAndSinjector(t *testing.T) {
	t.Parallel()
	h := newHibernation(t, 0)
	h.settle()
	agent, proxy := h.agent.Name, sinjectorName(h.agent)
	before := map[string]corev1.PodTemplateSpec{
		agent: h.deployment(agent).Spec.Template,
		proxy: h.deployment(proxy).Spec.Template,
	}

	var ca corev1.Secret
	key := client.ObjectKey{Namespace: tenantName, Name: h.r.Config.SinjectorCASecretName}
	if err := h.c.Get(t.Context(), key, &ca); err != nil {
		t.Fatal(err)
	}
	ca.Data = map[string][]byte{
		"ca.crt":          []byte("renewed CA"),
		corev1.TLSCertKey: []byte("renewed certificate"),
	}
	if err := h.c.Update(t.Context(), &ca); err != nil {
		t.Fatal(err)
	}
	h.settle()
	for name, template := range before {
		after := h.deployment(name).Spec.Template
		if equality.Semantic.DeepEqual(template, after) {
			t.Errorf("CA rotation did not roll %s", name)
		}
	}
}

// TestOpenCodeServerCredential runs every Agent behind a stable password that
// only reaches OpenCode through its Secret.
func TestOpenCodeServerCredential(t *testing.T) {
	t.Parallel()
	agt := testAgent(agentzv1alpha1.AgentSpec{
		Image: "agent:test",
		Env: []corev1.EnvVar{
			{Name: "OPENCODE_PASSWORD", Value: "chosen-by-user"},
			{Name: "OPENCODE_DB", Value: "opencode-dev.db"},
		},
	})
	r := newTestReconciler(t, agentzv1alpha1.TenantSpec{}, agt)

	if err := r.reconcileOpenCodeSecret(t.Context(), agt); err != nil {
		t.Fatal(err)
	}
	secret := &corev1.Secret{}
	key := client.ObjectKey{
		Namespace: agt.Namespace,
		Name:      agt.Name + agentzv1alpha1.OpenCodeSecretSuffix,
	}
	if err := r.Get(t.Context(), key, secret); err != nil {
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
	if err := r.Get(t.Context(), key, secret); err != nil {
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

	_, err = r.reconcileDeployment(t.Context(), agt, agentzv1alpha1.TierSpec{}, 1, true, "hash", sandboxConfig{Environment: testEnvironment})
	if err != nil {
		t.Fatal(err)
	}
	deployment := &appsv1.Deployment{}
	if err := r.Get(t.Context(), client.ObjectKeyFromObject(agt), deployment); err != nil {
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
