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

package agent

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	corev1 "k8s.io/api/core/v1"
	apiequality "k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/validation/field"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	"github.com/accuknox/agentz/internal/resources"
	"github.com/accuknox/agentz/internal/scope"
	"github.com/accuknox/agentz/internal/skill"
	"github.com/accuknox/agentz/internal/tool"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// +kubebuilder:webhook:path=/validate-agentz-accuknox-com-v1alpha1-agent,mutating=false,failurePolicy=fail,sideEffects=None,groups=agentz.accuknox.com,resources=agents,verbs=create;update,versions=v1alpha1,name=vagent-v1alpha1.kb.io,admissionReviewVersions=v1

// Validator validates Agent resources.
//
// +kubebuilder:object:generate=false
type Validator struct {
	reader client.Reader
	tiers  resources.Tiers
	pods   resources.TenantPods
}

var _ admission.Validator[*agentzv1alpha1.Agent] = &Validator{}

// NewValidator builds an Agent validator.
func NewValidator(reader client.Reader, tiers resources.Tiers, pods resources.TenantPods) *Validator {
	return &Validator{reader: reader, tiers: tiers, pods: pods}
}

// ValidateCreate validates Agent creation and enforces the Tenant's Agent
// count. A denial over the count is Forbidden, like a ResourceQuota denial,
// and carries AgentQuotaExceededCause.
func (v *Validator) ValidateCreate(ctx context.Context, agt *agentzv1alpha1.Agent) (admission.Warnings, error) {
	if allErrs := v.validateAgent(ctx, nil, agt); len(allErrs) > 0 {
		return nil, apierrors.NewInvalid(agt.GroupVersionKind().GroupKind(), agt.Name, allErrs)
	}

	tenantName, err := scope.Namespace(ctx, v.reader, agt.Namespace, agentzv1alpha1.ResourceScopeOrganisation)
	if err != nil {
		return nil, fmt.Errorf("resolve Agent Tenant: %w", err)
	}
	var tenant agentzv1alpha1.Tenant
	if err := v.reader.Get(ctx, client.ObjectKey{Name: tenantName}, &tenant); err != nil {
		return nil, fmt.Errorf("get Tenant: %w", err)
	}
	tier, err := v.tiers.For(&tenant)
	if err != nil {
		return nil, err
	}
	agents, err := scope.TenantAgents(ctx, v.reader, tenantName)
	if err != nil {
		return nil, err
	}
	if len(agents) < int(tier.Agents.Count) {
		return nil, nil
	}
	reason := fmt.Sprintf("The organisation's %s tier allows %d Agents", tenant.Spec.Tier, tier.Agents.Count)
	denied := apierrors.NewForbidden(agentzv1alpha1.Resource("agents"), agt.Name, errors.New(reason))
	denied.ErrStatus.Details.Causes = []metav1.StatusCause{{Type: agentzv1alpha1.AgentQuotaExceededCause, Message: reason}}
	return nil, denied
}

// ValidateUpdate validates Agent updates.
func (v *Validator) ValidateUpdate(ctx context.Context, oldAgt, newAgt *agentzv1alpha1.Agent) (admission.Warnings, error) {
	// Dependencies may already be deleting when controllers remove finalizers.
	if apiequality.Semantic.DeepEqual(oldAgt.Spec, newAgt.Spec) {
		return nil, nil
	}
	allErrs := v.validateAgent(ctx, oldAgt, newAgt)
	// Kubernetes supports expanding PVCs but cannot shrink their capacity.
	if oldAgt.Spec.NixStoreSize.Cmp(newAgt.Spec.NixStoreSize) > 0 {
		path := field.NewPath("spec").Child("nixStoreSize")
		allErrs = append(allErrs, field.Invalid(path, newAgt.Spec.NixStoreSize.String(), "must not decrease"))
	}
	if len(allErrs) == 0 {
		return nil, nil
	}

	return nil, apierrors.NewInvalid(newAgt.GroupVersionKind().GroupKind(), newAgt.Name, allErrs)
}

// ValidateDelete validates Agent deletion.
func (v *Validator) ValidateDelete(_ context.Context, _ *agentzv1alpha1.Agent) (admission.Warnings, error) {
	return nil, nil
}

