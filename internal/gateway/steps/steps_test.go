package steps

import (
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	wfv1 "github.com/argoproj/argo-workflows/v4/pkg/apis/workflow/v1alpha1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	kueue "sigs.k8s.io/kueue/apis/kueue/v1beta2"
	visibility "sigs.k8s.io/kueue/apis/visibility/v1beta2"

	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

func script(name, node string, deps ...string) gatewayapi.StepDefinition {
	step := gatewayapi.StepDefinition{
		Name:           &name,
		NodeName:       &node,
		Kind:           new(agentzv1alpha1.StepKindScript),
		Script:         &gatewayapi.StepScript{Interpreter: "bash", Source: "echo " + name},
		TimeoutSeconds: new(60),
	}
	if deps != nil {
		step.DependsOn = &deps
	}
	return step
}

func subagent(name, prompt string, model *string) gatewayapi.StepDefinition {
	return gatewayapi.StepDefinition{
		Name:           &name,
		NodeName:       new("collect"),
		Kind:           new(agentzv1alpha1.StepKindSubagent),
		Subagent:       &gatewayapi.StepSubagent{Prompt: prompt, Model: model},
		TimeoutSeconds: new(600),
	}
}

func request(steps ...gatewayapi.StepDefinition) gatewayapi.SubmitStepsRequest {
	return gatewayapi.SubmitStepsRequest{
		BatchKey:  "fetch",
		Rationale: "fetch every source",
		Steps:     steps,
	}
}

func batch(steps ...gatewayapi.StepDefinition) Batch {
	b, errs, err := Resolve(request(steps...), []string{"collect", "report"}, nil, testTemplates())
	if errs != nil || err != nil {
		panic(fmt.Sprint(errs, err))
	}
	return b
}

type resolveCase struct {
	name  string
	batch gatewayapi.SubmitStepsRequest
	want  []gatewayapi.FieldError
}

func TestResolve(t *testing.T) {
	t.Parallel()
	nodes := []string{"collect", "report"}
	tests := []resolveCase{
		{
			name:  "valid DAG",
			batch: request(script("a", "collect"), script("b", "collect", "a"), script("c", "report", "a", "b")),
		},
		{
			name:  "duplicate name",
			batch: request(script("a", "collect"), script("a", "collect")),
			want: []gatewayapi.FieldError{
				{Field: "steps.1.name", Message: `duplicate step name "a"`},
			},
		},
		{
			name:  "unknown node",
			batch: request(script("a", "deploy")),
			want: []gatewayapi.FieldError{
				{Field: "steps.0.node_name", Message: `workflow has no node "deploy". Its nodes are collect, report`},
			},
		},
		{
			name:  "dependency outside the batch",
			batch: request(script("a", "collect", "earlier")),
			want: []gatewayapi.FieldError{
				{Field: "steps.0.depends_on.0", Message: `no step "earlier" in this batch`},
			},
		},
		{
			name:  "self dependency",
			batch: request(script("a", "collect", "a")),
			want: []gatewayapi.FieldError{
				{Field: "steps.0.depends_on", Message: "dependencies form a cycle through a"},
			},
		},
		{
			name: "duplicate file names",
			batch: request(withFiles(
				script("a", "collect"),
				[]gatewayapi.StepInput{
					{Name: "in", From: gatewayapi.ArtifactRef{Upload: new("x")}},
					{Name: "in", From: gatewayapi.ArtifactRef{Upload: new("y")}},
				},
				gatewayapi.StepOutput{Name: "out", Type: gatewayapi.StepOutputTypeFile},
				gatewayapi.StepOutput{Name: "out", Type: gatewayapi.StepOutputTypeDirectory},
			)),
			want: []gatewayapi.FieldError{
				{Field: "steps.0.inputs.1.name", Message: `duplicate input "in"`},
				{Field: "steps.0.outputs.1.name", Message: `duplicate output "out"`},
			},
		},
		{
			name:  "cycle",
			batch: request(script("a", "collect", "c"), script("b", "collect", "a"), script("c", "collect", "b")),
			want: []gatewayapi.FieldError{
				{Field: "steps.0.depends_on", Message: "dependencies form a cycle through a"},
			},
		},
		{
			name: "missing definition without retry_of",
			batch: request(gatewayapi.StepDefinition{
				Name: new("a"),
				Kind: new(agentzv1alpha1.StepKindScript),
			}),
			want: []gatewayapi.FieldError{
				{
					Field:   "steps.0.node_name",
					Message: "required unless retry_of names an earlier step",
				},
				{
					Field:   "steps.0.script",
					Message: "required unless retry_of names an earlier step",
				},
				{
					Field:   "steps.0.timeout_seconds",
					Message: "required unless retry_of names an earlier step",
				},
			},
		},
		{name: "valid sub-agent", batch: request(subagent("s", "summarise", nil))},
		{
			name: "definition of another kind",
			batch: request(
				func() gatewayapi.StepDefinition {
					s := subagent("s", "summarise", nil)
					s.Script = script("s", "collect").Script
					return s
				}(),
				func() gatewayapi.StepDefinition {
					s := script("a", "collect")
					s.Subagent = &gatewayapi.StepSubagent{Prompt: "x"}
					return s
				}(),
			),
			want: []gatewayapi.FieldError{
				{Field: "steps.0.script", Message: "a subagent step takes no script"},
				{Field: "steps.1.subagent", Message: "a script step takes no subagent"},
			},
		},
		{
			name: "sub-agent without a prompt",
			batch: request(gatewayapi.StepDefinition{
				Name:           new("s"),
				NodeName:       new("collect"),
				Kind:           new(agentzv1alpha1.StepKindSubagent),
				TimeoutSeconds: new(60),
			}),
			want: []gatewayapi.FieldError{
				{
					Field:   "steps.0.subagent",
					Message: "required unless retry_of names an earlier step",
				},
			},
		},
		{
			name:  "model outside the sandbox",
			batch: request(subagent("s", "x", new("openai/other"))),
			want: []gatewayapi.FieldError{
				{
					Field:   "steps.0.subagent.model",
					Message: `the sandbox has no model "openai/other". Choose one of pool/default, openai/gpt`,
				},
			},
		},
		{
			name: "sub-agent output named transcript",
			batch: request(withFiles(subagent("s", "summarise", nil), nil,
				gatewayapi.StepOutput{Name: "transcript", Type: gatewayapi.StepOutputTypeFile})),
			want: []gatewayapi.FieldError{
				{
					Field:   "steps.0.outputs.0.name",
					Message: `a sub-agent stores its transcript as output "transcript". Choose another name`,
				},
			},
		},
		{
			name:  "retry of an unknown step",
			batch: request(gatewayapi.StepDefinition{RetryOf: new("steps-other.a")}),
			want: []gatewayapi.FieldError{
				{Field: "steps.0.retry_of", Message: `no step "steps-other.a" in this run`},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, got := resolve(t, tt.batch, nodes, nil, testTemplates())
			if !slices.Equal(got, tt.want) {
				t.Fatalf("resolve(t, ) = %#v, want %#v", got, tt.want)
			}
		})
	}
}

func TestResolveRetry(t *testing.T) {
	t.Parallel()
	nodes := []string{"collect", "report"}
	outputs := []gatewayapi.StepOutput{{Name: "tree", Type: gatewayapi.StepOutputTypeDirectory}}
	failed := withFiles(
		script("b", "report", "a"),
		[]gatewayapi.StepInput{{Name: "data", From: gatewayapi.ArtifactRef{Upload: new("data")}}},
		outputs...,
	)
	failed.Script.Source = "exit 1"
	earlier := *compile(batch(script("a", "collect"), failed))
	original := earlier.Name + ".b"

	again, errs := resolve(
		t,
		request(gatewayapi.StepDefinition{RetryOf: &original}),
		nodes,
		[]wfv1.Workflow{earlier},
		testTemplates(),
	)
	want := Step{
		Name:   "b",
		Node:   "report",
		Kind:   agentzv1alpha1.StepKindScript,
		Script: gatewayapi.StepScript{Interpreter: "bash", Source: "exit 1"},
		Inputs: []Input{{
			Name: "data",
			File: File{Key: "uploads/data", Type: gatewayapi.StepOutputTypeFile},
		}},
		Outputs: outputs,
		Timeout: 60,
		RetryOf: original,
	}
	if errs != nil || len(again.Steps) != 1 || !reflect.DeepEqual(again.Steps[0], want) {
		t.Fatalf("unchanged redo = %#v %v, want %#v", again.Steps, errs, want)
	}

	repaired := gatewayapi.StepDefinition{
		RetryOf: &original,
		Name:    new("b2"),
		Script:  &gatewayapi.StepScript{Interpreter: "python3", Source: "print(1)"},
	}
	fixed, errs := resolve(t, request(repaired), nodes, []wfv1.Workflow{earlier}, testTemplates())
	want.Name, want.Script = "b2", gatewayapi.StepScript{Interpreter: "python3", Source: "print(1)"}
	if errs != nil || !reflect.DeepEqual(fixed.Steps[0], want) {
		t.Fatalf("repaired redo = %#v %v, want %#v", fixed.Steps, errs, want)
	}
}

// TestResolveSubagent defaults a sub-agent to the sandbox's default model,
// refuses kinds the Agent has no template for, and redoes a sub-agent step
// with its prompt and model.
func TestResolveSubagent(t *testing.T) {
	t.Parallel()
	nodes := []string{"collect"}
	b := batch(subagent("s", "summarise", nil))
	if model := b.Steps[0].Subagent.Model; model == nil || *model != "pool/default" {
		t.Fatalf("model = %v, want the sandbox's default", model)
	}

	scriptOnly := testTemplates()
	scriptOnly.Spec.Templates = scriptOnly.Spec.Templates[:1]
	_, errs := resolve(t, request(subagent("s", "x", nil)), nodes, nil, scriptOnly)
	missing := []gatewayapi.FieldError{{
		Field:   "steps.0.kind",
		Message: "the Agent cannot run subagent steps yet. Retry shortly",
	}}
	if !slices.Equal(errs, missing) {
		t.Fatalf("missing template: resolve(t, ) = %#v, want %#v", errs, missing)
	}

	earlier := *compile(batch(withFiles(
		subagent("s", "summarise", new("openai/gpt")),
		nil,
		gatewayapi.StepOutput{Name: "notes", Type: gatewayapi.StepOutputTypeFile},
	)))
	original := earlier.Name + ".s"
	again, errs := resolve(
		t,
		request(gatewayapi.StepDefinition{RetryOf: &original}),
		nodes,
		[]wfv1.Workflow{earlier},
		testTemplates(),
	)
	want := Step{
		Name:     "s",
		Node:     "collect",
		Kind:     agentzv1alpha1.StepKindSubagent,
		Subagent: gatewayapi.StepSubagent{Prompt: "summarise", Model: new("openai/gpt")},
		Inputs:   []Input{},
		Outputs:  []gatewayapi.StepOutput{{Name: "notes", Type: gatewayapi.StepOutputTypeFile}},
		Timeout:  600,
		RetryOf:  original,
	}
	if errs != nil || !reflect.DeepEqual(again.Steps[0], want) {
		t.Fatalf("redo = %#v %v, want %#v", again.Steps, errs, want)
	}
	asScript := gatewayapi.StepDefinition{
		RetryOf: &original,
		Kind:    new(agentzv1alpha1.StepKindScript),
		Script:  &gatewayapi.StepScript{Interpreter: "sh", Source: "true"},
	}
	changed, errs := resolve(t, request(asScript), nodes, []wfv1.Workflow{earlier}, testTemplates())
	dropped := errs == nil && changed.Steps[0].Subagent == (gatewayapi.StepSubagent{})
	if !dropped || changed.Steps[0].Script.Source != "true" {
		t.Fatalf("redo as a script = %#v %v, want the copied sub-agent definition dropped", changed.Steps, errs)
	}
}

const (
	pinnedEnvironment = "registry.test/environments@sha256:1111111111111111111111111111111111111111111111111111111111111111"
	agentEnvironment  = "registry.test/environments@sha256:2222222222222222222222222222222222222222222222222222222222222222"
)

func testRun() *agentzv1alpha1.WorkflowRun {
	return &agentzv1alpha1.WorkflowRun{
		ObjectMeta: metav1.ObjectMeta{Name: "triage-1", Namespace: "ws-1", UID: "run-uid"},
		Spec:       agentzv1alpha1.WorkflowRunSpec{AgentName: "helper", WorkflowName: "triage"},
		Status: agentzv1alpha1.WorkflowRunStatus{
			Environment: agentzv1alpha1.SandboxEnvironment{Hash: "pinned", Image: pinnedEnvironment},
		},
	}
}

// environmentVolume is how the Agent controller's step templates mount the
// environment the Agent runs on.
func environmentVolume() []corev1.Volume {
	return []corev1.Volume{{
		Name: agentzv1alpha1.EnvironmentVolume,
		VolumeSource: corev1.VolumeSource{
			Image: &corev1.ImageVolumeSource{
				Reference:  agentEnvironment,
				PullPolicy: corev1.PullIfNotPresent,
			},
		},
	}}
}

// skillInput is how the Agent controller's subagent template loads a skill.
var skillInput = wfv1.Artifact{
	Name:    "skill-pdf",
	Path:    "/var/lib/agentz/skills/immutable/pdf",
	Mode:    new(int32(0o755)),
	Archive: &wfv1.ArchiveStrategy{Tar: &wfv1.TarStrategy{}},
	ArtifactLocation: wfv1.ArtifactLocation{
		Plugin: &wfv1.PluginArtifact{
			Name:          "agentz",
			Configuration: "directory",
			Key:           SkillsDir + "org-acme/immutable-skills/pdf/v3",
		},
	},
}

// testTemplates stands in for the Agent controller's step templates.
func testTemplates() *wfv1.WorkflowTemplate {
	return &wfv1.WorkflowTemplate{
		Spec: wfv1.WorkflowSpec{
			Templates: []wfv1.Template{
				{
					Name: string(agentzv1alpha1.StepKindScript),
					Metadata: wfv1.Metadata{
						Labels: map[string]string{
							agentzv1alpha1.StepKindTaintKey: string(agentzv1alpha1.StepKindScript),
						},
					},
					Volumes: environmentVolume(),
					Script: &wfv1.ScriptTemplate{
						Source: "{{inputs.parameters.source}}",
						Container: corev1.Container{
							Image:   "agent:v2",
							Command: []string{"{{inputs.parameters.interpreter}}"},
						},
					},
				},
				{
					Name: string(agentzv1alpha1.StepKindSubagent),
					Metadata: wfv1.Metadata{
						Labels: map[string]string{
							agentzv1alpha1.StepKindTaintKey: string(agentzv1alpha1.StepKindSubagent),
						},
					},
					Volumes: environmentVolume(),
					Inputs: wfv1.Inputs{
						Parameters: []wfv1.Parameter{{
							Name:    agentzv1alpha1.StepParamModel,
							Default: wfv1.AnyStringPtr("pool/default"),
							Enum:    []wfv1.AnyString{"pool/default", "openai/gpt"},
						}},
						Artifacts: wfv1.Artifacts{skillInput},
					},
					Script: &wfv1.ScriptTemplate{
						Source:    "{{inputs.parameters.prompt}}",
						Container: corev1.Container{Image: "agent:v2", Command: []string{"agentz", "subagent"}},
					},
				},
			},
		},
	}
}

func compile(b Batch) *wfv1.Workflow {
	wf, err := Compile(testRun(), "acme", b, testTemplates(), "gateway-aud")
	if err != nil {
		panic(err)
	}
	return wf
}

func resolve(t *testing.T, req gatewayapi.SubmitStepsRequest, nodes []string, earlier []wfv1.Workflow, kinds *wfv1.WorkflowTemplate) (Batch, []gatewayapi.FieldError) {
	t.Helper()
	b, errs, err := Resolve(req, nodes, earlier, kinds)
	if err != nil {
		t.Fatal(err)
	}
	return b, errs
}

func status(t *testing.T, wfs []wfv1.Workflow, pods []corev1.Pod, pending []visibility.PendingWorkload) gatewayapi.GetStepsResponse {
	t.Helper()
	got, err := Status(wfs, pods, pending)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

// finished marks every step of a compiled batch Succeeded.
func finished(wf *wfv1.Workflow) wfv1.Workflow {
	wf.Status.Nodes = wfv1.Nodes{}
	for _, task := range wf.Spec.Templates[0].DAG.Tasks {
		id := stepID(wf, task.Name)
		wf.Status.Nodes[id] = wfv1.NodeStatus{ID: id, Name: id, Phase: wfv1.NodeSucceeded}
	}
	return *wf
}

func withFiles(step gatewayapi.StepDefinition, inputs []gatewayapi.StepInput, outputs ...gatewayapi.StepOutput) gatewayapi.StepDefinition {
	if inputs != nil {
		step.Inputs = &inputs
	}
	if outputs != nil {
		step.Outputs = &outputs
	}
	return step
}

func TestCompile(t *testing.T) {
	t.Parallel()
	wf := compile(batch(script("a", "collect"), script("b", "report", "a")))

	if wf.Name != "steps-f77bc108bdac77e948dc" || wf.Namespace != "ws-1" {
		t.Fatalf("name = %s/%s", wf.Namespace, wf.Name)
	}
	if other := compile(Batch{Key: "other"}); other.Name == wf.Name {
		t.Fatal("different batch keys share a Workflow name")
	}
	owner := wf.OwnerReferences
	ownedByRun := len(owner) == 1 && owner[0].Kind == "WorkflowRun" && owner[0].UID == "run-uid"
	if !ownedByRun || owner[0].Controller == nil || !*owner[0].Controller {
		t.Fatalf("owner = %#v", owner)
	}
	wantLabels := map[string]string{
		"workflows.argoproj.io/controller-instanceid": "agentz",
		"agentz.accuknox.com/tenant":                  "acme",
		"agentz.accuknox.com/agent":                   "helper",
		"agentz.accuknox.com/workflow-run-uid":        "run-uid",
	}
	if !maps.Equal(wf.Labels, wantLabels) {
		t.Fatalf("labels = %v", wf.Labels)
	}
	key := wf.Annotations["agentz.accuknox.com/batch-key"]
	rationale := wf.Annotations["agentz.accuknox.com/rationale"]
	if key != "fetch" || rationale != "fetch every source" {
		t.Fatalf("annotations = %v", wf.Annotations)
	}

	spec := wf.Spec
	automount := spec.AutomountServiceAccountToken == nil || *spec.AutomountServiceAccountToken
	executor := spec.Executor != nil && spec.Executor.ServiceAccountName == "agentz-step-executor"
	if spec.ServiceAccountName != "helper-worker" || automount || !executor {
		t.Fatalf(
			"pod identity = %q automount=%v executor=%v",
			spec.ServiceAccountName,
			spec.AutomountServiceAccountToken,
			spec.Executor,
		)
	}
	wantPodLabels := map[string]string{
		"kueue.x-k8s.io/queue-name":            "helper",
		"agentz.accuknox.com/tenant":           "acme",
		"agentz.accuknox.com/agent":            "helper",
		"agentz.accuknox.com/workspace":        "ws-1",
		"agentz.accuknox.com/workflow-run-uid": "run-uid",
	}
	if spec.PodMetadata == nil || !maps.Equal(spec.PodMetadata.Labels, wantPodLabels) {
		t.Fatalf("pod labels = %v", spec.PodMetadata)
	}
	if spec.ActiveDeadlineSeconds != nil || spec.RetryStrategy != nil || spec.PodSpecPatch != "" {
		t.Fatal("batch must have no deadline, no retry and no pod-wide patch")
	}
	if len(spec.Templates) != 3 || spec.Entrypoint != spec.Templates[0].Name {
		t.Fatalf("templates = %#v", spec.Templates)
	}
	dag := spec.Templates[0]
	limited := dag.RetryStrategy != nil || dag.Timeout != "" || dag.ActiveDeadlineSeconds != nil
	if dag.DAG == nil || dag.DAG.FailFast == nil || *dag.DAG.FailFast || limited {
		t.Fatalf("dag template = %#v", dag)
	}
	b := dag.DAG.Tasks[1]
	params := map[string]string{}
	for _, p := range b.Arguments.Parameters {
		params[p.Name] = p.Value.String()
	}
	want := map[string]string{
		"step":        "b",
		"node":        "report",
		"interpreter": "bash",
		"source":      "echo b",
		"timeout":     "60",
	}
	dependsOnA := slices.Equal(b.Dependencies, []string{"a"})
	if b.Name != "b" || !dependsOnA || !maps.Equal(params, want) || b.TemplateRef != nil {
		t.Fatalf("task = %#v params=%v", b, params)
	}
	tmpl := wf.GetTemplateByName(b.Template)
	copied := tmpl != nil && tmpl.Script != nil && tmpl.Script.Image == "agent:v2"
	if !copied || tmpl.Metadata.Labels[agentzv1alpha1.StepKindTaintKey] != "script" {
		t.Fatalf("step template = %#v, want a copy of the Agent's script template", tmpl)
	}

	got := Submitted(wf)
	submitted := []gatewayapi.SubmittedStep{
		{Id: wf.Name + ".a", Name: "a"},
		{Id: wf.Name + ".b", Name: "b"},
	}
	if got.BatchId != wf.Name || !slices.Equal(got.Steps, submitted) {
		t.Fatalf("submitted = %#v", got)
	}
}

func TestCompileFiles(t *testing.T) {
	t.Parallel()
	gather := batch(withFiles(script("x", "collect"), nil,
		gatewayapi.StepOutput{Name: "report", Type: gatewayapi.StepOutputTypeFile},
		gatewayapi.StepOutput{Name: "tree", Type: gatewayapi.StepOutputTypeDirectory}))
	gather.Key = "gather"
	earlier := compile(gather)
	x := earlier.Name + ".x"
	inputs := []gatewayapi.StepInput{
		{
			Name: "report",
			From: gatewayapi.ArtifactRef{StepId: &x, Output: new("report")},
		},
		{Name: "tree", From: gatewayapi.ArtifactRef{StepId: &x, Output: new("tree")}},
		{Name: "data", From: gatewayapi.ArtifactRef{Upload: new("data")}},
		{Name: "log", From: gatewayapi.ArtifactRef{StepId: &x, Log: new(true)}},
	}
	resolved, errs := resolve(t, request(
		script("a", "collect"),
		withFiles(
			script("b", "report"),
			inputs,
			gatewayapi.StepOutput{Name: "summary", Type: gatewayapi.StepOutputTypeFile},
		),
	), []string{"collect", "report"}, []wfv1.Workflow{finished(earlier)}, testTemplates())
	if errs != nil {
		t.Fatal(errs)
	}
	wf := compile(resolved)

	plugin := func(key, config string) *wfv1.PluginArtifact {
		return &wfv1.PluginArtifact{Name: "agentz", Configuration: config, Key: key}
	}
	none := &wfv1.ArchiveStrategy{None: &wfv1.NoneStrategy{}}
	artifact := func(name, path, key string) wfv1.Artifact {
		return wfv1.Artifact{
			Name:             name,
			Path:             path,
			Archive:          none,
			ArtifactLocation: wfv1.ArtifactLocation{Plugin: plugin(key, "file")},
		}
	}
	b := wf.GetTemplateByName(wf.Spec.Templates[0].DAG.Tasks[1].Template)
	// Argo unpacks a directory input, which the plugin archived.
	traversable := artifact("tree", "/agentz/inputs/tree", earlier.Name+"/x/outputs/tree")
	traversable.Archive = &wfv1.ArchiveStrategy{Tar: &wfv1.TarStrategy{}}
	traversable.Plugin.Configuration = "directory"
	traversable.Mode = new(int32(0o755))
	wantInputs := []wfv1.Artifact{
		artifact("report", "/agentz/inputs/report", earlier.Name+"/x/outputs/report"),
		traversable,
		artifact("data", "/agentz/inputs/data", "uploads/data"),
		artifact("log", "/agentz/inputs/log", earlier.Name+"/x/main.log"),
	}
	if !reflect.DeepEqual(b.Inputs.Artifacts, wfv1.Artifacts(wantInputs)) {
		t.Fatalf("inputs = %#v", b.Inputs.Artifacts)
	}
	wantOutputs := wfv1.Artifacts{artifact("summary", "/agentz/outputs/summary", wf.Name+"/b/outputs/summary")}
	if !reflect.DeepEqual(b.Outputs.Artifacts, wantOutputs) {
		t.Fatalf("outputs = %#v", b.Outputs.Artifacts)
	}
	result := b.Outputs.Parameters
	if len(result) != 1 || result[0].Name != "result" || result[0].ValueFrom == nil {
		t.Fatalf("result parameter = %#v", result)
	}
	from := result[0].ValueFrom
	if from.Path != "/agentz/outputs/result.json" || from.Default == nil {
		t.Fatalf("result parameter = %#v", result)
	}
	logs := b.ArchiveLocation
	archived := logs != nil && logs.ArchiveLogs != nil && *logs.ArchiveLogs
	if !archived || !reflect.DeepEqual(logs.Plugin, plugin(wf.Name+"/b", "file")) {
		t.Fatalf("log archive = %#v", logs)
	}

	// The gateway token reaches only the plugin containers. A step without
	// inputs has no input plugin container to patch.
	for task, wantInit := range map[string]bool{"a": false, "b": true} {
		var patch corev1.PodSpec
		err := json.Unmarshal([]byte(wf.GetTemplateByName("step-"+task).PodSpecPatch), &patch)
		if err != nil {
			t.Fatal(err)
		}
		if len(patch.Volumes) != 1 || patch.Volumes[0].Projected == nil {
			t.Fatalf("%s token volume = %#v", task, patch.Volumes)
		}
		token := patch.Volumes[0].Projected.Sources[0].ServiceAccountToken
		forGateway := token != nil && token.Audience == "gateway-aud" && token.ExpirationSeconds != nil
		if !forGateway || *token.ExpirationSeconds != 600 {
			t.Fatalf("%s token = %#v", task, token)
		}
		names := func(containers []corev1.Container) []string {
			out := make([]string, 0, len(containers))
			for _, c := range containers {
				mounts := c.VolumeMounts
				tokenVolume := len(mounts) == 1 && mounts[0].Name == patch.Volumes[0].Name
				if !tokenVolume || mounts[0].MountPath+"/token" != TokenPath {
					t.Fatalf("%s mounts = %#v", c.Name, c.VolumeMounts)
				}
				out = append(out, c.Name)
			}
			return out
		}
		if got := names(patch.Containers); !slices.Equal(got, []string{"artifact-plugin-agentz"}) {
			t.Fatalf("%s patched containers = %v", task, got)
		}
		wantInits := []string(nil)
		if wantInit {
			wantInits = []string{"init-artifact-agentz"}
		}
		if got := names(patch.InitContainers); !slices.Equal(got, wantInits) {
			t.Fatalf("%s patched init containers = %v, want %v", task, got, wantInits)
		}
	}
}

type inputRejection struct {
	name    string
	from    gatewayapi.ArtifactRef
	earlier wfv1.Workflow
	want    string
}

func TestResolveRejectsInputs(t *testing.T) {
	t.Parallel()
	gather := batch(withFiles(
		script("x", "collect"),
		nil,
		gatewayapi.StepOutput{Name: "report", Type: gatewayapi.StepOutputTypeFile},
	))
	gather.Key = "gather"
	earlier := compile(gather)
	x := earlier.Name + ".x"
	running := *earlier.DeepCopy()
	done := finished(earlier.DeepCopy())
	tests := []inputRejection{
		{
			name:    "undeclared output",
			from:    gatewayapi.ArtifactRef{StepId: &x, Output: new("other")},
			earlier: done,
			want:    `step ` + x + ` declares no output "other"`,
		},
		{
			name:    "unfinished step",
			from:    gatewayapi.ArtifactRef{StepId: &x, Output: new("report")},
			earlier: running,
			want:    `step ` + x + ` has not succeeded`,
		},
		{
			name:    "unknown step",
			from:    gatewayapi.ArtifactRef{StepId: new("steps-elsewhere.x"), Output: new("report")},
			earlier: done,
			want:    `this run has no step "steps-elsewhere.x"`,
		},
		{
			name:    "upload and step",
			from:    gatewayapi.ArtifactRef{StepId: &x, Output: new("report"), Upload: new("data")},
			earlier: done,
			want:    errRef.Error(),
		},
		{
			name:    "step without output",
			from:    gatewayapi.ArtifactRef{StepId: &x},
			earlier: done,
			want:    errRef.Error(),
		},
		{
			name:    "output and log",
			from:    gatewayapi.ArtifactRef{StepId: &x, Output: new("report"), Log: new(true)},
			earlier: done,
			want:    errRef.Error(),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			step := withFiles(script("b", "report"), []gatewayapi.StepInput{{Name: "in", From: tt.from}})
			_, errs := resolve(
				t,
				request(script("a", "collect"), step),
				[]string{"collect", "report"},
				[]wfv1.Workflow{tt.earlier},
				testTemplates(),
			)
			want := []gatewayapi.FieldError{{Field: "steps.1.inputs.0.from", Message: tt.want}}
			if !slices.Equal(errs, want) {
				t.Fatalf("resolve(t, ) = %#v, want %#v", errs, want)
			}
		})
	}
}

// TestCompileSubagent runs a sub-agent step on the Agent's subagent template
// with its model and skills, and stores its transcript and token usage.
func TestCompileSubagent(t *testing.T) {
	t.Parallel()
	wf := compile(batch(subagent("s", "summarise the sources", nil), subagent("t", "review", new("openai/gpt"))))

	tasks := wf.Spec.Templates[0].DAG.Tasks
	prompts := []string{"summarise the sources", "review"}
	for i, wantModel := range []string{"pool/default", "openai/gpt"} {
		params := map[string]string{}
		for _, p := range tasks[i].Arguments.Parameters {
			params[p.Name] = p.Value.String()
		}
		want := map[string]string{
			"step":    tasks[i].Name,
			"node":    "collect",
			"prompt":  prompts[i],
			"model":   wantModel,
			"timeout": "600",
		}
		if !maps.Equal(params, want) {
			t.Fatalf("%s params = %v, want %v", tasks[i].Name, params, want)
		}
	}
	tmpl := wf.GetTemplateByName(tasks[0].Template)
	subagentKind := tmpl.Metadata.Labels[agentzv1alpha1.StepKindTaintKey] == "subagent"
	if tmpl.Script == nil || !slices.Equal(tmpl.Script.Command, []string{"agentz", "subagent"}) || !subagentKind {
		t.Fatalf("step template = %#v, want a copy of the Agent's subagent template", tmpl)
	}
	transcript := wfv1.Artifact{
		Name:    "transcript",
		Path:    "/agentz/outputs/transcript",
		Archive: &wfv1.ArchiveStrategy{None: &wfv1.NoneStrategy{}},
		ArtifactLocation: wfv1.ArtifactLocation{
			Plugin: &wfv1.PluginArtifact{
				Name:          "agentz",
				Configuration: "file",
				Key:           wf.Name + "/s/outputs/transcript",
			},
		},
	}
	if !reflect.DeepEqual(tmpl.Outputs.Artifacts, wfv1.Artifacts{transcript}) {
		t.Fatalf("outputs = %#v", tmpl.Outputs.Artifacts)
	}
	paths := map[string]string{}
	for _, p := range tmpl.Outputs.Parameters {
		paths[p.Name] = p.ValueFrom.Path
	}
	wantPaths := map[string]string{
		"result": "/agentz/outputs/result.json",
		"tokens": "/agentz/outputs/tokens.json",
	}
	if !maps.Equal(paths, wantPaths) {
		t.Fatalf("output parameters = %v", paths)
	}
	if !reflect.DeepEqual(tmpl.Inputs.Artifacts, wfv1.Artifacts{skillInput}) {
		t.Fatalf("inputs = %#v, want the template's skill", tmpl.Inputs.Artifacts)
	}
	// The plugin loads the skill in its input container, so that gets a token too.
	var patch corev1.PodSpec
	if err := json.Unmarshal([]byte(tmpl.PodSpecPatch), &patch); err != nil {
		t.Fatal(err)
	}
	if len(patch.InitContainers) != 1 || patch.InitContainers[0].Name != "init-artifact-agentz" {
		t.Fatalf("patched init containers = %#v", patch.InitContainers)
	}
	if !Permits(wf, "s", false, skillInput.Plugin.Key) {
		t.Fatal("the step may not load its skill")
	}

	named := withFiles(
		subagent("u", "x", nil),
		[]gatewayapi.StepInput{{Name: "skill-pdf", From: gatewayapi.ArtifactRef{Upload: new("data")}}},
	)
	_, errs := resolve(t, request(named), []string{"collect"}, nil, testTemplates())
	want := []gatewayapi.FieldError{{
		Field:   "steps.0.inputs.0.name",
		Message: `a sub-agent loads a skill as input "skill-pdf". Choose another name`,
	}}
	if !slices.Equal(errs, want) {
		t.Fatalf("input named like a skill: %#v, want %#v", errs, want)
	}
}

// TestCompileRunsOnPinnedEnvironment runs every step of every batch,
// retries included, on the run's environment, not the one the Agent has
// moved on to.
func TestCompileRunsOnPinnedEnvironment(t *testing.T) {
	t.Parallel()
	first := compile(batch(script("a", "collect"), subagent("s", "summarise", nil)))
	retryOf := first.Name + ".a"
	retried := request(gatewayapi.StepDefinition{RetryOf: &retryOf})
	retry, errs := resolve(t, retried, []string{"collect"}, []wfv1.Workflow{*first}, testTemplates())
	if errs != nil {
		t.Fatal(errs)
	}

	for _, wf := range []*wfv1.Workflow{first, compile(retry)} {
		for _, tmpl := range wf.Spec.Templates[1:] {
			if got := tmpl.Volumes[0].Image.Reference; got != pinnedEnvironment {
				t.Fatalf("%s step %s runs on %q, want the pinned %q", wf.Name, tmpl.Name, got, pinnedEnvironment)
			}
		}
	}
}

func TestSpecHash(t *testing.T) {
	t.Parallel()
	hash := func(b Batch) string {
		return compile(b).Annotations["agentz.accuknox.com/spec-hash"]
	}
	same := batch(script("a", "collect"))
	reworded := same
	reworded.Rationale = "say it differently"
	changed := batch(script("a", "report"))
	if hash(same) == "" || hash(same) != hash(reworded) {
		t.Fatal("a resubmission with the same steps must match")
	}
	if hash(same) == hash(changed) {
		t.Fatal("different steps must not match")
	}
}

type view struct {
	status   gatewayapi.StepStatus
	reason   string
	position int
	started  bool
	exit     string
}

type statusCase struct {
	name    string
	wf      func() *wfv1.Workflow
	pods    func(*wfv1.Workflow) []corev1.Pod
	pending []visibility.PendingWorkload
	want    map[string]view
}

func TestStatus(t *testing.T) {
	t.Parallel()
	submitted := metav1.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	started := metav1.Date(2026, 11, 30, 12, 1, 0, 0, time.UTC)
	finished := metav1.Date(2026, 11, 30, 12, 2, 0, 0, time.UTC)
	compiled := func() *wfv1.Workflow {
		wf := compile(batch(script("a", "collect"), script("b", "collect"), script("c", "report", "a", "b")))
		wf.CreationTimestamp = submitted
		return wf
	}
	node := func(wf *wfv1.Workflow, task string, phase wfv1.NodePhase, message string) wfv1.NodeStatus {
		return wfv1.NodeStatus{
			ID:          wf.Name + "-" + task,
			Name:        stepID(wf, task),
			DisplayName: task,
			Type:        wfv1.NodeTypePod,
			Phase:       phase,
			Message:     message,
			StartedAt:   submitted,
		}
	}
	pod := func(wf *wfv1.Workflow, task string, uid types.UID, gated bool) corev1.Pod {
		p := corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				UID:         uid,
				Annotations: map[string]string{"workflows.argoproj.io/node-id": wf.Name + "-" + task},
			},
		}
		if gated {
			p.Spec.SchedulingGates = []corev1.PodSchedulingGate{{Name: "kueue.x-k8s.io/admission"}}
			return p
		}
		p.Status.StartTime = &submitted
		p.Status.ContainerStatuses = []corev1.ContainerStatus{{
			Name: "main",
			State: corev1.ContainerState{
				Running: &corev1.ContainerStateRunning{StartedAt: started},
			},
		}}
		return p
	}
	pending := func(position int32, pod types.UID) visibility.PendingWorkload {
		return visibility.PendingWorkload{
			ObjectMeta: metav1.ObjectMeta{
				OwnerReferences: []metav1.OwnerReference{{Kind: "Pod", UID: pod}},
			},
			PositionInClusterQueue: position,
		}
	}
	tests := []statusCase{
		{
			name: "not started",
			wf:   compiled,
			want: map[string]view{
				"a": {status: gatewayapi.StepStatusQueued, reason: "Waiting to start"},
				"b": {status: gatewayapi.StepStatusQueued, reason: "Waiting to start"},
				"c": {status: gatewayapi.StepStatusQueued, reason: "Waiting for a, b"},
			},
		},
		{
			name: "waiting for quota then admitted",
			wf: func() *wfv1.Workflow {
				wf := compiled()
				wf.Status.Nodes = wfv1.Nodes{}
				for _, task := range []string{"a", "b"} {
					n := node(wf, task, wfv1.NodePending, "")
					wf.Status.Nodes[n.ID] = n
				}
				return wf
			},
			pods: func(wf *wfv1.Workflow) []corev1.Pod {
				return []corev1.Pod{pod(wf, "a", "pod-a", false), pod(wf, "b", "pod-b", true)}
			},
			pending: []visibility.PendingWorkload{pending(2, "pod-b"), pending(0, "someone-else")},
			want: map[string]view{
				"a": {status: gatewayapi.StepStatusRunning, started: true},
				"b": {
					status:   gatewayapi.StepStatusQueued,
					reason:   "Waiting for capacity",
					position: 3,
				},
				"c": {status: gatewayapi.StepStatusQueued, reason: "Waiting for a, b"},
			},
		},
		{
			name: "admitted and starting",
			wf: func() *wfv1.Workflow {
				wf := compiled()
				n := node(wf, "a", wfv1.NodePending, "")
				wf.Status.Nodes = wfv1.Nodes{n.ID: n}
				return wf
			},
			pods: func(wf *wfv1.Workflow) []corev1.Pod {
				starting := pod(wf, "a", "pod-a", false)
				starting.Status.ContainerStatuses = nil
				return []corev1.Pod{starting}
			},
			want: map[string]view{
				"a": {status: gatewayapi.StepStatusRunning},
				"b": {status: gatewayapi.StepStatusQueued, reason: "Waiting to start"},
				"c": {status: gatewayapi.StepStatusQueued, reason: "Waiting for a, b"},
			},
		},
		{
			name: "pod recreated after it ran",
			wf: func() *wfv1.Workflow {
				wf := compiled()
				n := node(wf, "a", wfv1.NodePending, "")
				n.Outputs = &wfv1.Outputs{ExitCode: new("0")}
				wf.Status.Nodes = wfv1.Nodes{n.ID: n}
				return wf
			},
			pods: func(wf *wfv1.Workflow) []corev1.Pod {
				return []corev1.Pod{pod(wf, "a", "pod-a2", true)}
			},
			want: map[string]view{
				"a": {status: gatewayapi.StepStatusQueued, reason: "Waiting for capacity"},
				"b": {status: gatewayapi.StepStatusQueued, reason: "Waiting to start"},
				"c": {status: gatewayapi.StepStatusQueued, reason: "Waiting for a, b"},
			},
		},
		{
			name: "finished without retry",
			wf: func() *wfv1.Workflow {
				wf := compiled()
				a := node(wf, "a", wfv1.NodeSucceeded, "")
				a.FinishedAt = finished
				a.Outputs = &wfv1.Outputs{ExitCode: new("0")}
				b := node(wf, "b", wfv1.NodeFailed, "main: Error (exit code 1)")
				b.FinishedAt = finished
				b.Outputs = &wfv1.Outputs{ExitCode: new("1")}
				c := node(wf, "c", wfv1.NodeOmitted, "omitted: depends condition not met")
				wf.Status.Nodes = wfv1.Nodes{a.ID: a, b.ID: b, c.ID: c}
				wf.Status.Phase = wfv1.WorkflowFailed
				return wf
			},
			want: map[string]view{
				"a": {status: gatewayapi.StepStatusSucceeded, exit: "0"},
				"b": {
					status: gatewayapi.StepStatusFailed,
					reason: "Exited with code 1. See its log",
					exit:   "1",
				},
				"c": {status: gatewayapi.StepStatusFailed, reason: "A dependency did not succeed"},
			},
		},
		{
			name: "being cancelled while running",
			wf: func() *wfv1.Workflow {
				wf := compiled()
				wf.Annotations["agentz.accuknox.com/cancel-requested-at"] = "2026-11-30T12:03:00Z"
				a := node(wf, "a", wfv1.NodeFailed, "main: Error (exit code 1)")
				a.FinishedAt = finished
				a.Outputs = &wfv1.Outputs{ExitCode: new("1")}
				b := node(wf, "b", wfv1.NodeFailed, "workflow shutdown with strategy:  Stop")
				b.FinishedAt = metav1.Date(2026, 11, 30, 12, 3, 5, 0, time.UTC)
				wf.Status.Nodes = wfv1.Nodes{a.ID: a, b.ID: b}
				return wf
			},
			pods: func(wf *wfv1.Workflow) []corev1.Pod {
				return []corev1.Pod{pod(wf, "b", "pod-b", false)}
			},
			want: map[string]view{
				"a": {
					status: gatewayapi.StepStatusFailed,
					reason: "Exited with code 1. See its log",
					exit:   "1",
				},
				"b": {
					status:  gatewayapi.StepStatusRunning,
					reason:  "Its batch is being canceled",
					started: true,
				},
				"c": {status: gatewayapi.StepStatusQueued, reason: "Its batch is being canceled"},
			},
		},
		{
			name: "being canceled while waiting for quota",
			wf: func() *wfv1.Workflow {
				wf := compiled()
				wf.Annotations["agentz.accuknox.com/cancel-requested-at"] = "2026-11-30T12:03:00Z"
				a := node(wf, "a", wfv1.NodeSucceeded, "")
				a.FinishedAt = metav1.Date(2026, 11, 30, 12, 2, 0, 0, time.UTC)
				b := node(wf, "b", wfv1.NodeFailed, "workflow shutdown with strategy:  Stop")
				b.FinishedAt = metav1.Date(2026, 11, 30, 12, 3, 5, 0, time.UTC)
				wf.Status.Nodes = wfv1.Nodes{a.ID: a, b.ID: b}
				return wf
			},
			pods: func(wf *wfv1.Workflow) []corev1.Pod {
				return []corev1.Pod{pod(wf, "b", "pod-b", true)}
			},
			pending: []visibility.PendingWorkload{pending(0, "pod-b")},
			want: map[string]view{
				"a": {status: gatewayapi.StepStatusSucceeded},
				"b": {status: gatewayapi.StepStatusQueued, reason: "Its batch is being canceled"},
				"c": {status: gatewayapi.StepStatusQueued, reason: "Its batch is being canceled"},
			},
		},
		{
			name: "cancelled while running",
			wf: func() *wfv1.Workflow {
				wf := compiled()
				wf.Annotations["agentz.accuknox.com/cancel-requested-at"] = "2026-11-30T12:03:00Z"
				wf.Annotations["agentz.accuknox.com/canceled-at"] = "2026-11-30T12:03:10Z"
				a := node(wf, "a", wfv1.NodeFailed, "main: Error (exit code 1)")
				a.FinishedAt = finished
				a.Outputs = &wfv1.Outputs{ExitCode: new("1")}
				b := node(wf, "b", wfv1.NodeFailed, "workflow shutdown with strategy:  Stop")
				b.FinishedAt = metav1.Date(2026, 11, 30, 12, 3, 5, 0, time.UTC)
				wf.Status.Nodes = wfv1.Nodes{a.ID: a, b.ID: b}
				return wf
			},
			want: map[string]view{
				"a": {
					status: gatewayapi.StepStatusFailed,
					reason: "Exited with code 1. See its log",
					exit:   "1",
				},
				"b": {status: gatewayapi.StepStatusCanceled, reason: "Its batch was canceled"},
				"c": {status: gatewayapi.StepStatusCanceled, reason: "Its batch was canceled"},
			},
		},
		{
			name: "cancelled while waiting for quota",
			wf: func() *wfv1.Workflow {
				wf := compiled()
				wf.Annotations["agentz.accuknox.com/cancel-requested-at"] = "2026-11-30T12:03:00Z"
				wf.Annotations["agentz.accuknox.com/canceled-at"] = "2026-11-30T12:03:10Z"
				a := node(wf, "a", wfv1.NodeSucceeded, "")
				a.FinishedAt = metav1.Date(2026, 11, 30, 12, 3, 1, 0, time.UTC)
				b := node(wf, "b", wfv1.NodePending, "")
				wf.Status.Nodes = wfv1.Nodes{a.ID: a, b.ID: b}
				return wf
			},
			pods: func(wf *wfv1.Workflow) []corev1.Pod {
				return []corev1.Pod{pod(wf, "b", "pod-b", true)}
			},
			pending: []visibility.PendingWorkload{pending(0, "pod-b")},
			want: map[string]view{
				"a": {status: gatewayapi.StepStatusSucceeded},
				"b": {status: gatewayapi.StepStatusCanceled, reason: "Its batch was canceled"},
				"c": {status: gatewayapi.StepStatusCanceled, reason: "Its batch was canceled"},
			},
		},
		{
			name: "batch failed before steps started",
			wf: func() *wfv1.Workflow {
				wf := compiled()
				wf.Status.Phase = wfv1.WorkflowError
				wf.Status.Message = `workflowtemplates.argoproj.io "helper-steps" not found`
				return wf
			},
			want: map[string]view{
				"a": {
					status: gatewayapi.StepStatusFailed,
					reason: "Its batch ended before it started",
				},
				"b": {
					status: gatewayapi.StepStatusFailed,
					reason: "Its batch ended before it started",
				},
				"c": {
					status: gatewayapi.StepStatusFailed,
					reason: "Its batch ended before it started",
				},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			wf := tt.wf()
			var pods []corev1.Pod
			if tt.pods != nil {
				pods = tt.pods(wf)
			}
			got := status(t, []wfv1.Workflow{*wf}, pods, tt.pending)
			batch := gatewayapi.RunBatch{
				Id:        wf.Name,
				BatchKey:  "fetch",
				Rationale: "fetch every source",
				CreatedAt: submitted.Time,
			}
			if len(got.Batches) != 1 || got.Batches[0] != batch {
				t.Fatalf("batches = %#v", got.Batches)
			}
			views := map[string]view{}
			for _, step := range got.Steps {
				identified := step.DependsOn != nil && step.Id == stepID(wf, step.Name) && step.BatchId == wf.Name
				if !identified || !step.CreatedAt.Equal(submitted.Time) || step.TimeoutSeconds != 60 {
					t.Fatalf("step identity = %#v", step)
				}
				v := view{status: step.Status, started: step.StartedAt != nil}
				if step.Reason != nil {
					v.reason = *step.Reason
				}
				if step.QueuePosition != nil {
					v.position = *step.QueuePosition
				}
				if step.ExitCode != nil {
					v.exit = strconv.Itoa(*step.ExitCode)
				}
				views[step.Name] = v
			}
			if !maps.Equal(views, tt.want) {
				t.Fatalf("steps = %+v, want %+v", views, tt.want)
			}
		})
	}
}

