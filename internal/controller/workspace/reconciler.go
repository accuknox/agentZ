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

// Package workspace provisions the Kubernetes namespace owned by a Workspace.
package workspace

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"time"

	cmapi "github.com/cert-manager/cert-manager/pkg/apis/certmanager/v1"
	cmclientset "github.com/cert-manager/cert-manager/pkg/client/clientset/versioned"
	ciliumv2 "github.com/cilium/cilium/pkg/k8s/apis/cilium.io/v2"
	slimv1 "github.com/cilium/cilium/pkg/k8s/slim/k8s/apis/meta/v1"
	ciliumlabels "github.com/cilium/cilium/pkg/labels"
	ciliumpolicyapi "github.com/cilium/cilium/pkg/policy/api"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/util/retry"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/accuknox/agentz/internal/controller/ctrlutil"
	"github.com/accuknox/agentz/internal/controller/gatewayrbac"
	"github.com/accuknox/agentz/internal/controller/sinjectorca"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	"github.com/accuknox/agentz/internal/gwreq"
	"github.com/accuknox/agentz/internal/networkpolicy"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

var errNetworkPolicyInvalid = errors.New("workspace network policy is invalid")

// Reconciler reconciles a Workspace object.
type Reconciler struct {
	client.Client
	// CustomerCluster keeps Workspace state off the control plane.
	CustomerCluster                bool
	Direct                         client.Client
	CertClient                     cmclientset.Interface
	GatewayClient                  *gatewayapi.ClientWithResponses
	Scheme                         *runtime.Scheme
	TokenPath                      string
	SinjectorCASecretName          string
	ClusterIssuerName              string
	GatewayServiceAccountName      string
	GatewayServiceAccountNamespace string
	SkillsS3Target                 networkpolicy.Target
	// RegistryPullSecret is copied into every Workspace namespace when set.
	RegistryPullSecret client.ObjectKey
}

// +kubebuilder:rbac:groups=agentz.accuknox.com,resources=workspaces,verbs=get;list;watch
// +kubebuilder:rbac:groups=agentz.accuknox.com,resources=workspaces/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=agentz.accuknox.com,resources=tenants,verbs=get;list;watch
// +kubebuilder:rbac:groups="",resources=namespaces,verbs=get;list;watch;create;update;patch
// +kubebuilder:rbac:groups=cilium.io,resources=ciliumnetworkpolicies,verbs=get;list;watch;create;update;patch
// +kubebuilder:rbac:groups=cert-manager.io,resources=certificates,verbs=get;list;watch;create;update;patch
// +kubebuilder:rbac:groups=rbac.authorization.k8s.io,resources=roles;rolebindings,verbs=get;list;watch;create;update;patch
// +kubebuilder:rbac:groups="",resources=secrets,verbs=get;list;watch;create;update;patch;delete

// Reconcile creates the deterministic namespace for a Workspace.
func (r *Reconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	var workspace agentzv1alpha1.Workspace
	err := r.Get(ctx, req.NamespacedName, &workspace)
	if apierrors.IsNotFound(err) {
		return ctrl.Result{}, nil
	}
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("get workspace: %w", err)
	}
	if !workspace.DeletionTimestamp.IsZero() {
		return ctrl.Result{}, nil
	}

	return r.reconcileSpec(ctx, &workspace)
}

