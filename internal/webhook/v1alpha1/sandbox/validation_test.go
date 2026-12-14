package sandbox

import (
	"context"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

func TestValidatorValidateDeleteRejectsReferencedSandbox(t *testing.T) {
	t.Parallel()

	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatalf("AddToScheme() error = %v", err)
	}
	if err := agentzv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatalf("AddToScheme() error = %v", err)
	}
	client := fake.NewClientBuilder().WithScheme(scheme).
		WithObjects(
			&corev1.Namespace{
				ObjectMeta: metav1.ObjectMeta{
					Name:   "default",
					Labels: map[string]string{agentzv1alpha1.TenantNameLabel: "default"},
				},
			},
			&agentzv1alpha1.Agent{
				ObjectMeta: metav1.ObjectMeta{Name: "agent", Namespace: "default"},
				Spec: agentzv1alpha1.AgentSpec{
					SandboxRef: agentzv1alpha1.ResourceReference{
						Scope: agentzv1alpha1.ResourceScopeOrganisation,
						Name:  "sandbox",
					},
				},
			},
		).
		Build()

	sandbox := &agentzv1alpha1.Sandbox{
		ObjectMeta: metav1.ObjectMeta{Name: "sandbox", Namespace: "default"},
	}

	_, err := NewValidator(client).ValidateDelete(context.Background(), sandbox)
	if !apierrors.IsInvalid(err) || !strings.Contains(err.Error(), "referenced by agent agent") {
		t.Fatalf("ValidateDelete() = %v, want agent reference conflict", err)
	}
}

func TestValidatorValidateCreateAllowsWorkspaceResources(t *testing.T) {
	t.Parallel()

	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatalf("AddToScheme() error = %v", err)
	}
	if err := agentzv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatalf("AddToScheme() error = %v", err)
	}

	const workspaceName = "workspace"
	organizationNamespace := agentzv1alpha1.ScopeNamespace(agentzv1alpha1.ResourceScopeOrganisation, "organization-id")
	workspace := &agentzv1alpha1.Workspace{
		ObjectMeta: metav1.ObjectMeta{Name: workspaceName},
		Spec: agentzv1alpha1.WorkspaceSpec{
			WorkspaceID:    "workspace-id",
			OrganizationID: "organization-id",
			SelectedOrganizationResources: agentzv1alpha1.SelectedOrganizationResources{
				MCPConnections:     []string{"shared-mcp"},
				InferenceProviders: []string{"shared-provider"},
			},
		},
	}
	workspaceNamespace := &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{
			Name: workspaceName,
			Labels: map[string]string{
				agentzv1alpha1.WorkspaceNameLabel:        workspaceName,
				agentzv1alpha1.TenantOrganizationIDLabel: organizationNamespace,
			},
		},
	}
	skill := &agentzv1alpha1.Skill{
		ObjectMeta: metav1.ObjectMeta{Name: "local-skill", Namespace: workspaceName},
	}
	conn := &agentzv1alpha1.MCPConnection{
		ObjectMeta: metav1.ObjectMeta{Name: "shared-mcp", Namespace: organizationNamespace},
		Status: agentzv1alpha1.MCPConnectionStatus{
			ToolCatalogReady: true,
			Tools:            []agentzv1alpha1.MCPConnectionTool{{Name: "search"}},
		},
	}
	provider := &agentzv1alpha1.InferenceProvider{
		ObjectMeta: metav1.ObjectMeta{Name: "shared-provider", Namespace: organizationNamespace},
		Spec: agentzv1alpha1.InferenceProviderSpec{
			Models: []agentzv1alpha1.InferenceModel{{ID: "model"}},
		},
	}
	client := fake.NewClientBuilder().WithScheme(scheme).WithObjects(workspace, workspaceNamespace, skill, conn, provider).Build()
	model := agentzv1alpha1.InferenceModelRef{
		Scope:    agentzv1alpha1.ResourceScopeOrganisation,
		Provider: "shared-provider",
		Model:    "model",
	}
	sandbox := &agentzv1alpha1.Sandbox{
		ObjectMeta: metav1.ObjectMeta{Name: "sandbox", Namespace: workspaceName},
		Spec: agentzv1alpha1.SandboxSpec{
			Skills: []agentzv1alpha1.ResourceReference{{
				Scope: agentzv1alpha1.ResourceScopeWorkspace,
				Name:  "local-skill",
			}},
			MCPConnectionRefs: []agentzv1alpha1.MCPConnectionRef{{
				ResourceReference: agentzv1alpha1.ResourceReference{
					Scope: agentzv1alpha1.ResourceScopeOrganisation,
					Name:  "shared-mcp",
				},
				Tools: []agentzv1alpha1.SandboxMCPTool{{Name: "search"}},
			}},
			Inference: agentzv1alpha1.SandboxInference{
				Models:       []agentzv1alpha1.InferenceModelRef{model},
				DefaultModel: model,
			},
		},
	}

	_, err := NewValidator(client).ValidateCreate(context.Background(), sandbox)
	if err != nil {
		t.Fatalf("ValidateCreate() error = %v", err)
	}
}

