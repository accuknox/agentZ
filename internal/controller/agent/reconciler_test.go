package agent

import (
	"encoding/json"
	"maps"
	"slices"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apiequality "k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

const (
	testEnvironment  = "registry.test/agentz/environments@sha256:aaaa"
	otherEnvironment = "registry.test/agentz/environments@sha256:bbbb"
)

// newEnvironmentTest returns a reconciler for an Agent on a Sandbox whose
// environment status is sandboxStatus, with a ready sinjector.
func newEnvironmentTest(t *testing.T, sandboxStatus agentzv1alpha1.SandboxStatus) (*Reconciler, client.Client) {
	t.Helper()
	agt := testAgent(agentzv1alpha1.AgentSpec{SandboxRef: agentzv1alpha1.ResourceReference{
		Scope: agentzv1alpha1.ResourceScopeOrganisation,
		Name:  "python",
	}})
	model := agentzv1alpha1.InferenceModelRef{
		Scope:    agentzv1alpha1.ResourceScopeOrganisation,
		Provider: "openai",
		Model:    "gpt",
	}
	text := agentzv1alpha1.InferenceModelModalities{
		Input:  []agentzv1alpha1.InferenceModelModality{agentzv1alpha1.InferenceModelModalityText},
		Output: []agentzv1alpha1.InferenceModelModality{agentzv1alpha1.InferenceModelModalityText},
	}
	r := newTestReconciler(t, agentzv1alpha1.TenantSpec{Tier: agentzv1alpha1.TierFree},
		agt,
		&agentzv1alpha1.InferenceProvider{
			ObjectMeta: metav1.ObjectMeta{Name: "openai", Namespace: tenantName},
			Spec: agentzv1alpha1.InferenceProviderSpec{
				Kind:   agentzv1alpha1.InferenceProviderKindOpenAI,
				Models: []agentzv1alpha1.InferenceModel{{ID: "gpt", Modalities: text}},
			},
		},
		&agentzv1alpha1.Sandbox{
			ObjectMeta: metav1.ObjectMeta{Name: "python", Namespace: tenantName},
			Spec: agentzv1alpha1.SandboxSpec{Inference: agentzv1alpha1.SandboxInference{
				Models:       []agentzv1alpha1.InferenceModelRef{model},
				DefaultModel: model,
			}},
			Status: sandboxStatus,
		},
		&agentzv1alpha1.Workspace{
			ObjectMeta: metav1.ObjectMeta{Name: tenantName},
			Spec:       agentzv1alpha1.WorkspaceSpec{Type: agentzv1alpha1.WorkspaceTypeCoding},
		},
		&appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Name: sinjectorName(agt), Namespace: tenantName},
			Status:     appsv1.DeploymentStatus{Replicas: 1, UpdatedReplicas: 1, ReadyReplicas: 1},
		},
	)
	r.Bao = &fakeBao{}
	return r, r.Client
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
	key := client.ObjectKey{Namespace: tenantName, Name: "agent"}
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
	err := c.Get(t.Context(), client.ObjectKey{Namespace: tenantName, Name: "agent" + skillsJobNameSuffix}, job)
	if err != nil {
		t.Fatalf("skills job: %v", err)
	}
	job.Status.Conditions = []batchv1.JobCondition{
		{Type: batchv1.JobComplete, Status: corev1.ConditionTrue},
	}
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
	err := c.Get(t.Context(), client.ObjectKey{Namespace: tenantName, Name: "agent"}, deployment)
	if err != nil {
		t.Fatalf("agent deployment: %v", err)
	}
	return deployment
}

