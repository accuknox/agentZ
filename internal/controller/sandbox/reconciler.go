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
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	agentgatewayv1alpha1 "github.com/agentgateway/agentgateway/controller/api/v1alpha1/agentgateway"
	agentgatewayclientset "github.com/agentgateway/agentgateway/controller/pkg/client/clientset/versioned"
	ciliumv2 "github.com/cilium/cilium/pkg/k8s/apis/cilium.io/v2"
	slimv1 "github.com/cilium/cilium/pkg/k8s/slim/k8s/apis/meta/v1"
	ciliumlabels "github.com/cilium/cilium/pkg/labels"
	ciliumapi "github.com/cilium/cilium/pkg/policy/api"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/util/retry"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	ctrlutil "sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	"sigs.k8s.io/controller-runtime/pkg/source"
	gwv1 "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/accuknox/agentz/internal/authorization"
	"github.com/accuknox/agentz/internal/environment"
	"github.com/accuknox/agentz/internal/inference"
	"github.com/accuknox/agentz/internal/mcp"
	"github.com/accuknox/agentz/internal/networkpolicy"
	"github.com/accuknox/agentz/internal/sandboxutil"
	"github.com/accuknox/agentz/internal/scope"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// Reconciler reconciles Sandbox lifecycle protection and MCP runtime.
type Reconciler struct {
	client.Client
	Scheme                 *runtime.Scheme
	AgentGateway           agentgatewayclientset.Interface
	TraceBackend           TraceBackend
	InferenceMaxBufferSize *agentgatewayv1alpha1.ByteSize
	GuardrailStoreName     string
	Environments           *environment.Environments
}

const (
	traceServiceName                  = "mcp-otel"
	traceEndpointSliceName            = "mcp-otel"
	agentGatewayControlPlaneName      = "agentgateway"
	agentGatewayControlPlaneNamespace = "agentgateway-system"
	agentGatewayControlPlanePort      = 9978
)

// +kubebuilder:rbac:groups=agentz.accuknox.com,resources=sandboxes,verbs=get;list;watch;patch
// +kubebuilder:rbac:groups=agentz.accuknox.com,resources=sandboxes/finalizers,verbs=update
// +kubebuilder:rbac:groups=agentz.accuknox.com,resources=sandboxes/status,verbs=get;patch;update
// +kubebuilder:rbac:groups=agentz.accuknox.com,resources=agents,verbs=get;list;watch
// +kubebuilder:rbac:groups=agentz.accuknox.com,resources=mcpconnections,verbs=get;list;watch
// +kubebuilder:rbac:groups=agentz.accuknox.com,resources=inferenceproviders;inferencepools,verbs=get;list;watch
// +kubebuilder:rbac:groups=agentz.accuknox.com,resources=workspaces,verbs=get;list;watch
// +kubebuilder:rbac:groups="",resources=services,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=discovery.k8s.io,resources=endpointslices,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=gateway.networking.k8s.io,resources=gateways;httproutes;referencegrants,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=agentgateway.dev,resources=agentgatewaybackends;agentgatewayparameters;agentgatewaypolicies,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=cilium.io,resources=ciliumnetworkpolicies,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=batch,resources=jobs,verbs=get;list;watch;create;patch
// +kubebuilder:rbac:groups="",resources=pods;nodes,verbs=get;list;watch
// +kubebuilder:rbac:groups="",resources=configmaps,verbs=get;list;watch;create;update;patch
// +kubebuilder:rbac:groups="",resources=secrets,verbs=get;list;watch

// Reconcile prevents unsafe deletion and manages namespace MCP runtime.
func (r *Reconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	sandbox := &agentzv1alpha1.Sandbox{}
	if err := r.Get(ctx, req.NamespacedName, sandbox); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if !sandbox.DeletionTimestamp.IsZero() {
		agentNames, err := r.referencingAgentNames(ctx, sandbox)
		if err != nil {
			return ctrl.Result{}, fmt.Errorf("find referencing agent: %w", err)
		}
		if len(agentNames) > 0 {
			return ctrl.Result{}, fmt.Errorf("sandbox %q is referenced by agent %q", sandbox.Name, agentNames[0])
		}
		if err := r.deleteStaleInferenceRuntime(ctx, sandbox, map[string]struct{}{}); err != nil {
			return ctrl.Result{}, err
		}
		grants := &gwv1.ReferenceGrantList{}
		grantLabels := client.MatchingLabels{
			inference.SandboxLabel: sandbox.Name,
			sandboxNamespaceLabel:  sandbox.Namespace,
		}
		if err := r.List(ctx, grants, grantLabels); err != nil {
			return ctrl.Result{}, fmt.Errorf("list inference backend reference grants: %w", err)
		}
		for i := range grants.Items {
			if err := r.Delete(ctx, &grants.Items[i]); err != nil && !apierrors.IsNotFound(err) {
				return ctrl.Result{}, fmt.Errorf("delete inference backend reference grant: %w", err)
			}
		}
		if err := r.reconcileInferenceGateway(ctx, sandbox.Namespace); err != nil {
			return ctrl.Result{}, err
		}
		if ctrlutil.ContainsFinalizer(sandbox, mcp.SandboxFinalizer) {
			patch := client.MergeFrom(sandbox.DeepCopy())
			ctrlutil.RemoveFinalizer(sandbox, mcp.SandboxFinalizer)
			if err := r.Patch(ctx, sandbox, patch); err != nil {
				return ctrl.Result{}, fmt.Errorf("remove finalizer: %w", err)
			}
		}
		return ctrl.Result{}, nil
	}

	if !ctrlutil.ContainsFinalizer(sandbox, mcp.SandboxFinalizer) {
		patch := client.MergeFrom(sandbox.DeepCopy())
		ctrlutil.AddFinalizer(sandbox, mcp.SandboxFinalizer)
		if err := r.Patch(ctx, sandbox, patch); err != nil {
			return ctrl.Result{}, fmt.Errorf("add finalizer: %w", err)
		}
	}
	inferenceReady, err := r.reconcileInference(ctx, sandbox)
	if err != nil {
		return ctrl.Result{}, errors.Join(err, r.updateStatus(ctx, sandbox, false, nil))
	}

	packages := DefaultPackagesForWebhook(sandbox.Spec.Packages)
	if !slices.Equal(sandbox.Spec.Packages, packages) {
		patch := client.MergeFrom(sandbox.DeepCopy())
		sandbox.Spec.Packages = packages
		if err := r.Patch(ctx, sandbox, patch); err != nil {
			return ctrl.Result{}, fmt.Errorf("default packages: %w", err)
		}
	}

	conns, err := mcp.LoadConnections(ctx, r.Client, sandbox)
	if err != nil {
		return ctrl.Result{}, err
	}
	if len(conns) == 0 {
		if err := r.cleanupSandboxRuntime(ctx, sandbox); err != nil {
			return ctrl.Result{}, err
		}
	}
	if err := r.reconcileGateway(ctx, sandbox.Namespace); err != nil {
		return ctrl.Result{}, err
	}
	if len(conns) > 0 {
		if err := r.reconcileBackend(ctx, sandbox, conns); err != nil {
			return ctrl.Result{}, err
		}
		if err := r.reconcileRoute(ctx, sandbox); err != nil {
			return ctrl.Result{}, err
		}
	}

	env, err := r.Environments.Ensure(ctx, packages)
	if err != nil {
		return ctrl.Result{}, errors.Join(fmt.Errorf("ensure environment: %w", err), r.updateStatus(ctx, sandbox, inferenceReady, nil))
	}
	if err := r.updateStatus(ctx, sandbox, inferenceReady, &env); err != nil {
		return ctrl.Result{}, err
	}
	if env.Image == "" && env.Failure == "" {
		// A finished build starts queued ones only when one of its own
		// Sandboxes reconciles, so queued Sandboxes poll.
		return ctrl.Result{RequeueAfter: 30 * time.Second}, nil
	}
	return ctrl.Result{}, nil
}

