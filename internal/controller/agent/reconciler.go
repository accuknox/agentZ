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
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	wfv1 "github.com/argoproj/argo-workflows/v4/pkg/apis/workflow/v1alpha1"
	ciliumv2 "github.com/cilium/cilium/pkg/k8s/apis/cilium.io/v2"
	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	coordinationv1 "k8s.io/api/coordination/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/accuknox/agentz/internal/controller/ctrlutil"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	"github.com/accuknox/agentz/internal/resources"
	"github.com/accuknox/agentz/internal/sandboxutil"
	"github.com/accuknox/agentz/internal/scope"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// Reconciler reconciles an Agent object.
type Reconciler struct {
	client.Client
	// APIReader reads past the cache where a stale read is unsafe.
	APIReader     client.Reader
	Scheme        *runtime.Scheme
	Config        RuntimeConfig
	Bao           OpenBaoProvisioner
	GatewayClient *gatewayapi.ClientWithResponses
	TokenPath     string

	// provisioned holds the last successful OpenBao write for each sinjector.
	provisioned sync.Map
}

// +kubebuilder:rbac:groups=agentz.accuknox.com,resources=agents,verbs=get;list;watch;patch;update
// +kubebuilder:rbac:groups=agentz.accuknox.com,resources=agents,verbs=cancel-steps;cancel-workflow-run;create-dashboard;create-workflow;create-workflow-schedule;delete-dashboard;delete-workflow-schedule;delete-workflows;get-artifact;get-dashboard;get-steps;get-workflow;get-workflow-run;list-dashboards;list-workflow-runs;list-workflow-schedules;list-workflows;publish-dashboard-data;put-artifact;receive-steps;set-workflowrun-status;start-workflow-run;submit-steps;update-workflow-schedule
// +kubebuilder:rbac:groups=agentz.accuknox.com,resources=agents/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=agentz.accuknox.com,resources=agents/finalizers,verbs=update
// +kubebuilder:rbac:groups=agentz.accuknox.com,resources=sandboxes,verbs=get;list;watch
// +kubebuilder:rbac:groups=agentz.accuknox.com,resources=inferenceproviders;inferencepools,verbs=get;list;watch
// +kubebuilder:rbac:groups=agentz.accuknox.com,resources=skills,verbs=get;list;watch
// +kubebuilder:rbac:groups=agentz.accuknox.com,resources=workspaces,verbs=get;list;watch
// +kubebuilder:rbac:groups=agentz.accuknox.com,resources=tenants,verbs=get;list;watch
// +kubebuilder:rbac:groups=apps,resources=deployments,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=batch,resources=jobs,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups="",resources=services,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups="",resources=secrets,verbs=get;list;watch;create;update;patch
// +kubebuilder:rbac:groups="",resources=configmaps,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups="",resources=persistentvolumeclaims,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups="",resources=serviceaccounts,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=cilium.io,resources=ciliumnetworkpolicies,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=rbac.authorization.k8s.io,resources=roles;rolebindings,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=argoproj.io,resources=workflowtemplates,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=coordination.k8s.io,resources=leases,verbs=get;list;watch;create;update
// +kubebuilder:rbac:groups="",resources=pods,verbs=get;list;watch
// +kubebuilder:rbac:groups=agentz.accuknox.com,resources=workflowruns,verbs=get;list;watch

// Reconcile moves the cluster state toward the desired Agent state.
func (r *Reconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	agt := &agentzv1alpha1.Agent{}
	if err := r.Get(ctx, req.NamespacedName, agt); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}

	if !agt.DeletionTimestamp.IsZero() {
		return ctrl.Result{}, r.reconcileDelete(ctx, agt)
	}
	return r.reconcileSpec(ctx, agt)
}

