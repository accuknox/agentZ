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

package mcpconn

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"reflect"
	"slices"

	agentgatewayv1alpha1 "github.com/agentgateway/agentgateway/controller/api/v1alpha1/agentgateway"
	baoapi "github.com/openbao/openbao/api/v2"
	appsv1 "k8s.io/api/apps/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/util/retry"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	gwv1 "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/accuknox/agentz/internal/controller/ctrlutil"
	"github.com/accuknox/agentz/internal/mcp"
	"github.com/accuknox/agentz/internal/scope"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

const (
	conditionAccepted        = mcp.ConditionAccepted
	conditionReady           = mcp.ConditionReady
	conditionDegraded        = mcp.ConditionDegraded
	reasonAccepted           = mcp.ReasonAccepted
	reasonReady              = mcp.ReasonReady
	reasonDegraded           = mcp.ReasonReconcileFailed
	connectionNameLabel      = "agentz.accuknox.com/mcp-connection"
	connectionNamespaceLabel = "agentz.accuknox.com/mcp-connection-namespace"
)

// MCPConnectionReconciler reconciles one MCPConnection object.
type MCPConnectionReconciler struct {
	client.Client
	Bao                    *baoapi.Client
	Scheme                 *runtime.Scheme
	OpenBaoSecretMountPath string
}

// +kubebuilder:rbac:groups=agentz.accuknox.com,resources=mcpconnections,verbs=get;list;watch;patch
// +kubebuilder:rbac:groups=agentz.accuknox.com,resources=mcpconnections/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=agentz.accuknox.com,resources=mcpconnections/finalizers,verbs=update
// +kubebuilder:rbac:groups=agentz.accuknox.com,resources=sandboxes,verbs=get;list;watch
// +kubebuilder:rbac:groups=agentz.accuknox.com,resources=workspaces,verbs=get;list;watch
// +kubebuilder:rbac:groups="",resources=pods;serviceaccounts;services,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=apps,resources=deployments,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=rbac.authorization.k8s.io,resources=roles;rolebindings,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=cilium.io,resources=ciliumnetworkpolicies,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=agentgateway.dev,resources=agentgatewaypolicies,verbs=get;list;watch;create;update;patch;delete

// Reconcile moves MCP runtime resources toward the declared connection state.
func (r *MCPConnectionReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	conn := &agentzv1alpha1.MCPConnection{}
	if err := r.Get(ctx, req.NamespacedName, conn); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}

	if !conn.DeletionTimestamp.IsZero() {
		if err := r.deleteRuntime(ctx, conn); err != nil {
			return ctrl.Result{}, err
		}
		return ctrl.Result{}, ctrlutil.RemoveFinalizer(ctx, r.Client, conn, mcp.MCPConnectionFinalizer)
	}
	if err := ctrlutil.AddFinalizer(ctx, r.Client, conn, mcp.MCPConnectionFinalizer); err != nil {
		return ctrl.Result{}, err
	}

	refs, err := ctrlutil.MCPConnectionSandboxes(ctx, r.Client, client.ObjectKeyFromObject(conn))
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("list referencing sandboxes: %w", err)
	}

	ready, err := r.extAuthReady(ctx, conn.Namespace)
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("read ext auth runtime status: %w", err)
	}
	extAuth := &extAuthStatus{
		serviceRef:    mcp.ManagedRef(conn.Namespace, mcp.ExtAuthServiceName),
		deploymentRef: mcp.ManagedRef(conn.Namespace, mcp.ExtAuthServiceName),
		ready:         ready,
	}

	if len(refs) == 0 {
		err = r.pruneAuthPolicies(ctx, conn, nil)
		if err != nil {
			return ctrl.Result{}, err
		}
		err = r.updateStatus(ctx, mcpConnectionStatusUpdate{
			connection: conn,
			state:      agentzv1alpha1.MCPConnectionStateAccepted,
			extAuth:    extAuth,
		})
		if err != nil {
			return ctrl.Result{}, fmt.Errorf("update accepted status: %w", err)
		}
		return ctrl.Result{}, nil
	}

	requiresExtAuth := conn.Spec.Auth != nil
	if requiresExtAuth && !extAuth.ready {
		err = errors.New("ext auth runtime is not ready")
		statusErr := r.updateStatus(ctx, mcpConnectionStatusUpdate{
			connection:  conn,
			state:       agentzv1alpha1.MCPConnectionStateDegraded,
			extAuth:     extAuth,
			requireAuth: requiresExtAuth,
			err:         err,
		})
		if statusErr != nil {
			return ctrl.Result{}, fmt.Errorf("update degraded status: %w", statusErr)
		}
		return ctrl.Result{}, err
	}

	policy, err := r.reconcileConnectionPolicies(ctx, conn, refs)
	if err != nil {
		statusErr := r.updateStatus(ctx, mcpConnectionStatusUpdate{
			connection:  conn,
			state:       agentzv1alpha1.MCPConnectionStateDegraded,
			extAuth:     extAuth,
			requireAuth: requiresExtAuth,
			err:         err,
		})
		if statusErr != nil {
			return ctrl.Result{}, fmt.Errorf("update degraded status: %w", statusErr)
		}
		return ctrl.Result{}, fmt.Errorf("reconcile connection policies: %w", err)
	}

	err = r.updateStatus(ctx, mcpConnectionStatusUpdate{
		connection:  conn,
		state:       agentzv1alpha1.MCPConnectionStateReady,
		authRef:     policy,
		extAuth:     extAuth,
		requireAuth: requiresExtAuth,
	})
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("update ready status: %w", err)
	}
	return ctrl.Result{}, nil
}