func (r *Reconciler) reconcileSpec(ctx context.Context, workspace *agentzv1alpha1.Workspace) (ctrl.Result, error) {
	attempt := workspace.Spec.ProvisioningAttempt
	expected := agentzv1alpha1.ScopeNamespace(agentzv1alpha1.ResourceScopeWorkspace, workspace.Spec.WorkspaceID)
	if workspace.Name != expected {
		cause := fmt.Errorf("workspace name must equal deterministic namespace %q", expected)
		reason := agentzv1alpha1.WorkspaceReasonIdentityInvalid
		return r.failWorkspace(ctx, workspace, attempt, reason, "workspace identity is invalid", cause)
	}
	state := workspace.Status.State
	terminal := state == agentzv1alpha1.WorkspaceStateReady || state == agentzv1alpha1.WorkspaceStateFailed
	changed := r.CustomerCluster && workspace.Status.ObservedGeneration != workspace.Generation
	if workspace.Status.ObservedAttempt != attempt || !terminal || changed {
		state = agentzv1alpha1.WorkspaceStateProvisioning
		reason := agentzv1alpha1.WorkspaceReasonProvisioning
		message := "workspace infrastructure provisioning is in progress"
		err := r.updateLifecycleStatus(ctx, workspace.Name, attempt, state, reason, message)
		if err != nil {
			return ctrl.Result{}, fmt.Errorf("mark workspace provisioning: %w", err)
		}
	}
	pending := func(reason, message string) (ctrl.Result, error) {
		var err error
		if state == agentzv1alpha1.WorkspaceStateProvisioning {
			err = r.updateLifecycleStatus(ctx, workspace.Name, attempt, state, reason, message)
		}
		return ctrl.Result{RequeueAfter: 2 * time.Second}, err
	}
	tenant, err := r.readyTenant(ctx, workspace.Spec.OrganizationID)
	if err != nil {
		return pending(agentzv1alpha1.WorkspaceReasonTenantUnavailable, "Organisation infrastructure is not ready")
	}
	labels := map[string]string{
		agentzv1alpha1.TenantManagedByLabel:      agentzv1alpha1.TenantManagedByValue,
		agentzv1alpha1.WorkspaceNameLabel:        workspace.Name,
		agentzv1alpha1.TenantOrganizationIDLabel: tenant.Name,
	}
	err = ctrlutil.ReconcileNamespace(ctx, r.Direct, r.Scheme, workspace, labels, map[string]string{
		agentzv1alpha1.WorkspaceIDAnnotation:          workspace.Spec.WorkspaceID,
		agentzv1alpha1.TenantOrganizationIDAnnotation: workspace.Spec.OrganizationID,
	})
	if errors.Is(err, ctrlutil.ErrNamespaceConflict) {
		reason := agentzv1alpha1.WorkspaceReasonNamespaceConflict
		message := "workspace namespace identity conflicts with an existing resource"
		return r.failWorkspace(ctx, workspace, attempt, reason, message, err)
	}
	if err != nil {
		return pending(agentzv1alpha1.WorkspaceReasonProvisioning, "workspace namespace is not ready")
	}
	owner := *metav1.NewControllerRef(workspace, agentzv1alpha1.SchemeGroupVersion.WithKind("Workspace"))
	err = gatewayrbac.Reconcile(ctx, r.Direct, gatewayrbac.Config{
		Namespace:               workspace.Name,
		ServiceAccountName:      r.GatewayServiceAccountName,
		ServiceAccountNamespace: r.GatewayServiceAccountNamespace,
		Labels:                  labels,
		Owner:                   owner,
	})
	if err != nil {
		return pending(agentzv1alpha1.WorkspaceReasonProvisioning, "workspace scoped access is not ready")
	}
	if err := r.reconcileRegistryPullSecret(ctx, workspace, labels); err != nil {
		return pending(agentzv1alpha1.WorkspaceReasonProvisioning, "workspace registry pull Secret is not ready")
	}
	if workspace.Spec.Type != agentzv1alpha1.WorkspaceTypeCoding {
		if err := r.reconcileStepExecutor(ctx, workspace, labels); err != nil {
			return pending(agentzv1alpha1.WorkspaceReasonProvisioning, "workspace step executor is not ready")
		}
	}
	err = r.reconcileIsolationPolicy(ctx, workspace, tenant)
	if errors.Is(err, errNetworkPolicyInvalid) {
		reason := agentzv1alpha1.WorkspaceReasonNetworkPolicyInvalid
		return r.failWorkspace(ctx, workspace, attempt, reason, "workspace network isolation policy is invalid", err)
	}
	if err != nil {
		return pending(agentzv1alpha1.WorkspaceReasonNetworkPolicyPending, "workspace network isolation is not ready")
	}
	certReady, err := sinjectorca.Reconcile(ctx, r.CertClient, sinjectorca.Config{
		Name:      r.SinjectorCASecretName,
		Namespace: workspace.Name,
		Issuer:    r.ClusterIssuerName,
		Labels:    labels,
		Owner:     owner,
	})
	if errors.Is(err, sinjectorca.ErrOwnershipConflict) {
		reason := agentzv1alpha1.WorkspaceReasonCertificateInvalid
		return r.failWorkspace(ctx, workspace, attempt, reason, "workspace certificate could not be reconciled safely", err)
	}
	if err != nil || !certReady {
		return pending(agentzv1alpha1.WorkspaceReasonCertificatePending, "workspace certificate is not ready")
	}
	return ctrl.Result{}, r.reconcileStatus(ctx, workspace, state)
}

