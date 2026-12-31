package steps

import (
	"reflect"
	"slices"
	"testing"

	wfv1 "github.com/argoproj/argo-workflows/v4/pkg/apis/workflow/v1alpha1"

	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

type permitCase struct {
	name string
	task string
	save bool
	key  string
	want bool
}

func TestPermits(t *testing.T) {
	t.Parallel()
	gather := batch(withFiles(script("x", "collect"), nil, gatewayapi.StepOutput{
		Name: "report",
		Type: gatewayapi.StepOutputTypeFile,
	}))
	gather.Key = "gather"
	earlier := compile(gather)
	x := earlier.Name + ".x"
	report := gatewayapi.StepInput{
		Name: "in",
		From: gatewayapi.ArtifactRef{StepId: &x, Output: new("report")},
	}
	summary := gatewayapi.StepOutput{Name: "summary", Type: gatewayapi.StepOutputTypeFile}
	req := request(withFiles(script("a", "collect"), []gatewayapi.StepInput{report}, summary), script("b", "collect", "a"))
	b, errs := resolve(t, req, []string{"collect"}, []wfv1.Workflow{finished(earlier)}, testTemplates())
	if errs != nil {
		t.Fatal(errs)
	}
	wf := compile(b)
	input := earlier.Name + "/x/outputs/report"
	tests := []permitCase{
		{"its input", "a", false, input, true},
		{"its declared output", "a", true, wf.Name + "/a/outputs/summary", true},
		{"its log", "a", true, wf.Name + "/a/main.log", true},
		{"another upload", "a", false, "uploads/report", false},
		{"overwriting its input", "a", true, input, false},
		{"reading its own output", "a", false, wf.Name + "/a/outputs/summary", false},
		{"an undeclared output", "a", true, wf.Name + "/a/outputs/other", false},
		{"a sibling's log", "a", true, wf.Name + "/b/main.log", false},
		{"another step's input", "b", false, input, false},
		{"a traversal", "a", true, wf.Name + "/a/outputs/summary/../../b/main.log", false},
		{"an unknown task", "c", true, wf.Name + "/c/main.log", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := Permits(wf, tt.task, tt.save, tt.key); got != tt.want {
				t.Fatalf("Permits(%s, save=%v, %s) = %v, want %v", tt.task, tt.save, tt.key, got, tt.want)
			}
		})
	}
}

func sibling(name string, from gatewayapi.ArtifactRef) gatewayapi.StepDefinition {
	return withFiles(script(name, "collect"), []gatewayapi.StepInput{{Name: "in", From: from}})
}