// SetupWithManager sets up the controller with the Manager.
func (r *MCPConnectionReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&agentzv1alpha1.MCPConnection{}).
		Watches(&agentzv1alpha1.Sandbox{}, handler.EnqueueRequestsFromMapFunc(r.mcpConnectionsForSandbox)).
		Watches(&appsv1.Deployment{}, handler.EnqueueRequestsFromMapFunc(r.mcpConnectionsForExtAuth)).
		Named("mcpconnection").
		Complete(r)
}

func (r *MCPConnectionReconciler) mcpConnectionsForExtAuth(ctx context.Context, obj client.Object) []reconcile.Request {
	if obj.GetName() != mcp.ExtAuthServiceName {
		return nil
	}
	connections := &agentzv1alpha1.MCPConnectionList{}
	if err := r.List(ctx, connections, client.InNamespace(obj.GetNamespace())); err != nil {
		slog.ErrorContext(ctx, "list MCP connections for ext auth deployment", slog.Any("err", err))
		return nil
	}
	requests := make([]reconcile.Request, 0, len(connections.Items))
	for i := range connections.Items {
		key := client.ObjectKeyFromObject(&connections.Items[i])
		requests = append(requests, reconcile.Request{NamespacedName: key})
	}
	return requests
}

func (r *MCPConnectionReconciler) mcpConnectionsForSandbox(ctx context.Context, obj client.Object) []reconcile.Request {
	sandbox := obj.(*agentzv1alpha1.Sandbox)
	requests := make([]reconcile.Request, 0, len(sandbox.Spec.MCPConnectionRefs))
	for _, ref := range sandbox.Spec.MCPConnectionRefs {
		namespace, err := scope.SelectedNamespace(ctx, r.Client, sandbox.Namespace, scope.Selection{
			Scope: ref.Scope,
			Kind:  agentzv1alpha1.OrganizationResourceKindMCPConnection,
			Name:  ref.Name,
		})
		if err != nil {
			continue
		}
		requests = append(requests, reconcile.Request{
			NamespacedName: types.NamespacedName{Namespace: namespace, Name: ref.Name},
		})
	}
	return requests
}

