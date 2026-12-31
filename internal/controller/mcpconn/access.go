package mcpconn

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	gwv1 "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/accuknox/agentz/internal/controller/ctrlutil"
	"github.com/accuknox/agentz/internal/mcp"
	resourcescope "github.com/accuknox/agentz/internal/scope"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

func (r *ExtAuthRuntimeReconciler) reconcileExtAuthAccess(ctx context.Context, scope extAuthScope) error {
	if err := r.reconcileExtAuthServiceAccount(ctx, scope); err != nil {
		return err
	}
	if err := r.reconcileExtAuthRole(ctx, scope); err != nil {
		return err
	}
	if err := r.reconcileExtAuthRoleBinding(ctx, scope); err != nil {
		return err
	}
	if err := r.reconcileExtAuthScopeReader(ctx, scope); err != nil {
		return err
	}
	return r.reconcileExtAuthWorkspaceAccess(ctx, scope)
}

func (r *ExtAuthRuntimeReconciler) workspaceAccess(ctx context.Context, ns *corev1.Namespace) ([]workspaceAccess, error) {
	if ns.Labels[agentzv1alpha1.WorkspaceNameLabel] != "" {
		return nil, nil
	}
	organizationID := ns.Annotations[agentzv1alpha1.TenantOrganizationIDAnnotation]
	if organizationID == "" {
		return nil, errors.New("tenant namespace has no organization identity")
	}
	providers := &agentzv1alpha1.InferenceProviderList{}
	if err := r.List(ctx, providers, client.InNamespace(ns.Name)); err != nil {
		return nil, fmt.Errorf("list organization inference providers: %w", err)
	}
	subscriptions := make(map[string]struct{}, len(providers.Items))
	for i := range providers.Items {
		provider := &providers.Items[i]
		if provider.Spec.Kind == agentzv1alpha1.InferenceProviderKindOpenAICodex {
			subscriptions[provider.Name] = struct{}{}
		}
	}
	workspaces := &agentzv1alpha1.WorkspaceList{}
	if err := r.List(ctx, workspaces); err != nil {
		return nil, fmt.Errorf("list organization workspaces: %w", err)
	}

	access := make([]workspaceAccess, 0, len(workspaces.Items))
	for i := range workspaces.Items {
		workspace := &workspaces.Items[i]
		if workspace.Spec.OrganizationID != organizationID {
			continue
		}
		expected := agentzv1alpha1.ScopeNamespace(agentzv1alpha1.ResourceScopeWorkspace, workspace.Spec.WorkspaceID)
		if workspace.Name != expected {
			continue
		}
		selected := workspace.Spec.SelectedOrganizationResources
		inferenceAccess := slices.ContainsFunc(selected.InferenceProviders, func(name string) bool {
			_, ok := subscriptions[name]
			return ok
		})
		access = append(access, workspaceAccess{
			name:      workspace.Name,
			namespace: expected,
			mcp:       len(selected.MCPConnections) > 0,
			inference: inferenceAccess,
			owner:     *metav1.NewControllerRef(workspace, agentzv1alpha1.SchemeGroupVersion.WithKind("Workspace")),
		})
	}
	slices.SortFunc(access, func(a, b workspaceAccess) int {
		return strings.Compare(a.namespace, b.namespace)
	})
	return access, nil
}

func (r *ExtAuthRuntimeReconciler) reconcileExtAuthServiceAccount(ctx context.Context, scope extAuthScope) error {
	account := &corev1.ServiceAccount{
		ObjectMeta: metav1.ObjectMeta{Name: mcp.ExtAuthServiceName, Namespace: scope.namespace},
	}
	return r.apply(ctx, account, scope.labels, scope.ownerRefs, func() {})
}

func (r *ExtAuthRuntimeReconciler) reconcileExtAuthRole(ctx context.Context, scope extAuthScope) error {
	role := &rbacv1.Role{
		ObjectMeta: metav1.ObjectMeta{Name: mcp.ExtAuthServiceName, Namespace: scope.namespace},
	}
	return r.apply(ctx, role, scope.labels, scope.ownerRefs, func() {
		role.Rules = []rbacv1.PolicyRule{
			{
				APIGroups: []string{agentzv1alpha1.SchemeGroupVersion.Group},
				Resources: []string{
					"sandboxes",
					"inferenceproviders",
					"inferencepools",
					"guardrailpolicies",
					"guardrailconnections",
					"mcpconnections",
				},
				Verbs: []string{"get", "list", "watch"},
			},
			{
				APIGroups: []string{agentzv1alpha1.SchemeGroupVersion.Group},
				Resources: []string{"mcpconnections/status", "inferenceproviders/status"},
				Verbs:     []string{"get", "update", "patch"},
			},
		}
	})
}

