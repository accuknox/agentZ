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

// Package ctrlutil provides shared Kubernetes reconciliation helpers.
package ctrlutil

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"time"

	agw "github.com/agentgateway/agentgateway/controller/api/v1alpha1/agentgateway"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	gwv1 "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/accuknox/agentz/internal/inference"
	"github.com/accuknox/agentz/internal/mcp"
	"github.com/accuknox/agentz/internal/runtime/configuration"
	"github.com/accuknox/agentz/internal/scope"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// ErrNamespaceConflict indicates a namespace owned by a different scope.
var ErrNamespaceConflict = errors.New("namespace identity conflicts")

// ReconcileNamespace checks the entire identity before changing an existing namespace.
func ReconcileNamespace(ctx context.Context, c client.Client, scheme *runtime.Scheme, owner client.Object, labels, annotations map[string]string) error {
	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: owner.GetName()}}
	_, err := controllerutil.CreateOrPatch(ctx, c, ns, func() error {
		if ns.UID != "" {
			for key, value := range labels {
				if ns.Labels[key] != value {
					return ErrNamespaceConflict
				}
			}
			for key, value := range annotations {
				if ns.Annotations[key] != value {
					return ErrNamespaceConflict
				}
			}
			for _, ref := range ns.OwnerReferences {
				if ref.Controller != nil && *ref.Controller && ref.UID != owner.GetUID() {
					return ErrNamespaceConflict
				}
			}
		}
		if ns.Labels == nil {
			ns.Labels = make(map[string]string, len(labels))
		}
		maps.Copy(ns.Labels, labels)
		if ns.Annotations == nil {
			ns.Annotations = make(map[string]string, len(annotations)+1)
		}
		maps.Copy(ns.Annotations, annotations)
		ns.Annotations[agentzv1alpha1.KubeArmorVisibilityAnnotation] = "process"
		if err := controllerutil.SetControllerReference(owner, ns, scheme); err != nil {
			return fmt.Errorf("%w: controller owner", ErrNamespaceConflict)
		}
		return nil
	})
	return err
}

// AddFinalizer patches finalizer onto obj unless obj already has it.
func AddFinalizer(ctx context.Context, c client.Writer, obj client.Object, finalizer string) error {
	if controllerutil.ContainsFinalizer(obj, finalizer) {
		return nil
	}
	patch := client.MergeFrom(obj.DeepCopyObject().(client.Object))
	controllerutil.AddFinalizer(obj, finalizer)
	if err := c.Patch(ctx, obj, patch); err != nil {
		return fmt.Errorf("add finalizer %s: %w", finalizer, err)
	}
	return nil
}

// RemoveFinalizer patches finalizer off obj if obj has it.
func RemoveFinalizer(ctx context.Context, c client.Writer, obj client.Object, finalizer string) error {
	if !controllerutil.ContainsFinalizer(obj, finalizer) {
		return nil
	}
	patch := client.MergeFrom(obj.DeepCopyObject().(client.Object))
	controllerutil.RemoveFinalizer(obj, finalizer)
	if err := c.Patch(ctx, obj, patch); client.IgnoreNotFound(err) != nil {
		return fmt.Errorf("remove finalizer %s: %w", finalizer, err)
	}
	return nil
}

// CollectStage deletes a staged obj once no write can still be waiting for it.
// Activation competes on resourceVersion, so a live object is never deleted.
func CollectStage(ctx context.Context, c client.Writer, obj client.Object) (reconcile.Result, error) {
	if wait := time.Until(obj.GetCreationTimestamp().Add(10 * time.Minute)); wait > 0 {
		return reconcile.Result{RequeueAfter: wait}, nil
	}
	return reconcile.Result{}, configuration.Delete(ctx, c, obj)
}

// RestrictedContainer never runs a container as root, lets it escalate
// privilege or leaves it a capability. uid and gid, when set, pin its user and
// group.
func RestrictedContainer(readOnlyRootFilesystem *bool, uid, gid *int64) *corev1.SecurityContext {
	return &corev1.SecurityContext{
		RunAsNonRoot:             new(true),
		RunAsUser:                uid,
		RunAsGroup:               gid,
		ReadOnlyRootFilesystem:   readOnlyRootFilesystem,
		AllowPrivilegeEscalation: new(false),
		Capabilities:             &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}},
	}
}

