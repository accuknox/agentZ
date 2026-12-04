package steps

import (
	"testing"

	wfv1 "github.com/argoproj/argo-workflows/v4/pkg/apis/workflow/v1alpha1"

	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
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
	b, errs := resolve(t, request(
		withFiles(script("a", "collect"),
			[]gatewayapi.StepInput{{Name: "in", From: gatewayapi.ArtifactRef{StepId: &x, Output: new("report")}}},
			gatewayapi.StepOutput{Name: "summary", Type: gatewayapi.StepOutputTypeFile}),
		script("b", "collect"),
	), []string{"collect"}, []wfv1.Workflow{finished(earlier)}, testTemplates())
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

type locateCase struct {
	ref      gatewayapi.ArtifactRef
	key      string
	fileType gatewayapi.StepOutputType
}

func TestLocate(t *testing.T) {
	t.Parallel()
	// Downloads may read a step that has not finished: its log and any
	// output it already stored.
	wf := compile(batch(withFiles(script("x", "collect"), nil, gatewayapi.StepOutput{
		Name: "tree",
		Type: gatewayapi.StepOutputTypeDirectory,
	})))
	x := wf.Name + ".x"
	tests := []locateCase{
		{
			ref:      gatewayapi.ArtifactRef{StepId: &x, Output: new("tree")},
			key:      wf.Name + "/x/outputs/tree",
			fileType: gatewayapi.StepOutputTypeDirectory,
		},
		{
			ref:      gatewayapi.ArtifactRef{StepId: &x, Log: new(true)},
			key:      wf.Name + "/x/main.log",
			fileType: gatewayapi.StepOutputTypeFile,
		},
		{
			ref:      gatewayapi.ArtifactRef{Upload: new("data")},
			key:      "uploads/data",
			fileType: gatewayapi.StepOutputTypeFile,
		},
	}
	for _, tt := range tests {
		file, err := Locate(tt.ref, []wfv1.Workflow{*wf})
		if err != nil || file.Key != tt.key || file.Type != tt.fileType {
			t.Fatalf("Locate(%+v) = %+v, %v; want %s %s", tt.ref, file, err, tt.key, tt.fileType)
		}
	}
}
