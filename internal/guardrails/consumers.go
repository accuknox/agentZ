package guardrails

import (
	"context"
	"fmt"
	"slices"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/accuknox/agentz/internal/runtime/configuration"
	"github.com/accuknox/agentz/internal/scope"
	api "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// EachSandbox visits the live sandboxes in namespaces that belong to one
// organization.
func EachSandbox(ctx context.Context, reader client.Reader, organization string, namespaces []string, visit func(*api.Sandbox) error) error {
	for _, namespace := range namespaces {
		var sandboxes api.SandboxList
		if err := reader.List(ctx, &sandboxes, client.InNamespace(namespace)); err != nil {
			return err
		}
		for i := range sandboxes.Items {
			sandbox := &sandboxes.Items[i]
			if !configuration.Live(sandbox) {
				continue
			}
			owner, err := scope.Namespace(ctx, reader, namespace, api.ResourceScopeOrganisation)
			if apierrors.IsNotFound(err) || err == nil && owner != organization {
				break
			}
			if err != nil {
				return err
			}
			if err := visit(sandbox); err != nil {
				return err
			}
		}
	}
	return nil
}

// Uses reports whether an assignment made in namespace includes policy.
func Uses(assignment api.GuardrailAssignment, namespace, organization string, policy client.Object) bool {
	return slices.ContainsFunc(assignment.Policies, func(ref api.ResourceReference) bool {
		source := namespace
		if ref.Scope == api.ResourceScopeOrganisation {
			source = organization
		}
		return ref.Name == policy.GetName() && source == policy.GetNamespace()
	})
}

// ValidateConsumers rejects a change that would leave a sandbox in this cluster
// without a complete effective policy. A nil policy means the baseline changed.
func ValidateConsumers(ctx context.Context, reader client.Reader, tenant *api.Tenant, policy *api.GuardrailPolicy) error {
	reader = scope.Snapshot(reader)
	mandatory := policy == nil ||
		policy.Namespace == tenant.Name && slices.Contains(tenant.Spec.Guardrails.MandatoryPolicies, policy.Name)
	if mandatory {
		err := ValidateConfiguration(ctx, reader, tenant.Name, tenant.Spec.Guardrails, api.GuardrailAssignment{}, policy)
		if err != nil {
			return err
		}
	}
	namespaces := []string{tenant.Name}
	switch {
	case policy != nil && policy.Namespace != tenant.Name:
		namespaces = []string{policy.Namespace}
	default:
		var workspaces api.WorkspaceList
		if err := reader.List(ctx, &workspaces); err != nil {
			return err
		}
		for _, workspace := range workspaces.Items {
			if workspace.Spec.OrganizationID == tenant.Spec.OrganizationID {
				namespaces = append(namespaces, workspace.Name)
			}
		}
	}
	return EachSandbox(ctx, reader, tenant.Name, namespaces, func(sandbox *api.Sandbox) error {
		if !mandatory && !Uses(sandbox.Spec.Guardrails, sandbox.Namespace, tenant.Name, policy) {
			return nil
		}
		err := ValidateConfiguration(ctx, reader, sandbox.Namespace, tenant.Spec.Guardrails, sandbox.Spec.Guardrails, policy)
		if err != nil {
			return fmt.Errorf("sandbox %q: %w", sandbox.Name, err)
		}
		return nil
	})
}
