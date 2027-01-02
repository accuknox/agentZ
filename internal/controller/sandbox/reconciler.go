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

// Package sandbox reconciles Sandboxes: their environments and the MCP and
// inference gateways of their namespaces.
package sandbox

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	agentgatewayv1alpha1 "github.com/agentgateway/agentgateway/controller/api/v1alpha1/agentgateway"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/util/retry"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	"sigs.k8s.io/controller-runtime/pkg/source"
	gwv1 "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/accuknox/agentz/internal/controller/ctrlutil"
	"github.com/accuknox/agentz/internal/environment"
	"github.com/accuknox/agentz/internal/inference"
	"github.com/accuknox/agentz/internal/mcp"
	"github.com/accuknox/agentz/internal/networkpolicy"
	"github.com/accuknox/agentz/internal/resources"
	"github.com/accuknox/agentz/internal/runtime/configuration"
	"github.com/accuknox/agentz/internal/sandboxutil"
	"github.com/accuknox/agentz/internal/scope"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// Reconciler reconciles Sandbox lifecycle protection and MCP runtime.
type Reconciler struct {
	client.Client
	Scheme                 *runtime.Scheme
	TraceBackend           TraceBackend
	InferenceMaxBufferSize *agentgatewayv1alpha1.ByteSize
	GuardrailStoreName     string
	// Destinations limits the hosts tenants may name on this cluster.
	Destinations   networkpolicy.Destinations
	Environments   *environment.Environments
	ProxyResources corev1.ResourceRequirements
	Tiers          resources.Tiers
}

const (
	agentGatewayControlPlaneName      = "agentgateway"
	agentGatewayControlPlaneNamespace = "agentgateway-system"
	agentGatewayControlPlanePort      = 9978
)

// +kubebuilder:rbac:groups=agentz.accuknox.com,resources=sandboxes,verbs=get;list;watch;patch;delete
// +kubebuilder:rbac:groups=agentz.accuknox.com,resources=sandboxes/finalizers,verbs=update
// +kubebuilder:rbac:groups=agentz.accuknox.com,resources=sandboxes/status,verbs=get;patch;update
// +kubebuilder:rbac:groups=agentz.accuknox.com,resources=agents,verbs=get;list;watch
// +kubebuilder:rbac:groups=agentz.accuknox.com,resources=mcpconnections,verbs=get;list;watch
// +kubebuilder:rbac:groups=agentz.accuknox.com,resources=inferenceproviders;inferencepools,verbs=get;list;watch
// +kubebuilder:rbac:groups=agentz.accuknox.com,resources=workspaces,verbs=get;list;watch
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
	if configuration.Staged(sandbox) {
		return ctrlutil.CollectStage(ctx, r.Client, sandbox)
	}
	if !sandbox.DeletionTimestamp.IsZero() {
		return ctrl.Result{}, r.reconcileDelete(ctx, sandbox)
	}

	if err := ctrlutil.AddFinalizer(ctx, r.Client, sandbox, mcp.SandboxFinalizer); err != nil {
		return ctrl.Result{}, err
	}
	return r.reconcileSpec(ctx, sandbox)
}

func (r *Reconciler) reconcileDelete(ctx context.Context, sandbox *agentzv1alpha1.Sandbox) error {
	reader := scope.Snapshot(r.Client)
	agents, err := referencingAgents(ctx, reader, sandbox)
	if err != nil {
		return fmt.Errorf("find referencing agent: %w", err)
	}
	if len(agents) > 0 {
		return fmt.Errorf("sandbox %q is referenced by agent %q", sandbox.Name, agents[0].Name)
	}
	if err := r.deleteStaleInferenceRuntime(ctx, sandbox, nil, nil); err != nil {
		return err
	}
	if err := r.reconcileInferenceGateway(ctx, reader, sandbox.Namespace); err != nil {
		return err
	}
	return ctrlutil.RemoveFinalizer(ctx, r.Client, sandbox, mcp.SandboxFinalizer)
}

