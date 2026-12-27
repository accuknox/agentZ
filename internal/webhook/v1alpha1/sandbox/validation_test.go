package sandbox

import (
	"errors"
	"slices"
	"testing"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/accuknox/agentz/internal/networkpolicy"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

func testScheme(t *testing.T) *runtime.Scheme {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatalf("AddToScheme() error = %v", err)
	}
	if err := agentzv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatalf("AddToScheme() error = %v", err)
	}
	return scheme
}

// rejectedFields returns the fields an Invalid admission error rejects.
func rejectedFields(err error) []string {
	var status *apierrors.StatusError
	if !errors.As(err, &status) || !apierrors.IsInvalid(err) {
		return nil
	}
	fields := make([]string, 0, len(status.ErrStatus.Details.Causes))
	for _, cause := range status.ErrStatus.Details.Causes {
		fields = append(fields, cause.Field)
	}
	return fields
}

func TestValidatorValidateDeleteRejectsReferencedSandbox(t *testing.T) {
	t.Parallel()

	reader := fake.NewClientBuilder().WithScheme(testScheme(t)).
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

	_, err := NewValidator(reader, networkpolicy.Destinations{}).ValidateDelete(t.Context(), sandbox)
	if !slices.Contains(rejectedFields(err), "metadata.name") {
		t.Fatalf("ValidateDelete() = %v, want agent reference conflict", err)
	}
}

func TestValidatorValidateCreateAllowsWorkspaceResources(t *testing.T) {
	t.Parallel()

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
	objects := []client.Object{workspace, workspaceNamespace, skill, conn, provider}
	reader := fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(objects...).Build()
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

	_, err := NewValidator(reader, networkpolicy.Destinations{}).ValidateCreate(t.Context(), sandbox)
	if err != nil {
		t.Fatalf("ValidateCreate() error = %v", err)
	}
}

func TestValidatorValidateCreateRejectsNonChatDefaultModels(t *testing.T) {
	t.Parallel()

	const ns = "workspace"
	reader := fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(
		&corev1.Namespace{
			ObjectMeta: metav1.ObjectMeta{
				Name:   ns,
				Labels: map[string]string{agentzv1alpha1.WorkspaceNameLabel: ns},
			},
		},
		&agentzv1alpha1.InferenceProvider{
			ObjectMeta: metav1.ObjectMeta{Name: "provider", Namespace: ns},
			Spec: agentzv1alpha1.InferenceProviderSpec{
				Models: []agentzv1alpha1.InferenceModel{
					{ID: "chat"},
					{
						ID:        "embedding",
						Endpoints: []agentzv1alpha1.InferenceModelEndpoint{"/embeddings"},
					},
				},
			},
		},
	).Build()
	ref := func(model string) agentzv1alpha1.InferenceModelRef {
		return agentzv1alpha1.InferenceModelRef{
			Scope:    agentzv1alpha1.ResourceScopeWorkspace,
			Provider: "provider",
			Model:    model,
		}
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

	_, err := NewValidator(reader, networkpolicy.Destinations{}).ValidateCreate(t.Context(), sandbox)
	roles := []string{"spec.inference.defaultModel", "spec.inference.smallModel", "spec.inference.attachmentModel"}
	for _, path := range roles {
		if !slices.Contains(rejectedFields(err), path) {
			t.Fatalf("ValidateCreate() = %v, want %s rejected", err, path)
		}
	}

	sandbox.Spec.Inference.DefaultModel = ref("chat")
	sandbox.Spec.Inference.SmallModel = nil
	sandbox.Spec.Inference.AttachmentModel = nil
	if _, err := NewValidator(reader, networkpolicy.Destinations{}).ValidateCreate(t.Context(), sandbox); err != nil {
		t.Fatalf("ValidateCreate() error = %v, want approved embeddings allowed", err)
	}
}

func TestValidatorValidateCreateRequiresImageCapableAttachmentModel(t *testing.T) {
	t.Parallel()

	const ns = "workspace"
	text := []agentzv1alpha1.InferenceModelModality{agentzv1alpha1.InferenceModelModalityText}
	vision := []agentzv1alpha1.InferenceModelModality{
		agentzv1alpha1.InferenceModelModalityText,
		agentzv1alpha1.InferenceModelModalityImage,
	}
	attachments := agentzv1alpha1.InferenceModelCapabilities{Attachment: true}
	reader := fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(
		&corev1.Namespace{
			ObjectMeta: metav1.ObjectMeta{
				Name:   ns,
				Labels: map[string]string{agentzv1alpha1.WorkspaceNameLabel: ns},
			},
		},
		&agentzv1alpha1.InferenceProvider{
			ObjectMeta: metav1.ObjectMeta{Name: "provider", Namespace: ns},
			Spec: agentzv1alpha1.InferenceProviderSpec{
				Models: []agentzv1alpha1.InferenceModel{
					{ID: "text", Modalities: agentzv1alpha1.InferenceModelModalities{Input: vision}},
					{
						ID:           "vision",
						Capabilities: attachments,
						Modalities:   agentzv1alpha1.InferenceModelModalities{Input: vision},
					},
					{
						ID:           "files",
						Capabilities: attachments,
						Modalities:   agentzv1alpha1.InferenceModelModalities{Input: text},
					},
				},
			},
		},
	).Build()
	ref := func(model string) agentzv1alpha1.InferenceModelRef {
		return agentzv1alpha1.InferenceModelRef{
			Scope:    agentzv1alpha1.ResourceScopeWorkspace,
			Provider: "provider",
			Model:    model,
		}
	}
	cases := map[string]bool{"text": false, "vision": true, "files": false}
	for model, accepted := range cases {
		attachment := ref(model)
		sandbox := &agentzv1alpha1.Sandbox{
			ObjectMeta: metav1.ObjectMeta{Name: "sandbox", Namespace: ns},
			Spec: agentzv1alpha1.SandboxSpec{
				Inference: agentzv1alpha1.SandboxInference{
					Models:          []agentzv1alpha1.InferenceModelRef{ref("text"), ref("vision"), ref("files")},
					DefaultModel:    ref("text"),
					AttachmentModel: &attachment,
				},
			},
		}
		_, err := NewValidator(reader, networkpolicy.Destinations{}).ValidateCreate(t.Context(), sandbox)
		rejected := slices.Contains(rejectedFields(err), "spec.inference.attachmentModel")
		if accepted && err != nil {
			t.Errorf("attachment model %s: ValidateCreate() = %v, want accepted", model, err)
		}
		if !accepted && !rejected {
			t.Errorf("attachment model %s: ValidateCreate() = %v, want attachmentModel rejected", model, err)
		}
	}
}