func (r *MCPConnectionReconciler) reconcileConnectionPolicies(ctx context.Context, conn *agentzv1alpha1.MCPConnection, refs []agentzv1alpha1.Sandbox) (*agentzv1alpha1.MCPConnectionManagedResourceRef, error) {
	if conn.Spec.Auth == nil && len(conn.Spec.Endpoint.Headers) == 0 {
		return nil, r.pruneAuthPolicies(ctx, conn, nil)
	}

	var managedRef *agentzv1alpha1.MCPConnectionManagedResourceRef
	desiredPolicies := make(map[client.ObjectKey]struct{}, len(refs))
	for _, sandbox := range refs {
		name := mcp.SandboxAuthPolicyName(sandbox.Name, conn.Name)
		obj := &agentgatewayv1alpha1.AgentgatewayPolicy{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: sandbox.Namespace},
		}
		var transformation *agentgatewayv1alpha1.Transformation
		if len(conn.Spec.Endpoint.Headers) > 0 {
			names := slices.Collect(maps.Keys(conn.Spec.Endpoint.Headers))
			slices.Sort(names)
			setHeaders := make([]agentgatewayv1alpha1.HeaderTransformation, 0, len(names))
			for _, headerName := range names {
				value := fmt.Sprintf("%q", conn.Spec.Endpoint.Headers[headerName])
				setHeaders = append(setHeaders, agentgatewayv1alpha1.HeaderTransformation{
					Name:  agentgatewayv1alpha1.HeaderName(headerName),
					Value: agentgatewayv1alpha1.CELExpression(value),
				})
			}
			transformation = &agentgatewayv1alpha1.Transformation{
				Request: &agentgatewayv1alpha1.Transform{Set: setHeaders},
			}
		}

		var extAuth *agentgatewayv1alpha1.ExtAuth
		if conn.Spec.Auth != nil {
			extAuthPort := mcp.ExtAuthPort
			extAuthNamespace := gwv1.Namespace(conn.Namespace)
			extAuth = &agentgatewayv1alpha1.ExtAuth{
				BackendRef: &gwv1.BackendObjectReference{
					Name:      gwv1.ObjectName(mcp.ExtAuthServiceName),
					Namespace: &extAuthNamespace,
					Port:      &extAuthPort,
				},
				GRPC: &agentgatewayv1alpha1.AgentExtAuthGRPC{
					ContextExtensions: map[string]string{
						"agentz.namespace":                sandbox.Namespace,
						"agentz.sandbox":                  sandbox.Name,
						"agentz.mcp_connection":           conn.Name,
						"agentz.mcp_connection_namespace": conn.Namespace,
					},
				},
			}
		}

		section := gwv1.SectionName(conn.Name)
		_, err := controllerutil.CreateOrUpdate(ctx, r.Client, obj, func() error {
			obj.Spec = agentgatewayv1alpha1.AgentgatewayPolicySpec{
				TargetRefs: []agentgatewayv1alpha1.LocalPolicyTargetReferenceWithSectionName{{
					LocalPolicyTargetReference: agentgatewayv1alpha1.LocalPolicyTargetReference{
						Group: "agentgateway.dev",
						Kind:  "AgentgatewayBackend",
						Name:  gwv1.ObjectName(mcp.SandboxBackendName(sandbox.Name)),
					},
					SectionName: &section,
				}},
				Backend: &agentgatewayv1alpha1.BackendFull{
					Transformation: transformation,
					ExtAuth:        extAuth,
				},
			}

			obj.Labels = map[string]string{
				connectionNameLabel:      conn.Name,
				connectionNamespaceLabel: conn.Namespace,
			}
			obj.OwnerReferences = nil
			if conn.Namespace == sandbox.Namespace {
				return ctrl.SetControllerReference(conn, obj, r.Scheme)
			}
			return nil
		})
		if err != nil {
			return nil, fmt.Errorf("reconcile auth policy %q: %w", name, err)
		}

		if managedRef == nil {
			managedRef = mcp.ManagedRef(sandbox.Namespace, name)
		}
		desiredPolicies[client.ObjectKeyFromObject(obj)] = struct{}{}
	}
	return managedRef, r.pruneAuthPolicies(ctx, conn, desiredPolicies)
}

type mcpConnectionStatusUpdate struct {
	connection  *agentzv1alpha1.MCPConnection
	state       agentzv1alpha1.MCPConnectionState
	authRef     *agentzv1alpha1.MCPConnectionManagedResourceRef
	extAuth     *extAuthStatus
	requireAuth bool
	err         error
}