// referencingAgentNames resolves explicit scope because Sandbox names are only
// unique within their target namespace, while the Agent index is cluster-wide.
func (r *Reconciler) referencingAgentNames(ctx context.Context, sandbox *agentzv1alpha1.Sandbox) ([]string, error) {
	agents, err := r.referencingAgents(ctx, sandbox)
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(agents))
	for i := range agents {
		names = append(names, agents[i].Name)
	}
	slices.Sort(names)
	return names, nil
}

func (r *Reconciler) referencingAgents(ctx context.Context, sandbox *agentzv1alpha1.Sandbox) ([]agentzv1alpha1.Agent, error) {
	agents := &agentzv1alpha1.AgentList{}
	err := r.List(
		ctx,
		agents,
		client.MatchingFields{sandboxutil.AgentBySandboxIndex: sandbox.Name},
	)
	if err != nil {
		return nil, err
	}

	matched := make([]agentzv1alpha1.Agent, 0, len(agents.Items))
	for i := range agents.Items {
		agt := &agents.Items[i]
		namespace, err := scope.SelectedNamespace(
			ctx,
			r.Client,
			agt.Namespace,
			scope.Selection{
				Scope: agt.Spec.SandboxRef.Scope,
				Kind:  agentzv1alpha1.OrganizationResourceKindSandbox,
				Name:  agt.Spec.SandboxRef.Name,
			},
		)
		if err != nil {
			return nil, fmt.Errorf("resolve Agent Sandbox scope: %w", err)
		}
		if namespace == sandbox.Namespace {
			matched = append(matched, *agt)
		}
	}
	slices.SortFunc(
		matched,
		func(a, b agentzv1alpha1.Agent) int {
			if order := strings.Compare(a.Namespace, b.Namespace); order != 0 {
				return order
			}
			return strings.Compare(a.Name, b.Name)
		},
	)
	return matched, nil
}

// updateStatus computes spec-derived counters and persists them to status
// with env, when known.
func (r *Reconciler) updateStatus(ctx context.Context, sandbox *agentzv1alpha1.Sandbox, inferenceReady bool, env *environment.Environment) error {
	return retry.RetryOnConflict(
		retry.DefaultRetry,
		func() error {
			current := &agentzv1alpha1.Sandbox{}
			key := types.NamespacedName{Namespace: sandbox.Namespace, Name: sandbox.Name}
			if err := r.Get(ctx, key, current); err != nil {
				return client.IgnoreNotFound(err)
			}
			status := current.Status.DeepCopy()
			status.PackageCount = len(current.Spec.Packages)
			status.AllowedHostCount = len(current.Spec.AllowedHosts)
			status.MCPRefCount = len(current.Spec.MCPConnectionRefs)
			status.ModelCount = len(current.Spec.Inference.Models)
			status.InferenceReady = inferenceReady
			if env != nil {
				status.Environment = agentzv1alpha1.SandboxEnvironment{Hash: env.Hash, Image: env.Image}
				condition := metav1.Condition{
					Type:               agentzv1alpha1.SandboxConditionEnvironmentReady,
					Status:             metav1.ConditionFalse,
					ObservedGeneration: sandbox.Generation,
					Reason:             agentzv1alpha1.SandboxReasonEnvironmentBuilding,
					Message:            "The environment build is queued or running.",
				}
				switch {
				case env.Image != "":
					condition.Status = metav1.ConditionTrue
					condition.Reason = agentzv1alpha1.SandboxReasonEnvironmentBuilt
					condition.Message = "The environment is built."
				case env.Failure != "":
					condition.Reason = agentzv1alpha1.SandboxReasonEnvironmentBuildFailed
					condition.Message = env.Failure
				}
				apimeta.SetStatusCondition(&status.Conditions, condition)
			}
			if reflect.DeepEqual(current.Status, *status) {
				return nil
			}
			patch := client.MergeFrom(current.DeepCopy())
			current.Status = *status
			return r.Status().Patch(ctx, current, patch)
		},
	)
}

// SetupWithManager sets up the Sandbox controller with the Manager.
func (r *Reconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&agentzv1alpha1.Sandbox{}).
		Watches(&agentzv1alpha1.GuardrailPolicy{}, handler.EnqueueRequestsFromMapFunc(r.sandboxesForGuardrailChange)).
		Watches(&agentzv1alpha1.GuardrailConnection{}, handler.EnqueueRequestsFromMapFunc(r.sandboxesForGuardrailChange)).
		Watches(&agentzv1alpha1.Tenant{}, handler.EnqueueRequestsFromMapFunc(r.sandboxesForGuardrailChange)).
		Watches(&agentzv1alpha1.Agent{}, handler.EnqueueRequestsFromMapFunc(r.sandboxForAgent)).
		Watches(&agentzv1alpha1.MCPConnection{}, handler.EnqueueRequestsFromMapFunc(r.sandboxesForMCPConnection)).
		Watches(
			&agentzv1alpha1.InferenceProvider{},
			handler.EnqueueRequestsFromMapFunc(r.sandboxesForInferenceProvider),
		).
		Watches(&agentzv1alpha1.InferencePool{}, handler.EnqueueRequestsFromMapFunc(r.sandboxesForInferencePool)).
		Watches(&gwv1.Gateway{}, handler.EnqueueRequestsFromMapFunc(r.sandboxesForInferenceGateway)).
		Owns(&gwv1.HTTPRoute{}).
		Watches(
			&agentgatewayv1alpha1.AgentgatewayPolicy{},
			handler.EnqueueRequestsFromMapFunc(r.sandboxesForInferencePolicy),
		).
		Watches(&batchv1.Job{}, handler.EnqueueRequestsFromMapFunc(r.sandboxesForEnvironmentBuild)).
		// A newly Ready architecture needs a build for every environment.
		WatchesRawSource(source.Kind(
			mgr.GetCache(),
			&corev1.Node{},
			handler.TypedEnqueueRequestsFromMapFunc(r.allSandboxes),
			predicate.TypedFuncs[*corev1.Node]{
				UpdateFunc: func(e event.TypedUpdateEvent[*corev1.Node]) bool {
					return environment.ReadyArch(e.ObjectOld) != environment.ReadyArch(e.ObjectNew)
				},
				DeleteFunc: func(event.TypedDeleteEvent[*corev1.Node]) bool { return false },
			},
		)).
		Named("sandbox").
		Complete(r)
}

