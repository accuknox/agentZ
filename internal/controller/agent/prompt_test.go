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

type systemPromptCase struct {
	name        string
	workspace   agentzv1alpha1.WorkspaceType
	memory      bool
	browser     bool
	instruction string
	override    bool
	want        []string
	absent      []string
}

// Every agent, even one that overrides the base instructions, must know which
// messages come from AgentZ rather than a person.
var platformPrompt = []string{"You are atlas", "`<system-update>`", "`<background-result>`", "# Your computer", "# Skills"}

var behaviorPrompt = []string{"# How a turn works", "# How you talk", "# Acting and asking", "# Results you can stand behind"}

var systemPromptCases = []systemPromptCase{
	{
		name:      "general with every feature",
		workspace: agentzv1alpha1.WorkspaceTypeGeneral,
		memory:    true,
		browser:   true,
		want:      slices.Concat(behaviorPrompt, []string{"# Memory", "# Browser", "# Workflows and dashboards", "`<step-results>`"}),
		absent:    []string{"# Working in code", "# Your role"},
	},
	{
		name:      "general without memory or browser",
		workspace: agentzv1alpha1.WorkspaceTypeGeneral,
		want:      []string{"# Workflows and dashboards"},
		absent:    []string{"# Memory", "# Browser"},
	},
	{
		name:      "coding ignores memory",
		workspace: agentzv1alpha1.WorkspaceTypeCoding,
		memory:    true,
		browser:   true,
		want:      []string{"# Working in code", "# Browser"},
		absent:    []string{"# Memory", "# Workflows and dashboards", "`<step-results>`", "run_steps", "skill-creator"},
	},
	{
		name:        "owner instructions refine the defaults",
		workspace:   agentzv1alpha1.WorkspaceTypeGeneral,
		instruction: "Answer in French.",
		want:        []string{"# Your role", "defaults above"},
	},
	{
		name:        "override keeps only platform instructions",
		workspace:   agentzv1alpha1.WorkspaceTypeGeneral,
		memory:      true,
		browser:     true,
		instruction: "Answer in French.",
		override:    true,
		want:        []string{"# Memory", "# Browser", "# Workflows and dashboards", "how you work"},
		absent:      slices.Concat(behaviorPrompt, []string{"# Getting work done", "defaults above"}),
	},
}

func TestSystemPrompt(t *testing.T) {
	t.Parallel()
	for _, tc := range systemPromptCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			agt := &agentzv1alpha1.Agent{ObjectMeta: metav1.ObjectMeta{Name: "atlas"}}
			agt.Spec.Memory.Enabled = tc.memory
			agt.Spec.Browser.Enabled = tc.browser
			agt.Spec.Instruction = tc.instruction
			agt.Spec.OverrideBaseInstructions = tc.override
			files, err := renderOpencodeInstructions(agt, tc.workspace)
			if err != nil {
				t.Fatal(err)
			}
			owner := files[len(files)-1].Path == opencodeInstructionPath
			if owner != (tc.instruction != "") {
				t.Fatalf("owner instructions rendered = %v, want %v", owner, tc.instruction != "")
			}
			prompt := files[0].Content
			for _, s := range slices.Concat(platformPrompt, tc.want) {
				if !strings.Contains(prompt, s) {
					t.Errorf("prompt lacks %q", s)
				}
			}
			for _, s := range tc.absent {
				if strings.Contains(prompt, s) {
					t.Errorf("prompt contains %q", s)
				}
			}
		})
	}
}
