package workflowrun

import (
	"io"
	"log"
	"net/http/httptest"
	"strings"
	"testing"

	wfv1 "github.com/argoproj/argo-workflows/v4/pkg/apis/workflow/v1alpha1"
	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/registry"
	"github.com/google/go-containerregistry/pkg/v1/random"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/accuknox/agentz/internal/environment"
	"github.com/accuknox/agentz/internal/gateway/steps"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

const buildNamespace = "agentz-system"

// sandboxReports makes the Sandbox report on its current spec, as its
// controller does after reconciling it. It reports the environment for hash,
// built unless reason says otherwise.
func (h *harness) sandboxReports(hash, reason, message string) {
	h.t.Helper()
	sandbox := h.sandbox()
	sandbox.Status.Environment = agentzv1alpha1.SandboxEnvironment{Hash: hash}
	status := metav1.ConditionFalse
	if reason == agentzv1alpha1.SandboxReasonEnvironmentBuilt {
		sandbox.Status.Environment.Image = "registry.test/env-" + hash
		status = metav1.ConditionTrue
	}
	apimeta.SetStatusCondition(&sandbox.Status.Conditions, metav1.Condition{
		Type:               agentzv1alpha1.SandboxConditionEnvironmentReady,
		Status:             status,
		ObservedGeneration: sandbox.Generation,
		Reason:             reason,
		Message:            message,
	})
	if err := h.r.Update(h.t.Context(), sandbox); err != nil {
		h.t.Fatal(err)
	}
}

// editSandbox changes the Sandbox's spec, which its controller has yet to see.
func (h *harness) editSandbox() {
	h.t.Helper()
	sandbox := h.sandbox()
	sandbox.Generation++
	if err := h.r.Update(h.t.Context(), sandbox); err != nil {
		h.t.Fatal(err)
	}
}

func (h *harness) sandbox() *agentzv1alpha1.Sandbox {
	h.t.Helper()
	sandbox := &agentzv1alpha1.Sandbox{}
	err := h.r.Get(h.t.Context(), client.ObjectKey{Namespace: testNamespace, Name: "sandbox"}, sandbox)
	if err != nil {
		h.t.Fatal(err)
	}
	return sandbox
}

// reconcileTimes reconciles n times and returns the stored run.
func (h *harness) reconcileTimes(n int) *agentzv1alpha1.WorkflowRun {
	h.t.Helper()
	var run *agentzv1alpha1.WorkflowRun
	for range n {
		run = h.mustReconcile()
	}
	return run
}

// compileWith compiles a one-step batch of the run against the Agent's step
// template, whose environment is the Agent's current one, and returns the
// step's environment.
func compileWith(t *testing.T, run *agentzv1alpha1.WorkflowRun, retryOf, agentEnvironment string) string {
	t.Helper()
	kinds := &wfv1.WorkflowTemplate{Spec: wfv1.WorkflowSpec{Templates: []wfv1.Template{{
		Name:   string(agentzv1alpha1.StepKindScript),
		Script: &wfv1.ScriptTemplate{},
		Volumes: []corev1.Volume{{
			Name: agentzv1alpha1.EnvironmentVolume,
			VolumeSource: corev1.VolumeSource{
				Image: &corev1.ImageVolumeSource{
					Reference:  agentEnvironment,
					PullPolicy: corev1.PullIfNotPresent,
				},
			},
		}},
	}}}}
	batch := steps.Batch{
		Key: "batch-" + retryOf,
		Steps: []steps.Step{{
			Name:    "a",
			Node:    "collect",
			Kind:    agentzv1alpha1.StepKindScript,
			Timeout: 60,
			RetryOf: retryOf,
		}},
	}
	wf, err := steps.Compile(run, "tenant", batch, kinds, "gateway")
	if err != nil {
		t.Fatal(err)
	}
	return wf.Spec.Templates[1].Volumes[0].Image.Reference
}

// TestRunPinsBuiltEnvironment records the Sandbox's environment when the run
// is created and starts on it.
func TestRunPinsBuiltEnvironment(t *testing.T) {
	t.Parallel()
	h := newHarness(t, &agentzv1alpha1.WorkflowRun{ObjectMeta: metav1.ObjectMeta{Name: "run"}})

	run := h.start()

	want := agentzv1alpha1.SandboxEnvironment{
		Hash:  "built",
		Image: "registry.test/env-built",
	}
	if run.Status.Environment != want {
		t.Fatalf("environment = %+v, want %+v", run.Status.Environment, want)
	}
}

// TestRunWaitsForEnvironment keeps a run Pending while its environment
// builds and starts it on the environment once built.
func TestRunWaitsForEnvironment(t *testing.T) {
	t.Parallel()
	h := newHarness(t, &agentzv1alpha1.WorkflowRun{ObjectMeta: metav1.ObjectMeta{Name: "run"}})
	h.sandboxReports(
		"next",
		agentzv1alpha1.SandboxReasonEnvironmentBuilding,
		"The environment build is queued or running.",
	)

	run := h.reconcileTimes(4)

	if run.Status.Phase != agentzv1alpha1.WorkflowRunPhasePending || len(h.agent.created) != 0 {
		t.Fatalf("phase = %q after %d sessions, want Pending without one", run.Status.Phase, len(h.agent.created))
	}
	if want := (agentzv1alpha1.SandboxEnvironment{Hash: "next"}); run.Status.Environment != want {
		t.Fatalf("environment = %+v, want %+v", run.Status.Environment, want)
	}

	h.sandboxReports("next", agentzv1alpha1.SandboxReasonEnvironmentBuilt, "The environment is built.")
	run = h.mustReconcile()

	running := run.Status.Phase == agentzv1alpha1.WorkflowRunPhaseRunning
	if !running || run.Status.Environment.Image != "registry.test/env-next" {
		t.Fatalf("phase = %q on %+v, want Running on the built environment", run.Status.Phase, run.Status.Environment)
	}
}

// TestRunWaitsForSandboxToSeeEdit pins the environment of packages edited
// just before the run, not the one the Sandbox reported before the edit.
func TestRunWaitsForSandboxToSeeEdit(t *testing.T) {
	t.Parallel()
	h := newHarness(t, &agentzv1alpha1.WorkflowRun{ObjectMeta: metav1.ObjectMeta{Name: "run"}})
	h.editSandbox()

	run := h.reconcileTimes(3)
	if run.Status.Phase != agentzv1alpha1.WorkflowRunPhasePending || run.Status.Environment.Hash != "" {
		t.Fatalf("phase = %q on %+v, want Pending and unpinned", run.Status.Phase, run.Status.Environment)
	}

	h.sandboxReports("edited", agentzv1alpha1.SandboxReasonEnvironmentBuilt, "The environment is built.")
	run = h.mustReconcile()

	want := agentzv1alpha1.SandboxEnvironment{
		Hash:  "edited",
		Image: "registry.test/env-edited",
	}
	if run.Status.Phase != agentzv1alpha1.WorkflowRunPhaseRunning || run.Status.Environment != want {
		t.Fatalf("phase = %q on %+v, want Running on %+v", run.Status.Phase, run.Status.Environment, want)
	}
}

// TestFailedEnvironmentFailsRun fails the run with the build error.
func TestFailedEnvironmentFailsRun(t *testing.T) {
	t.Parallel()
	h := newHarness(t, &agentzv1alpha1.WorkflowRun{ObjectMeta: metav1.ObjectMeta{Name: "run"}})
	h.sandboxReports("broken", agentzv1alpha1.SandboxReasonEnvironmentBuildFailed, "attribute 'nope' missing")

	run := h.reconcileTimes(3)

	want := "The environment failed to build: attribute 'nope' missing"
	if run.Status.Phase != agentzv1alpha1.WorkflowRunPhaseFailed || run.Status.Message != want {
		t.Fatalf("status = %q %q, want Failed %q", run.Status.Phase, run.Status.Message, want)
	}
	if run.Status.Environment.Hash != "broken" || len(h.agent.created) != 0 {
		t.Fatalf(
			"environment = %+v after %d sessions, want the broken pin and none",
			run.Status.Environment,
			len(h.agent.created),
		)
	}
}

// TestSandboxEditKeepsPin runs every later batch, retries included, on the
// pinned environment after the Sandbox and its Agent move on.
func TestSandboxEditKeepsPin(t *testing.T) {
	t.Parallel()
	h := newHarness(t, &agentzv1alpha1.WorkflowRun{ObjectMeta: metav1.ObjectMeta{Name: "run"}})
	h.start()

	h.editSandbox()
	h.sandboxReports("edited", agentzv1alpha1.SandboxReasonEnvironmentBuilt, "The environment is built.")
	run := h.mustReconcile()

	want := agentzv1alpha1.SandboxEnvironment{
		Hash:  "built",
		Image: "registry.test/env-built",
	}
	if run.Status.Environment != want {
		t.Fatalf("environment = %+v after the edit, want %+v", run.Status.Environment, want)
	}
	for _, retryOf := range []string{"", "steps-first.a"} {
		if got := compileWith(t, run, retryOf, "registry.test/env-edited"); got != want.Image {
			t.Fatalf("batch retrying %q runs on %q, want the pinned %q", retryOf, got, want.Image)
		}
	}
}

// TestMovedOnSandboxKeepsBuildingPin finishes the pinned environment's build
// after the Sandbox moves on to other packages, and fails the run if that
// build fails.
func TestMovedOnSandboxKeepsBuildingPin(t *testing.T) {
	t.Parallel()
	for _, build := range []batchv1.JobConditionType{batchv1.JobComplete, batchv1.JobFailed} {
		t.Run(string(build), func(t *testing.T) {
			t.Parallel()
			h := newHarness(t, &agentzv1alpha1.WorkflowRun{ObjectMeta: metav1.ObjectMeta{Name: "run"}})
			repo := h.environments()
			pinned := h.ensure("ripgrep")
			h.editSandbox()
			h.sandboxReports(pinned, agentzv1alpha1.SandboxReasonEnvironmentBuilding, "")
			h.reconcileTimes(3)

			h.editSandbox()
			h.sandboxReports(h.ensure("ripgrep", "jq"), agentzv1alpha1.SandboxReasonEnvironmentBuilding, "")
			run := h.mustReconcile()
			if run.Status.Phase != agentzv1alpha1.WorkflowRunPhasePending || run.Status.Environment.Hash != pinned {
				t.Fatalf("phase = %q on %+v, want Pending on %s", run.Status.Phase, run.Status.Environment, pinned)
			}

			job := &batchv1.Job{}
			err := h.r.Get(t.Context(), client.ObjectKey{Namespace: buildNamespace, Name: "env-" + pinned + "-amd64"}, job)
			if err != nil {
				t.Fatal(err)
			}
			if build == batchv1.JobComplete {
				image, err := random.Image(64, 1)
				if err != nil {
					t.Fatal(err)
				}
				if err := remote.Write(repo.Tag(job.Name), image); err != nil {
					t.Fatal(err)
				}
			}
			job.Status.Conditions = []batchv1.JobCondition{{
				Type:    build,
				Status:  corev1.ConditionTrue,
				Message: "deadline exceeded",
			}}
			if err := h.r.Status().Update(t.Context(), job); err != nil {
				t.Fatal(err)
			}
			run = h.mustReconcile()

			if build == batchv1.JobFailed {
				want := "The environment failed to build: deadline exceeded"
				if run.Status.Phase != agentzv1alpha1.WorkflowRunPhaseFailed || run.Status.Message != want {
					t.Fatalf("status = %q %q, want Failed %q", run.Status.Phase, run.Status.Message, want)
				}
				return
			}
			index, err := remote.Index(repo.Tag("env-" + pinned))
			if err != nil {
				t.Fatal(err)
			}
			digest, err := index.Digest()
			if err != nil {
				t.Fatal(err)
			}
			want := agentzv1alpha1.SandboxEnvironment{
				Hash:  pinned,
				Image: repo.Digest(digest.String()).String(),
			}
			if run.Status.Phase != agentzv1alpha1.WorkflowRunPhaseRunning || run.Status.Environment != want {
				t.Fatalf("phase = %q on %+v, want Running on %+v", run.Status.Phase, run.Status.Environment, want)
			}
		})
	}
}

// environments gives the harness an environment module with one amd64 node
// and an in-memory registry.
func (h *harness) environments() name.Repository {
	h.t.Helper()
	server := httptest.NewServer(registry.New(registry.Logger(log.New(io.Discard, "", 0))))
	h.t.Cleanup(server.Close)
	repo, err := name.NewRepository(strings.TrimPrefix(server.URL, "http://")+"/environments", name.Insecure)
	if err != nil {
		h.t.Fatal(err)
	}
	node := &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{
			Name:   "node",
			Labels: map[string]string{corev1.LabelArchStable: "amd64"},
		},
		Status: corev1.NodeStatus{
			Conditions: []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionTrue}},
		},
	}
	if err := h.r.Create(h.t.Context(), node); err != nil {
		h.t.Fatal(err)
	}
	h.r.Environments, err = environment.New(h.t.Context(), h.r.Client, h.r.Client, environment.Config{
		Namespace:        buildNamespace,
		Repository:       repo.String(),
		Insecure:         true,
		BuilderImage:     "builder:test",
		NixCacheEndpoint: "https://cache.nixos.org",
	})
	if err != nil {
		h.t.Fatal(err)
	}
	return repo
}

// ensure starts the environment for packages as the Sandbox controller does.
func (h *harness) ensure(packages ...string) string {
	h.t.Helper()
	env, err := h.r.Environments.Ensure(h.t.Context(), packages)
	if err != nil {
		h.t.Fatal(err)
	}
	return env.Hash
}