func TestStatusFiles(t *testing.T) {
	t.Parallel()
	declared := []gatewayapi.StepOutput{
		{Name: "report", Type: gatewayapi.StepOutputTypeFile},
		{Name: "tree", Type: gatewayapi.StepOutputTypeDirectory},
	}
	wf := compile(batch(withFiles(script("a", "collect"), nil, declared...), script("b", "collect")))
	result := func(task, value string) {
		id := stepID(wf, task)
		node := wfv1.NodeStatus{
			ID:    id,
			Name:  id,
			Phase: wfv1.NodeSucceeded,
			Outputs: &wfv1.Outputs{
				Parameters: []wfv1.Parameter{
					{Name: "result", Value: wfv1.AnyStringPtr(value)},
				},
			},
		}
		if wf.Status.Nodes == nil {
			wf.Status.Nodes = wfv1.Nodes{}
		}
		wf.Status.Nodes[id] = node
	}
	result("a", `{"count":3}`)
	result("b", strings.Repeat("x", 70000))

	got := status(t, []wfv1.Workflow{*wf}, nil, nil).Steps
	if !slices.Equal(got[0].Outputs, declared) || got[0].Result == nil || *got[0].Result != `{"count":3}` {
		t.Fatalf("a = outputs %v result %v", got[0].Outputs, got[0].Result)
	}
	const tooLarge = "Result not shown because it is 68.4 KiB, over the 64 KiB limit. Write large output to a declared output file."
	withheld := got[1].Outputs != nil && len(got[1].Outputs) == 0 && got[1].Result == nil
	if !withheld || got[1].Reason == nil || *got[1].Reason != tooLarge {
		t.Fatalf(
			"b = outputs %#v result %v reason %v, want none, no result and why",
			got[1].Outputs,
			got[1].Result,
			got[1].Reason,
		)
	}
}