func (r *MCPConnectionReconciler) updateStatus(ctx context.Context, update mcpConnectionStatusUpdate) error {
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		current := &agentzv1alpha1.MCPConnection{}
		if err := r.Get(ctx, client.ObjectKeyFromObject(update.connection), current); err != nil {
			return client.IgnoreNotFound(err)
		}

		status := current.Status.DeepCopy()
		status.ObservedGeneration = current.Generation
		status.State = update.state
		status.AuthMode = resolveAuthMode(current.Spec.Auth)
		status.ServiceRef = nil
		status.AuthPolicyRef = update.authRef
		status.ExtAuthServiceRef = nil
		status.ExtAuthDeploymentRef = nil
		if update.extAuth != nil {
			status.ExtAuthServiceRef = update.extAuth.serviceRef
			status.ExtAuthDeploymentRef = update.extAuth.deploymentRef
		}

		ready := metav1.ConditionFalse
		degraded := metav1.ConditionFalse
		readyReason := reasonAccepted
		readyMessage := "MCP runtime is accepted"
		degradedReason := reasonAccepted
		degradedMessage := "No MCP runtime failure detected"
		if update.state == agentzv1alpha1.MCPConnectionStateReady {
			ready = metav1.ConditionTrue
			readyReason = reasonReady
			readyMessage = "MCP runtime is ready"
		}
		if update.err != nil || update.state == agentzv1alpha1.MCPConnectionStateDegraded {
			degraded = metav1.ConditionTrue
			degradedReason = reasonDegraded
			degradedMessage = "MCP runtime reconcile failed"
			if update.err != nil {
				degradedMessage = update.err.Error()
			}
		}

		status.SetCondition(ctrlutil.Condition(current.Generation, conditionAccepted, metav1.ConditionTrue, reasonAccepted, "MCPConnection spec accepted"))
		status.SetCondition(ctrlutil.Condition(current.Generation, conditionReady, ready, readyReason, readyMessage))
		status.SetCondition(ctrlutil.Condition(current.Generation, conditionDegraded, degraded, degradedReason, degradedMessage))
		extAuthCondition := ctrlutil.Condition(current.Generation, extAuthConditionType, metav1.ConditionFalse, reasonAccepted, "Ext auth runtime is not required")
		if update.extAuth != nil && update.extAuth.ready {
			extAuthCondition.Status = metav1.ConditionTrue
			extAuthCondition.Reason = reasonReady
			extAuthCondition.Message = "Ext auth runtime is ready"
		}
		if update.extAuth != nil && !update.extAuth.ready {
			extAuthCondition.Reason = "DeploymentNotReady"
			extAuthCondition.Message = "Ext auth runtime is not ready"
		}
		if update.requireAuth && update.extAuth == nil {
			extAuthCondition.Reason = reasonDegraded
			extAuthCondition.Message = "Ext auth runtime is unavailable"
		}
		status.SetCondition(extAuthCondition)
		if reflect.DeepEqual(current.Status, *status) {
			return nil
		}
		patch := client.MergeFrom(current.DeepCopy())
		current.Status = *status
		return r.Status().Patch(ctx, current, patch)
	})
}

// resolveAuthMode returns a human-readable auth mode string for a given Auth
// spec pointer.
func resolveAuthMode(auth *agentzv1alpha1.MCPConnectionAuth) string {
	if auth == nil {
		return "None"
	}
	if auth.Bearer != nil {
		return "Bearer"
	}
	if auth.OAuth != nil {
		return "OAuth"
	}
	return "None"
}

func (r *MCPConnectionReconciler) pruneAuthPolicies(ctx context.Context, conn *agentzv1alpha1.MCPConnection, desired map[client.ObjectKey]struct{}) error {
	managed := &agentgatewayv1alpha1.AgentgatewayPolicyList{}
	err := r.List(ctx, managed, client.MatchingLabels{
		connectionNameLabel:      conn.Name,
		connectionNamespaceLabel: conn.Namespace,
	})
	if err != nil {
		return fmt.Errorf("list managed auth policies: %w", err)
	}
	for i := range managed.Items {
		policy := &managed.Items[i]
		if _, keep := desired[client.ObjectKeyFromObject(policy)]; keep {
			continue
		}
		// A sandbox can switch to a same-named connection in another scope.
		err := r.Delete(ctx, policy, client.Preconditions{ResourceVersion: &policy.ResourceVersion})
		if client.IgnoreNotFound(err) != nil {
			return fmt.Errorf("delete managed auth policy %q: %w", policy.Name, err)
		}
	}
	return nil
}

func (r *MCPConnectionReconciler) deleteRuntime(ctx context.Context, conn *agentzv1alpha1.MCPConnection) error {
	if err := r.pruneAuthPolicies(ctx, conn, nil); err != nil {
		return err
	}

	path := mcp.SecretPath(conn.Namespace, conn.Name)
	if conn.Spec.Auth != nil {
		if conn.Spec.Auth.Bearer != nil && conn.Spec.Auth.Bearer.SecretRef != nil {
			path = conn.Spec.Auth.Bearer.SecretRef.Path
		}
		if conn.Spec.Auth.OAuth != nil && conn.Spec.Auth.OAuth.SecretRef != nil {
			path = conn.Spec.Auth.OAuth.SecretRef.Path
		}
	}
	err := r.Bao.KVv2(r.OpenBaoSecretMountPath).DeleteMetadata(ctx, path)
	if err != nil && !errors.Is(err, baoapi.ErrSecretNotFound) {
		return fmt.Errorf("delete mcp connection secret metadata %q: %w", path, err)
	}
	return nil
}