func (r *Reconciler) reconcileSpec(ctx context.Context, sandbox *agentzv1alpha1.Sandbox) (ctrl.Result, error) {
	inferenceReady, err := r.reconcileInference(ctx, sandbox)
	if err != nil {
		return ctrl.Result{}, errors.Join(err, r.updateStatus(ctx, sandbox, false, nil))
	}

	if err := r.reconcileMCP(ctx, sandbox); err != nil {
		return ctrl.Result{}, errors.Join(err, r.updateStatus(ctx, sandbox, inferenceReady, nil))
	}
	// Build with the current defaults even when the spec predates them.
	env, err := r.Environments.Ensure(ctx, DefaultPackagesForWebhook(sandbox.Spec.Packages))
	if err != nil {
		err = fmt.Errorf("ensure environment: %w", err)
		return ctrl.Result{}, errors.Join(err, r.updateStatus(ctx, sandbox, inferenceReady, nil))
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

func (r *Reconciler) reconcileMCP(ctx context.Context, sandbox *agentzv1alpha1.Sandbox) error {
	reader := scope.Snapshot(r.Client)
	conns, err := mcp.LoadConnections(ctx, reader, sandbox)
	if err != nil {
		return err
	}
	if len(conns) == 0 {
		if err := r.cleanupSandboxRuntime(ctx, sandbox); err != nil {
			return err
		}
	}
	if err := r.reconcileGateway(ctx, reader, sandbox.Namespace); err != nil {
		return err
	}
	if len(conns) == 0 {
		return nil
	}
	if err := r.reconcileBackend(ctx, sandbox, conns); err != nil {
		return err
	}
	return r.reconcileRoute(ctx, reader, sandbox)
}

// referencingAgents resolves explicit scope because Sandbox names are only
// unique within their target namespace, while the Agent index is cluster-wide.
func referencingAgents(ctx context.Context, reader client.Reader, sandbox *agentzv1alpha1.Sandbox) ([]agentzv1alpha1.Agent, error) {
	agents := &agentzv1alpha1.AgentList{}
	err := reader.List(ctx, agents, client.MatchingFields{sandboxutil.AgentBySandboxIndex: sandbox.Name})
	if err != nil {
		return nil, err
	}

	matched := make([]agentzv1alpha1.Agent, 0, len(agents.Items))
	for i := range agents.Items {
		agt := &agents.Items[i]
		namespace, err := scope.SelectedNamespace(ctx, reader, agt.Namespace, scope.Selection{
			Scope: agt.Spec.SandboxRef.Scope,
			Kind:  agentzv1alpha1.OrganizationResourceKindSandbox,
			Name:  agt.Spec.SandboxRef.Name,
		})
		if err != nil {
			return nil, fmt.Errorf("resolve Agent Sandbox scope: %w", err)
		}
		if namespace == sandbox.Namespace {
			matched = append(matched, *agt)
		}
	}
	slices.SortFunc(matched, func(a, b agentzv1alpha1.Agent) int {
		if order := strings.Compare(a.Namespace, b.Namespace); order != 0 {
			return order
		}
		return strings.Compare(a.Name, b.Name)
	})
	return matched, nil
}

// updateStatus computes spec-derived counters and persists them to status
// with env, when known.
func (r *Reconciler) updateStatus(ctx context.Context, sandbox *agentzv1alpha1.Sandbox, inferenceReady bool, env *environment.Environment) error {
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		current := &agentzv1alpha1.Sandbox{}
		key := types.NamespacedName{Namespace: sandbox.Namespace, Name: sandbox.Name}
		if err := r.Get(ctx, key, current); err != nil {
			return client.IgnoreNotFound(err)
		}
		stale := current.UID != sandbox.UID || current.Generation != sandbox.Generation
		if stale || configuration.Staged(current) {
			return nil
		}
		status := current.Status.DeepCopy()
		status.PackageCount = len(current.Spec.Packages)
		status.AllowedHostCount = len(current.Spec.AllowedHosts)
		status.MCPRefCount = len(current.Spec.MCPConnectionRefs)
		status.ModelCount = len(current.Spec.Inference.Models)
		status.InferenceReady = inferenceReady
		status.GuardrailRevision = sandbox.Status.GuardrailRevision
		if env != nil {
			status.Environment = agentzv1alpha1.SandboxEnvironment{
				Hash:  env.Hash,
				Image: env.Image,
			}
			condition := ctrlutil.Condition(
				sandbox.Generation,
				agentzv1alpha1.SandboxConditionEnvironmentReady,
				metav1.ConditionFalse,
				agentzv1alpha1.SandboxReasonEnvironmentBuilding,
				"The environment build is queued or running.",
			)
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
		return ctrlutil.PatchStatus(ctx, r.Client, current, &current.Status, status)
	})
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
			&agentzv1alpha1.Workspace{},
			handler.EnqueueRequestsFromMapFunc(r.sandboxesForWorkspace),
			builder.WithPredicates(predicate.GenerationChangedPredicate{}),
		).
		Watches(&agentzv1alpha1.InferenceProvider{}, handler.EnqueueRequestsFromMapFunc(r.sandboxesForInferenceProvider)).
		Watches(&agentzv1alpha1.InferencePool{}, handler.EnqueueRequestsFromMapFunc(r.sandboxesForInferencePool)).
		Watches(&gwv1.Gateway{}, handler.EnqueueRequestsFromMapFunc(r.sandboxesForInferenceGateway)).
		Owns(&gwv1.HTTPRoute{}).
		Watches(&agentgatewayv1alpha1.AgentgatewayPolicy{}, handler.EnqueueRequestsFromMapFunc(r.sandboxesForInferencePolicy)).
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
	return sandboxRequests(sandboxes.Items)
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
			requests = append(requests, reconcile.Request{
				NamespacedName: client.ObjectKeyFromObject(&sandboxes.Items[i]),
			})
		}
	}
	return requests
}