func TestStatusLineage(t *testing.T) {
	t.Parallel()
	first := compile(batch(script("a", "collect")))
	original := first.Name + ".a"
	redo := request(gatewayapi.StepDefinition{RetryOf: &original})
	redo.BatchKey = "redo"
	resolved, errs := resolve(t, redo, []string{"collect"}, []wfv1.Workflow{*first}, testTemplates())
	if errs != nil {
		t.Fatal(errs)
	}
	second := compile(resolved)
	second.CreationTimestamp = metav1.Date(2026, 11, 30, 13, 0, 0, 0, time.UTC)
	got := status(t, []wfv1.Workflow{*first, *second}, nil, nil).Steps
	if len(got) != 2 || got[0].Id != original || got[0].RetryOf != nil || got[0].RetriedBy == nil {
		t.Fatalf("lineage = %+v", got)
	}
	retried := slices.Equal(*got[0].RetriedBy, []string{second.Name + ".a"})
	if !retried || got[1].RetryOf == nil || *got[1].RetryOf != original || got[1].RetriedBy != nil {
		t.Fatalf("lineage = %+v", got)
	}
}

func TestOverQuota(t *testing.T) {
	t.Parallel()
	queue := func(cpu string, scriptPods int64) *kueue.ClusterQueue {
		quota := func(name corev1.ResourceName, q resource.Quantity) kueue.ResourceQuota {
			return kueue.ResourceQuota{Name: name, NominalQuota: q}
		}
		compute := []kueue.ResourceQuota{
			quota(corev1.ResourceCPU, resource.MustParse(cpu)),
			quota(corev1.ResourceMemory, resource.MustParse("4Gi")),
		}
		kinds := []kueue.FlavorQuotas{
			{
				Name: "agentz-subagent",
				Resources: []kueue.ResourceQuota{
					quota(corev1.ResourcePods, *resource.NewQuantity(5, resource.DecimalSI)),
				},
			},
			{
				Name: "agentz-script",
				Resources: []kueue.ResourceQuota{
					quota(corev1.ResourcePods, *resource.NewQuantity(scriptPods, resource.DecimalSI)),
				},
			},
		}
		groups := []kueue.ResourceGroup{
			{Flavors: []kueue.FlavorQuotas{{Name: "agentz-step", Resources: compute}}},
			{Flavors: kinds},
		}
		return &kueue.ClusterQueue{Spec: kueue.ClusterQueueSpec{ResourceGroups: groups}}
	}
	b := batch(script("a", "collect"))
	if got := OverQuota(b, queue("4", 2)); got != "" {
		t.Fatalf("a fitting step is over quota: %s", got)
	}
	got := OverQuota(b, queue("100m", 2))
	if got != "script steps need 250m cpu each, but this Organisation's whole step quota allows 100m. Ask an administrator to raise it" {
		t.Fatalf("too little cpu = %q", got)
	}
	if got := OverQuota(b, queue("4", 0)); !strings.Contains(got, "need 1 pods each") {
		t.Fatalf("no script pods = %q", got)
	}
}