func (r *Reconciler) allSandboxes(ctx context.Context, _ *corev1.Node) []reconcile.Request {
	sandboxes := &agentzv1alpha1.SandboxList{}
	if err := r.List(ctx, sandboxes); err != nil {
		slog.ErrorContext(ctx, "list sandboxes for node change", slog.Any("err", err))
		return nil
	}
	requests := make([]reconcile.Request, len(sandboxes.Items))
	for i := range sandboxes.Items {
		requests[i] = reconcile.Request{NamespacedName: client.ObjectKeyFromObject(&sandboxes.Items[i])}
	}
	return requests
}

func (r *Reconciler) sandboxesForEnvironmentBuild(ctx context.Context, obj client.Object) []reconcile.Request {
	hash := obj.GetLabels()[environment.HashLabel]
	if hash == "" {
		return nil
	}
	sandboxes := &agentzv1alpha1.SandboxList{}
	if err := r.List(ctx, sandboxes); err != nil {
		slog.ErrorContext(ctx, "list sandboxes for environment build", slog.Any("err", err))
		return nil
	}
	var requests []reconcile.Request
	for i := range sandboxes.Items {
		if sandboxes.Items[i].Status.Environment.Hash == hash {
			requests = append(requests, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(&sandboxes.Items[i])})
		}
	}
	return requests
}

func (r *Reconciler) sandboxesForInferenceGateway(ctx context.Context, obj client.Object) []reconcile.Request {
	if obj.GetName() != inference.GatewayName {
		return nil
	}
	return r.inferenceSandboxRequests(ctx, obj.GetNamespace())
}

func (r *Reconciler) sandboxesForInferencePolicy(ctx context.Context, obj client.Object) []reconcile.Request {
	if name := obj.GetLabels()[inference.SandboxLabel]; name != "" {
		return []reconcile.Request{{
			NamespacedName: types.NamespacedName{
				Namespace: obj.GetNamespace(),
				Name:      name,
			},
		}}
	}
	if obj.GetName() != inferenceTracePolicyName {
		return nil
	}
	return r.inferenceSandboxRequests(ctx, obj.GetNamespace())
}

func (r *Reconciler) inferenceSandboxRequests(ctx context.Context, namespace string) []reconcile.Request {
	sandboxes := &agentzv1alpha1.SandboxList{}
	if err := r.List(ctx, sandboxes, client.InNamespace(namespace)); err != nil {
		slog.ErrorContext(ctx, "list inference sandboxes for runtime status", slog.Any("err", err))
		return nil
	}
	requests := make([]reconcile.Request, 0, len(sandboxes.Items))
	for i := range sandboxes.Items {
		if len(sandboxes.Items[i].Spec.Inference.Models) == 0 {
			continue
		}
		requests = append(
			requests,
			reconcile.Request{
				NamespacedName: types.NamespacedName{
					Namespace: namespace,
					Name:      sandboxes.Items[i].Name,
				},
			},
		)
	}
	return requests
}

func (r *Reconciler) sandboxesForInferenceProvider(ctx context.Context, obj client.Object) []reconcile.Request {
	provider := obj.(*agentzv1alpha1.InferenceProvider)
	sandboxes := &agentzv1alpha1.SandboxList{}
	err := r.List(
		ctx,
		sandboxes,
		client.MatchingFields{inference.SandboxByProviderIndex: provider.Name},
	)
	if err != nil {
		slog.ErrorContext(
			ctx,
			"list sandboxes for inference provider",
			slog.String("namespace", provider.Namespace),
			slog.String("provider", provider.Name),
			slog.Any("err", err),
		)
		return nil
	}
	requests := make([]reconcile.Request, 0, len(sandboxes.Items))
	for _, sandbox := range sandboxes.Items {
		var matched bool
		for _, model := range sandbox.Spec.Inference.Models {
			if model.Provider != provider.Name {
				continue
			}
			ns, err := scope.SelectedNamespace(
				ctx,
				r.Client,
				sandbox.Namespace,
				scope.Selection{
					Scope: model.Scope,
					Kind:  agentzv1alpha1.OrganizationResourceKindInferenceProvider,
					Name:  model.Provider,
				},
			)
			if err == nil && ns == provider.Namespace {
				matched = true
				break
			}
		}
		if !matched {
			continue
		}
		requests = append(
			requests,
			reconcile.Request{
				NamespacedName: client.ObjectKeyFromObject(&sandbox),
			},
		)
	}
	return requests
}

func (r *Reconciler) sandboxesForInferencePool(ctx context.Context, obj client.Object) []reconcile.Request {
	pool := obj.(*agentzv1alpha1.InferencePool)
	sandboxes := &agentzv1alpha1.SandboxList{}
	err := r.List(
		ctx,
		sandboxes,
		client.MatchingFields{inference.SandboxByPoolIndex: pool.Name},
	)
	if err != nil {
		slog.ErrorContext(
			ctx,
			"list sandboxes for inference pool",
			slog.String("namespace", pool.Namespace),
			slog.String("pool", pool.Name),
			slog.Any("err", err),
		)
		return nil
	}
	requests := make([]reconcile.Request, 0, len(sandboxes.Items))
	for _, sandbox := range sandboxes.Items {
		var matched bool
		for _, model := range sandbox.Spec.Inference.Models {
			if model.Provider != agentzv1alpha1.InferencePoolProvider || model.Model != pool.Name {
				continue
			}
			ns, err := scope.Namespace(ctx, r.Client, sandbox.Namespace, model.Scope)
			if err == nil && ns == pool.Namespace {
				matched = true
				break
			}
		}
		if !matched {
			continue
		}
		requests = append(
			requests,
			reconcile.Request{
				NamespacedName: client.ObjectKeyFromObject(&sandbox),
			},
		)
	}
	return requests
}

func (r *Reconciler) sandboxForAgent(ctx context.Context, obj client.Object) []reconcile.Request {
	agt, ok := obj.(*agentzv1alpha1.Agent)
	if !ok {
		return nil
	}
	ref := agt.Spec.SandboxRef
	if ref.Name == "" {
		return nil
	}
	namespace, err := scope.SelectedNamespace(
		ctx,
		r.Client,
		agt.Namespace,
		scope.Selection{
			Scope: ref.Scope,
			Kind:  agentzv1alpha1.OrganizationResourceKindSandbox,
			Name:  ref.Name,
		},
	)
	if err != nil {
		slog.ErrorContext(ctx, "resolve Agent Sandbox scope", slog.Any("err", err))
		return nil
	}
	return []reconcile.Request{{
		NamespacedName: types.NamespacedName{
			Name:      ref.Name,
			Namespace: namespace,
		},
	}}
}