func (r *Reconciler) sandboxesForWorkspace(ctx context.Context, obj client.Object) []reconcile.Request {
	return r.inferenceSandboxRequests(ctx, obj.GetName())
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
		requests = append(requests, reconcile.Request{
			NamespacedName: types.NamespacedName{
				Namespace: namespace,
				Name:      sandboxes.Items[i].Name,
			},
		})
	}
	return requests
}

func (r *Reconciler) sandboxesForInferenceProvider(ctx context.Context, obj client.Object) []reconcile.Request {
	provider := obj.(*agentzv1alpha1.InferenceProvider)
	sandboxes, err := ctrlutil.ProviderSandboxes(ctx, r.Client, provider)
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
	return sandboxRequests(sandboxes)
}

func (r *Reconciler) sandboxesForInferencePool(ctx context.Context, obj client.Object) []reconcile.Request {
	pool := obj.(*agentzv1alpha1.InferencePool)
	sandboxes, err := ctrlutil.PoolSandboxes(ctx, r.Client, pool)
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
	return sandboxRequests(sandboxes)
}

func sandboxRequests(sandboxes []agentzv1alpha1.Sandbox) []reconcile.Request {
	requests := make([]reconcile.Request, len(sandboxes))
	for i := range sandboxes {
		requests[i] = reconcile.Request{NamespacedName: client.ObjectKeyFromObject(&sandboxes[i])}
	}
	return requests
}

func (r *Reconciler) sandboxForAgent(ctx context.Context, obj client.Object) []reconcile.Request {
	agt := obj.(*agentzv1alpha1.Agent)
	ref := agt.Spec.SandboxRef
	if ref.Name == "" {
		return nil
	}
	namespace, err := scope.SelectedNamespace(ctx, r.Client, agt.Namespace, scope.Selection{
		Scope: ref.Scope,
		Kind:  agentzv1alpha1.OrganizationResourceKindSandbox,
		Name:  ref.Name,
	})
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
	sandboxes, err := ctrlutil.MCPConnectionSandboxes(ctx, r.Client, client.ObjectKeyFromObject(obj))
	if err != nil {
		slog.ErrorContext(
			ctx,
			"list sandboxes for mcp connection",
			slog.String("namespace", obj.GetNamespace()),
			slog.String("mcpConnection", obj.GetName()),
			slog.Any("err", err),
		)
		return nil
	}
	return sandboxRequests(sandboxes)
}

func (r *Reconciler) sandboxesForGuardrailChange(ctx context.Context, _ client.Object) []reconcile.Request {
	sandboxes := &agentzv1alpha1.SandboxList{}
	if err := r.List(ctx, sandboxes); err != nil {
		slog.ErrorContext(ctx, "list sandboxes for guardrail change", slog.Any("err", err))
		return nil
	}
	return sandboxRequests(sandboxes.Items)
}
