package agent

import (
	"context"
	"slices"
	"testing"

	ciliumv2 "github.com/cilium/cilium/pkg/k8s/apis/cilium.io/v2"
	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apiequality "k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/accuknox/agentz/internal/skill"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

const (
	testNamespace    = "ws-1"
	testEnvironment  = "registry.test/agentz/environments@sha256:aaaa"
	otherEnvironment = "registry.test/agentz/environments@sha256:bbbb"
)

type noopBao struct{}

func (noopBao) ProvisionSinjector(context.Context, RuntimeConfig, SinjectorOpenBaoOptions) error {
	return nil
}

func (noopBao) CleanupSinjector(context.Context, RuntimeConfig, SinjectorOpenBaoOptions) error {
	return nil
}

// newEnvironmentTest returns a reconciler for an Agent on a Sandbox whose
// environment status is sandboxStatus, with a ready sinjector.
func newEnvironmentTest(t *testing.T, sandboxStatus agentzv1alpha1.SandboxStatus) (*Reconciler, client.Client) {
	t.Helper()
	scheme := runtime.NewScheme()
	utilruntime.Must(corev1.AddToScheme(scheme))
	utilruntime.Must(appsv1.AddToScheme(scheme))
	utilruntime.Must(batchv1.AddToScheme(scheme))
	utilruntime.Must(rbacv1.AddToScheme(scheme))
	utilruntime.Must(ciliumv2.AddToScheme(scheme))
	utilruntime.Must(agentzv1alpha1.AddToScheme(scheme))
	agt := &agentzv1alpha1.Agent{
		ObjectMeta: metav1.ObjectMeta{Name: "helper", Namespace: testNamespace, UID: "agent-uid"},
		Spec: agentzv1alpha1.AgentSpec{
			SandboxRef: agentzv1alpha1.ResourceReference{Scope: agentzv1alpha1.ResourceScopeWorkspace, Name: "python"},
		},
	}
	sandbox := &agentzv1alpha1.Sandbox{
		ObjectMeta: metav1.ObjectMeta{Name: "python", Namespace: testNamespace},
		Spec:       agentzv1alpha1.SandboxSpec{Packages: []string{"python3"}},
		Status:     sandboxStatus,
	}
	c := fake.NewClientBuilder().
		WithScheme(scheme).
		WithStatusSubresource(&agentzv1alpha1.Agent{}, &agentzv1alpha1.Sandbox{}, &batchv1.Job{}, &appsv1.Deployment{}).
		WithObjects(
			agt,
			sandbox,
			&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{
				Name:   testNamespace,
				Labels: map[string]string{agentzv1alpha1.WorkspaceNameLabel: testNamespace},
			}},
			&agentzv1alpha1.Workspace{
				ObjectMeta: metav1.ObjectMeta{Name: testNamespace},
				Spec:       agentzv1alpha1.WorkspaceSpec{Type: agentzv1alpha1.WorkspaceTypeCoding},
			},
			&appsv1.Deployment{
				ObjectMeta: metav1.ObjectMeta{Name: sinjectorName(agt), Namespace: testNamespace},
				Status:     appsv1.DeploymentStatus{ReadyReplicas: 1},
			},
		).
		Build()
	r := &Reconciler{
		Client: c,
		Scheme: scheme,
		Bao:    noopBao{},
		Config: RuntimeConfig{
			AgentDefaultImage: "agent:base",
			ControllerImage:   "agentz:test",
			SkillStore: skill.Config{
				Endpoint:        "http://s3.test:9000",
				Region:          "us-east-1",
				Bucket:          "agentz",
				AccessKeyID:     "id",
				SecretAccessKey: "secret",
			},
		},
	}
	return r, c
}