func (r *Reconciler) sandboxesForMCPConnection(ctx context.Context, obj client.Object) []reconcile.Request {
	conn, ok := obj.(*agentzv1alpha1.MCPConnection)
	if !ok {
		return nil
	}

	sandboxes := &agentzv1alpha1.SandboxList{}
	err := r.List(
		ctx,
		sandboxes,
		client.MatchingFields{mcp.SandboxByMCPConnectionIndex: conn.Name},
	)
	if err != nil {
		slog.ErrorContext(
			ctx,
			"list sandboxes for mcp connection",
			slog.String("namespace", conn.Namespace),
			slog.String("mcpConnection", conn.Name),
			slog.Any("err", err),
		)
		return nil
	}

	requests := make([]reconcile.Request, 0, len(sandboxes.Items))
	for _, sandbox := range sandboxes.Items {
		var matched bool
		for _, ref := range sandbox.Spec.MCPConnectionRefs {
			if ref.Name != conn.Name {
				continue
			}
			ns, err := scope.SelectedNamespace(
				ctx,
				r.Client,
				sandbox.Namespace,
				scope.Selection{
					Scope: ref.Scope,
					Kind:  agentzv1alpha1.OrganizationResourceKindMCPConnection,
					Name:  ref.Name,
				},
			)
			if err == nil && ns == conn.Namespace {
				matched = true
				break
			}
		}
		if !matched {
			continue
		}
		requests = append(
			requests,
			reconcile.Request{
				NamespacedName: types.NamespacedName{
					Namespace: sandbox.Namespace,
					Name:      sandbox.Name,
				},
			},
		)
	}
	return requests
}

func (r *Reconciler) reconcileGateway(ctx context.Context, namespace string) error {
	owners, err := r.gatewayOwners(ctx, namespace)
	if err != nil {
		return err
	}
	grants := &gwv1.HTTPRouteList{}
	err = r.List(ctx, grants, client.InNamespace(namespace), client.HasLabels{authorization.DelegationLabel})
	if err != nil {
		return err
	}
	delegated := slices.ContainsFunc(grants.Items, func(route gwv1.HTTPRoute) bool {
		for _, parent := range route.Spec.ParentRefs {
			if parent.Name == gwv1.ObjectName(mcp.GatewayName) {
				return true
			}
		}
		return false
	})
	if len(owners) == 0 && delegated {
		return nil
	}
	if len(owners) == 0 {
		if err := r.deleteTracePolicy(ctx, namespace); err != nil {
			return err
		}
		if err := r.deleteNamedTraceBackend(ctx, namespace, traceBackendName); err != nil {
			return err
		}
		if err := r.deleteTraceEndpointResources(ctx, namespace); err != nil {
			return err
		}

		policy := &ciliumv2.CiliumNetworkPolicy{
			ObjectMeta: metav1.ObjectMeta{
				Name:      mcp.GatewayName,
				Namespace: namespace,
			},
		}
		if err := r.Delete(ctx, policy); err != nil && !apierrors.IsNotFound(err) {
			return fmt.Errorf("delete gateway network policy: %w", err)
		}

		gw := &gwv1.Gateway{
			ObjectMeta: metav1.ObjectMeta{
				Namespace: namespace,
				Name:      mcp.GatewayName,
			},
		}
		if err := r.Delete(ctx, gw); err != nil && !apierrors.IsNotFound(err) {
			return fmt.Errorf("delete namespace gateway: %w", err)
		}

		err := r.deleteAgentgatewayParameters(ctx, namespace, mcp.AgentgatewayParametersName)
		if err != nil {
			return err
		}
		return nil
	}

	gw := &gwv1.Gateway{}
	gw.Name = mcp.GatewayName
	gw.Namespace = namespace
	_, err = ctrlutil.CreateOrPatch(
		ctx,
		r.Client,
		gw,
		func() error {
			desired := mcp.Gateway(namespace)
			for _, listener := range gw.Spec.Listeners {
				if listener.Name == "delegation" {
					desired.Spec.Listeners = append(desired.Spec.Listeners, listener)
				}
			}
			gw.Spec = desired.Spec
			if !delegated {
				gw.OwnerReferences = sandboxOwnerReferences(owners)
			}
			return nil
		},
	)
	if err != nil {
		return fmt.Errorf("reconcile gateway: %w", err)
	}
	if err := r.reconcileGatewayNetworkPolicy(ctx, namespace, owners); err != nil {
		return err
	}
	if err := r.reconcileTracePolicy(ctx, namespace, owners); err != nil {
		return err
	}
	return r.ensureAgentgatewayParameters(ctx, namespace, mcp.AgentgatewayParametersName)
}

