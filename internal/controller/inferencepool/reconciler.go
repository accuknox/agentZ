// Package inferencepool reconciles Pool backends and derived status.
package inferencepool

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"time"

	agentgatewayv1alpha1 "github.com/agentgateway/agentgateway/controller/api/v1alpha1/agentgateway"
	externalsecretsv1 "github.com/external-secrets/external-secrets/apis/externalsecrets/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/util/retry"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/accuknox/agentz/internal/controller/ctrlutil"
	"github.com/accuknox/agentz/internal/inference"
	"github.com/accuknox/agentz/internal/runtime/configuration"
	"github.com/accuknox/agentz/internal/scope"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// Reconciler reconciles InferencePool runtime and derived status.
type Reconciler struct {
	client.Client
	Scheme          *runtime.Scheme
	StoreName       string
	RefreshInterval time.Duration
}

// +kubebuilder:rbac:groups=agentz.accuknox.com,resources=inferencepools,verbs=get;list;watch;patch;delete
// +kubebuilder:rbac:groups=agentz.accuknox.com,resources=inferencepools/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=agentz.accuknox.com,resources=inferencepools/finalizers,verbs=update
// +kubebuilder:rbac:groups=agentz.accuknox.com,resources=inferenceproviders;sandboxes;workspaces,verbs=get;list;watch
// +kubebuilder:rbac:groups=agentgateway.dev,resources=agentgatewaybackends,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=agentgateway.dev,resources=agentgatewaypolicies,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=external-secrets.io,resources=externalsecrets,verbs=get;list;watch;create;update;patch;delete

// Reconcile moves one Pool backend and status toward the desired state.
func (r *Reconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	pool := &agentzv1alpha1.InferencePool{}
	if err := r.Get(ctx, req.NamespacedName, pool); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if configuration.Staged(pool) {
		return ctrlutil.CollectStage(ctx, r.Client, pool)
	}
	if !pool.DeletionTimestamp.IsZero() {
		return r.reconcileDelete(ctx, pool)
	}
	err := ctrlutil.AddFinalizer(ctx, r.Client, pool, agentzv1alpha1.InferencePoolFinalizer)
	if err != nil {
		return ctrl.Result{}, err
	}

	definition, issues, err := inference.ResolvePool(ctx, r.Client, pool)
	if err != nil {
		return ctrl.Result{}, errors.Join(err, r.updateStatus(ctx, pool, definition, nil, err))
	}
	if len(issues) > 0 {
		err := invalidPoolError(issues[0].Message)
		cleanupErr := r.reconcileCredentialProjections(ctx, pool, inference.PoolDefinition{})
		if cleanupErr != nil {
			return ctrl.Result{}, errors.Join(err, cleanupErr, r.updateStatus(ctx, pool, definition, nil, err))
		}
		cleanupErr = r.reconcileAuthPolicies(ctx, pool, inference.PoolDefinition{})
		if cleanupErr != nil {
			return ctrl.Result{}, errors.Join(err, cleanupErr, r.updateStatus(ctx, pool, definition, nil, err))
		}
		backend := &agentgatewayv1alpha1.AgentgatewayBackend{}
		key := client.ObjectKeyFromObject(pool)
		cleanupErr = r.Get(ctx, key, backend)
		if cleanupErr != nil && !apierrors.IsNotFound(cleanupErr) {
			return ctrl.Result{}, cleanupErr
		}
		if metav1.IsControlledBy(backend, pool) {
			cleanupErr = r.Delete(ctx, backend, client.Preconditions{UID: &backend.UID})
			if cleanupErr != nil && !apierrors.IsNotFound(cleanupErr) {
				return ctrl.Result{}, cleanupErr
			}
		}
		return ctrl.Result{}, r.updateStatus(ctx, pool, definition, nil, err)
	}
	if err := r.reconcileCredentialProjections(ctx, pool, definition); err != nil {
		return ctrl.Result{}, errors.Join(err, r.updateStatus(ctx, pool, definition, nil, err))
	}
	desired, err := inference.RenderPoolBackend(pool, definition)
	if err != nil {
		return ctrl.Result{}, errors.Join(err, r.updateStatus(ctx, pool, definition, nil, err))
	}
	backend := &agentgatewayv1alpha1.AgentgatewayBackend{
		ObjectMeta: metav1.ObjectMeta{Name: pool.Name, Namespace: pool.Namespace},
	}
	_, err = controllerutil.CreateOrPatch(ctx, r.Client, backend, func() error {
		if backend.UID != "" && !metav1.IsControlledBy(backend, pool) {
			return errors.New("inference backend name is already in use")
		}
		backend.Labels = desired.Labels
		backend.Spec = desired.Spec
		return controllerutil.SetControllerReference(pool, backend, r.Scheme)
	})
	if err != nil {
		return ctrl.Result{}, errors.Join(err, r.updateStatus(ctx, pool, definition, backend, err))
	}
	if err := r.reconcileAuthPolicies(ctx, pool, definition); err != nil {
		return ctrl.Result{}, errors.Join(err, r.updateStatus(ctx, pool, definition, backend, err))
	}
	return ctrl.Result{}, r.updateStatus(ctx, pool, definition, backend, nil)
}