func environmentStatus(reason, message, image string) agentzv1alpha1.SandboxStatus {
	status := metav1.ConditionFalse
	if reason == agentzv1alpha1.SandboxReasonEnvironmentBuilt {
		status = metav1.ConditionTrue
	}
	return agentzv1alpha1.SandboxStatus{
		Environment: agentzv1alpha1.SandboxEnvironment{Hash: reason, Image: image},
		Conditions: []metav1.Condition{{
			Type:    agentzv1alpha1.SandboxConditionEnvironmentReady,
			Status:  status,
			Reason:  reason,
			Message: message,
		}},
	}
}

func reconcileAgent(t *testing.T, r *Reconciler) {
	t.Helper()
	key := client.ObjectKey{Namespace: testNamespace, Name: "helper"}
	if _, err := r.Reconcile(t.Context(), ctrl.Request{NamespacedName: key}); err != nil {
		t.Fatal(err)
	}
}

// startAgent reconciles until the Agent's skills are synced and its
// Deployment runs.
func startAgent(t *testing.T, r *Reconciler, c client.Client) *appsv1.Deployment {
	t.Helper()
	reconcileAgent(t, r)
	job := &batchv1.Job{}
	if err := c.Get(t.Context(), client.ObjectKey{Namespace: testNamespace, Name: "helper-skills"}, job); err != nil {
		t.Fatalf("skills job: %v", err)
	}
	job.Status.Conditions = []batchv1.JobCondition{{Type: batchv1.JobComplete, Status: corev1.ConditionTrue}}
	if err := c.Status().Update(t.Context(), job); err != nil {
		t.Fatal(err)
	}
	reconcileAgent(t, r)
	deployment := agentDeployment(t, c)
	if *deployment.Spec.Replicas != 1 {
		t.Fatalf("replicas = %d after the skills sync, want 1", *deployment.Spec.Replicas)
	}
	return deployment
}

func agentDeployment(t *testing.T, c client.Client) *appsv1.Deployment {
	t.Helper()
	deployment := &appsv1.Deployment{}
	if err := c.Get(t.Context(), client.ObjectKey{Namespace: testNamespace, Name: "helper"}, deployment); err != nil {
		t.Fatalf("agent deployment: %v", err)
	}
	return deployment
}

func setSandboxStatus(t *testing.T, c client.Client, status agentzv1alpha1.SandboxStatus, packages ...string) {
	t.Helper()
	sandbox := &agentzv1alpha1.Sandbox{}
	if err := c.Get(t.Context(), client.ObjectKey{Namespace: testNamespace, Name: "python"}, sandbox); err != nil {
		t.Fatal(err)
	}
	if packages != nil {
		sandbox.Spec.Packages = packages
		if err := c.Update(t.Context(), sandbox); err != nil {
			t.Fatal(err)
		}
	}
	sandbox.Status = status
	if err := c.Status().Update(t.Context(), sandbox); err != nil {
		t.Fatal(err)
	}
}

// mountedEnvironment returns the environment image every listed container
// mounts at /nix, failing if any does not.
func mountedEnvironment(t *testing.T, deployment *appsv1.Deployment) string {
	t.Helper()
	pod := deployment.Spec.Template.Spec
	var reference string
	for _, volume := range pod.Volumes {
		if volume.Name != agentzv1alpha1.EnvironmentVolume {
			continue
		}
		if volume.Image == nil || volume.Image.PullPolicy != corev1.PullIfNotPresent {
			t.Fatalf("environment volume = %+v, want an IfNotPresent image volume", volume.VolumeSource)
		}
		reference = volume.Image.Reference
	}
	if reference == "" {
		t.Fatal("pod has no environment image volume")
	}
	for _, container := range pod.Containers {
		if container.Name != "agent" && container.Name != filesystemContainerName {
			continue
		}
		want := corev1.VolumeMount{Name: agentzv1alpha1.EnvironmentVolume, MountPath: "/nix", SubPath: "nix", ReadOnly: true}
		if !slices.ContainsFunc(container.VolumeMounts, func(m corev1.VolumeMount) bool { return apiequality.Semantic.DeepEqual(m, want) }) {
			t.Fatalf("%s container does not mount the environment at /nix", container.Name)
		}
	}
	for _, init := range pod.InitContainers {
		if init.Name != homeInitName {
			t.Fatalf("init container %q runs, want only %s", init.Name, homeInitName)
		}
	}
	return reference
}