// TestStatusSubagent reports a sub-agent's model, final answer, transcript and
// token usage.
func TestStatusSubagent(t *testing.T) {
	t.Parallel()
	wf := compile(batch(subagent("s", "summarise", nil), script("a", "collect")))
	id := stepID(wf, "s")
	params := []wfv1.Parameter{
		{Name: "result", Value: wfv1.AnyStringPtr("Three sources agree.")},
		{Name: "tokens", Value: wfv1.AnyStringPtr("1234")},
	}
	wf.Status.Nodes = wfv1.Nodes{
		id: {
			ID:      id,
			Name:    id,
			Phase:   wfv1.NodeSucceeded,
			Outputs: &wfv1.Outputs{Parameters: params},
		},
	}

	got := status(t, []wfv1.Workflow{*wf}, nil, nil).Steps
	s, a := got[0], got[1]
	model := s.Model != nil && *s.Model == "pool/default"
	tokens := s.Tokens != nil && *s.Tokens == 1234
	answered := s.Result != nil && *s.Result == "Three sources agree."
	if s.Kind != agentzv1alpha1.StepKindSubagent || !model || !tokens || !answered {
		t.Fatalf("sub-agent step = %+v", s)
	}
	if !slices.Equal(s.Outputs, []gatewayapi.StepOutput{{Name: "transcript", Type: gatewayapi.StepOutputTypeFile}}) {
		t.Fatalf("sub-agent outputs = %v", s.Outputs)
	}
	if a.Model != nil || a.Tokens != nil {
		t.Fatalf("script step = model %v tokens %v", a.Model, a.Tokens)
	}
}

