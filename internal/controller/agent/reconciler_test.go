package agent

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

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
		return agentzv1alpha1.InferenceModelRef{Scope: agentzv1alpha1.ResourceScopeWorkspace, Provider: provider, Model: model}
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
			SandboxRef: agentzv1alpha1.ResourceReference{Scope: agentzv1alpha1.ResourceScopeWorkspace, Name: "sandbox"},
		},
	}
	envCfg, err := (&Reconciler{Client: c}).resolveSandbox(context.Background(), agt)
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
	if got := slices.Sorted(maps.Keys(cfg.Provider["mixed"].Models)); !slices.Equal(got, []string{"chat"}) {
		t.Fatalf("mixed models = %v, want [chat]", got)
	}
}