// Hosted reports readiness to the gateway before recording it. On workers the
// runtime reads local status, so an offline control plane cannot block progress.
func (r *Reconciler) reconcileStatus(ctx context.Context, workspace *agentzv1alpha1.Workspace, state agentzv1alpha1.WorkspaceState) error {
	if state != agentzv1alpha1.WorkspaceStateProvisioning {
		return nil
	}
	attempt := workspace.Spec.ProvisioningAttempt
	err := r.reportLifecycleState(ctx, workspace, attempt, gatewayapi.UpdateWorkspaceLifecycleRequestStateReady, nil)
	if err != nil {
		return err
	}
	ready, reason := agentzv1alpha1.WorkspaceStateReady, agentzv1alpha1.WorkspaceReasonInfrastructureReady
	err = r.updateLifecycleStatus(ctx, workspace.Name, attempt, ready, reason, "workspace infrastructure is ready")
	if err != nil {
		return fmt.Errorf("mark workspace ready: %w", err)
	}
	return nil
}

// SetupWithManager sets up the controller with the Manager.
func (r *Reconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&agentzv1alpha1.Workspace{}, builder.WithPredicates(predicate.GenerationChangedPredicate{})).
		Owns(&corev1.Namespace{}).
		Owns(&ciliumv2.CiliumNetworkPolicy{}).
		Owns(&cmapi.Certificate{}).
		Owns(&rbacv1.Role{}).
		Owns(&rbacv1.RoleBinding{}).
		Owns(&corev1.ServiceAccount{}).
		Owns(&corev1.Secret{}).
		Watches(&corev1.Secret{}, handler.EnqueueRequestsFromMapFunc(r.workspacesForRegistryPullSecret)).
		Named("workspace").
		Complete(r)
}

func (r *Reconciler) workspacesForRegistryPullSecret(ctx context.Context, secret client.Object) []reconcile.Request {
	if client.ObjectKeyFromObject(secret) != r.RegistryPullSecret {
		return nil
	}
	var workspaces agentzv1alpha1.WorkspaceList
	if err := r.List(ctx, &workspaces); err != nil {
		logf.FromContext(ctx).Error(err, "list workspaces for registry pull Secret")
		return nil
	}
	requests := make([]reconcile.Request, len(workspaces.Items))
	for i, workspace := range workspaces.Items {
		requests[i].Name = workspace.Name
	}
	return requests
}

// reconcileRegistryPullSecret keeps the Workspace's copy of the registry pull
// Secret, which only kubelet reads through imagePullSecrets.
func (r *Reconciler) reconcileRegistryPullSecret(ctx context.Context, workspace *agentzv1alpha1.Workspace, labels map[string]string) error {
	pull := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      agentzv1alpha1.WorkspaceRegistryPullSecretName,
			Namespace: workspace.Name,
		},
	}
	if r.RegistryPullSecret.Name == "" {
		if err := r.Direct.Delete(ctx, pull); client.IgnoreNotFound(err) != nil {
			return fmt.Errorf("delete registry pull Secret: %w", err)
		}
		return nil
	}
	source := &corev1.Secret{}
	if err := r.Get(ctx, r.RegistryPullSecret, source); err != nil {
		return fmt.Errorf("get registry pull Secret: %w", err)
	}
	_, err := controllerutil.CreateOrPatch(ctx, r.Direct, pull, func() error {
		pull.Labels = maps.Clone(labels)
		pull.Type = source.Type
		pull.Data = source.Data
		return controllerutil.SetControllerReference(workspace, pull, r.Scheme)
	})
	if err != nil {
		return fmt.Errorf("reconcile registry pull Secret: %w", err)
	}
	return nil
}

func (r *Reconciler) readyTenant(ctx context.Context, organizationID string) (*agentzv1alpha1.Tenant, error) {
	name := agentzv1alpha1.ScopeNamespace(agentzv1alpha1.ResourceScopeOrganisation, organizationID)
	var tenant agentzv1alpha1.Tenant
	if err := r.Direct.Get(ctx, client.ObjectKey{Name: name}, &tenant); err != nil {
		return nil, fmt.Errorf("get organization tenant %q: %w", name, err)
	}
	if tenant.Spec.OrganizationID != organizationID {
		return nil, fmt.Errorf("organization tenant %q has a different organization ID", name)
	}

	ready := apimeta.FindStatusCondition(tenant.Status.Conditions, agentzv1alpha1.TenantConditionReady)
	if ready == nil || ready.Status != metav1.ConditionTrue {
		return nil, fmt.Errorf("organization tenant %q is not ready", name)
	}
	conditionStale := ready.ObservedGeneration != tenant.Generation
	statusStale := tenant.Status.ObservedGeneration != tenant.Generation
	if conditionStale || statusStale {
		return nil, fmt.Errorf("organization tenant %q has not observed its current generation", name)
	}
	if tenant.Status.Namespace != name {
		return nil, fmt.Errorf("organization tenant %q has namespace %q", name, tenant.Status.Namespace)
	}
	return &tenant, nil
}