func (r *Reconciler) reconcileDelete(ctx context.Context, agt *agentzv1alpha1.Agent) error {
	if !controllerutil.ContainsFinalizer(agt, sinjectorFinalizer) {
		return nil
	}
	if err := r.cleanupSinjector(ctx, agt); err != nil {
		return fmt.Errorf("cleanup sinjector: %w", err)
	}
	return ctrlutil.RemoveFinalizer(ctx, r.Client, agt, sinjectorFinalizer)
}

func (r *Reconciler) degraded(ctx context.Context, agt *agentzv1alpha1.Agent, step string, err error) error {
	updateErr := r.setDegradedStatus(ctx, client.ObjectKeyFromObject(agt), agt.Generation, err)
	if updateErr != nil {
		return fmt.Errorf("set degraded status: %w", updateErr)
	}
	return fmt.Errorf("%s: %w", step, err)
}

type deploymentInputs struct {
	claimUID     string
	sandbox      sandboxConfig
	tier         agentzv1alpha1.TierSpec
	opencode     []byte
	instructions []opencodeInstructionFile
}

func (r *Reconciler) reconcileSpec(ctx context.Context, agt *agentzv1alpha1.Agent) (ctrl.Result, error) {
	envCfg, err := r.resolveSandbox(ctx, agt)
	if err != nil {
		return ctrl.Result{}, r.degraded(ctx, agt, "resolve sandbox", err)
	}
	tier, err := r.Config.Tiers.ForNamespace(ctx, r.Client, agt.Namespace)
	if err != nil {
		return ctrl.Result{}, r.degraded(ctx, agt, "resolve tier", err)
	}
	opencodeCfg, instructionFiles, err := renderOpencodeConfig(agt, envCfg)
	if err != nil {
		return ctrl.Result{}, r.degraded(ctx, agt, "render opencode config", err)
	}
	cfg := deploymentInputs{
		sandbox:      envCfg,
		tier:         tier,
		opencode:     opencodeCfg,
		instructions: instructionFiles,
	}
	if err := r.reconcileResources(ctx, agt, &cfg); err != nil {
		return ctrl.Result{}, err
	}
	if err := ctrlutil.AddFinalizer(ctx, r.Client, agt, sinjectorFinalizer); err != nil {
		return ctrl.Result{}, err
	}

	return r.reconcileRuntime(ctx, agt, &cfg)
}

func (r *Reconciler) reconcileResources(ctx context.Context, agt *agentzv1alpha1.Agent, cfg *deploymentInputs) error {
	err := r.reconcileConfigMap(ctx, agt, string(cfg.opencode), cfg.instructions, cfg.sandbox.Skills)
	if err != nil {
		return r.degraded(ctx, agt, "reconcile configmap", err)
	}
	if err := r.reconcileImmutableSkillsBucketSecret(ctx, agt); err != nil {
		return r.degraded(ctx, agt, "reconcile immutable skills bucket secret", err)
	}
	if err := r.reconcileServiceAccount(ctx, agt, agt.Name, resourceLabels(agt)); err != nil {
		return r.degraded(ctx, agt, "reconcile agent serviceaccount", err)
	}
	if err := r.reconcileGatewayAccess(ctx, agt); err != nil {
		return r.degraded(ctx, agt, "reconcile agent gateway access", err)
	}
	if err := r.reconcileOpenCodeSecret(ctx, agt); err != nil {
		return r.degraded(ctx, agt, "reconcile opencode secret", err)
	}
	if err := r.reconcileBrowser(ctx, agt); err != nil {
		return r.degraded(ctx, agt, "reconcile browser", err)
	}
	if err := r.reconcileService(ctx, agt); err != nil {
		return r.degraded(ctx, agt, "reconcile service", err)
	}
	cfg.claimUID, err = r.reconcileClaim(ctx, agt)
	if err != nil {
		return r.degraded(ctx, agt, "reconcile agent pvcs", err)
	}
	return nil
}

