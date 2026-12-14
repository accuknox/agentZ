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
	want := corev1.VolumeMount{
		Name:      configVolume,
		MountPath: opencodeInstructionPath,
		SubPath:   opencodeInstructionKey,
		ReadOnly:  true,
	}
	mounts := deployment.Spec.Template.Spec.Containers[0].VolumeMounts
	mounted := slices.ContainsFunc(mounts, func(m corev1.VolumeMount) bool {
		return apiequality.Semantic.DeepEqual(m, want)
	})
	if !mounted {
		t.Fatalf("agent container mounts %v, want %v", mounts, want)
	}
	if strings.HasPrefix(opencodeInstructionPath, opencodeConfigDir+"/") {
		t.Fatalf("instructions at %s resolve through the ConfigMap volume", opencodeInstructionPath)
	}
}
