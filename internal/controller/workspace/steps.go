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

package workspace

import (
	"context"
	"fmt"
	"maps"

	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// argoWorkflowLabel marks every pod Argo runs for a Workflow.
const argoWorkflowLabel = "workflows.argoproj.io/workflow"

// The manager must hold every permission it grants the executor.
// +kubebuilder:rbac:groups=argoproj.io,resources=workflowtaskresults,verbs=create;patch
// +kubebuilder:rbac:groups="",resources=serviceaccounts;secrets,verbs=get;list;watch;create;update;patch

// reconcileStepExecutor provisions the identity Argo's executor containers
// use in step pods. Argo mounts its legacy token Secret into those containers
// only; it may report task results and nothing else.
func (r *Reconciler) reconcileStepExecutor(ctx context.Context, workspace *agentzv1alpha1.Workspace, labels map[string]string) error {
	name := agentzv1alpha1.StepExecutorServiceAccount
	reconcile := func(obj client.Object, name string, mutate func()) error {
		obj.SetName(name)
		obj.SetNamespace(workspace.Name)
		_, err := controllerutil.CreateOrPatch(ctx, r.Direct, obj, func() error {
			obj.SetLabels(maps.Clone(labels))
			mutate()
			return controllerutil.SetControllerReference(workspace, obj, r.Scheme)
		})
		if err != nil {
			return fmt.Errorf("reconcile step executor %T: %w", obj, err)
		}
		return nil
	}

	if err := reconcile(&corev1.ServiceAccount{}, name, func() {}); err != nil {
		return err
	}
	token := &corev1.Secret{}
	// Argo looks the Secret up by this name.
	err := reconcile(token, name+".service-account-token", func() {
		token.Type = corev1.SecretTypeServiceAccountToken
		metav1.SetMetaDataAnnotation(&token.ObjectMeta, corev1.ServiceAccountNameKey, name)
	})
	if err != nil {
		return err
	}
	role := &rbacv1.Role{}
	err = reconcile(role, name, func() {
		role.Rules = []rbacv1.PolicyRule{{
			APIGroups: []string{"argoproj.io"},
			Resources: []string{"workflowtaskresults"},
			Verbs:     []string{"create", "patch"},
		}}
	})
	if err != nil {
		return err
	}
	binding := &rbacv1.RoleBinding{}
	return reconcile(binding, name, func() {
		binding.RoleRef = rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "Role", Name: name}
		binding.Subjects = []rbacv1.Subject{{Kind: rbacv1.ServiceAccountKind, Name: name, Namespace: workspace.Name}}
	})
}