func (r *ExtAuthRuntimeReconciler) reconcileExtAuthScopeReader(ctx context.Context, scope extAuthScope) error {
	ns, workspaces := scope.namespace, scope.workspaces
	labels, ownerRefs := scope.labels, scope.ownerRefs
	name := mcp.ExtAuthOpenBaoName(ns) + "-scope-reader"
	organizationNamespace, err := resourcescope.Namespace(ctx, r.Client, ns, agentzv1alpha1.ResourceScopeOrganisation)
	if err != nil {
		return err
	}
	guardrailMeta := metav1.ObjectMeta{Name: name + "-guardrails", Namespace: organizationNamespace}
	guardrailRole := &rbacv1.Role{ObjectMeta: guardrailMeta}
	err = r.apply(ctx, guardrailRole, labels, ownerRefs, func() {
		guardrailRole.Rules = []rbacv1.PolicyRule{{
			APIGroups: []string{agentzv1alpha1.SchemeGroupVersion.Group},
			Resources: []string{"guardrailpolicies", "guardrailconnections"},
			Verbs:     []string{"get"},
		}}
	})
	if err != nil {
		return err
	}
	guardrailBinding := &rbacv1.RoleBinding{ObjectMeta: guardrailMeta}
	err = r.apply(ctx, guardrailBinding, labels, ownerRefs, func() {
		ctrlutil.BindRole(guardrailBinding, guardrailMeta.Name, mcp.ExtAuthServiceName, ns)
	})
	if err != nil {
		return err
	}

	namespaces := []string{ns}
	workspaceNames := make([]string, 0, len(workspaces))
	if ns != organizationNamespace {
		namespaces = append(namespaces, organizationNamespace)
		workspaceNames = append(workspaceNames, ns)
	}
	for _, workspace := range workspaces {
		if !workspace.mcp && !workspace.inference {
			continue
		}
		namespaces = append(namespaces, workspace.namespace)
		workspaceNames = append(workspaceNames, workspace.name)
	}
	role := &rbacv1.ClusterRole{ObjectMeta: metav1.ObjectMeta{Name: name}}
	err = r.apply(ctx, role, labels, ownerRefs, func() {
		role.Rules = []rbacv1.PolicyRule{
			{
				APIGroups:     []string{agentzv1alpha1.SchemeGroupVersion.Group},
				Resources:     []string{"tenants"},
				ResourceNames: []string{organizationNamespace},
				Verbs:         []string{"get", "list", "watch"},
			},
			{
				APIGroups:     []string{""},
				Resources:     []string{"namespaces"},
				ResourceNames: namespaces,
				Verbs:         []string{"get", "list", "watch"},
			},
		}
		if len(workspaceNames) > 0 {
			role.Rules = append(role.Rules, rbacv1.PolicyRule{
				APIGroups:     []string{agentzv1alpha1.SchemeGroupVersion.Group},
				Resources:     []string{"workspaces"},
				ResourceNames: workspaceNames,
				Verbs:         []string{"get", "list", "watch"},
			})
		}
	})
	if err != nil {
		return err
	}

	binding := &rbacv1.ClusterRoleBinding{ObjectMeta: metav1.ObjectMeta{Name: name}}
	return r.apply(ctx, binding, labels, ownerRefs, func() {
		binding.RoleRef = rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: name}
		binding.Subjects = []rbacv1.Subject{{
			Kind:      rbacv1.ServiceAccountKind,
			Name:      mcp.ExtAuthServiceName,
			Namespace: ns,
		}}
	})
}

func (r *ExtAuthRuntimeReconciler) reconcileExtAuthWorkspaceAccess(ctx context.Context, scope extAuthScope) error {
	org, workspaces, labels := scope.namespace, scope.workspaces, scope.labels
	name := mcp.ExtAuthOpenBaoName(org)
	for _, workspace := range workspaces {
		grant := &gwv1.ReferenceGrant{
			ObjectMeta: metav1.ObjectMeta{
				Name:      mcp.ExtAuthServiceName + "-" + workspace.name,
				Namespace: org,
			},
		}
		owners := []metav1.OwnerReference{workspace.owner}
		var err error
		switch {
		case workspace.mcp || workspace.inference:
			err = r.apply(ctx, grant, labels, owners, func() {
				service := gwv1.ObjectName(mcp.ExtAuthServiceName)
				grant.Spec = gwv1.ReferenceGrantSpec{
					From: []gwv1.ReferenceGrantFrom{{
						Group:     "agentgateway.dev",
						Kind:      "AgentgatewayPolicy",
						Namespace: gwv1.Namespace(workspace.namespace),
					}},
					To: []gwv1.ReferenceGrantTo{{Kind: "Service", Name: &service}},
				}
			})
		default:
			err = ctrlutil.Delete(ctx, r.Client, grant)
		}
		if err != nil {
			return err
		}

		role := &rbacv1.Role{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: workspace.namespace},
		}
		binding := &rbacv1.RoleBinding{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: workspace.namespace},
		}
		if !workspace.mcp && !workspace.inference {
			if err := ctrlutil.Delete(ctx, r.Client, binding, role); err != nil {
				return err
			}
			continue
		}
		err = r.apply(ctx, role, labels, owners, func() {
			resources := []string{"sandboxes"}
			if workspace.inference {
				resources = append(resources, "inferencepools")
			}
			role.Rules = []rbacv1.PolicyRule{{
				APIGroups: []string{agentzv1alpha1.SchemeGroupVersion.Group},
				Resources: resources,
				Verbs:     []string{"get"},
			}}
		})
		if err != nil {
			return err
		}
		err = r.apply(ctx, binding, labels, owners, func() {
			ctrlutil.BindRole(binding, name, mcp.ExtAuthServiceName, org)
		})
		if err != nil {
			return err
		}
	}
	return nil
}

func (r *ExtAuthRuntimeReconciler) reconcileExtAuthRoleBinding(ctx context.Context, scope extAuthScope) error {
	binding := &rbacv1.RoleBinding{
		ObjectMeta: metav1.ObjectMeta{Name: mcp.ExtAuthServiceName, Namespace: scope.namespace},
	}
	return r.apply(ctx, binding, scope.labels, scope.ownerRefs, func() {
		ctrlutil.BindRole(binding, mcp.ExtAuthServiceName, mcp.ExtAuthServiceName, scope.namespace)
	})
}
