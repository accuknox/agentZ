package agent

import (
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// TestInstructionsLeaveSkillsAlone renders the philosophy for each workspace
// type. Neither turns a finished task into a new skill unasked.
func TestInstructionsLeaveSkillsAlone(t *testing.T) {
	t.Parallel()
	agt := &agentzv1alpha1.Agent{ObjectMeta: metav1.ObjectMeta{Name: "ledger"}}
	for _, workspace := range []agentzv1alpha1.WorkspaceType{agentzv1alpha1.WorkspaceTypeGeneral, agentzv1alpha1.WorkspaceTypeCoding} {
		t.Run(string(workspace), func(t *testing.T) {
			t.Parallel()
			files, err := renderOpencodeInstructions(agt, workspace)
			if err != nil {
				t.Fatal(err)
			}
			philosophy := files[0].Content
			if files[0].Path != opencodePhilosophyPath || !strings.Contains(philosophy, "You are ledger,") {
				t.Fatalf("philosophy %s =\n%s", files[0].Path, philosophy)
			}
			if !strings.Contains(philosophy, "Only create or update skills when the user explicitly asks.") {
				t.Fatalf("philosophy creates skills unasked:\n%s", philosophy)
			}
		})
	}
}