// validateAgent checks agt, and old is the stored Agent on update. Unchanged
// resources are not rechecked, so Agents stored under earlier rules stay
// editable, as with Kubernetes validation ratcheting.
func (v *Validator) validateAgent(ctx context.Context, old, agt *agentzv1alpha1.Agent) field.ErrorList {
	var allErrs field.ErrorList
	specPath := field.NewPath("spec")
	allErrs = append(allErrs, tool.Validate(agt.Spec.Tools, specPath.Child("tools"))...)
	resourcesChanged := old == nil || !apiequality.Semantic.DeepEqual(old.Spec.Resources, agt.Spec.Resources)
	browserChanged := old == nil || old.Spec.Browser.Enabled != agt.Spec.Browser.Enabled
	if !apiequality.Semantic.DeepEqual(agt.Spec.Resources, corev1.ResourceRequirements{}) {
		path := specPath.Child("resources")
		if resourcesChanged {
			allErrs = append(allErrs, resources.ValidateRequirements(agt.Spec.Resources, path)...)
		}
		if resourcesChanged || browserChanged {
			requests := agt.Spec.Resources.Requests
			allErrs = append(allErrs, v.pods.ValidateAgentPodRequests(requests, agt.Spec.Browser.Enabled, path.Child("requests"))...)
		}
	}

	if agt.Spec.Memory.Enabled {
		var workspace agentzv1alpha1.Workspace
		err := v.reader.Get(ctx, client.ObjectKey{Name: agt.Namespace}, &workspace)
		if err != nil {
			return append(allErrs, field.InternalError(specPath.Child("memory"), err))
		}
		if workspace.Spec.Type == agentzv1alpha1.WorkspaceTypeCoding {
			allErrs = append(allErrs, field.Forbidden(specPath.Child("memory"), "memory is disabled in coding workspaces"))
		}
	}

	// Agents carry literal env values only. A reference could hand the Agent
	// any Secret or ConfigMap in its namespace.
	for i, item := range agt.Spec.Env {
		if item.ValueFrom != nil {
			path := specPath.Child("env").Index(i).Child("valueFrom")
			allErrs = append(allErrs, field.Forbidden(path, "env values must be literal"))
		}
	}

	if agt.Name == agentzv1alpha1.AgentNameMCPConnection {
		allErrs = append(allErrs, field.Invalid(field.NewPath("metadata", "name"), agt.Name, "reserved agent name"))
	}

	sandboxPath := specPath.Child("sandboxRef")
	if strings.TrimSpace(agt.Spec.SandboxRef.Name) == "" {
		allErrs = append(allErrs, field.Required(sandboxPath.Child("name"), "field is required"))
	}
	if v.reader != nil && agt.Spec.SandboxRef.Name != "" {
		namespace, err := scope.SelectedNamespace(ctx, v.reader, agt.Namespace, scope.Selection{
			Scope: agt.Spec.SandboxRef.Scope,
			Kind:  agentzv1alpha1.OrganizationResourceKindSandbox,
			Name:  agt.Spec.SandboxRef.Name,
		})
		if err != nil {
			message := "scope cannot be resolved from the Agent namespace"
			return append(allErrs, field.Invalid(sandboxPath.Child("scope"), agt.Spec.SandboxRef.Scope, message))
		}
		sandbox := &agentzv1alpha1.Sandbox{}
		key := client.ObjectKey{Namespace: namespace, Name: agt.Spec.SandboxRef.Name}
		err = v.reader.Get(ctx, key, sandbox)
		switch {
		case apierrors.IsNotFound(err):
			allErrs = append(allErrs, field.NotFound(sandboxPath.Child("name"), agt.Spec.SandboxRef.Name))
		case err != nil:
			allErrs = append(allErrs, field.InternalError(sandboxPath.Child("name"), fmt.Errorf("get sandbox: %w", err)))
		case !sandbox.DeletionTimestamp.IsZero():
			allErrs = append(allErrs, field.Forbidden(sandboxPath.Child("name"), "referenced sandbox is terminating"))
		}
	}

	if utf8.RuneCountInString(agt.Spec.Instruction) > 32000 {
		message := "instruction must be at most 32000 characters"
		allErrs = append(allErrs, field.Invalid(specPath.Child("instruction"), agt.Spec.Instruction, message))
	}
	if v.reader != nil {
		allErrs = append(allErrs, skill.ValidateReferences(ctx, v.reader, agt.Namespace, agt.Spec.Skills)...)
	}
	return allErrs
}