// TestResolveSiblingInputs lets a step read a file of another step of the
// same batch, which it then depends on, and lets its pod load just that file.
func TestResolveSiblingInputs(t *testing.T) {
	t.Parallel()
	producer := withFiles(
		script("a", "collect"),
		nil,
		gatewayapi.StepOutput{Name: "report.csv", Type: gatewayapi.StepOutputTypeFile},
		gatewayapi.StepOutput{Name: "pages", Type: gatewayapi.StepOutputTypeDirectory},
	)
	consumer := withFiles(script("b", "collect", "a"), []gatewayapi.StepInput{
		{
			Name: "data.csv",
			From: gatewayapi.ArtifactRef{Step: new("a"), Output: new("report.csv")},
		},
		{
			Name: "pages",
			From: gatewayapi.ArtifactRef{Step: new("a"), Output: new("pages")},
		},
		{Name: "a.log", From: gatewayapi.ArtifactRef{Step: new("a"), Log: new(true)}},
		{
			Name: "notes",
			From: gatewayapi.ArtifactRef{Step: new("s"), Output: new("transcript")},
		},
		{
			Name: "answer",
			From: gatewayapi.ArtifactRef{Step: new("s"), Output: new("result")},
		},
	})
	b := batch(consumer, producer, subagent("s", "summarise", nil))
	wf := compile(b)
	got := b.Steps[0]
	want := []File{
		{Key: wf.Name + "/a/outputs/report.csv", Type: gatewayapi.StepOutputTypeFile},
		{Key: wf.Name + "/a/outputs/pages", Type: gatewayapi.StepOutputTypeDirectory},
		{Key: wf.Name + "/a/main.log", Type: gatewayapi.StepOutputTypeFile},
		{Key: wf.Name + "/s/outputs/transcript", Type: gatewayapi.StepOutputTypeFile},
		{Key: wf.Name + "/s/outputs/result", Type: gatewayapi.StepOutputTypeFile},
	}
	for i, input := range got.Inputs {
		if input.File != want[i] {
			t.Fatalf("input %s = %+v, want %+v", input.Name, input.File, want[i])
		}
		if !Permits(wf, "b", false, input.File.Key) || Permits(wf, "b", true, input.File.Key) {
			t.Fatalf("b may not load %s, or may overwrite it", input.File.Key)
		}
	}
	if !slices.Equal(got.DependsOn, []string{"a", "s"}) {
		t.Fatalf("depends_on = %v, want a once and s", got.DependsOn)
	}
	if !Permits(wf, "a", true, want[0].Key) {
		t.Fatal("a may not save its own output")
	}
	tmpl := wf.GetTemplateByName("step-b")
	in := tmpl.Inputs.Artifacts[0]
	if in.Name != "input-0" || in.Path != "/agentz/inputs/data.csv" {
		t.Fatalf("dotted input = %s at %s, want an Argo-safe alias at its own name", in.Name, in.Path)
	}

	status := status(t, []wfv1.Workflow{finished(wf)}, nil, nil)
	a := wf.Name + ".a"
	wantRefs := []gatewayapi.StepInput{
		{
			Name: "data.csv",
			From: gatewayapi.ArtifactRef{StepId: &a, Output: new("report.csv")},
		},
		{Name: "pages", From: gatewayapi.ArtifactRef{StepId: &a, Output: new("pages")}},
		{Name: "a.log", From: gatewayapi.ArtifactRef{StepId: &a, Log: new(true)}},
	}
	refs := *status.Steps[0].Inputs
	if !reflect.DeepEqual(refs[:3], wantRefs) || *refs[3].From.Output != "transcript" || *refs[4].From.Output != "result" {
		t.Fatalf("status inputs = %+v, want the refs they were resolved from", refs)
	}
	if out := status.Steps[1].Outputs[0].Name; out != "report.csv" {
		t.Fatalf("status output = %q, want its dotted name", out)
	}
	batches := []wfv1.Workflow{*wf}
	file, err := Locate(gatewayapi.ArtifactRef{StepId: &a, Output: new("report.csv")}, batches)
	if err != nil || file != want[0] {
		t.Fatalf("Locate(dotted output) = %+v, %v", file, err)
	}
	_, err = Locate(gatewayapi.ArtifactRef{Step: new("a"), Output: new("report.csv")}, batches)
	if err == nil {
		t.Fatal("Locate resolved a step name outside a submission")
	}
}

type siblingRejection struct {
	name  string
	steps []gatewayapi.StepDefinition
	want  []gatewayapi.FieldError
}