func setSandboxStatus(t *testing.T, c client.Client, status agentzv1alpha1.SandboxStatus) {
	t.Helper()
	sandbox := &agentzv1alpha1.Sandbox{}
	err := c.Get(t.Context(), client.ObjectKey{Namespace: tenantName, Name: "python"}, sandbox)
	if err != nil {
		t.Fatal(err)
	}
	sandbox.Status = status
	if err := c.Update(t.Context(), sandbox); err != nil {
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
		want := corev1.VolumeMount{
			Name:      agentzv1alpha1.EnvironmentVolume,
			MountPath: "/nix",
			SubPath:   "nix",
			ReadOnly:  true,
		}
		mounted := slices.ContainsFunc(container.VolumeMounts, func(m corev1.VolumeMount) bool {
			return apiequality.Semantic.DeepEqual(m, want)
		})
		if !mounted {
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
	built := environmentStatus(agentzv1alpha1.SandboxReasonEnvironmentBuilt, "The environment is built.", testEnvironment)
	r, c := newEnvironmentTest(t, built)

	deployment := startAgent(t, r, c)
	if got := mountedEnvironment(t, deployment); got != testEnvironment {
		t.Fatalf("environment = %s, want %s", got, testEnvironment)
	}
	if image := deployment.Spec.Template.Spec.Containers[0].Image; image != "agent:test" {
		t.Fatalf("image = %s, want the platform base image for an empty spec.image", image)
	}
}

// TestAgentKeepsEnvironmentWhileBuildingOrFailed keeps the Agent running,
// unchanged, on its environment while a package edit builds and after its
// build fails. Agent edits still apply on that environment.
func TestAgentKeepsEnvironmentWhileBuildingOrFailed(t *testing.T) {
	t.Parallel()
	built := environmentStatus(agentzv1alpha1.SandboxReasonEnvironmentBuilt, "The environment is built.", testEnvironment)
	r, c := newEnvironmentTest(t, built)
	running := startAgent(t, r, c)

	building := environmentStatus(agentzv1alpha1.SandboxReasonEnvironmentBuilding, "The environment build is queued or running.", "")
	setSandboxStatus(t, c, building)
	reconcileAgent(t, r)
	if got := agentDeployment(t, c); !apiequality.Semantic.DeepEqual(got.Spec, running.Spec) {
		t.Fatal("a building environment changed the running Deployment")
	}

	failed := environmentStatus(agentzv1alpha1.SandboxReasonEnvironmentBuildFailed, "unknown nix packages: nope", "")
	setSandboxStatus(t, c, failed)
	reconcileAgent(t, r)
	if got := agentDeployment(t, c); !apiequality.Semantic.DeepEqual(got.Spec, running.Spec) {
		t.Fatal("a failed environment build changed the running Deployment")
	}

	agt := &agentzv1alpha1.Agent{}
	err := c.Get(t.Context(), client.ObjectKey{Namespace: tenantName, Name: "agent"}, agt)
	if err != nil {
		t.Fatal(err)
	}
	ready := apimeta.FindStatusCondition(agt.Status.Conditions, agentzv1alpha1.ConditionTypeReady.String())
	if ready.Reason == agentzv1alpha1.ReasonEnvironmentNotReady {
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

// TestAgentWithoutEnvironmentReportsSandboxError keeps an Agent not ready when
// its Sandbox never built an environment, and reports the build error.
func TestAgentWithoutEnvironmentReportsSandboxError(t *testing.T) {
	t.Parallel()
	failed := environmentStatus(agentzv1alpha1.SandboxReasonEnvironmentBuildFailed, "unknown nix packages: nope", "")
	r, c := newEnvironmentTest(t, failed)

	reconcileAgent(t, r)
	err := c.Get(t.Context(), client.ObjectKey{Namespace: tenantName, Name: "agent"}, &appsv1.Deployment{})
	if !apierrors.IsNotFound(err) {
		t.Fatalf("get deployment = %v, want none without an environment", err)
	}
	agt := &agentzv1alpha1.Agent{}
	err = c.Get(t.Context(), client.ObjectKey{Namespace: tenantName, Name: "agent"}, agt)
	if err != nil {
		t.Fatal(err)
	}
	ready := apimeta.FindStatusCondition(agt.Status.Conditions, agentzv1alpha1.ConditionTypeReady.String())
	blocked := ready != nil && ready.Status == metav1.ConditionFalse &&
		ready.Reason == agentzv1alpha1.ReasonEnvironmentNotReady
	if !blocked || ready.Message != "unknown nix packages: nope" {
		t.Fatalf("Ready = %+v, want False with the Sandbox's build error", ready)
	}
	degraded := apimeta.IsStatusConditionTrue(agt.Status.Conditions, agentzv1alpha1.ConditionTypeDegraded.String())
	if !degraded {
		t.Fatal("Agent is not degraded by a failed environment build")
	}
}

// TestAgentRollsOnceOntoNewEnvironment switches the Agent to the Sandbox's
// new environment once it is ready, and only then.
func TestAgentRollsOnceOntoNewEnvironment(t *testing.T) {
	t.Parallel()
	built := environmentStatus(agentzv1alpha1.SandboxReasonEnvironmentBuilt, "The environment is built.", testEnvironment)
	r, c := newEnvironmentTest(t, built)
	running := startAgent(t, r, c)

	rebuilt := environmentStatus(agentzv1alpha1.SandboxReasonEnvironmentBuilt, "The environment is built.", otherEnvironment)
	setSandboxStatus(t, c, rebuilt)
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

// TestOpencodeConfigOmitsNonChatModels keeps OpenCode's config valid when a
// Sandbox approves embeddings next to chat models.
func TestOpencodeConfigOmitsNonChatModels(t *testing.T) {
	t.Parallel()
	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := agentzv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	const ns = "workspace"
	chat := agentzv1alpha1.InferenceModel{
		ID:          "chat",
		DisplayName: "Chat",
		Modalities: agentzv1alpha1.InferenceModelModalities{
			Input:  []agentzv1alpha1.InferenceModelModality{agentzv1alpha1.InferenceModelModalityText},
			Output: []agentzv1alpha1.InferenceModelModality{agentzv1alpha1.InferenceModelModalityText},
		},
		Limits: agentzv1alpha1.InferenceModelLimits{Context: 1000, Output: 100},
	}
	embedding := agentzv1alpha1.InferenceModel{
		ID:          "embedding",
		DisplayName: "Embedding",
		Modalities: agentzv1alpha1.InferenceModelModalities{
			Input: []agentzv1alpha1.InferenceModelModality{agentzv1alpha1.InferenceModelModalityText},
		},
		Limits:    agentzv1alpha1.InferenceModelLimits{Context: 1000},
		Endpoints: []agentzv1alpha1.InferenceModelEndpoint{"/embeddings"},
	}
	ref := func(provider, model string) agentzv1alpha1.InferenceModelRef {
		return agentzv1alpha1.InferenceModelRef{
			Scope:    agentzv1alpha1.ResourceScopeWorkspace,
			Provider: provider,
			Model:    model,
		}
	}
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{
			Name:   ns,
			Labels: map[string]string{agentzv1alpha1.WorkspaceNameLabel: ns},
		}},
		&agentzv1alpha1.Workspace{ObjectMeta: metav1.ObjectMeta{Name: ns}},
		&agentzv1alpha1.InferenceProvider{
			ObjectMeta: metav1.ObjectMeta{Name: "mixed", Namespace: ns},
			Spec: agentzv1alpha1.InferenceProviderSpec{
				Kind:   agentzv1alpha1.InferenceProviderKindOpenAICompatible,
				Models: []agentzv1alpha1.InferenceModel{chat, embedding},
			},
		},
		&agentzv1alpha1.InferenceProvider{
			ObjectMeta: metav1.ObjectMeta{Name: "embeddings", Namespace: ns},
			Spec: agentzv1alpha1.InferenceProviderSpec{
				Kind:   agentzv1alpha1.InferenceProviderKindOpenAI,
				Models: []agentzv1alpha1.InferenceModel{embedding},
			},
		},
		&agentzv1alpha1.Sandbox{
			ObjectMeta: metav1.ObjectMeta{Name: "sandbox", Namespace: ns},
			Spec: agentzv1alpha1.SandboxSpec{
				Inference: agentzv1alpha1.SandboxInference{
					Models: []agentzv1alpha1.InferenceModelRef{
						ref("mixed", "chat"),
						ref("mixed", "embedding"),
						ref("embeddings", "embedding"),
					},
					DefaultModel: ref("mixed", "chat"),
				},
			},
		},
	).Build()
	agt := &agentzv1alpha1.Agent{
		ObjectMeta: metav1.ObjectMeta{Name: "agent", Namespace: ns},
		Spec: agentzv1alpha1.AgentSpec{
			SandboxRef: agentzv1alpha1.ResourceReference{
				Scope: agentzv1alpha1.ResourceScopeWorkspace,
				Name:  "sandbox",
			},
		},
	}
	envCfg, err := (&Reconciler{Client: c}).resolveSandbox(t.Context(), agt)
	if err != nil {
		t.Fatal(err)
	}
	raw, _, err := renderOpencodeConfig(agt, envCfg)
	if err != nil {
		t.Fatal(err)
	}
	var cfg opencodeConfigFile
	if err := json.Unmarshal(raw, &cfg); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(cfg.EnabledProviders, []string{"mixed"}) {
		t.Fatalf("enabled providers = %v, want [mixed]", cfg.EnabledProviders)
	}
	models := slices.Sorted(maps.Keys(cfg.Provider["mixed"].Models))
	if !slices.Equal(models, []string{"chat"}) {
		t.Fatalf("mixed models = %v, want [chat]", models)
	}
}

type selectModelsCase struct {
	name       string
	inference  agentzv1alpha1.SandboxInference
	attachment string
	fails      bool
}

// TestSelectModels keeps text-only defaults without an attachment model and
// rejects a default that is not one of the Sandbox's chat models.
func TestSelectModels(t *testing.T) {
	t.Parallel()
	image := []agentzv1alpha1.InferenceModelModality{
		agentzv1alpha1.InferenceModelModalityText,
		agentzv1alpha1.InferenceModelModalityImage,
	}
	models := map[string]opencodeModelFile{
		"text":   {},
		"vision": {Attachment: true, Modalities: opencodeModelModalitiesFile{Input: image}},
	}
	providers := map[string]*opencodeProviderFile{"openai": {Models: models}}
	ref := func(provider, model string) agentzv1alpha1.InferenceModelRef {
		return agentzv1alpha1.InferenceModelRef{Provider: provider, Model: model}
	}
	vision := ref("openai", "vision")
	text := ref("openai", "text")
	cases := []selectModelsCase{
		{
			name:      "text-only default",
			inference: agentzv1alpha1.SandboxInference{DefaultModel: text},
		},
		{
			name:       "vision default",
			inference:  agentzv1alpha1.SandboxInference{DefaultModel: vision},
			attachment: "openai/vision",
		},
		{
			name:       "vision attachment",
			inference:  agentzv1alpha1.SandboxInference{DefaultModel: text, AttachmentModel: &vision},
			attachment: "openai/vision",
		},
		{
			name:      "text-only attachment",
			inference: agentzv1alpha1.SandboxInference{DefaultModel: vision, AttachmentModel: &text},
			fails:     true,
		},
		{
			name:      "default is not a chat model",
			inference: agentzv1alpha1.SandboxInference{DefaultModel: ref("openai", "embedding")},
			fails:     true,
		},
		{
			name:      "default provider has no chat models",
			inference: agentzv1alpha1.SandboxInference{DefaultModel: ref("embeddings", "embedding")},
			fails:     true,
		},
	}
	for _, tc := range cases {
		cfg := sandboxConfig{Providers: providers}
		sandbox := &agentzv1alpha1.Sandbox{
			Spec: agentzv1alpha1.SandboxSpec{Inference: tc.inference},
		}
		err := cfg.selectModels(sandbox)
		if (err != nil) != tc.fails {
			t.Fatalf("%s: error = %v, want failure %v", tc.name, err, tc.fails)
		}
		if err == nil && cfg.AttachmentModel != tc.attachment {
			t.Fatalf("%s: attachment model = %q, want %q", tc.name, cfg.AttachmentModel, tc.attachment)
		}
	}
}
