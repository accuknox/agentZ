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

// Package mcpconn reconciles MCPConnections and the ext-auth runtime each
// tenant namespace shares.
package mcpconn

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"reflect"
	"slices"
	"strings"

	agentgatewayv1alpha1 "github.com/agentgateway/agentgateway/controller/api/v1alpha1/agentgateway"
	baoapi "github.com/openbao/openbao/api/v2"
	appsv1 "k8s.io/api/apps/v1"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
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
	"github.com/accuknox/agentz/internal/custody"
	"github.com/accuknox/agentz/internal/mcp"
	"github.com/accuknox/agentz/internal/runtime/configuration"
	"github.com/accuknox/agentz/internal/scope"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

const (
	connectionNameLabel      = "agentz.accuknox.com/mcp-connection"
	connectionNamespaceLabel = "agentz.accuknox.com/mcp-connection-namespace"
)

// MCPConnectionReconciler reconciles one MCPConnection object.
type MCPConnectionReconciler struct {
	client.Client
	Bao                    *baoapi.Client
	Scheme                 *runtime.Scheme
	OpenBaoSecretMountPath string
	// CustomerCluster receives encrypted credentials, whose stored revisions
	// must keep refusing a delayed delivery after they are removed.
	CustomerCluster bool
}

// +kubebuilder:rbac:groups=agentz.accuknox.com,resources=mcpconnections,verbs=get;list;watch;patch;delete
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
	if configuration.Staged(conn) {
		if r.CustomerCluster && mcp.NeedsCredential(&conn.Spec) {
			// An encrypted credential can take days to arrive. The control plane
			// deletes the connection if it is canceled.
			return ctrl.Result{}, nil
		}
		return ctrlutil.CollectStage(ctx, r.Client, conn)
	}
	if err := ctrlutil.AddFinalizer(ctx, r.Client, conn, mcp.MCPConnectionFinalizer); err != nil {
		return ctrl.Result{}, err
	}
	if err := r.retireSuperseded(ctx, conn); err != nil {
		return ctrl.Result{}, err
	}

	refs, err := ctrlutil.MCPConnectionSandboxes(ctx, r.Client, client.ObjectKeyFromObject(conn))
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("list referencing sandboxes: %w", err)
	}

	extAuthReady, err := r.extAuthReady(ctx, conn.Namespace)
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("read ext auth runtime status: %w", err)
	}

	if len(refs) == 0 {
		err = r.pruneAuthPolicies(ctx, conn, nil)
		if err != nil {
			return ctrl.Result{}, err
		}
		err = r.updateStatus(ctx, mcpConnectionStatusUpdate{
			connection:   conn,
			state:        agentzv1alpha1.MCPConnectionStateAccepted,
			extAuthReady: extAuthReady,
		})
		if err != nil {
			return ctrl.Result{}, fmt.Errorf("update accepted status: %w", err)
		}
		return ctrl.Result{}, nil
	}

	if conn.Spec.Auth != nil && !extAuthReady {
		err = errors.New("ext auth runtime is not ready")
		statusErr := r.updateStatus(ctx, mcpConnectionStatusUpdate{
			connection:   conn,
			state:        agentzv1alpha1.MCPConnectionStateDegraded,
			extAuthReady: extAuthReady,
			err:          err,
		})
		if statusErr != nil {
			return ctrl.Result{}, fmt.Errorf("update degraded status: %w", statusErr)
		}
		return ctrl.Result{}, err
	}

	policy, err := r.reconcileConnectionPolicies(ctx, conn, refs)
	if err != nil {
		statusErr := r.updateStatus(ctx, mcpConnectionStatusUpdate{
			connection:   conn,
			state:        agentzv1alpha1.MCPConnectionStateDegraded,
			extAuthReady: extAuthReady,
			err:          err,
		})
		if statusErr != nil {
			return ctrl.Result{}, fmt.Errorf("update degraded status: %w", statusErr)
		}
		return ctrl.Result{}, fmt.Errorf("reconcile connection policies: %w", err)
	}

	err = r.updateStatus(ctx, mcpConnectionStatusUpdate{
		connection:   conn,
		state:        agentzv1alpha1.MCPConnectionStateReady,
		authRef:      policy,
		extAuthReady: extAuthReady,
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
		Watches(&agentgatewayv1alpha1.AgentgatewayBackend{}, handler.EnqueueRequestsFromMapFunc(r.mcpConnectionsForBackend)).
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

func (r *MCPConnectionReconciler) mcpConnectionsForBackend(ctx context.Context, obj client.Object) []reconcile.Request {
	owner := metav1.GetControllerOf(obj)
	if owner == nil || owner.Kind != "Sandbox" {
		return nil
	}
	sandbox := &agentzv1alpha1.Sandbox{}
	err := r.Get(ctx, client.ObjectKey{Namespace: obj.GetNamespace(), Name: owner.Name}, sandbox)
	if err != nil {
		if client.IgnoreNotFound(err) != nil {
			slog.ErrorContext(ctx, "get sandbox for MCP backend", slog.Any("err", err))
		}
		return nil
	}
	return r.mcpConnectionsForSandbox(ctx, sandbox)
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
		rendered, err := r.backendRendered(ctx, &sandbox, conn)
		if err != nil {
			return nil, err
		}
		if !rendered {
			continue
		}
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
						"agentz.mcp_connection_uid":       string(conn.UID),
					},
				},
			}
		}

		section := gwv1.SectionName(conn.Name)
		_, err = controllerutil.CreateOrUpdate(ctx, r.Client, obj, func() error {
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

// backendRendered reports whether the sandbox's backend already sends this
// connection's requests to conn's server. Until then the backend may still
// name a deleted connection's server, which must not receive conn's credential.
func (r *MCPConnectionReconciler) backendRendered(ctx context.Context, sandbox *agentzv1alpha1.Sandbox, conn *agentzv1alpha1.MCPConnection) (bool, error) {
	backend := &agentgatewayv1alpha1.AgentgatewayBackend{}
	key := client.ObjectKey{
		Namespace: sandbox.Namespace,
		Name:      mcp.SandboxBackendName(sandbox.Name),
	}
	if err := r.Get(ctx, key, backend); err != nil {
		return false, client.IgnoreNotFound(err)
	}
	uids := strings.Split(backend.Annotations[mcp.BackendConnectionsAnnotation], ",")
	return slices.Contains(uids, string(conn.UID)), nil
}

type mcpConnectionStatusUpdate struct {
	connection   *agentzv1alpha1.MCPConnection
	state        agentzv1alpha1.MCPConnectionState
	authRef      *agentzv1alpha1.MCPConnectionManagedResourceRef
	extAuthReady bool
	err          error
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
		status.AuthPolicyRef = update.authRef
		status.ExtAuthServiceRef = mcp.ManagedRef(current.Namespace, mcp.ExtAuthServiceName)
		status.ExtAuthDeploymentRef = mcp.ManagedRef(current.Namespace, mcp.ExtAuthServiceName)

		ready := metav1.ConditionFalse
		degraded := metav1.ConditionFalse
		readyReason := mcp.ReasonAccepted
		readyMessage := "MCP runtime is accepted"
		degradedReason := mcp.ReasonAccepted
		degradedMessage := "No MCP runtime failure detected"
		if update.state == agentzv1alpha1.MCPConnectionStateReady {
			ready = metav1.ConditionTrue
			readyReason = mcp.ReasonReady
			readyMessage = "MCP runtime is ready"
		}
		if update.err != nil || update.state == agentzv1alpha1.MCPConnectionStateDegraded {
			degraded = metav1.ConditionTrue
			degradedReason = mcp.ReasonReconcileFailed
			degradedMessage = "MCP runtime reconcile failed"
			if update.err != nil {
				degradedMessage = update.err.Error()
			}
		}

		generation := current.Generation
		accepted := ctrlutil.Condition(generation, mcp.ConditionAccepted, metav1.ConditionTrue, mcp.ReasonAccepted, "MCPConnection spec accepted")
		status.SetCondition(accepted)
		status.SetCondition(ctrlutil.Condition(generation, mcp.ConditionReady, ready, readyReason, readyMessage))
		status.SetCondition(ctrlutil.Condition(generation, mcp.ConditionDegraded, degraded, degradedReason, degradedMessage))
		extAuth := ctrlutil.Condition(generation, mcp.ConditionExtAuthReady, metav1.ConditionTrue, mcp.ReasonReady, "Ext auth runtime is ready")
		if !update.extAuthReady {
			extAuth.Status = metav1.ConditionFalse
			extAuth.Reason = "DeploymentNotReady"
			extAuth.Message = "Ext auth runtime is not ready"
		}
		status.SetCondition(extAuth)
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

	revisions := mcp.SupersededRevisions(conn)
	if revision := mcp.Revision(conn); revision != "" {
		revisions = append(revisions, revision)
	}
	return r.retire(ctx, conn, revisions)
}

// retireSuperseded removes replaced credentials once discovery has succeeded
// with the current one. Until then an operator can still see that rotation
// failed without the server's last working credential being lost.
func (r *MCPConnectionReconciler) retireSuperseded(ctx context.Context, conn *agentzv1alpha1.MCPConnection) error {
	revisions := mcp.SupersededRevisions(conn)
	healthy := apimeta.FindStatusCondition(conn.Status.Conditions, mcp.ConditionProbeHealthy)
	works := healthy != nil && healthy.Status == metav1.ConditionTrue && healthy.ObservedGeneration == conn.Generation
	if len(revisions) == 0 || !works {
		return nil
	}
	if err := r.retire(ctx, conn, revisions); err != nil {
		return err
	}
	before := conn.DeepCopy()
	mcp.ForgetSuperseded(conn)
	patch := client.MergeFromWithOptions(before, client.MergeFromWithOptimisticLock{})
	if err := r.Patch(ctx, conn, patch); err != nil {
		return fmt.Errorf("record retired MCP credentials: %w", err)
	}
	return nil
}

func (r *MCPConnectionReconciler) retire(ctx context.Context, conn *agentzv1alpha1.MCPConnection, revisions []string) error {
	if len(revisions) == 0 {
		return nil
	}
	remove := custody.Remover(r.Bao.KVv2(r.OpenBaoSecretMountPath), r.CustomerCluster)
	for _, revision := range revisions {
		if err := remove(ctx, mcp.RevisionPath(conn, revision)); err != nil {
			return fmt.Errorf("remove MCP connection %s credential %s: %w", conn.Name, revision, err)
		}
	}
	return nil
}