func (r *Reconciler) reconcileRuntime(ctx context.Context, agt *agentzv1alpha1.Agent, cfg *deploymentInputs) (ctrl.Result, error) {
	lease, err := r.activityLease(ctx, agt)
	if err != nil {
		return ctrl.Result{}, r.degraded(ctx, agt, "get activity lease", err)
	}
	// A conflicting renewal can reject the sleep mark written by reconcileActivity.
	waking := wasAsleep(agt, lease)
	replicas, requeueAfter, err := r.reconcileActivity(ctx, agt, lease, cfg.tier.Agents.IdleTimeout.Duration)
	if err != nil {
		return ctrl.Result{}, r.degraded(ctx, agt, "reconcile activity", err)
	}
	state := runtimeState{awake: replicas > 0, waking: waking}
	failed := agt.Status.FailedWake()
	retry := lease.Annotations[agentzv1alpha1.AgentWakeRetryAnnotation]
	if state.awake && failed != "" && retry == failed {
		replicas, requeueAfter = 0, wakePoll
	}

	state.proxy, err = r.reconcileSinjector(ctx, agt, cfg.tier, replicas, cfg.sandbox.AllowedHosts)
	if err != nil {
		return ctrl.Result{}, r.degraded(ctx, agt, "reconcile sinjector", err)
	}
	// A rollout may resume interrupted work on startup and needs the proxy first.
	if replicas > 0 && !deploymentReady(state.proxy) && !state.waking {
		return r.reconcileStatus(ctx, agt, nil, state, 2*time.Second)
	}

	if err := r.reconcileEgressPolicy(ctx, agt, cfg.sandbox); err != nil {
		return ctrl.Result{}, r.degraded(ctx, agt, "reconcile egress policy", err)
	}
	blocked, err := r.reconcileSkillsJob(ctx, agt, cfg.sandbox.Skills, cfg.tier.Placement)
	if err != nil {
		return ctrl.Result{}, r.degraded(ctx, agt, "reconcile skills job", err)
	}

	// The sync Job writes into the Agent's ReadWriteOnce claim. Scaling to
	// zero frees the claim and keeps the template's environment.
	if blocked != nil {
		replicas = 0
	}
	if replicas > 0 {
		stopping, err := r.agentStopping(ctx, agt)
		if err != nil {
			return ctrl.Result{}, err
		}
		if stopping {
			replicas, requeueAfter = 0, wakePoll
		}
	}
	state.agent, err = r.reconcileDeployment(ctx, agt, cfg, replicas, state.awake)
	if err != nil {
		return ctrl.Result{}, r.degraded(ctx, agt, "reconcile deployment", err)
	}

	switch {
	case state.agent == nil:
		blocked = environmentBlocker(cfg.sandbox.EnvironmentReady)
	case cfg.sandbox.WorkspaceType != agentzv1alpha1.WorkspaceTypeCoding:
		environment := deploymentEnvironment(state.agent)
		if err := r.reconcileSteps(ctx, agt, cfg.tier, cfg.sandbox, environment); err != nil {
			return ctrl.Result{}, r.degraded(ctx, agt, "reconcile steps", err)
		}
	}

	return r.reconcileStatus(ctx, agt, blocked, state, requeueAfter)
}

func environmentBlocker(ready *metav1.Condition) *blocker {
	blocked := &blocker{
		reason:  agentzv1alpha1.ReasonEnvironmentNotReady,
		message: "Waiting for the Sandbox environment",
	}
	if ready != nil {
		blocked.message = ready.Message
		blocked.failed = ready.Reason == agentzv1alpha1.SandboxReasonEnvironmentBuildFailed
	}
	return blocked
}

func (r *Reconciler) reconcileStatus(ctx context.Context, agt *agentzv1alpha1.Agent, blocked *blocker, state runtimeState, requeueAfter time.Duration) (ctrl.Result, error) {
	waking, err := r.updateAgentStatus(ctx, client.ObjectKeyFromObject(agt), blocked, state)
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("update agent status: %w", err)
	}
	if waking && (requeueAfter == 0 || requeueAfter > wakePoll) {
		requeueAfter = wakePoll
	}
	return ctrl.Result{RequeueAfter: requeueAfter}, nil
}