// invalidPoolError is a configuration problem users can correct, so its message
// is safe to show. Other reconcile errors stay internal.
type invalidPoolError string

// Error describes the invalid pool configuration.
func (e invalidPoolError) Error() string {
	return "Pool configuration is invalid: " + string(e)
}

// SetupWithManager registers Pool watches and owned backends.
func (r *Reconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&agentzv1alpha1.InferencePool{}).
		Watches(&agentzv1alpha1.InferenceProvider{}, handler.EnqueueRequestsFromMapFunc(r.poolsForProvider)).
		Watches(&externalsecretsv1.ExternalSecret{}, handler.EnqueueRequestsFromMapFunc(r.poolsForProvider)).
		Watches(&agentzv1alpha1.Workspace{}, handler.EnqueueRequestsFromMapFunc(r.poolsForWorkspace)).
		Owns(&agentgatewayv1alpha1.AgentgatewayBackend{}).
		Owns(&agentgatewayv1alpha1.AgentgatewayPolicy{}).
		Owns(&externalsecretsv1.ExternalSecret{}).
		Named("inference-pool").
		Complete(r)
}

func (r *Reconciler) reconcileCredentialProjections(ctx context.Context, pool *agentzv1alpha1.InferencePool, definition inference.PoolDefinition) error {
	desired := make(map[string]struct{}, len(definition.Members))
	for i := range definition.Members {
		member := &definition.Members[i]
		if member.Ref.Scope != agentzv1alpha1.ResourceScopeOrganisation {
			continue
		}
		resources, err := inference.RenderRuntime(member.Provider, r.StoreName, r.RefreshInterval)
		if err != nil {
			return err
		}
		if resources.ExternalSecret == nil {
			continue
		}
		source := &externalsecretsv1.ExternalSecret{}
		err = r.Get(ctx, client.ObjectKeyFromObject(member.Provider), source)
		if err != nil {
			return fmt.Errorf("get inherited provider credentials %q: %w", member.Provider.Name, err)
		}

		owned := metav1.IsControlledBy(source, member.Provider) && source.UID != ""
		if !owned || !source.DeletionTimestamp.IsZero() {
			return errors.New("inherited credential source does not belong to the selected provider")
		}
		name := inference.PoolProviderSecretName(pool.Name, member.Provider.Name)
		desired[name] = struct{}{}
		projection := &externalsecretsv1.ExternalSecret{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: pool.Namespace},
		}
		_, err = controllerutil.CreateOrPatch(ctx, r.Client, projection, func() error {
			if projection.UID != "" && !metav1.IsControlledBy(projection, pool) {
				return errors.New("inherited provider credential projection name is already in use")
			}
			projection.Labels = map[string]string{inference.PoolLabel: pool.Name}
			projection.Spec = resources.ExternalSecret.Spec
			projection.Spec.Target.Name = name
			return controllerutil.SetControllerReference(pool, projection, r.Scheme)
		})
		if err != nil {
			return fmt.Errorf("reconcile inherited provider credentials %q: %w", member.Provider.Name, err)
		}
	}

	projections := &externalsecretsv1.ExternalSecretList{}
	if err := r.List(ctx, projections, client.InNamespace(pool.Namespace)); err != nil {
		return fmt.Errorf("list inherited provider credential projections: %w", err)
	}
	for i := range projections.Items {
		projection := &projections.Items[i]
		if !metav1.IsControlledBy(projection, pool) {
			continue
		}
		if _, ok := desired[projection.Name]; ok {
			continue
		}
		err := r.Delete(ctx, projection, client.Preconditions{UID: &projection.UID})
		if err != nil && !apierrors.IsNotFound(err) {
			return fmt.Errorf("delete stale inherited provider credentials %q: %w", projection.Name, err)
		}
	}
	return nil
}

