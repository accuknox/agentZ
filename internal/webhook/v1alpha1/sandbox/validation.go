/*
Copyright 2026 AccuKnox Inc.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package sandbox

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/accuknox/agentz/internal/runtime/configuration"

	apiequality "k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/util/validation/field"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	"github.com/accuknox/agentz/internal/inference"
	"github.com/accuknox/agentz/internal/networkpolicy"
	"github.com/accuknox/agentz/internal/sandboxutil"
	"github.com/accuknox/agentz/internal/scope"
	"github.com/accuknox/agentz/internal/skill"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// +kubebuilder:webhook:path=/validate-agentz-accuknox-com-v1alpha1-sandbox,mutating=false,failurePolicy=fail,sideEffects=None,groups=agentz.accuknox.com,resources=sandboxes,verbs=create;update;delete,versions=v1alpha1,name=vsandbox-v1alpha1.kb.io,admissionReviewVersions=v1

// Validator validates Sandbox resources.
//
// +kubebuilder:object:generate=false
type Validator struct {
	client  client.Reader
	allowed networkpolicy.Destinations
}

var _ admission.Validator[*agentzv1alpha1.Sandbox] = &Validator{}

// NewValidator builds a Sandbox validator.
func NewValidator(c client.Reader, allowed networkpolicy.Destinations) *Validator {
	return &Validator{client: c, allowed: allowed}
}

// ValidateCreate validates Sandbox creation.
func (v *Validator) ValidateCreate(ctx context.Context, sandbox *agentzv1alpha1.Sandbox) (admission.Warnings, error) {
	return nil, v.validateSandbox(ctx, sandbox)
}

// ValidateUpdate validates Sandbox updates.
func (v *Validator) ValidateUpdate(ctx context.Context, oldSandbox, newSandbox *agentzv1alpha1.Sandbox) (admission.Warnings, error) {
	// Dependencies may already be deleting when controllers remove finalizers.
	if apiequality.Semantic.DeepEqual(oldSandbox.Spec, newSandbox.Spec) {
		return nil, nil
	}
	return nil, v.validateSandbox(ctx, newSandbox)
}

// ValidateDelete validates Sandbox deletion.
func (v *Validator) ValidateDelete(ctx context.Context, sandbox *agentzv1alpha1.Sandbox) (admission.Warnings, error) {
	agentNames, err := sandboxutil.ReferencingAgentNames(ctx, v.client, sandbox.Namespace, sandbox.Name)
	if err != nil {
		return nil, err
	}
	if len(agentNames) == 0 {
		return nil, nil
	}

	path := field.NewPath("metadata", "name")
	fields := field.ErrorList{field.Forbidden(path, "sandbox is referenced by agent "+agentNames[0])}
	return nil, apierrors.NewInvalid(sandbox.GroupVersionKind().GroupKind(), sandbox.Name, fields)
}

func (v *Validator) validateSandbox(ctx context.Context, sandbox *agentzv1alpha1.Sandbox) error {
	fields := validateAllowedHostFields(sandbox, v.allowed)
	fields = append(fields, skill.ValidateReferences(ctx, v.client, sandbox.Namespace, sandbox.Spec.Skills)...)
	fields = append(fields, v.validateMCPConnectionRefs(ctx, sandbox)...)
	fields = append(fields, v.validateInference(ctx, sandbox)...)
	if len(fields) == 0 {
		return nil
	}

	return apierrors.NewInvalid(sandbox.GroupVersionKind().GroupKind(), sandbox.Name, fields)
}

func (v *Validator) validateInference(ctx context.Context, sandbox *agentzv1alpha1.Sandbox) field.ErrorList {
	fields := field.ErrorList{}
	path := field.NewPath("spec").Child("inference")
	modelsPath := path.Child("models")
	if len(sandbox.Spec.Inference.Models) == 0 {
		return append(fields, field.Required(modelsPath, "at least one model is required"))
	}

	allowed := make(map[agentzv1alpha1.InferenceModelRef]struct{}, len(sandbox.Spec.Inference.Models))
	byProvider := make(map[agentzv1alpha1.ResourceReference][]string, len(sandbox.Spec.Inference.Models))
	pools := map[string]struct{}{}
	for i, model := range sandbox.Spec.Inference.Models {
		modelPath := modelsPath.Index(i)
		if strings.TrimSpace(model.Provider) == "" {
			fields = append(fields, field.Required(modelPath.Child("provider"), "field is required"))
		}
		if strings.TrimSpace(model.Model) == "" {
			fields = append(fields, field.Required(modelPath.Child("model"), "field is required"))
		}
		if _, exists := allowed[model]; exists {
			fields = append(fields, field.Duplicate(modelPath, model))
			continue
		}
		allowed[model] = struct{}{}
		if model.Provider == agentzv1alpha1.InferencePoolProvider {
			if model.Scope != agentzv1alpha1.ResourceScopeWorkspace {
				supported := []string{string(agentzv1alpha1.ResourceScopeWorkspace)}
				fields = append(fields, field.NotSupported(modelPath.Child("scope"), model.Scope, supported))
				continue
			}
			pools[model.Model] = struct{}{}
			continue
		}
		provider := agentzv1alpha1.ResourceReference{Scope: model.Scope, Name: model.Provider}
		byProvider[provider] = append(byProvider[provider], model.Model)
	}

	defaultModel, smallModel := sandbox.Spec.Inference.DefaultModel, sandbox.Spec.Inference.SmallModel
	const notAllowed = "must belong to the model allowlist"
	if _, exists := allowed[defaultModel]; !exists {
		fields = append(fields, field.Invalid(path.Child("defaultModel"), defaultModel, notAllowed))
	}
	if smallModel != nil {
		if _, exists := allowed[*smallModel]; !exists {
			fields = append(fields, field.Invalid(path.Child("smallModel"), smallModel, notAllowed))
		}
	}
	poolNamespace, poolErr := scope.Namespace(ctx, v.client, sandbox.Namespace, agentzv1alpha1.ResourceScopeWorkspace)
	for poolID := range pools {
		if poolErr != nil {
			message := "Workspace inference pool scope cannot be resolved from the Sandbox namespace"
			fields = append(fields, field.Invalid(modelsPath, poolID, message))
			continue
		}
		pool := &agentzv1alpha1.InferencePool{}
		err := v.client.Get(ctx, client.ObjectKey{Namespace: poolNamespace, Name: poolID}, pool)
		if apierrors.IsNotFound(err) {
			fields = append(fields, field.NotFound(modelsPath, poolID))
			continue
		}
		if err != nil {
			err = fmt.Errorf("get inference pool %q: %w", poolID, err)
			fields = append(fields, field.InternalError(modelsPath, err))
			continue
		}
		if !configuration.Live(pool) {
			fields = append(fields, field.Forbidden(modelsPath, fmt.Sprintf("pool %q is not active", poolID)))
		}
		contract := pool.Status.Contract
		if contract == nil {
			continue
		}
		selected := agentzv1alpha1.InferenceModelRef{
			Scope:    agentzv1alpha1.ResourceScopeWorkspace,
			Provider: agentzv1alpha1.InferencePoolProvider,
			Model:    poolID,
		}
		acceptsImages := inference.AcceptsImages(contract.Capabilities, contract.Modalities)
		fields = append(fields, validateAttachmentModel(path, sandbox, selected, acceptsImages)...)
	}

	for ref, modelIDs := range byProvider {
		ns, err := scope.SelectedNamespace(ctx, v.client, sandbox.Namespace, scope.Selection{
			Scope: ref.Scope,
			Kind:  agentzv1alpha1.OrganizationResourceKindInferenceProvider,
			Name:  ref.Name,
		})
		if err != nil {
			message := "inference provider scope cannot be resolved from the Sandbox namespace"
			fields = append(fields, field.Invalid(modelsPath, ref, message))
			continue
		}
		provider := &agentzv1alpha1.InferenceProvider{}
		err = v.client.Get(ctx, client.ObjectKey{Namespace: ns, Name: ref.Name}, provider)
		if apierrors.IsNotFound(err) {
			fields = append(fields, field.NotFound(modelsPath, ref.Name))
			continue
		}
		if err != nil {
			err = fmt.Errorf("get inference provider %q: %w", ref.Name, err)
			fields = append(fields, field.InternalError(modelsPath, err))
			continue
		}
		if !configuration.Live(provider) {
			fields = append(fields, field.Forbidden(modelsPath, fmt.Sprintf("provider %q is not active", ref.Name)))
			continue
		}
		if provider.Spec.Kind == agentzv1alpha1.InferenceProviderKindClaudeSubscription {
			message := "Claude subscriptions are only available to external Claude agents"
			fields = append(fields, field.Forbidden(modelsPath, message))
			continue
		}
		enabled := make(map[string]agentzv1alpha1.InferenceModel, len(provider.Spec.Models))
		for _, model := range provider.Spec.Models {
			enabled[model.ID] = model
		}
		for _, modelID := range modelIDs {
			model, exists := enabled[modelID]
			if !exists {
				fields = append(fields, field.NotFound(path.Child("models"), ref.Name+"/"+modelID))
				continue
			}
			selected := agentzv1alpha1.InferenceModelRef{
				Scope:    ref.Scope,
				Provider: ref.Name,
				Model:    modelID,
			}
			if inference.ChatModel(model) {
				acceptsImages := inference.AcceptsImages(model.Capabilities, model.Modalities)
				fields = append(fields, validateAttachmentModel(path, sandbox, selected, acceptsImages)...)
				continue
			}
			if selected == sandbox.Spec.Inference.DefaultModel {
				fields = append(fields, field.Invalid(path.Child("defaultModel"), selected, "must be a chat model"))
			}
			small := sandbox.Spec.Inference.SmallModel
			if small != nil && selected == *small {
				fields = append(fields, field.Invalid(path.Child("smallModel"), selected, "must be a chat model"))
			}
			attachment := sandbox.Spec.Inference.AttachmentModel
			if attachment != nil && selected == *attachment {
				fields = append(fields, field.Invalid(path.Child("attachmentModel"), selected, "must be a chat model"))
			}
		}
	}
	return fields
}

func validateAttachmentModel(path *field.Path, sandbox *agentzv1alpha1.Sandbox, selected agentzv1alpha1.InferenceModelRef, acceptsImages bool) field.ErrorList {
	attachment := sandbox.Spec.Inference.AttachmentModel
	if attachment == nil || *attachment != selected || acceptsImages {
		return nil
	}
	return field.ErrorList{field.Invalid(path.Child("attachmentModel"), selected, "must accept image attachments")}
}

func validateAllowedHostFields(sandbox *agentzv1alpha1.Sandbox, allowed networkpolicy.Destinations) field.ErrorList {
	fields := field.ErrorList{}
	path := field.NewPath("spec").Child("allowedHosts")
	for i, entry := range sandbox.Spec.AllowedHosts {
		if _, err := sandboxutil.ParseHost(entry, allowed); err != nil {
			fields = append(fields, field.Invalid(path.Index(i), entry, err.Error()))
		}
	}
	return fields
}

func (v *Validator) validateMCPConnectionRefs(ctx context.Context, sandbox *agentzv1alpha1.Sandbox) field.ErrorList {
	fields := field.ErrorList{}
	path := field.NewPath("spec").Child("mcpConnectionRefs")
	seen := map[agentzv1alpha1.ResourceReference]int{}

	for i, ref := range sandbox.Spec.MCPConnectionRefs {
		name := ref.Name
		namePath := path.Index(i).Child("name")
		if name == "" {
			fields = append(fields, field.Required(namePath, "field is required"))
			continue
		}

		key := agentzv1alpha1.ResourceReference{Scope: ref.Scope, Name: name}
		if first, ok := seen[key]; ok {
			fields = append(fields, field.Duplicate(namePath, fmt.Sprintf("%s (first seen at index %d)", name, first)))
			continue
		}
		seen[key] = i

		ns, err := scope.SelectedNamespace(ctx, v.client, sandbox.Namespace, scope.Selection{
			Scope: ref.Scope,
			Kind:  agentzv1alpha1.OrganizationResourceKindMCPConnection,
			Name:  name,
		})
		if err != nil {
			message := "scope cannot be resolved from the Sandbox namespace"
			fields = append(fields, field.Invalid(path.Index(i).Child("scope"), ref.Scope, message))
			continue
		}

		conn := &agentzv1alpha1.MCPConnection{}
		err = v.client.Get(ctx, client.ObjectKey{Namespace: ns, Name: name}, conn)
		if apierrors.IsNotFound(err) {
			fields = append(fields, field.NotFound(namePath, name))
			continue
		}
		if err != nil {
			fields = append(fields, field.InternalError(namePath, fmt.Errorf("get mcpconnection %q: %w", name, err)))
			continue
		}
		toolsPath := path.Index(i).Child("tools")
		if len(ref.Tools) == 0 {
			fields = append(fields, field.Required(toolsPath, "at least one tool is required"))
			continue
		}
		if !conn.Status.ToolCatalogReady {
			message := fmt.Sprintf("mcp connection %q tool catalog is not ready", name)
			fields = append(fields, field.Forbidden(toolsPath, message))
			continue
		}

		toolNames := make([]string, 0, len(conn.Status.Tools))
		for _, tool := range conn.Status.Tools {
			toolName := strings.TrimSpace(tool.Name)
			if toolName == "" {
				continue
			}
			toolNames = append(toolNames, toolName)
		}
		slices.Sort(toolNames)

		seenTools := map[string]int{}
		for toolIndex, tool := range ref.Tools {
			toolPath := toolsPath.Index(toolIndex).Child("name")
			toolName := strings.TrimSpace(tool.Name)
			if toolName == "" {
				fields = append(fields, field.Required(toolPath, "field is required"))
				continue
			}
			if firstToolIndex, ok := seenTools[toolName]; ok {
				message := fmt.Sprintf("%s (first seen at index %d)", toolName, firstToolIndex)
				fields = append(fields, field.Duplicate(toolPath, message))
				continue
			}
			seenTools[toolName] = toolIndex
			if !slices.Contains(toolNames, toolName) {
				fields = append(fields, field.NotSupported(toolPath, toolName, toolNames))
			}
		}
	}

	return fields
}