// SetupWithManager sets up the controller with the Manager.
func (r *Reconciler) SetupWithManager(mgr ctrl.Manager) error {
	indexer := mgr.GetFieldIndexer()
	err := indexer.IndexField(context.Background(), &agentzv1alpha1.WorkflowRun{}, runningRunAgentIndex, runningRunAgent)
	if err != nil {
		return fmt.Errorf("index running workflow runs: %w", err)
	}
	err = indexer.IndexField(context.Background(), &agentzv1alpha1.StepRun{}, activeStepsAgentIndex, activeStepsAgent)
	if err != nil {
		return fmt.Errorf("index active step runs: %w", err)
	}
	return ctrl.NewControllerManagedBy(mgr).
		For(&agentzv1alpha1.Agent{}).
		Watches(&agentzv1alpha1.Sandbox{}, handler.EnqueueRequestsFromMapFunc(r.agentsForSandbox)).
		Watches(&agentzv1alpha1.InferenceProvider{}, handler.EnqueueRequestsFromMapFunc(r.agentsForInferenceProvider)).
		Watches(&agentzv1alpha1.InferencePool{}, handler.EnqueueRequestsFromMapFunc(r.agentsForInferencePool)).
		Watches(&agentzv1alpha1.Skill{}, handler.EnqueueRequestsFromMapFunc(r.agentsForSkill)).
		Watches(
			&agentzv1alpha1.Tenant{},
			handler.EnqueueRequestsFromMapFunc(r.agentsForTenant),
			builder.WithPredicates(resources.TierChanged),
		).
		Owns(&appsv1.Deployment{}).
		Owns(&batchv1.Job{}).
		Owns(&corev1.Service{}).
		Owns(&corev1.ConfigMap{}).
		Owns(&corev1.Secret{}).
		Watches(&corev1.Secret{}, handler.EnqueueRequestsFromMapFunc(r.agentsForCA)).
		Owns(&corev1.ServiceAccount{}).
		Owns(&rbacv1.Role{}).
		Owns(&rbacv1.RoleBinding{}).
		Owns(&ciliumv2.CiliumNetworkPolicy{}).
		Owns(&wfv1.WorkflowTemplate{}).
		Watches(&coordinationv1.Lease{}, handler.EnqueueRequestsFromMapFunc(r.agentForWake)).
		Watches(&corev1.Pod{}, handler.EnqueueRequestsFromMapFunc(agentForPod)).
		Named("agent").
		Complete(r)
}

func (r *Reconciler) agentsForCA(ctx context.Context, obj client.Object) []reconcile.Request {
	if obj.GetName() != r.Config.SinjectorCASecretName {
		return nil
	}
	var agents agentzv1alpha1.AgentList
	if err := r.List(ctx, &agents, client.InNamespace(obj.GetNamespace())); err != nil {
		slog.ErrorContext(ctx, "list agents for sinjector CA", "namespace", obj.GetNamespace(), "err", err)
		return nil
	}
	return agentRequests(agents.Items)
}

func (r *Reconciler) agentsForSandbox(ctx context.Context, obj client.Object) []reconcile.Request {
	sandbox := obj.(*agentzv1alpha1.Sandbox)
	agents := &agentzv1alpha1.AgentList{}
	err := r.List(ctx, agents, client.MatchingFields{sandboxutil.AgentBySandboxIndex: sandbox.Name})
	if err != nil {
		return nil
	}

	var requests []reconcile.Request
	for i := range agents.Items {
		agt := &agents.Items[i]
		namespace, err := scope.SelectedNamespace(ctx, r.Client, agt.Namespace, scope.Selection{
			Scope: agt.Spec.SandboxRef.Scope,
			Kind:  agentzv1alpha1.OrganizationResourceKindSandbox,
			Name:  agt.Spec.SandboxRef.Name,
		})
		if err != nil || namespace != sandbox.Namespace {
			continue
		}
		requests = append(requests, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(agt)})
	}
	return requests
}