// ProviderSandboxes lists the Sandboxes with a model from provider.
func ProviderSandboxes(ctx context.Context, c client.Reader, provider *agentzv1alpha1.InferenceProvider) ([]agentzv1alpha1.Sandbox, error) {
	var resolutionErr error
	c = scope.Snapshot(c)
	matches, err := sandboxesWith(ctx, c, inference.SandboxByProviderIndex, provider.Name, func(sandbox *agentzv1alpha1.Sandbox) bool {
		return slices.ContainsFunc(sandbox.Spec.Inference.Models, func(model agentzv1alpha1.InferenceModelRef) bool {
			if model.Provider != provider.Name {
				return false
			}
			ns, err := scope.SelectedNamespace(ctx, c, sandbox.Namespace, scope.Selection{
				Scope: model.Scope,
				Kind:  agentzv1alpha1.OrganizationResourceKindInferenceProvider,
				Name:  model.Provider,
			})
			unselected := errors.Is(err, scope.ErrNotSelected) || errors.Is(err, scope.ErrInvalidScope)
			if err != nil && !unselected {
				resolutionErr = err
			}
			return err == nil && ns == provider.Namespace
		})
	})
	return matches, errors.Join(err, resolutionErr)
}

// PoolSandboxes lists the Sandboxes with pool as a model.
func PoolSandboxes(ctx context.Context, c client.Reader, pool *agentzv1alpha1.InferencePool) ([]agentzv1alpha1.Sandbox, error) {
	return sandboxesWith(ctx, c, inference.SandboxByPoolIndex, pool.Name, func(sandbox *agentzv1alpha1.Sandbox) bool {
		return slices.ContainsFunc(sandbox.Spec.Inference.Models, func(model agentzv1alpha1.InferenceModelRef) bool {
			if model.Provider != agentzv1alpha1.InferencePoolProvider || model.Model != pool.Name {
				return false
			}
			return model.Scope == agentzv1alpha1.ResourceScopeWorkspace && sandbox.Namespace == pool.Namespace
		})
	})
}

// MCPConnectionSandboxes lists the Sandboxes that use the MCPConnection
// named by connection.
func MCPConnectionSandboxes(ctx context.Context, c client.Reader, connection types.NamespacedName) ([]agentzv1alpha1.Sandbox, error) {
	return sandboxesWith(ctx, c, mcp.SandboxByMCPConnectionIndex, connection.Name, func(sandbox *agentzv1alpha1.Sandbox) bool {
		return slices.ContainsFunc(sandbox.Spec.MCPConnectionRefs, func(ref agentzv1alpha1.MCPConnectionRef) bool {
			if ref.Name != connection.Name {
				return false
			}
			ns, err := scope.SelectedNamespace(ctx, c, sandbox.Namespace, scope.Selection{
				Scope: ref.Scope,
				Kind:  agentzv1alpha1.OrganizationResourceKindMCPConnection,
				Name:  ref.Name,
			})
			return err == nil && ns == connection.Namespace
		})
	})
}

// sandboxesWith lists the Sandboxes index maps to name, keeping the ones
// uses accepts. The index is cluster-wide while names are only unique within
// a namespace, so uses resolves each reference's scope.
func sandboxesWith(ctx context.Context, c client.Reader, index, name string, uses func(*agentzv1alpha1.Sandbox) bool) ([]agentzv1alpha1.Sandbox, error) {
	sandboxes := &agentzv1alpha1.SandboxList{}
	if err := c.List(ctx, sandboxes, client.MatchingFields{index: name}); err != nil {
		return nil, err
	}
	return slices.DeleteFunc(sandboxes.Items, func(sandbox agentzv1alpha1.Sandbox) bool {
		return configuration.Staged(&sandbox) || !uses(&sandbox)
	}), nil
}

// BindRole grants the Role named role to the ServiceAccount account in
// namespace.
func BindRole(binding *rbacv1.RoleBinding, role, account, namespace string) {
	binding.RoleRef = rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "Role", Name: role}
	binding.Subjects = []rbacv1.Subject{{Kind: rbacv1.ServiceAccountKind, Name: account, Namespace: namespace}}
}