func (r *Reconciler) poolsForWorkspace(ctx context.Context, obj client.Object) []reconcile.Request {
	pools := &agentzv1alpha1.InferencePoolList{}
	if err := r.List(ctx, pools, client.InNamespace(obj.GetName())); err != nil {
		slog.ErrorContext(ctx, "list pools for Workspace", slog.Any("err", err))
		return nil
	}
	requests := make([]reconcile.Request, 0, len(pools.Items))
	for _, pool := range pools.Items {
		requests = append(requests, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(&pool)})
	}
	return requests
}

func (r *Reconciler) reconcileAuthPolicies(ctx context.Context, pool *agentzv1alpha1.InferencePool, definition inference.PoolDefinition) error {
	desired := make(map[string]bool, len(definition.Members))
	for i := range definition.Members {
		member := &definition.Members[i]
		if member.Provider.Spec.Kind != agentzv1alpha1.InferenceProviderKindOpenAICodex {
			continue
		}
		policy := inference.RenderInferenceAuthPolicy(pool.Namespace, pool.Name, &member.Section, member.Provider, pool.Name)
		desired[policy.Name] = true
		current := &agentgatewayv1alpha1.AgentgatewayPolicy{
			ObjectMeta: metav1.ObjectMeta{Name: policy.Name, Namespace: pool.Namespace},
		}
		_, err := controllerutil.CreateOrPatch(ctx, r.Client, current, func() error {
			if current.UID != "" && !metav1.IsControlledBy(current, pool) {
				return errors.New("pool auth policy name is already in use")
			}
			current.Spec = policy.Spec
			return controllerutil.SetControllerReference(pool, current, r.Scheme)
		})
		if err != nil {
			return fmt.Errorf("reconcile pool auth policy: %w", err)
		}
	}
	policies := &agentgatewayv1alpha1.AgentgatewayPolicyList{}
	if err := r.List(ctx, policies, client.InNamespace(pool.Namespace)); err != nil {
		return fmt.Errorf("list pool auth policies: %w", err)
	}
	for i := range policies.Items {
		policy := &policies.Items[i]
		if !metav1.IsControlledBy(policy, pool) {
			continue
		}
		if _, ok := desired[policy.Name]; ok {
			continue
		}
		err := r.Delete(ctx, policy, client.Preconditions{UID: &policy.UID})
		if err != nil && !apierrors.IsNotFound(err) {
			return fmt.Errorf("delete stale pool auth policy %q: %w", policy.Name, err)
		}
	}
	return nil
}

func (r *Reconciler) poolsForProvider(ctx context.Context, obj client.Object) []reconcile.Request {
	pools := &agentzv1alpha1.InferencePoolList{}
	err := r.List(ctx, pools, client.MatchingFields{inference.PoolByProviderIndex: obj.GetName()})
	if err != nil {
		slog.ErrorContext(
			ctx,
			"list pools for inference provider",
			slog.String("namespace", obj.GetNamespace()),
			slog.String("provider", obj.GetName()),
			slog.Any("err", err),
		)
		return nil
	}
	requests := make([]reconcile.Request, 0, len(pools.Items))
	for i := range pools.Items {
		pool := &pools.Items[i]
		var matched bool
		for _, member := range pool.Spec.Members {
			if member.Provider != obj.GetName() {
				continue
			}
			ns, err := scope.SelectedNamespace(ctx, r.Client, pool.Namespace, scope.Selection{
				Scope: member.Scope,
				Kind:  agentzv1alpha1.OrganizationResourceKindInferenceProvider,
				Name:  member.Provider,
			})
			if err == nil && ns == obj.GetNamespace() {
				matched = true
				break
			}
		}
		if !matched {
			continue
		}
		requests = append(requests, reconcile.Request{
			NamespacedName: types.NamespacedName{Namespace: pool.Namespace, Name: pool.Name},
		})
	}
	return requests
}