//nolint:gocyclo
func (r *Reconciler) reconcileBackend(ctx context.Context, sandbox *agentzv1alpha1.Sandbox, conns []agentzv1alpha1.MCPConnection) error {
	client := r.AgentGateway.AgentgatewayAgentgateway().AgentgatewayBackends(sandbox.Namespace)
	name := mcp.SandboxBackendName(sandbox.Name)

	obj, err := client.Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		if !apierrors.IsNotFound(err) {
			return fmt.Errorf("get backend: %w", err)
		}
		obj = &agentgatewayv1alpha1.AgentgatewayBackend{
			ObjectMeta: metav1.ObjectMeta{
				Name:      name,
				Namespace: sandbox.Namespace,
			},
		}
	}

	refsByName := make(map[string]agentzv1alpha1.MCPConnectionRef, len(sandbox.Spec.MCPConnectionRefs))
	for _, ref := range sandbox.Spec.MCPConnectionRefs {
		name := strings.TrimSpace(ref.Name)
		if name == "" {
			return fmt.Errorf("sandbox %q has an mcp connection ref with an empty name", sandbox.Name)
		}
		if _, ok := refsByName[name]; ok {
			return fmt.Errorf(
				"sandbox %q references mcp connection %q more than once",
				sandbox.Name,
				name,
			)
		}
		tools := make([]agentzv1alpha1.SandboxMCPTool, 0, len(ref.Tools))
		seenTools := make(map[string]struct{}, len(ref.Tools))
		for _, rawTool := range ref.Tools {
			toolName := strings.TrimSpace(rawTool.Name)
			if toolName == "" {
				return fmt.Errorf(
					"sandbox %q mcp connection %q has an empty tool name",
					sandbox.Name,
					name,
				)
			}
			if _, ok := seenTools[toolName]; ok {
				return fmt.Errorf(
					"sandbox %q mcp connection %q enables tool %q more than once",
					sandbox.Name,
					name,
					toolName,
				)
			}
			seenTools[toolName] = struct{}{}
			tools = append(
				tools,
				agentzv1alpha1.SandboxMCPTool{
					Name:           toolName,
					RequireConsent: rawTool.RequireConsent,
				},
			)
		}
		refsByName[name] = agentzv1alpha1.MCPConnectionRef{
			ResourceReference: agentzv1alpha1.ResourceReference{
				Scope: ref.Scope,
				Name:  name,
			},
			Tools: tools,
		}
	}

	connsByName := make(map[string]agentzv1alpha1.MCPConnection, len(conns))
	for _, conn := range conns {
		connsByName[conn.Name] = conn
	}
	for name, ref := range refsByName {
		conn, ok := connsByName[name]
		if !ok {
			return fmt.Errorf(
				"sandbox %q references missing mcp connection %q",
				sandbox.Name,
				name,
			)
		}
		if !conn.Status.ToolCatalogReady {
			return fmt.Errorf(
				"sandbox %q mcp connection %q tool catalog is not ready",
				sandbox.Name,
				name,
			)
		}
		if len(ref.Tools) == 0 {
			return fmt.Errorf(
				"sandbox %q mcp connection %q has no enabled tools, so patch or recreate the Sandbox",
				sandbox.Name,
				name,
			)
		}

		toolNames := make(map[string]struct{}, len(conn.Status.Tools))
		for _, tool := range conn.Status.Tools {
			toolNames[tool.Name] = struct{}{}
		}
		for _, tool := range ref.Tools {
			toolName := tool.Name
			if _, ok := toolNames[toolName]; ok {
				continue
			}
			return fmt.Errorf(
				"sandbox %q mcp connection %q enables unknown tool %q",
				sandbox.Name,
				name,
				toolName,
			)
		}
	}

	targetCount := len(conns)
	if targetCount == 1 {
		targetCount++
	}
	targets := make([]agentgatewayv1alpha1.McpTargetSelector, 0, targetCount)
	matchExpressions := make([]agentgatewayv1alpha1.CELExpression, 0, len(sandbox.Spec.MCPConnectionRefs))
	for _, conn := range conns {
		target, err := mcp.ParseTarget(&conn)
		if err != nil {
			return fmt.Errorf("resolve target for %q: %w", conn.Name, err)
		}
		policies := &agentgatewayv1alpha1.BackendSimple{}
		if target.Secure {
			policies.TLS = &agentgatewayv1alpha1.BackendTLS{
				Sni: &target.Host,
			}
			if conn.Spec.Endpoint.InsecureSkipVerify {
				mode := agentgatewayv1alpha1.InsecureTLSModeAll
				policies.TLS.InsecureSkipVerify = &mode
			}
		}
		if conn.Spec.Endpoint.Timeout != nil {
			policies.HTTP = &agentgatewayv1alpha1.BackendHTTP{
				RequestTimeout: &agentgatewayv1alpha1.Duration{
					Duration: conn.Spec.Endpoint.Timeout.Duration,
				},
			}
		}
		if policies.TLS == nil && policies.HTTP == nil {
			policies = nil
		}

		targets = append(
			targets,
			agentgatewayv1alpha1.McpTargetSelector{
				Name: gwv1.SectionName(conn.Name),
				Static: &agentgatewayv1alpha1.McpTarget{
					Host:     &target.Host,
					Port:     target.Port,
					Path:     target.Path,
					Protocol: target.Protocol,
					Policies: policies,
				},
			},
		)

		ref, ok := refsByName[conn.Name]
		if !ok {
			return fmt.Errorf("mcp connection ref %q is missing from sandbox spec", conn.Name)
		}
		for _, tool := range ref.Tools {
			matchExpressions = append(
				matchExpressions,
				agentgatewayv1alpha1.CELExpression(
					fmt.Sprintf(
						`mcp.tool.target == %q && mcp.tool.name == %q`,
						conn.Name,
						tool.Name,
					),
				),
			)
		}
	}
	if len(conns) == 1 {
		host := mcp.ExtAuthServiceName + "." + conns[0].Namespace + ".svc.cluster.local"
		path := agentgatewayv1alpha1.LongString(mcp.ExtAuthMCPPath)
		protocol := agentgatewayv1alpha1.MCPProtocolStreamableHTTP
		targets = append(
			targets,
			agentgatewayv1alpha1.McpTargetSelector{
				Name: gwv1.SectionName(mcp.MCPHelperTargetName),
				Static: &agentgatewayv1alpha1.McpTarget{
					Host:     &host,
					Port:     mcp.ExtAuthMCPPort,
					Path:     &path,
					Protocol: &protocol,
				},
			},
		)
	}

	currentSpec := obj.Spec.DeepCopy()
	currentOwners := slices.Clone(obj.OwnerReferences)

	obj.Spec = agentgatewayv1alpha1.AgentgatewayBackendSpec{
		MCP: &agentgatewayv1alpha1.MCPBackend{
			Targets:        targets,
			SessionRouting: agentgatewayv1alpha1.Stateful,
			// One unhealthy MCP target must not make healthy targets unreachable.
			// Agentgateway still fails requests when every target is unavailable.
			FailureMode: agentgatewayv1alpha1.FailOpen,
		},
	}
	obj.Spec.Policies = &agentgatewayv1alpha1.BackendFull{
		MCP: &agentgatewayv1alpha1.BackendMCP{
			Authorization: &agentgatewayv1alpha1.Authorization{
				Action: agentgatewayv1alpha1.AuthorizationPolicyActionAllow,
				Policy: agentgatewayv1alpha1.AuthorizationPolicy{
					MatchExpressions: matchExpressions,
				},
			},
		},
	}
	if err := ctrl.SetControllerReference(sandbox, obj, r.Scheme); err != nil {
		return fmt.Errorf("set backend owner: %w", err)
	}

	if obj.CreationTimestamp.IsZero() {
		if _, err := client.Create(ctx, obj, metav1.CreateOptions{}); err != nil {
			return fmt.Errorf("create backend: %w", err)
		}
		return nil
	}
	unchanged := reflect.DeepEqual(currentSpec, obj.Spec)
	if unchanged {
		unchanged = reflect.DeepEqual(currentOwners, obj.OwnerReferences)
	}
	if unchanged {
		return nil
	}
	if _, err := client.Update(ctx, obj, metav1.UpdateOptions{}); err != nil {
		return fmt.Errorf("update backend: %w", err)
	}
	return nil
}