// Delete deletes objs in order, skipping the ones already gone.
func Delete(ctx context.Context, c client.Writer, objs ...client.Object) error {
	for _, obj := range objs {
		if err := c.Delete(ctx, obj); client.IgnoreNotFound(err) != nil {
			return fmt.Errorf("delete %T %s: %w", obj, obj.GetName(), err)
		}
	}
	return nil
}

// PatchStatus updates the status field of obj only when it changed.
func PatchStatus[T any](ctx context.Context, c client.StatusClient, obj client.Object, current, desired *T) error {
	if reflect.DeepEqual(*current, *desired) {
		return nil
	}
	patch := client.MergeFrom(obj.DeepCopyObject().(client.Object))
	*current = *desired
	return c.Status().Patch(ctx, obj, patch)
}

// Condition binds a controller observation to the reconciled spec.
func Condition(generation int64, kind string, status metav1.ConditionStatus, reason, message string) metav1.Condition {
	return metav1.Condition{
		ObservedGeneration: generation,
		Type:               kind,
		Status:             status,
		Reason:             reason,
		Message:            message,
	}
}

// SetGatewayEnv keeps the existing order. Sandbox and delegation reconcile
// different variables on the same proxy, and reordering them rolls its pods.
func SetGatewayEnv(parameters *agw.AgentgatewayParameters, variable corev1.EnvVar) {
	env := parameters.Spec.Env
	matches := func(v corev1.EnvVar) bool { return v.Name == variable.Name }
	i := slices.IndexFunc(env, matches)
	if i < 0 {
		parameters.Spec.Env = append(env, variable)
		return
	}
	env[i] = variable
	tail := slices.DeleteFunc(env[i+1:], matches)
	parameters.Spec.Env = env[:i+1+len(tail)]
}

// GatewayTarget selects a local gateway, optionally restricted to one listener port.
func GatewayTarget(name string, port *int32) []agw.LocalPolicyTargetReferenceWithSectionName {
	return []agw.LocalPolicyTargetReferenceWithSectionName{{
		LocalPolicyTargetReference: agw.LocalPolicyTargetReference{
			Group: gwv1.GroupName,
			Kind:  "Gateway",
			Name:  gwv1.ObjectName(name),
		},
		Port: port,
	}}
}

// CredentialProxy runs a trusted controller container with access to the
// service account used for OpenBao authentication. Callers fail closed while
// it is unreachable, so a stopping pod keeps serving until Services stop
// routing to it, then drains within its 15 second shutdown.
func CredentialProxy(account string, labels, selector map[string]string, replicas int32, placement agentzv1alpha1.Placement, container corev1.Container) appsv1.DeploymentSpec {
	container.SecurityContext = RestrictedContainer(new(true), nil, nil)
	container.Lifecycle = &corev1.Lifecycle{
		PreStop: &corev1.LifecycleHandler{Sleep: &corev1.SleepAction{Seconds: 5}},
	}
	zero := intstr.FromInt32(0)
	one := intstr.FromInt32(1)
	return appsv1.DeploymentSpec{
		Replicas: &replicas,
		Selector: &metav1.LabelSelector{MatchLabels: maps.Clone(selector)},
		Strategy: appsv1.DeploymentStrategy{
			Type: appsv1.RollingUpdateDeploymentStrategyType,
			RollingUpdate: &appsv1.RollingUpdateDeployment{
				MaxUnavailable: &zero,
				MaxSurge:       &one,
			},
		},
		Template: corev1.PodTemplateSpec{
			ObjectMeta: metav1.ObjectMeta{Labels: maps.Clone(labels)},
			Spec: corev1.PodSpec{
				ServiceAccountName:            account,
				AutomountServiceAccountToken:  new(true),
				TerminationGracePeriodSeconds: new(int64(25)),
				NodeSelector:                  placement.NodeSelector,
				Tolerations:                   placement.Tolerations,
				SecurityContext: &corev1.PodSecurityContext{
					RunAsNonRoot:   new(true),
					SeccompProfile: &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault},
				},
				Containers: []corev1.Container{container},
			},
		},
	}
}