func (r *Reconciler) reconcileIsolationPolicy(ctx context.Context, workspace *agentzv1alpha1.Workspace, tenant *agentzv1alpha1.Tenant) error {
	namespace := &corev1.Namespace{}
	key := client.ObjectKey{Name: workspace.Name}
	if err := r.Direct.Get(ctx, key, namespace); err != nil {
		return err
	}
	if err := networkpolicy.ReconcileRuntimeIsolation(ctx, r.Direct, namespace); err != nil {
		return err
	}
	skillsJobs := ciliumpolicyapi.NewESFromK8sLabelSelector(ciliumlabels.LabelSourceK8sKeyPrefix, &slimv1.LabelSelector{
		MatchExpressions: []slimv1.LabelSelectorRequirement{{
			Key:      agentzv1alpha1.AgentSkillsJobLabel,
			Operator: slimv1.LabelSelectorOpExists,
		}},
	})
	gateway := ciliumpolicyapi.NewESFromLabels(
		ciliumlabels.NewLabel("io.kubernetes.pod.namespace", r.GatewayServiceAccountNamespace, ciliumlabels.LabelSourceK8s),
		ciliumlabels.NewLabel("io.cilium.k8s.policy.serviceaccount", r.GatewayServiceAccountName, ciliumlabels.LabelSourceK8s),
	)
	skillsRule := (&ciliumpolicyapi.Rule{
		Description:      "Restrict skill sync Jobs to the configured Skill store.",
		EndpointSelector: skillsJobs,
		Egress:           networkpolicy.ExternalEgress([]networkpolicy.Target{r.SkillsS3Target}),
	}).WithEnableDefaultDeny(true, true)
	gatewayIngress := networkpolicy.TCPIngress([]ciliumpolicyapi.EndpointSelector{gateway}, "4096", "4097")
	isolation := &ciliumv2.CiliumNetworkPolicy{
		ObjectMeta: metav1.ObjectMeta{
			Name:      agentzv1alpha1.WorkspaceIsolationPolicyName,
			Namespace: workspace.Name,
		},
		Spec: networkpolicy.Infrastructure("Isolate Agents while allowing Workspace infrastructure and DNS.", gatewayIngress),
	}
	agentRule := networkpolicy.AgentIngress(isolation.Spec, r.GatewayServiceAccountNamespace, r.GatewayServiceAccountName)
	policies := []*ciliumv2.CiliumNetworkPolicy{
		// Install Agent ingress before the existing policy stops selecting Agents.
		{
			ObjectMeta: metav1.ObjectMeta{
				Name:      networkpolicy.AgentRuntimePolicyName,
				Namespace: workspace.Name,
			},
			Spec: agentRule,
		},
		isolation,
		{
			ObjectMeta: metav1.ObjectMeta{
				Name:      agentzv1alpha1.WorkspaceSkillsPolicyName,
				Namespace: workspace.Name,
			},
			Spec: skillsRule,
		},
	}
	if workspace.Spec.Type != agentzv1alpha1.WorkspaceTypeCoding {
		stepRule := &ciliumpolicyapi.Rule{
			Description: "Let Argo's executor in step pods reach the Kubernetes API.",
			EndpointSelector: ciliumpolicyapi.NewESFromK8sLabelSelector(
				ciliumlabels.LabelSourceK8sKeyPrefix,
				&slimv1.LabelSelector{
					MatchLabels: map[string]string{
						agentzv1alpha1.ArgoInstanceIDLabel: agentzv1alpha1.ArgoInstanceID,
					},
					MatchExpressions: []slimv1.LabelSelectorRequirement{{
						Key:      agentzv1alpha1.StepRunUIDLabel,
						Operator: slimv1.LabelSelectorOpExists,
					}},
				},
			),
			Egress: []ciliumpolicyapi.EgressRule{networkpolicy.KubeAPIServerEgress()},
		}
		policies = append(policies, &ciliumv2.CiliumNetworkPolicy{
			ObjectMeta: metav1.ObjectMeta{
				Name:      agentzv1alpha1.StepPolicyName,
				Namespace: workspace.Name,
			},
			Spec: stepRule,
		})
	}

	for _, policy := range policies {
		// Sanitize mutates selectors and protocol casing, so validate a copy
		// before storing the controller's canonical policy.
		err := policy.Spec.DeepCopy().Sanitize()
		if err != nil {
			return fmt.Errorf("%w: validate %q: %v", errNetworkPolicyInvalid, policy.Name, err)
		}
	}

	for _, policy := range policies {
		spec := policy.Spec
		_, err := controllerutil.CreateOrPatch(ctx, r.Direct, policy, func() error {
			if policy.Labels == nil {
				policy.Labels = map[string]string{}
			}
			policy.Labels[agentzv1alpha1.TenantManagedByLabel] = agentzv1alpha1.TenantManagedByValue
			policy.Labels[agentzv1alpha1.WorkspaceNameLabel] = workspace.Name
			policy.Labels[agentzv1alpha1.TenantOrganizationIDLabel] = tenant.Name
			policy.Spec = spec
			policy.Specs = nil
			return controllerutil.SetControllerReference(workspace, policy, r.Scheme)
		})
		if err != nil {
			return fmt.Errorf("reconcile workspace network policy: %w", err)
		}
	}
	return nil
}