func (r *Reconciler) reconcileRoute(ctx context.Context, sandbox *agentzv1alpha1.Sandbox) error {
	route := &gwv1.HTTPRoute{}
	route.Name = mcp.SandboxRouteName(sandbox.Name)
	route.Namespace = sandbox.Namespace
	agents, err := r.referencingAgents(ctx, sandbox)
	if err != nil {
		return fmt.Errorf("find sandbox agents: %w", err)
	}
	// HTTPRoute permits 64 matches per rule and 128 per route. Removing an
	// unrepresentable route keeps a previously valid route from failing open.
	if len(agents) == 0 || len(agents) > 128 {
		err := r.Delete(ctx, route)
		if err != nil && !apierrors.IsNotFound(err) {
			return fmt.Errorf("delete route without valid matches: %w", err)
		}
		if len(agents) > 128 {
			return fmt.Errorf("route has %d agent matches, but the maximum is 128", len(agents))
		}
		return nil
	}

	_, err = ctrlutil.CreateOrPatch(
		ctx,
		r.Client,
		route,
		func() error {
			group := gwv1.Group("agentgateway.dev")
			kind := gwv1.Kind("AgentgatewayBackend")
			pathType := gwv1.PathMatchPathPrefix
			matches := make([]gwv1.HTTPRouteMatch, 0, len(agents))
			for i := range agents {
				path := mcp.AgentRoutePath(
					sandbox.Name,
					agents[i].Namespace,
					agents[i].Name,
				)
				matches = append(matches, gwv1.HTTPRouteMatch{
					Path: &gwv1.HTTPPathMatch{
						Type:  &pathType,
						Value: &path,
					},
				})
			}
			backendRefs := []gwv1.HTTPBackendRef{{
				BackendRef: gwv1.BackendRef{
					BackendObjectReference: gwv1.BackendObjectReference{
						Group: &group,
						Kind:  &kind,
						Name: gwv1.ObjectName(
							mcp.SandboxBackendName(sandbox.Name),
						),
					},
				},
			}}
			rules := make([]gwv1.HTTPRouteRule, 0, (len(matches)+63)/64)
			for len(matches) > 0 {
				n := min(len(matches), 64)
				rules = append(rules, gwv1.HTTPRouteRule{
					Matches:     matches[:n],
					BackendRefs: backendRefs,
				})
				matches = matches[n:]
			}
			route.Spec = gwv1.HTTPRouteSpec{
				CommonRouteSpec: gwv1.CommonRouteSpec{
					ParentRefs: []gwv1.ParentReference{{
						Name:        gwv1.ObjectName(mcp.GatewayName),
						SectionName: new(gwv1.SectionName("http")),
					}},
				},
				Rules: rules,
			}
			return ctrl.SetControllerReference(sandbox, route, r.Scheme)
		},
	)
	if err != nil {
		return fmt.Errorf("reconcile route: %w", err)
	}
	return nil
}

func (r *Reconciler) cleanupSandboxRuntime(ctx context.Context, sandbox *agentzv1alpha1.Sandbox) error {
	route := &gwv1.HTTPRoute{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: sandbox.Namespace,
			Name:      mcp.SandboxRouteName(sandbox.Name),
		},
	}
	if err := r.Delete(ctx, route); err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("delete route: %w", err)
	}

	err := r.AgentGateway.AgentgatewayAgentgateway().AgentgatewayBackends(sandbox.Namespace).Delete(
		ctx,
		mcp.SandboxBackendName(sandbox.Name),
		metav1.DeleteOptions{},
	)
	if err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("delete backend: %w", err)
	}
	return nil
}

func (r *Reconciler) gatewayOwners(ctx context.Context, namespace string) ([]agentzv1alpha1.Sandbox, error) {
	sandboxes := &agentzv1alpha1.SandboxList{}
	if err := r.List(ctx, sandboxes, client.InNamespace(namespace)); err != nil {
		return nil, fmt.Errorf("list sandboxes: %w", err)
	}

	owners := make([]agentzv1alpha1.Sandbox, 0, len(sandboxes.Items))
	for _, sandbox := range sandboxes.Items {
		if !sandbox.DeletionTimestamp.IsZero() {
			continue
		}
		conns, err := mcp.LoadConnections(ctx, r.Client, &sandbox)
		if err != nil {
			return nil, err
		}
		if len(conns) == 0 {
			continue
		}
		owners = append(owners, sandbox)
	}
	slices.SortFunc(
		owners,
		func(a, b agentzv1alpha1.Sandbox) int {
			return strings.Compare(a.Name, b.Name)
		},
	)
	return owners, nil
}

func sandboxOwnerReferences(owners []agentzv1alpha1.Sandbox) []metav1.OwnerReference {
	refs := make([]metav1.OwnerReference, 0, len(owners))
	for _, sandbox := range owners {
		refs = append(
			refs,
			metav1.OwnerReference{
				APIVersion: agentzv1alpha1.SchemeGroupVersion.String(),
				Kind:       "Sandbox",
				Name:       sandbox.Name,
				UID:        sandbox.UID,
			},
		)
	}
	return refs
}