// TestAgentRunsOnReadyEnvironment mounts the Sandbox's ready environment in
// the Agent and its filesystem sidecar, on the platform base image.
func TestAgentRunsOnReadyEnvironment(t *testing.T) {
	t.Parallel()
	r, c := newEnvironmentTest(t, environmentStatus(agentzv1alpha1.SandboxReasonEnvironmentBuilt, "The environment is built.", testEnvironment))

	deployment := startAgent(t, r, c)
	if got := mountedEnvironment(t, deployment); got != testEnvironment {
		t.Fatalf("environment = %s, want %s", got, testEnvironment)
	}
	if image := deployment.Spec.Template.Spec.Containers[0].Image; image != "agent:base" {
		t.Fatalf("image = %s, want the platform base image for an empty spec.image", image)
	}
}

// TestAgentImagePullSecrets pulls the Agent's images with the Workspace's
// registry pull Secret only when one is configured, and no container mounts it.
func TestAgentImagePullSecrets(t *testing.T) {
	t.Parallel()
	for _, pullSecrets := range [][]corev1.LocalObjectReference{
		nil,
		{{Name: agentzv1alpha1.WorkspaceRegistryPullSecretName}},
	} {
		r, c := newEnvironmentTest(t, environmentStatus(agentzv1alpha1.SandboxReasonEnvironmentBuilt, "The environment is built.", testEnvironment))
		r.Config.ImagePullSecrets = pullSecrets

		pod := startAgent(t, r, c).Spec.Template.Spec
		if !slices.Equal(pod.ImagePullSecrets, pullSecrets) {
			t.Fatalf("imagePullSecrets = %v, want %v", pod.ImagePullSecrets, pullSecrets)
		}
		for _, volume := range pod.Volumes {
			if volume.Secret != nil && volume.Secret.SecretName == agentzv1alpha1.WorkspaceRegistryPullSecretName {
				t.Fatalf("volume %q mounts the registry pull Secret", volume.Name)
			}
		}
	}
}

// TestAgentKeepsEnvironmentWhileBuildingOrFailed keeps the Agent running,
// unchanged, on its environment while a package edit builds and after its
// build fails. Agent edits still apply on that environment.
func TestAgentKeepsEnvironmentWhileBuildingOrFailed(t *testing.T) {
	t.Parallel()
	r, c := newEnvironmentTest(t, environmentStatus(agentzv1alpha1.SandboxReasonEnvironmentBuilt, "The environment is built.", testEnvironment))
	running := startAgent(t, r, c)

	setSandboxStatus(t, c, environmentStatus(agentzv1alpha1.SandboxReasonEnvironmentBuilding, "The environment build is queued or running.", ""), "python3", "ripgrep")
	reconcileAgent(t, r)
	if got := agentDeployment(t, c); !apiequality.Semantic.DeepEqual(got.Spec, running.Spec) {
		t.Fatal("a building environment changed the running Deployment")
	}

	setSandboxStatus(t, c, environmentStatus(agentzv1alpha1.SandboxReasonEnvironmentBuildFailed, "unknown nix packages: nope", ""), "python3", "nope")
	reconcileAgent(t, r)
	if got := agentDeployment(t, c); !apiequality.Semantic.DeepEqual(got.Spec, running.Spec) {
		t.Fatal("a failed environment build changed the running Deployment")
	}

	agt := &agentzv1alpha1.Agent{}
	if err := c.Get(t.Context(), client.ObjectKey{Namespace: testNamespace, Name: "helper"}, agt); err != nil {
		t.Fatal(err)
	}
	if ready := apimeta.FindStatusCondition(agt.Status.Conditions, agentzv1alpha1.ConditionTypeReady.String()); ready.Reason == agentzv1alpha1.ReasonEnvironmentNotReady {
		t.Fatalf("Ready = %+v, want the running Deployment's state", ready)
	}
	agt.Spec.Instruction = "Answer in French."
	if err := c.Update(t.Context(), agt); err != nil {
		t.Fatal(err)
	}
	reconcileAgent(t, r)
	updated := agentDeployment(t, c)
	if apiequality.Semantic.DeepEqual(updated.Spec, running.Spec) {
		t.Fatal("an Agent edit did not reach the Deployment while its Sandbox environment failed")
	}
	if got := mountedEnvironment(t, updated); got != testEnvironment {
		t.Fatalf("environment = %s, want the last ready %s", got, testEnvironment)
	}
}

