package agent

import (
	"slices"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	apiequality "k8s.io/apimachinery/pkg/api/equality"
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

// TestInstructionPathIsStable mounts the instructions as a file of their own.
// A ConfigMap volume's files resolve into a directory renamed for every pod,
// which OpenCode reports to resumed sessions as changed instructions.
func TestInstructionPathIsStable(t *testing.T) {
	t.Parallel()
	agt := &agentzv1alpha1.Agent{
		ObjectMeta: metav1.ObjectMeta{Name: "ledger"},
		Spec:       agentzv1alpha1.AgentSpec{Instruction: "Reply tersely."},
	}
	deployment := (&Reconciler{}).buildDeployment(agt, agentzv1alpha1.TierSpec{}, 1, "", sandboxConfig{}, "")
	want := corev1.VolumeMount{Name: configVolume, MountPath: opencodeInstructionPath, SubPath: opencodeInstructionKey, ReadOnly: true}
	mounted := slices.ContainsFunc(deployment.Spec.Template.Spec.Containers[0].VolumeMounts, func(m corev1.VolumeMount) bool {
		return apiequality.Semantic.DeepEqual(m, want)
	})
	if !mounted {
		t.Fatalf("agent container mounts %v, want %v", deployment.Spec.Template.Spec.Containers[0].VolumeMounts, want)
	}
	if strings.HasPrefix(opencodeInstructionPath, opencodeConfigDir+"/") {
		t.Fatalf("instructions at %s resolve through the ConfigMap volume", opencodeInstructionPath)
	}
}