func TestResolveRejectsSiblingInputs(t *testing.T) {
	t.Parallel()
	a := withFiles(script("a", "collect"), nil, gatewayapi.StepOutput{Name: "out", Type: gatewayapi.StepOutputTypeFile})
	tests := []siblingRejection{
		{
			name: "undeclared output",
			steps: []gatewayapi.StepDefinition{
				a,
				sibling("b", gatewayapi.ArtifactRef{Step: new("a"), Output: new("other")}),
			},
			want: []gatewayapi.FieldError{{
				Field:   "steps.1.inputs.0.from.step",
				Message: `step a declares no output "other"`,
			}},
		},
		{
			name: "unknown step",
			steps: []gatewayapi.StepDefinition{
				sibling("b", gatewayapi.ArtifactRef{Step: new("z"), Log: new(true)}),
			},
			want: []gatewayapi.FieldError{{
				Field:   "steps.0.inputs.0.from",
				Message: `no step named "z" in this run`,
			}},
		},
		{
			name: "own file",
			steps: []gatewayapi.StepDefinition{
				sibling("b", gatewayapi.ArtifactRef{Step: new("b"), Log: new(true)}),
			},
			want: []gatewayapi.FieldError{{
				Field:   "steps.0.inputs.0.from.step",
				Message: "a step cannot read its own files",
			}},
		},
		{
			name:  "step without output or log",
			steps: []gatewayapi.StepDefinition{a, sibling("b", gatewayapi.ArtifactRef{Step: new("a")})},
			want:  []gatewayapi.FieldError{{Field: "steps.1.inputs.0.from", Message: errRef.Error()}},
		},
		{
			name: "cycle through inputs",
			steps: []gatewayapi.StepDefinition{
				sibling("x", gatewayapi.ArtifactRef{Step: new("y"), Log: new(true)}),
				sibling("y", gatewayapi.ArtifactRef{Step: new("x"), Log: new(true)}),
			},
			want: []gatewayapi.FieldError{{
				Field:   "steps.0.depends_on",
				Message: "dependencies form a cycle through x",
			}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, errs := resolve(t, request(tt.steps...), []string{"collect"}, nil, testTemplates())
			if !slices.Equal(errs, tt.want) {
				t.Fatalf("resolve() = %#v, want %#v", errs, tt.want)
			}
		})
	}
}

type nodeCase struct {
	name    string
	running []string
	given   *string
	want    string
	errs    []gatewayapi.FieldError
}

// TestResolveRunningNode puts a step without node_name on the node the run
// is executing, and asks for that node to be marked Running when it is unclear.
func TestResolveRunningNode(t *testing.T) {
	t.Parallel()
	mark := "Mark the node you are executing Running with set_workflowrun_status first"
	tests := []nodeCase{
		{name: "the Running node", running: []string{"report"}, want: "report"},
		{name: "an explicit node", running: nil, given: new("collect"), want: "collect"},
		{
			name: "no Running node",
			errs: []gatewayapi.FieldError{{
				Field:   "steps.0.node_name",
				Message: "no node of the run is Running. " + mark,
			}},
		},
		{
			name:    "two Running nodes",
			running: []string{"collect", "report"},
			errs: []gatewayapi.FieldError{{
				Field:   "steps.0.node_name",
				Message: "nodes collect, report are all Running. " + mark,
			}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			run := testRun()
			run.Status.Nodes = nil
			for _, name := range tt.running {
				run.Status.Nodes = append(run.Status.Nodes, agentzv1alpha1.WorkflowRunNodeStatus{
					Name:  name,
					Phase: agentzv1alpha1.WorkflowRunNodePhaseRunning,
				})
			}
			a, b := script("a", ""), script("b", "")
			a.NodeName, b.NodeName = tt.given, tt.given
			got, errs := Component{Request: request(a, b)}.Resolve(testStepRun(), run, []string{"collect", "report"}, nil, testTemplates())
			if !slices.Equal(errs, tt.errs) {
				t.Fatalf("Resolve() errors = %#v, want %#v", errs, tt.errs)
			}
			if tt.errs == nil && (got.Steps[0].Node != tt.want || got.Steps[1].Node != tt.want) {
				t.Fatalf("nodes = %s, %s, want %s", got.Steps[0].Node, got.Steps[1].Node, tt.want)
			}
		})
	}
}

func TestResultArtifactIsBoundToItsAttempt(t *testing.T) {
	wf := compile(batch(script("a", "collect"), script("b", "collect")))
	result := gatewayapi.ArtifactRef{StepId: new(wf.Name + ".a"), Output: new("result")}
	file, err := Locate(result, []wfv1.Workflow{*wf})
	if err != nil {
		t.Fatal(err)
	}
	if !Permits(wf, "a", true, file.Key) || Permits(wf, "b", true, file.Key) {
		t.Fatalf("result artifact authorization for %q", file.Key)
	}
}