func (r *Reconciler) reconcileDelete(ctx context.Context, pool *agentzv1alpha1.InferencePool) (ctrl.Result, error) {
	if !controllerutil.ContainsFinalizer(pool, agentzv1alpha1.InferencePoolFinalizer) {
		return ctrl.Result{}, nil
	}
	sandboxes := &agentzv1alpha1.SandboxList{}
	selector := client.MatchingFields{inference.SandboxByPoolIndex: pool.Name}
	err := r.List(ctx, sandboxes, client.InNamespace(pool.Namespace), selector)
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("list pool references before deletion: %w", err)
	}
	if len(sandboxes.Items) > 0 {
		return ctrl.Result{RequeueAfter: 5 * time.Second}, nil
	}
	backend := &agentgatewayv1alpha1.AgentgatewayBackend{
		ObjectMeta: metav1.ObjectMeta{Name: pool.Name, Namespace: pool.Namespace},
	}
	err = r.Get(ctx, client.ObjectKeyFromObject(backend), backend)
	switch {
	case apierrors.IsNotFound(err):
		return ctrl.Result{}, ctrlutil.RemoveFinalizer(ctx, r.Client, pool, agentzv1alpha1.InferencePoolFinalizer)
	case err != nil:
		return ctrl.Result{}, fmt.Errorf("read pool backend for cleanup: %w", err)
	case !metav1.IsControlledBy(backend, pool):
		return ctrl.Result{}, errors.New("pool backend name is owned by another resource")
	}
	err = r.Delete(ctx, backend, client.Preconditions{UID: &backend.UID})
	if err != nil && !apierrors.IsNotFound(err) {
		return ctrl.Result{}, fmt.Errorf("delete pool backend: %w", err)
	}
	return ctrl.Result{RequeueAfter: 500 * time.Millisecond}, nil
}