func (r *Reconciler) agentsForInferenceProvider(ctx context.Context, obj client.Object) []reconcile.Request {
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
	return r.agentsForSandboxes(ctx, sandboxes)
}

func (r *Reconciler) agentsForInferencePool(ctx context.Context, obj client.Object) []reconcile.Request {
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
	return r.agentsForSandboxes(ctx, sandboxes)
}

func (r *Reconciler) agentsForSandboxes(ctx context.Context, sandboxes []agentzv1alpha1.Sandbox) []reconcile.Request {
	requests := make([]reconcile.Request, 0, len(sandboxes))
	for i := range sandboxes {
		requests = append(requests, r.agentsForSandbox(ctx, &sandboxes[i])...)
	}
	return requests
}

func (r *Reconciler) agentsForSkill(ctx context.Context, obj client.Object) []reconcile.Request {
	agents := &agentzv1alpha1.AgentList{}
	if err := r.List(ctx, agents); err != nil {
		return nil
	}
	target := client.ObjectKeyFromObject(obj)
	references := func(namespace string, refs []agentzv1alpha1.ResourceReference) bool {
		return slices.ContainsFunc(refs, func(ref agentzv1alpha1.ResourceReference) bool {
			key, err := r.skillKey(ctx, namespace, ref)
			return err == nil && key == target
		})
	}
	var requests []reconcile.Request
	for i := range agents.Items {
		agt := &agents.Items[i]
		referenced := references(agt.Namespace, agt.Spec.Skills)
		if !referenced {
			sandbox, err := r.agentSandbox(ctx, agt)
			referenced = err == nil && references(sandbox.Namespace, sandbox.Spec.Skills)
		}
		if referenced {
			requests = append(requests, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(agt)})
		}
	}
	return requests
}

func (r *Reconciler) agentsForTenant(ctx context.Context, obj client.Object) []reconcile.Request {
	agents, err := scope.TenantAgents(ctx, r.Client, obj.GetName())
	if err != nil {
		slog.ErrorContext(ctx, "list Agents for Tenant", slog.String("tenant", obj.GetName()), slog.Any("err", err))
		return nil
	}
	return agentRequests(agents)
}

func agentRequests(agents []agentzv1alpha1.Agent) []reconcile.Request {
	requests := make([]reconcile.Request, 0, len(agents))
	for i := range agents {
		requests = append(requests, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(&agents[i])})
	}
	return requests
}

func (r *Reconciler) reconcileClaim(ctx context.Context, agt *agentzv1alpha1.Agent) (string, error) {
	nixPVC := &corev1.PersistentVolumeClaim{
		ObjectMeta: metav1.ObjectMeta{
			Name:      agt.Name + "-nix",
			Namespace: agt.Namespace,
		},
	}
	_, err := controllerutil.CreateOrPatch(ctx, r.Client, nixPVC, func() error {
		nixPVC.Labels = resourceLabels(agt)
		nixPVC.Spec.AccessModes = []corev1.PersistentVolumeAccessMode{
			corev1.ReadWriteOnce,
		}
		nixPVC.Spec.Resources.Requests = corev1.ResourceList{
			corev1.ResourceStorage: agt.Spec.NixStoreSize,
		}
		return ctrl.SetControllerReference(agt, nixPVC, r.Scheme)
	})
	if err != nil {
		return "", fmt.Errorf("ensure agent nix pvc: %w", err)
	}

	return string(nixPVC.UID), nil
}

func (r *Reconciler) proxyAddress(agt *agentzv1alpha1.Agent) string {
	return fmt.Sprintf("http://%s.%s.svc.cluster.local:4096", sinjectorName(agt), agt.Namespace)
}