func (r *Reconciler) failWorkspace(ctx context.Context, workspace *agentzv1alpha1.Workspace, attempt int64, reason, message string, cause error) (ctrl.Result, error) {
	logf.FromContext(ctx).Error(cause, "workspace namespace provisioning failed", "workspace", workspace.Name, "attempt", attempt)
	state := gatewayapi.UpdateWorkspaceLifecycleRequestStateFailed
	failureReason := "Workspace setup failed. Retry provisioning or contact an administrator."
	if err := r.reportLifecycleState(ctx, workspace, attempt, state, &failureReason); err != nil {
		return ctrl.Result{}, err
	}
	err := r.updateLifecycleStatus(ctx, workspace.Name, attempt, agentzv1alpha1.WorkspaceStateFailed, reason, message)
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("mark workspace failed: %w", err)
	}
	return ctrl.Result{}, nil
}

func (r *Reconciler) reportLifecycleState(ctx context.Context, workspace *agentzv1alpha1.Workspace, attempt int64, state gatewayapi.UpdateWorkspaceLifecycleRequestState, failureReason *string) error {
	if r.CustomerCluster {
		return nil
	}
	tenantNamespace := agentzv1alpha1.ScopeNamespace(agentzv1alpha1.ResourceScopeOrganisation, workspace.Spec.OrganizationID)
	resp, err := r.GatewayClient.UpdateWorkspaceLifecycleWithResponse(
		ctx,
		workspace.Spec.WorkspaceID,
		gatewayapi.UpdateWorkspaceLifecycleJSONRequestBody{
			FailureReason:       failureReason,
			ProvisioningAttempt: attempt,
			State:               state,
		},
		gwreq.RequestEditor(r.TokenPath, tenantNamespace),
	)
	if err != nil {
		return fmt.Errorf("report workspace lifecycle: %w", err)
	}
	if resp.StatusCode() != http.StatusNoContent {
		return fmt.Errorf("report workspace lifecycle returned status %d", resp.StatusCode())
	}
	return nil
}

func (r *Reconciler) updateLifecycleStatus(ctx context.Context, name string, attempt int64, state agentzv1alpha1.WorkspaceState, reason, message string) error {
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		var workspace agentzv1alpha1.Workspace
		if err := r.Direct.Get(ctx, client.ObjectKey{Name: name}, &workspace); err != nil {
			return err
		}
		if workspace.Spec.ProvisioningAttempt != attempt {
			return nil
		}

		workspace.Status.Namespace = workspace.Name
		workspace.Status.ObservedGeneration = workspace.Generation
		workspace.Status.ObservedAttempt = attempt
		workspace.Status.State = state
		set := func(kind string, active bool) {
			status := metav1.ConditionFalse
			if active {
				status = metav1.ConditionTrue
			}
			workspace.Status.SetCondition(ctrlutil.Condition(workspace.Generation, kind, status, reason, message))
		}
		set(agentzv1alpha1.WorkspaceConditionProgressing, state == agentzv1alpha1.WorkspaceStateProvisioning)
		set(agentzv1alpha1.WorkspaceConditionReady, state == agentzv1alpha1.WorkspaceStateReady)
		set(agentzv1alpha1.WorkspaceConditionDegraded, state == agentzv1alpha1.WorkspaceStateFailed)
		return r.Direct.Status().Update(ctx, &workspace)
	})
}