func TestStatusKeepsStartsOfDeletedPods(t *testing.T) {
	t.Parallel()
	scheme := runtime.NewScheme()
	if err := wfv1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	wf := compile(batch(script("a", "collect"), script("b", "collect")))
	wf.Namespace = "ws"
	started := metav1.Date(2026, 11, 30, 12, 1, 0, 0, time.UTC)
	wf.Status.Nodes = wfv1.Nodes{}
	pods := make([]corev1.Pod, 0, 2)
	for _, task := range []string{"a", "b"} {
		id := wf.Name + "-" + task
		wf.Status.Nodes[id] = wfv1.NodeStatus{
			ID:    id,
			Name:  stepID(wf, task),
			Type:  wfv1.NodeTypePod,
			Phase: wfv1.NodeRunning,
		}
		pod := corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Annotations: map[string]string{"workflows.argoproj.io/node-id": id},
			},
		}
		pod.Status.StartTime = &metav1.Time{Time: started.Add(-time.Minute)}
		if task == "a" {
			pod.Status.ContainerStatuses = []corev1.ContainerStatus{{
				Name: "main",
				State: corev1.ContainerState{
					Running: &corev1.ContainerStateRunning{StartedAt: started},
				},
			}}
		}
		pods = append(pods, pod)
	}
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(wf).Build()
	for range 2 {
		if err := RecordStarts(t.Context(), c, wf, pods); err != nil {
			t.Fatal(err)
		}
	}

	stored := &wfv1.Workflow{}
	if err := c.Get(t.Context(), ctrlclient.ObjectKeyFromObject(wf), stored); err != nil {
		t.Fatal(err)
	}
	got := status(t, []wfv1.Workflow{*stored}, nil, nil).Steps
	if got[0].StartedAt == nil || !got[0].StartedAt.Equal(started.Time) {
		t.Fatalf("a started at %v, want %v from its deleted pod", got[0].StartedAt, started)
	}
	if got[1].StartedAt != nil {
		t.Fatalf("b started at %v, but its command never started", got[1].StartedAt)
	}
}

