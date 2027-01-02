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

// Package gatewayrbac grants the gateway access inside one managed namespace.
package gatewayrbac

import (
	"context"
	"errors"
	"fmt"
	"maps"

	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	"github.com/accuknox/agentz/internal/controller/ctrlutil"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

const accessName = "gateway"

// Config identifies one namespace and the gateway ServiceAccount allowed to
// manage its API resources.
type Config struct {
	Namespace               string
	ServiceAccountName      string
	ServiceAccountNamespace string
	Labels                  map[string]string
	Owner                   metav1.OwnerReference
}

// The manager must hold every permission delegated by this Role because
// Kubernetes rejects RBAC privilege escalation during reconciliation.
// +kubebuilder:rbac:groups="",resources=persistentvolumeclaims,verbs=get;list;watch
// +kubebuilder:rbac:groups=coordination.k8s.io,resources=leases,verbs=create;get;update
// +kubebuilder:rbac:groups="",resources=secrets,verbs=get
// +kubebuilder:rbac:groups=agentz.accuknox.com,resources=agents;skills;sandboxes;inferencepools;inferenceproviders;guardrailconnections;guardrailpolicies;mcpconnections,verbs=create;delete;get;list;update;watch
// +kubebuilder:rbac:groups=agentz.accuknox.com,resources=stepruns;workflowruns,verbs=create;delete;get;list;watch
// +kubebuilder:rbac:groups=agentz.accuknox.com,resources=secrets,verbs=create;delete;get;list;patch;watch
// +kubebuilder:rbac:groups=agentz.accuknox.com,resources=agents/finalizers;workflows/finalizers;workflowschedules/finalizers,verbs=update
// +kubebuilder:rbac:groups=agentz.accuknox.com,resources=workflows;workflowschedules,verbs=create;delete;get;list;update
// +kubebuilder:rbac:groups=agentz.accuknox.com,resources=stepruns/status,verbs=patch
// +kubebuilder:rbac:groups=agentz.accuknox.com,resources=workflowruns/status,verbs=get;patch;update
// +kubebuilder:rbac:groups=argoproj.io,resources=workflows,verbs=create;get;list;patch
// +kubebuilder:rbac:groups=argoproj.io,resources=workflowtemplates,verbs=get
// +kubebuilder:rbac:groups="",resources=pods,verbs=get;list
// +kubebuilder:rbac:groups=kueue.x-k8s.io,resources=localqueues,verbs=get
// +kubebuilder:rbac:groups=visibility.kueue.x-k8s.io,resources=localqueues/pendingworkloads,verbs=get

// Reconcile converges the namespace-local gateway Role and RoleBinding.
func Reconcile(ctx context.Context, c client.Client, cfg Config) error {
	if cfg.ServiceAccountName == "" {
		return errors.New("gateway service account name is required")
	}
	if cfg.ServiceAccountNamespace == "" {
		return errors.New("gateway service account namespace is required")
	}

	role := &rbacv1.Role{
		ObjectMeta: metav1.ObjectMeta{Name: accessName, Namespace: cfg.Namespace},
	}
	_, err := controllerutil.CreateOrPatch(ctx, c, role, func() error {
		role.Labels = maps.Clone(cfg.Labels)
		role.OwnerReferences = []metav1.OwnerReference{cfg.Owner}
		role.Rules = rules()
		return nil
	})
	if err != nil {
		return fmt.Errorf("reconcile gateway role: %w", err)
	}

	binding := &rbacv1.RoleBinding{
		ObjectMeta: metav1.ObjectMeta{Name: accessName, Namespace: cfg.Namespace},
	}
	_, err = controllerutil.CreateOrPatch(ctx, c, binding, func() error {
		binding.Labels = maps.Clone(cfg.Labels)
		binding.OwnerReferences = []metav1.OwnerReference{cfg.Owner}
		ctrlutil.BindRole(binding, accessName, cfg.ServiceAccountName, cfg.ServiceAccountNamespace)
		return nil
	})
	if err != nil {
		return fmt.Errorf("reconcile gateway role binding: %w", err)
	}
	return nil
}

func rules() []rbacv1.PolicyRule {
	group := agentzv1alpha1.SchemeGroupVersion.Group
	return []rbacv1.PolicyRule{
		{
			APIGroups: []string{"gateway.networking.k8s.io"},
			Resources: []string{"gateways", "httproutes"},
			Verbs:     []string{"get", "list", "create", "update", "patch", "delete"},
		},
		{
			APIGroups: []string{"agentgateway.dev"},
			Resources: []string{"agentgatewaybackends", "agentgatewaypolicies", "agentgatewayparameters"},
			Verbs:     []string{"get", "list", "create", "update", "patch", "delete"},
		},
		{
			APIGroups: []string{"cilium.io"},
			Resources: []string{"ciliumnetworkpolicies"},
			Verbs:     []string{"get", "list", "create", "update", "patch", "delete"},
		},
		{
			APIGroups: []string{"external-secrets.io"},
			Resources: []string{"externalsecrets"},
			Verbs:     []string{"get", "list", "create", "update", "patch", "delete"},
		},
		// The gateway reads Agents' own browser and OpenCode credentials.
		{
			APIGroups: []string{""},
			Resources: []string{"secrets"},
			Verbs:     []string{"get"},
		},
		{
			APIGroups: []string{""},
			Resources: []string{"persistentvolumeclaims"},
			Verbs:     []string{"get", "list", "watch"},
		},
		// Agent activity and per-conversation prompt admission.
		{
			APIGroups: []string{"coordination.k8s.io"},
			Resources: []string{"leases"},
			Verbs:     []string{"create", "get", "update"},
		},
		{
			APIGroups: []string{group},
			Resources: []string{
				"agents",
				"skills",
				"sandboxes",
				"inferencepools",
				"inferenceproviders",
				"guardrailconnections",
				"guardrailpolicies",
				"mcpconnections",
			},
			Verbs: []string{"create", "delete", "get", "list", "update", "watch"},
		},
		{
			APIGroups: []string{group},
			Resources: []string{"stepruns", "workflowruns"},
			Verbs:     []string{"create", "delete", "get", "list", "watch"},
		},
		// Patch replaces the value of a website login.
		{
			APIGroups: []string{group},
			Resources: []string{"secrets"},
			Verbs:     []string{"create", "delete", "get", "list", "patch", "watch"},
		},
		{
			APIGroups: []string{group},
			Resources: []string{"stepruns/status"},
			Verbs:     []string{"patch"},
		},
		// Orchestration: compile, cancel and derive the status of step
		// batches, and authorize step pods' file transfers. The gateway's
		// ClusterRole lists and watches step batches and pods.
		{
			APIGroups: []string{"argoproj.io"},
			Resources: []string{"workflows"},
			Verbs:     []string{"create", "get", "list", "patch"},
		},
		{
			APIGroups: []string{"argoproj.io"},
			Resources: []string{"workflowtemplates"},
			Verbs:     []string{"get"},
		},
		{
			APIGroups: []string{""},
			Resources: []string{"pods"},
			Verbs:     []string{"get", "list"},
		},
		{
			APIGroups: []string{"kueue.x-k8s.io"},
			Resources: []string{"localqueues"},
			Verbs:     []string{"get"},
		},
		{
			APIGroups: []string{"visibility.kueue.x-k8s.io"},
			Resources: []string{"localqueues/pendingworkloads"},
			Verbs:     []string{"get"},
		},
		{
			APIGroups: []string{group},
			Resources: []string{"agents/finalizers", "workflows/finalizers", "workflowschedules/finalizers"},
			Verbs:     []string{"update"},
		},
		{
			APIGroups: []string{group},
			Resources: []string{"workflows", "workflowschedules"},
			Verbs:     []string{"create", "delete", "get", "list", "update"},
		},
		{
			APIGroups: []string{group},
			Resources: []string{"workflowruns/status"},
			Verbs:     []string{"get", "patch", "update"},
		},
	}
}