func TestValidatorValidateCreateRejectsNonChatDefaultModels(t *testing.T) {
	t.Parallel()

	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatalf("AddToScheme() error = %v", err)
	}
	if err := agentzv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatalf("AddToScheme() error = %v", err)
	}
	const ns = "workspace"
	client := fake.NewClientBuilder().WithScheme(scheme).WithObjects(
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{
			Name:   ns,
			Labels: map[string]string{agentzv1alpha1.WorkspaceNameLabel: ns},
		}},
		&agentzv1alpha1.InferenceProvider{
			ObjectMeta: metav1.ObjectMeta{Name: "provider", Namespace: ns},
			Spec: agentzv1alpha1.InferenceProviderSpec{
				Models: []agentzv1alpha1.InferenceModel{
					{ID: "chat"},
					{ID: "embedding", Endpoints: []agentzv1alpha1.InferenceModelEndpoint{"/embeddings"}},
				},
			},
		},
	).Build()
	ref := func(model string) agentzv1alpha1.InferenceModelRef {
		return agentzv1alpha1.InferenceModelRef{Scope: agentzv1alpha1.ResourceScopeWorkspace, Provider: "provider", Model: model}
	}
	embedding := ref("embedding")
	sandbox := &agentzv1alpha1.Sandbox{
		ObjectMeta: metav1.ObjectMeta{Name: "sandbox", Namespace: ns},
		Spec: agentzv1alpha1.SandboxSpec{
			Inference: agentzv1alpha1.SandboxInference{
				Models:          []agentzv1alpha1.InferenceModelRef{ref("chat"), embedding},
				DefaultModel:    embedding,
				SmallModel:      &embedding,
				AttachmentModel: &embedding,
			},
		},
	}

	_, err := NewValidator(client).ValidateCreate(context.Background(), sandbox)
	roles := []string{"spec.inference.defaultModel", "spec.inference.smallModel", "spec.inference.attachmentModel"}
	for _, path := range roles {
		if !apierrors.IsInvalid(err) || !strings.Contains(err.Error(), path+": Invalid value") {
			t.Fatalf("ValidateCreate() = %v, want %s rejected", err, path)
		}
	}

	sandbox.Spec.Inference.DefaultModel = ref("chat")
	sandbox.Spec.Inference.SmallModel = nil
	sandbox.Spec.Inference.AttachmentModel = nil
	if _, err := NewValidator(client).ValidateCreate(context.Background(), sandbox); err != nil {
		t.Fatalf("ValidateCreate() error = %v, want approved embeddings allowed", err)
	}
}

func TestValidatorValidateCreateRequiresImageCapableAttachmentModel(t *testing.T) {
	t.Parallel()

	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatalf("AddToScheme() error = %v", err)
	}
	if err := agentzv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatalf("AddToScheme() error = %v", err)
	}
	const ns = "workspace"
	text := []agentzv1alpha1.InferenceModelModality{agentzv1alpha1.InferenceModelModalityText}
	vision := []agentzv1alpha1.InferenceModelModality{agentzv1alpha1.InferenceModelModalityText, agentzv1alpha1.InferenceModelModalityImage}
	client := fake.NewClientBuilder().WithScheme(scheme).WithObjects(
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{
			Name:   ns,
			Labels: map[string]string{agentzv1alpha1.WorkspaceNameLabel: ns},
		}},
		&agentzv1alpha1.InferenceProvider{
			ObjectMeta: metav1.ObjectMeta{Name: "provider", Namespace: ns},
			Spec: agentzv1alpha1.InferenceProviderSpec{
				Models: []agentzv1alpha1.InferenceModel{
					{ID: "text", Modalities: agentzv1alpha1.InferenceModelModalities{Input: vision}},
					{ID: "vision", Capabilities: agentzv1alpha1.InferenceModelCapabilities{Attachment: true}, Modalities: agentzv1alpha1.InferenceModelModalities{Input: vision}},
					{ID: "files", Capabilities: agentzv1alpha1.InferenceModelCapabilities{Attachment: true}, Modalities: agentzv1alpha1.InferenceModelModalities{Input: text}},
				},
			},
		},
	).Build()
	ref := func(model string) agentzv1alpha1.InferenceModelRef {
		return agentzv1alpha1.InferenceModelRef{Scope: agentzv1alpha1.ResourceScopeWorkspace, Provider: "provider", Model: model}
	}
	for model, accepted := range map[string]bool{"text": false, "vision": true, "files": false} {
		attachment := ref(model)
		sandbox := &agentzv1alpha1.Sandbox{
			ObjectMeta: metav1.ObjectMeta{Name: "sandbox", Namespace: ns},
			Spec: agentzv1alpha1.SandboxSpec{Inference: agentzv1alpha1.SandboxInference{
				Models:          []agentzv1alpha1.InferenceModelRef{ref("text"), ref("vision"), ref("files")},
				DefaultModel:    ref("text"),
				AttachmentModel: &attachment,
			}},
		}
		_, err := NewValidator(client).ValidateCreate(context.Background(), sandbox)
		rejected := apierrors.IsInvalid(err) && strings.Contains(err.Error(), "spec.inference.attachmentModel: Invalid value")
		if accepted != (err == nil) || !accepted && !rejected {
			t.Errorf("attachment model %s: ValidateCreate() = %v, want accepted %v", model, err, accepted)
		}
	}
}