func (r *Reconciler) reconcileTracePolicy(ctx context.Context, namespace string, owners []agentzv1alpha1.Sandbox) error {
	if err := r.deleteTraceEndpointResources(ctx, namespace); err != nil {
		return err
	}
	if err := r.reconcileTraceBackend(ctx, namespace, traceBackendName, owners); err != nil {
		return err
	}

	client := r.AgentGateway.AgentgatewayAgentgateway().AgentgatewayPolicies(namespace)
	obj, err := client.Get(ctx, tracePolicyName, metav1.GetOptions{})
	if err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("get trace policy: %w", err)
	}
	if apierrors.IsNotFound(err) {
		obj = &agentgatewayv1alpha1.AgentgatewayPolicy{
			ObjectMeta: metav1.ObjectMeta{
				Name:      tracePolicyName,
				Namespace: namespace,
			},
		}
	}

	currentSpec := obj.Spec.DeepCopy()
	currentOwners := slices.Clone(obj.OwnerReferences)
	backendRef := r.TraceBackend.BackendRef(traceBackendName)
	randomSampling := agentgatewayv1alpha1.CELExpression(`true`)
	attrs := &agentgatewayv1alpha1.LogTracingAttributes{
		Add: []agentgatewayv1alpha1.AttributeAdd{
			{
				Name:       "agentz.tenant_namespace",
				Expression: `request.path.split("/")[3]`,
			},
			{
				Name:       "agentz.agent_name",
				Expression: `request.path.split("/")[4]`,
			},
			{
				Name:       "session.id",
				Expression: `mcp.sessionId`,
			},
			{
				Name:       "mcp.connection.name",
				Expression: `mcp.tool.target`,
			},
			{
				Name:       "mcp.tool.name",
				Expression: `mcp.tool.name`,
			},
			{
				Name:       "tool.name",
				Expression: `mcp.tool.name`,
			},
			{
				Name:       "tool.parameters",
				Expression: `mcp.tool.arguments`,
			},
			{
				Name:       "output.value",
				Expression: `mcp.tool.result`,
			},
			{
				Name:       "tool.error",
				Expression: `mcp.tool.error`,
			},
		},
	}
	resources := []agentgatewayv1alpha1.ResourceAdd{
		{
			Name:       "service.name",
			Expression: agentgatewayv1alpha1.CELExpression(strconv.Quote("agentz-mcp-gateway")),
		},
		{
			Name:       "service.namespace",
			Expression: agentgatewayv1alpha1.CELExpression(strconv.Quote(namespace)),
		},
	}

	obj.OwnerReferences = sandboxOwnerReferences(owners)
	obj.Spec = agentgatewayv1alpha1.AgentgatewayPolicySpec{
		TargetRefs: []agentgatewayv1alpha1.LocalPolicyTargetReferenceWithSectionName{{
			LocalPolicyTargetReference: agentgatewayv1alpha1.LocalPolicyTargetReference{
				Group: gwv1.Group("gateway.networking.k8s.io"),
				Kind:  gwv1.Kind("Gateway"),
				Name:  gwv1.ObjectName(mcp.GatewayName),
			},
		}},
		Frontend: &agentgatewayv1alpha1.Frontend{
			Tracing: &agentgatewayv1alpha1.Tracing{
				PolicyBackendEndpoint: agentgatewayv1alpha1.PolicyBackendEndpoint{
					BackendRef: backendRef,
				},
				Protocol:       agentgatewayv1alpha1.OTLPProtocolGrpc,
				Attributes:     attrs,
				Resources:      resources,
				RandomSampling: &randomSampling,
			},
		},
	}

	if obj.CreationTimestamp.IsZero() {
		if _, err := client.Create(ctx, obj, metav1.CreateOptions{}); err != nil {
			return fmt.Errorf("create trace policy: %w", err)
		}
		return nil
	}
	unchanged := reflect.DeepEqual(currentSpec, obj.Spec)
	if unchanged {
		unchanged = reflect.DeepEqual(currentOwners, obj.OwnerReferences)
	}
	if unchanged {
		return nil
	}
	if _, err := client.Update(ctx, obj, metav1.UpdateOptions{}); err != nil {
		return fmt.Errorf("update trace policy: %w", err)
	}
	return nil
}

func (r *Reconciler) deleteTracePolicy(ctx context.Context, namespace string) error {
	err := r.AgentGateway.AgentgatewayAgentgateway().AgentgatewayPolicies(namespace).Delete(
		ctx,
		tracePolicyName,
		metav1.DeleteOptions{},
	)
	if err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("delete trace policy: %w", err)
	}
	return nil
}

func (r *Reconciler) deleteNamedTraceBackend(ctx context.Context, namespace, name string) error {
	err := r.AgentGateway.AgentgatewayAgentgateway().AgentgatewayBackends(namespace).Delete(
		ctx,
		name,
		metav1.DeleteOptions{},
	)
	if err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("delete trace backend: %w", err)
	}
	return nil
}

func (r *Reconciler) reconcileTraceBackend(ctx context.Context, namespace, name string, owners []agentzv1alpha1.Sandbox) error {
	client := r.AgentGateway.AgentgatewayAgentgateway().AgentgatewayBackends(namespace)
	if r.TraceBackend.Mode == TraceBackendModeService {
		return r.deleteNamedTraceBackend(ctx, namespace, name)
	}

	obj, err := client.Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		if !apierrors.IsNotFound(err) {
			return fmt.Errorf("get trace backend: %w", err)
		}
		obj = &agentgatewayv1alpha1.AgentgatewayBackend{
			ObjectMeta: metav1.ObjectMeta{
				Name:      name,
				Namespace: namespace,
			},
		}
	}

	currentSpec := obj.Spec.DeepCopy()
	currentOwners := slices.Clone(obj.OwnerReferences)
	obj.OwnerReferences = sandboxOwnerReferences(owners)
	obj.Spec = agentgatewayv1alpha1.AgentgatewayBackendSpec{
		Static: &agentgatewayv1alpha1.StaticBackend{
			Host: r.TraceBackend.Host,
			Port: r.TraceBackend.Port,
		},
	}

	if obj.CreationTimestamp.IsZero() {
		if _, err := client.Create(ctx, obj, metav1.CreateOptions{}); err != nil {
			return fmt.Errorf("create trace backend: %w", err)
		}
		return nil
	}
	specEqual := reflect.DeepEqual(currentSpec, obj.Spec)
	ownersEqual := reflect.DeepEqual(currentOwners, obj.OwnerReferences)
	if specEqual && ownersEqual {
		return nil
	}
	if _, err := client.Update(ctx, obj, metav1.UpdateOptions{}); err != nil {
		return fmt.Errorf("update trace backend: %w", err)
	}
	return nil
}

func (r *Reconciler) deleteTraceEndpointResources(ctx context.Context, namespace string) error {
	slice := &discoveryv1.EndpointSlice{
		ObjectMeta: metav1.ObjectMeta{
			Name:      traceEndpointSliceName,
			Namespace: namespace,
		},
	}
	if err := r.Delete(ctx, slice); err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("delete trace endpoint slice: %w", err)
	}

	svc := &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{
			Name:      traceServiceName,
			Namespace: namespace,
		},
	}
	if err := r.Delete(ctx, svc); err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("delete trace endpoint service: %w", err)
	}
	return nil
}