// TestAgentWithoutEnvironmentReportsSandboxError keeps an Agent whose
// Sandbox never built an environment not ready, with the build error.
func TestAgentWithoutEnvironmentReportsSandboxError(t *testing.T) {
	t.Parallel()
	r, c := newEnvironmentTest(t, environmentStatus(agentzv1alpha1.SandboxReasonEnvironmentBuildFailed, "unknown nix packages: nope", ""))

	reconcileAgent(t, r)
	err := c.Get(t.Context(), client.ObjectKey{Namespace: testNamespace, Name: "helper"}, &appsv1.Deployment{})
	if !apierrors.IsNotFound(err) {
		t.Fatalf("get deployment = %v, want none without an environment", err)
	}
	agt := &agentzv1alpha1.Agent{}
	if err := c.Get(t.Context(), client.ObjectKey{Namespace: testNamespace, Name: "helper"}, agt); err != nil {
		t.Fatal(err)
	}
	ready := apimeta.FindStatusCondition(agt.Status.Conditions, agentzv1alpha1.ConditionTypeReady.String())
	if ready == nil || ready.Status != metav1.ConditionFalse || ready.Reason != agentzv1alpha1.ReasonEnvironmentNotReady || ready.Message != "unknown nix packages: nope" {
		t.Fatalf("Ready = %+v, want False with the Sandbox's build error", ready)
	}
	if !apimeta.IsStatusConditionTrue(agt.Status.Conditions, agentzv1alpha1.ConditionTypeDegraded.String()) {
		t.Fatal("Agent is not degraded by a failed environment build")
	}
}

// TestAgentRollsOnceOntoNewEnvironment switches the Agent to the Sandbox's
// new environment once it is ready, and only then.
func TestAgentRollsOnceOntoNewEnvironment(t *testing.T) {
	t.Parallel()
	r, c := newEnvironmentTest(t, environmentStatus(agentzv1alpha1.SandboxReasonEnvironmentBuilt, "The environment is built.", testEnvironment))
	running := startAgent(t, r, c)

	setSandboxStatus(t, c, environmentStatus(agentzv1alpha1.SandboxReasonEnvironmentBuilt, "The environment is built.", otherEnvironment), "python3", "ripgrep")
	reconcileAgent(t, r)
	rolled := agentDeployment(t, c)
	if got := mountedEnvironment(t, rolled); got != otherEnvironment {
		t.Fatalf("environment = %s, want the new %s", got, otherEnvironment)
	}
	running.Spec.Template.Spec.Volumes = rolled.Spec.Template.Spec.Volumes
	if !apiequality.Semantic.DeepEqual(rolled.Spec, running.Spec) {
		t.Fatal("the new environment changed more than the environment volume")
	}

	reconcileAgent(t, r)
	if got := agentDeployment(t, c); !apiequality.Semantic.DeepEqual(got.Spec, rolled.Spec) {
		t.Fatal("the Deployment rolled again without a new environment")
	}
}