func (r *Reconciler) updateStatus(ctx context.Context, pool *agentzv1alpha1.InferencePool, definition inference.PoolDefinition, backend *agentgatewayv1alpha1.AgentgatewayBackend, reconcileErr error) error {
	return retry.RetryOnConflict(retry.DefaultBackoff, func() error {
		current := &agentzv1alpha1.InferencePool{}
		if err := r.Get(ctx, client.ObjectKeyFromObject(pool), current); err != nil {
			return err
		}
		status := agentzv1alpha1.InferencePoolStatus{
			ObservedGeneration: current.Generation,
			State:              agentzv1alpha1.InferencePoolStateAccepted,
			Protocol:           definition.Protocol,
			Warnings:           definition.Warnings,
			Members:            make([]agentzv1alpha1.InferencePoolMemberStatus, 0, len(definition.Members)),
			Conditions:         current.Status.Conditions,
		}
		if len(definition.Members) > 0 && reconcileErr == nil {
			contract := definition.Contract
			status.Contract = &contract
		}

		var readyMembers int
		for _, member := range definition.Members {
			ready := member.Provider.Status.State == agentzv1alpha1.InferenceProviderStateReady
			reason := "ProviderReady"
			message := "provider is ready"
			if !ready {
				reason = "ProviderNotReady"
				message = "provider is not ready"
				condition := meta.FindStatusCondition(member.Provider.Status.Conditions, string(agentzv1alpha1.InferenceProviderConditionReady))
				if condition != nil {
					reason = condition.Reason
					message = condition.Message
				}
			}
			if ready && member.Provider.Namespace != pool.Namespace {
				resources, err := inference.RenderRuntime(member.Provider, r.StoreName, r.RefreshInterval)
				if err != nil {
					return err
				}
				if resources.ExternalSecret != nil {
					name := inference.PoolProviderSecretName(pool.Name, member.Provider.Name)
					key := client.ObjectKey{Name: name, Namespace: pool.Namespace}
					projection := &externalsecretsv1.ExternalSecret{}
					err = r.Get(ctx, key, projection)
					if err != nil && !apierrors.IsNotFound(err) {
						return err
					}
					ready = metav1.IsControlledBy(projection, pool) && inference.ExternalSecretReady(projection)
					if !ready {
						reason = "CredentialsNotReady"
						message = "inherited provider credentials are not ready"
					}
				}
			}
			if ready {
				readyMembers++
			}
			status.Members = append(status.Members, agentzv1alpha1.InferencePoolMemberStatus{
				Scope:    member.Ref.Scope,
				Provider: member.Ref.Provider,
				Model:    member.Ref.Model,
				Protocol: member.Protocol,
				Ready:    ready,
				Reason:   reason,
				Message:  message,
			})
		}

		var accepted, backendRejected bool
		if backend != nil {
			condition := meta.FindStatusCondition(backend.Status.Conditions, "Accepted")
			if condition != nil {
				accepted = condition.Status == metav1.ConditionTrue
				backendRejected = condition.Status == metav1.ConditionFalse
			}
		}
		switch {
		case reconcileErr != nil || backendRejected:
			status.State = agentzv1alpha1.InferencePoolStateDegraded
		case readyMembers == 0:
			status.State = agentzv1alpha1.InferencePoolStateDegraded
		case accepted && readyMembers == len(definition.Members):
			status.State = agentzv1alpha1.InferencePoolStateReady
		case accepted && readyMembers > 0:
			status.State = agentzv1alpha1.InferencePoolStatePartiallyDegraded
		}

		acceptedStatus := metav1.ConditionTrue
		acceptedReason := "Accepted"
		acceptedMessage := "Pool configuration is valid"
		var invalid invalidPoolError
		switch {
		case errors.As(reconcileErr, &invalid):
			acceptedStatus = metav1.ConditionFalse
			acceptedReason = "Invalid"
			acceptedMessage = invalid.Error()
		case reconcileErr != nil:
			acceptedStatus = metav1.ConditionFalse
			acceptedReason = "ReconcileFailed"
			acceptedMessage = "Pool configuration could not be applied. It is retried automatically."
		}
		generation := current.Generation
		acceptedType := string(agentzv1alpha1.InferencePoolConditionAccepted)
		meta.SetStatusCondition(&status.Conditions, ctrlutil.Condition(generation, acceptedType, acceptedStatus, acceptedReason, acceptedMessage))
		backendStatus := metav1.ConditionFalse
		backendReason := "BackendPending"
		backendMessage := "Model routing is being prepared"
		switch {
		case accepted:
			backendStatus = metav1.ConditionTrue
			backendReason = "BackendAccepted"
			backendMessage = "Model routing is ready"
		case backendRejected:
			backendReason = "BackendRejected"
			backendMessage = "Model routing could not be configured"
		}
		backendType := string(agentzv1alpha1.InferencePoolConditionBackendReady)
		meta.SetStatusCondition(&status.Conditions, ctrlutil.Condition(generation, backendType, backendStatus, backendReason, backendMessage))
		membersStatus := metav1.ConditionFalse
		membersReason := "MembersNotReady"
		membersMessage := fmt.Sprintf("%d of %d members are ready", readyMembers, len(definition.Members))
		if readyMembers == len(definition.Members) && len(definition.Members) > 0 {
			membersStatus = metav1.ConditionTrue
			membersReason = "MembersReady"
			membersMessage = "all members are ready"
		}
		membersType := string(agentzv1alpha1.InferencePoolConditionMembersReady)
		meta.SetStatusCondition(&status.Conditions, ctrlutil.Condition(generation, membersType, membersStatus, membersReason, membersMessage))
		readyStatus := metav1.ConditionFalse
		if status.State == agentzv1alpha1.InferencePoolStateReady {
			readyStatus = metav1.ConditionTrue
		}
		state := string(status.State)
		readyType := string(agentzv1alpha1.InferencePoolConditionReady)
		meta.SetStatusCondition(&status.Conditions, ctrlutil.Condition(generation, readyType, readyStatus, state, "pool state is "+state))
		if reflect.DeepEqual(current.Status, status) {
			return nil
		}
		current.Status = status
		return r.Status().Update(ctx, current)
	})
}