func (r *Reconciler) reconcileGatewayNetworkPolicy(ctx context.Context, namespace string, owners []agentzv1alpha1.Sandbox) error {
	policy := &ciliumv2.CiliumNetworkPolicy{
		ObjectMeta: metav1.ObjectMeta{
			Name:      mcp.GatewayName,
			Namespace: namespace,
		},
	}

	_, err := ctrlutil.CreateOrPatch(
		ctx,
		r.Client,
		policy,
		func() error {
			ingress := make([]ciliumapi.IngressRule, 0, len(owners))
			targets := []networkpolicy.Target{}
			extAuthNamespaces := []string{}
			for i := range owners {
				connections, err := mcp.LoadConnections(ctx, r.Client, &owners[i])
				if err != nil {
					return fmt.Errorf("load sandbox connections: %w", err)
				}
				for j := range connections {
					target, err := mcp.ParseTarget(&connections[j])
					if err != nil {
						return fmt.Errorf("resolve MCP target: %w", err)
					}
					targets = append(
						targets,
						networkpolicy.Target{
							Host: target.Host,
							Port: target.Port,
						},
					)
					extAuthNamespaces = append(extAuthNamespaces, connections[j].Namespace)
				}
				agents, err := r.referencingAgents(ctx, &owners[i])
				if err != nil {
					return fmt.Errorf("find sandbox agents: %w", err)
				}
				for j := range agents {
					agt := &agents[j]
					routePath := mcp.AgentRoutePath(
						owners[i].Name,
						agt.Namespace,
						agt.Name,
					)
					// Cilium matches the path and query string. OpenCode adds ?codemode=false.
					path := "^" + regexp.QuoteMeta(routePath) + "([/?].*)?$"
					ingress = append(
						ingress,
						ciliumapi.IngressRule{
							IngressCommonRule: ciliumapi.IngressCommonRule{
								FromEndpoints: []ciliumapi.EndpointSelector{
									ciliumapi.NewESFromLabels(
										ciliumlabels.NewLabel(
											"io.kubernetes.pod.namespace",
											agt.Namespace,
											ciliumlabels.LabelSourceK8s,
										),
										ciliumlabels.NewLabel(
											"app.kubernetes.io/name",
											"agentz-agent",
											ciliumlabels.LabelSourceK8s,
										),
										ciliumlabels.NewLabel(
											"app.kubernetes.io/instance",
											agt.Name,
											ciliumlabels.LabelSourceK8s,
										),
										ciliumlabels.NewLabel(
											"agentz.accuknox.com/agent",
											agt.Name,
											ciliumlabels.LabelSourceK8s,
										),
									),
									// Sub-agent workers use the Agent's sandbox routes.
									networkpolicy.AgentPods(agt.Namespace, agt.Name, agt.Name+agentzv1alpha1.StepWorkerSuffix),
								},
							},
							ToPorts: []ciliumapi.PortRule{{
								Ports: []ciliumapi.PortProtocol{{
									Port:     "80",
									Protocol: ciliumapi.ProtoTCP,
								}},
								Rules: &ciliumapi.L7Rules{
									HTTP: ciliumapi.PortRulesHTTP{
										{Method: "GET", Path: path},
										{Method: "POST", Path: path},
										{Method: "DELETE", Path: path},
									},
								},
							}},
						},
					)
				}
			}
			policy.OwnerReferences = sandboxOwnerReferences(owners)
			policy.Spec = gatewayNetworkPolicySpec(
				namespace,
				mcp.GatewayName,
				r.TraceBackend,
			)
			policy.Spec.Ingress = ingress
			policy.Spec.Egress = append(
				policy.Spec.Egress,
				networkpolicy.ExternalEgress(targets)...,
			)
			slices.Sort(extAuthNamespaces)
			for _, namespace := range slices.Compact(extAuthNamespaces) {
				policy.Spec.Egress = append(
					policy.Spec.Egress,
					networkpolicy.ServiceEgress(
						namespace,
						mcp.ExtAuthServiceName,
						mcp.ExtAuthPort,
						mcp.ExtAuthMCPPort,
					)...,
				)
			}
			return nil
		},
	)
	if err != nil {
		return fmt.Errorf("reconcile gateway network policy: %w", err)
	}
	return nil
}

func gatewayNetworkPolicySpec(namespace, gatewayName string, traceBackend TraceBackend) *ciliumapi.Rule {
	rule := &ciliumapi.Rule{
		EndpointSelector: ciliumapi.NewESFromLabels(
			ciliumlabels.NewLabel(
				"io.kubernetes.pod.namespace",
				namespace,
				ciliumlabels.LabelSourceK8s,
			),
			ciliumlabels.NewLabel(
				"app.kubernetes.io/name",
				gatewayName,
				ciliumlabels.LabelSourceK8s,
			),
			ciliumlabels.NewLabel(
				"app.kubernetes.io/instance",
				gatewayName,
				ciliumlabels.LabelSourceK8s,
			),
			ciliumlabels.NewLabel(
				"gateway.networking.k8s.io/gateway-name",
				gatewayName,
				ciliumlabels.LabelSourceK8s,
			),
		),
		Egress: []ciliumapi.EgressRule{{
			EgressCommonRule: ciliumapi.EgressCommonRule{
				ToEndpoints: []ciliumapi.EndpointSelector{
					ciliumapi.NewESFromK8sLabelSelector(
						ciliumlabels.LabelSourceK8sKeyPrefix,
						&slimv1.LabelSelector{},
					),
				},
			},
		}},
	}
	rule.Egress = append(
		rule.Egress,
		networkpolicy.ServiceEgress(
			agentGatewayControlPlaneNamespace,
			agentGatewayControlPlaneName,
			agentGatewayControlPlanePort,
		)...,
	)
	rule.Egress = append(rule.Egress, traceBackend.Egress()...)
	return rule
}

func (r *Reconciler) ensureAgentgatewayParameters(ctx context.Context, namespace, name string) error {
	client := r.AgentGateway.AgentgatewayAgentgateway().AgentgatewayParameters(namespace)

	obj, err := client.Get(ctx, name, metav1.GetOptions{})
	if err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("get agentgateway parameters: %w", err)
	}
	if apierrors.IsNotFound(err) {
		obj = &agentgatewayv1alpha1.AgentgatewayParameters{
			ObjectMeta: metav1.ObjectMeta{
				Name:      name,
				Namespace: namespace,
			},
		}
	}

	desiredService := &agentgatewayv1alpha1.KubernetesResourceOverlay{
		Spec: &apiextensionsv1.JSON{Raw: []byte(`{"type":"ClusterIP"}`)},
	}

	if obj.CreationTimestamp.IsZero() {
		obj.Spec.Service = desiredService
		if _, err := client.Create(ctx, obj, metav1.CreateOptions{}); err != nil {
			return fmt.Errorf("create agentgateway parameters: %w", err)
		}
		return nil
	}

	if reflect.DeepEqual(obj.Spec.Service, desiredService) {
		return nil
	}

	return retry.RetryOnConflict(
		retry.DefaultRetry,
		func() error {
			current, err := client.Get(ctx, name, metav1.GetOptions{})
			if err != nil {
				return fmt.Errorf("get agentgateway parameters for update: %w", err)
			}
			if reflect.DeepEqual(current.Spec.Service, desiredService) {
				return nil
			}
			current.Spec.Service = desiredService
			_, err = client.Update(ctx, current, metav1.UpdateOptions{})
			if err != nil {
				return fmt.Errorf("update agentgateway parameters: %w", err)
			}
			return nil
		},
	)
}

func (r *Reconciler) deleteAgentgatewayParameters(ctx context.Context, namespace, name string) error {
	err := r.AgentGateway.AgentgatewayAgentgateway().AgentgatewayParameters(namespace).Delete(
		ctx,
		name,
		metav1.DeleteOptions{},
	)
	if err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("delete agentgateway parameters: %w", err)
	}
	return nil
}

func (r *Reconciler) sandboxesForGuardrailChange(ctx context.Context, _ client.Object) []reconcile.Request {
	list := &agentzv1alpha1.SandboxList{}
	if err := r.List(ctx, list); err != nil {
		slog.ErrorContext(ctx, "list sandboxes for guardrail change", "err", err)
		return nil
	}
	requests := make([]reconcile.Request, 0, len(list.Items))
	for _, item := range list.Items {
		requests = append(requests, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(&item)})
	}
	return requests
}
