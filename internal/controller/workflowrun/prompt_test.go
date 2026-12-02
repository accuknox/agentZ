package workflowrun

import (
	"strings"
	"testing"

	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

type promptCase struct {
	name    string
	run     agentzv1alpha1.WorkflowRun
	want    []string
	without []string
}

// TestPrompt starts a run from its frozen definition when it has one, and
// keeps its files in the run's own directory.
func TestPrompt(t *testing.T) {
	t.Parallel()
	saved := agentzv1alpha1.WorkflowRun{
		ObjectMeta: metav1.ObjectMeta{Name: "digest-1", UID: "0b6f2d1c-7e8a-4c3b-9f10-2a3b4c5d6e7f"},
		Spec: agentzv1alpha1.WorkflowRunSpec{
			AgentName:    "researcher",
			WorkflowName: "daily-digest",
			Inputs:       apiextensionsv1.JSON{Raw: []byte(`{"sources":3}`)},
		},
	}
	frozen := *saved.DeepCopy()
	frozen.Spec.Definition = &apiextensionsv1.JSON{Raw: []byte(`{"nodes":[{"name":"summarise"}]}`)}
	run := []string{
		`"daily-digest" for agent "researcher"`,
		"WorkflowRun name: digest-1",
		"Keep this run's files in /home/agentz/runs/digest-1",
		`{"sources":3}`,
	}
	tests := []promptCase{
		{
			name:    "saved definition",
			run:     saved,
			want:    append([]string{"Load the workflow definition with the get_workflow tool."}, run...),
			without: []string{"Frozen workflow JSON"},
		},
		{
			name: "frozen definition",
			run:  frozen,
			want: append([]string{
				"Use the frozen workflow definition below.",
				"Frozen workflow JSON:\n\n" + `{"nodes":[{"name":"summarise"}]}`,
			}, run...),
			without: []string{"get_workflow tool"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			body, err := buildPromptRequest(&tt.run)
			if err != nil {
				t.Fatal(err)
			}
			for _, want := range tt.want {
				if !strings.Contains(body.Text, want) {
					t.Errorf("prompt lacks %q:\n%s", want, body.Text)
				}
			}
			for _, unwanted := range tt.without {
				if strings.Contains(body.Text, unwanted) {
					t.Errorf("prompt contains %q", unwanted)
				}
			}
		})
	}
}