type failureCase struct {
	name    string
	phase   wfv1.NodePhase
	message string
	exit    string
	host    string
	pod     *corev1.Pod
	want    string
}

// TestStatusFailures explains every way a step fails in AgentZ's terms. The
// pods and Argo nodes are trimmed from real step batches.
func TestStatusFailures(t *testing.T) {
	t.Parallel()
	step := script("a", "collect")
	step.TimeoutSeconds = new(90)
	wf := compile(batch(withFiles(
		step,
		nil,
		gatewayapi.StepOutput{Name: "report", Type: gatewayapi.StepOutputTypeFile},
	)))
	id := stepID(wf, "a")
	terminated := func(name, reason string, code int32, message string) corev1.ContainerStatus {
		return corev1.ContainerStatus{
			Name: name,
			State: corev1.ContainerState{
				Terminated: &corev1.ContainerStateTerminated{
					ExitCode: code,
					Reason:   reason,
					Message:  message,
				},
			},
		}
	}
	waiting := func(name, reason string) corev1.ContainerStatus {
		return corev1.ContainerStatus{
			Name:  name,
			State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: reason}},
		}
	}
	completed := func(name string) corev1.ContainerStatus { return terminated(name, "Completed", 0, "") }
	podStarted := metav1.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	// ran sets when a container ran, in seconds after its pod started.
	ran := func(status corev1.ContainerStatus, from, to int) corev1.ContainerStatus {
		status.State.Terminated.StartedAt = metav1.NewTime(podStarted.Add(time.Duration(from) * time.Second))
		status.State.Terminated.FinishedAt = metav1.NewTime(podStarted.Add(time.Duration(to) * time.Second))
		return status
	}
	pod := func(reason string, statuses ...corev1.ContainerStatus) *corev1.Pod {
		return &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Annotations: map[string]string{"workflows.argoproj.io/node-id": id},
			},
			Spec: corev1.PodSpec{
				Containers: []corev1.Container{
					{Name: "wait"},
					{
						Name: "main",
						Resources: corev1.ResourceRequirements{
							Limits: corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("1Gi")},
						},
					},
				},
			},
			Status: corev1.PodStatus{
				Phase:             corev1.PodFailed,
				Reason:            reason,
				StartTime:         &podStarted,
				ContainerStatuses: statuses,
			},
		}
	}
	tests := []failureCase{
		{
			name:    "timed out",
			phase:   wfv1.NodeFailed,
			message: "main: Error (exit code 124)",
			exit:    "124",
			host:    "node-1",
			pod: pod("",
				completed("artifact-plugin-agentz"), ran(terminated("main", "Error", 124, ""), 200, 291), completed("wait")),
			want: "Timed out after 1m 30s",
		},
		{
			name:    "timed out ignoring SIGTERM",
			phase:   wfv1.NodeFailed,
			message: "main: Error (exit code 137)",
			exit:    "137",
			host:    "node-1",
			pod: pod("",
				completed("artifact-plugin-agentz"), ran(terminated("main", "Error", 137, ""), 200, 300), completed("wait")),
			want: "Timed out after 1m 30s. It ignored the stop signal and was killed 10s later",
		},
		{
			name:    "exited with the timed-out code in time",
			phase:   wfv1.NodeFailed,
			message: "main: Error (exit code 124)",
			exit:    "124",
			host:    "node-1",
			pod: pod("",
				completed("artifact-plugin-agentz"), ran(terminated("main", "Error", 124, ""), 5, 20), completed("wait")),
			want: "Exited with code 124. See its log",
		},
		{
			name:    "could not start",
			phase:   wfv1.NodeFailed,
			message: "Pod was active on the node longer than the specified deadline",
			host:    "node-1",
			pod: pod("DeadlineExceeded",
				waiting("artifact-plugin-agentz", "PodInitializing"),
				waiting("main", "PodInitializing"),
				waiting("wait", "PodInitializing")),
			want: "Could not start within 15m 0s",
		},
		{
			name:    "started too late to finish",
			phase:   wfv1.NodeFailed,
			message: "Pod was active on the node longer than the specified deadline",
			exit:    "143",
			host:    "node-1",
			pod: pod("DeadlineExceeded",
				completed("artifact-plugin-agentz"), ran(terminated("main", "Error", 143, ""), 960, 1000), completed("wait")),
			want: "Could not start within 15m 0s",
		},
		{
			name:    "outputs not saved in time",
			phase:   wfv1.NodeFailed,
			message: "Pod was active on the node longer than the specified deadline",
			exit:    "0",
			host:    "node-1",
			pod: pod("DeadlineExceeded",
				completed("artifact-plugin-agentz"), ran(completed("main"), 20, 80), terminated("wait", "Error", 143, "")),
			want: "Could not save its outputs",
		},
		{
			name:    "exited non-zero",
			phase:   wfv1.NodeFailed,
			message: "main: Error (exit code 3)",
			exit:    "3",
			host:    "node-1",
			pod:     pod("", completed("artifact-plugin-agentz"), terminated("main", "Error", 3, ""), completed("wait")),
			want:    "Exited with code 3. See its log",
		},
		{
			name:    "out of memory",
			phase:   wfv1.NodeFailed,
			message: "main: OOMKilled (exit code 137)",
			exit:    "137",
			host:    "node-1",
			pod: pod("",
				completed("artifact-plugin-agentz"), terminated("main", "OOMKilled", 137, ""), completed("wait")),
			want: "Ran out of memory (limit 1Gi)",
		},
		{
			name:    "declared output never written",
			phase:   wfv1.NodeError,
			message: "wait: Error (exit code 64): /agentz/outputs/report no such file or directory; ",
			exit:    "0",
			host:    "node-1",
			pod: pod("",
				completed("artifact-plugin-agentz"),
				completed("main"),
				terminated("wait", "Error", 64, "/agentz/outputs/report no such file or directory; ")),
			want: "Did not write its declared output report",
		},
		{
			name:    "outputs not saved",
			phase:   wfv1.NodeError,
			message: "wait: Error (exit code 64): failed to save outputs: plugin returned 500",
			exit:    "0",
			host:    "node-1",
			pod: pod("",
				completed("artifact-plugin-agentz"),
				completed("main"),
				terminated("wait", "Error", 64, "failed to save outputs: plugin returned 500")),
			want: "Could not save its outputs",
		},
		{
			name:    "runtime never started",
			phase:   wfv1.NodeError,
			message: "Pod failed before main container starts due to CreateContainerConfigError: secret \"x\" not found",
			host:    "node-1",
			pod:     pod("", waiting("main", "CreateContainerConfigError"), waiting("wait", "PodInitializing")),
			want:    "Its runtime could not start",
		},
		{
			name:    "evicted",
			phase:   wfv1.NodeFailed,
			message: "The node was low on resource: memory. Threshold quantity: 100Mi, available: 50Mi.",
			host:    "node-1",
			pod: pod("Evicted",
				terminated("main", "ContainerStatusUnknown", 137, "The container could not be located when the pod was terminated")),
			want: "Interrupted by the cluster before it finished",
		},
		{
			name:    "never admitted",
			phase:   wfv1.NodeFailed,
			message: "couldn't assign flavors to pod set main: insufficient quota for cpu in flavor agentz-step, request > maximum capacity (24 > 8)",
			pod:     pod(InadmissibleReason, waiting("main", "PodInitializing")),
			want:    "Can never start because it needs more than the organization's whole step quota",
		},
		{
			name:    "pod deleted",
			phase:   wfv1.NodeError,
			message: "pod deleted",
			host:    "node-1",
			want:    "Interrupted by the cluster before it finished",
		},
		{
			name:    "pod deleted after exiting",
			phase:   wfv1.NodeFailed,
			message: "main: Error (exit code 2)",
			exit:    "2",
			host:    "node-1",
			want:    "Exited with code 2. See its log",
		},
		{
			name:    "pod never created",
			phase:   wfv1.NodeError,
			message: `pods "steps-x-step-a-1" is forbidden: exceeded quota: compute, requested: limits.memory=1Gi`,
			want:    "Its runtime could not start",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			wf := wf.DeepCopy()
			node := wfv1.NodeStatus{
				ID:           id,
				Name:         id,
				Type:         wfv1.NodeTypePod,
				Phase:        tt.phase,
				Message:      tt.message,
				HostNodeName: tt.host,
			}
			if tt.exit != "" {
				node.Outputs = &wfv1.Outputs{ExitCode: &tt.exit}
			}
			wf.Status.Nodes = wfv1.Nodes{id: node}
			var pods []corev1.Pod
			if tt.pod != nil {
				pods = []corev1.Pod{*tt.pod}
			}
			got := status(t, []wfv1.Workflow{*wf}, pods, nil).Steps[0]
			if got.Status != gatewayapi.StepStatusFailed || got.Reason == nil || *got.Reason != tt.want {
				t.Fatalf("step = %s %v, want Failed %q", got.Status, got.Reason, tt.want)
			}
		})
	}
}
