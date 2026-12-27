// Package inferenceprovider reconciles provider credentials and AgentGateway
// runtime resources.
package inferenceprovider

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/accuknox/agentz/internal/custody"
	"github.com/accuknox/agentz/internal/networkpolicy"
	"github.com/accuknox/agentz/internal/runtime/configuration"

	agentgatewayv1alpha1 "github.com/agentgateway/agentgateway/controller/api/v1alpha1/agentgateway"
	externalsecretsv1 "github.com/external-secrets/external-secrets/apis/externalsecrets/v1"
	baoapi "github.com/openbao/openbao/api/v2"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/events"
	"k8s.io/client-go/util/retry"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/accuknox/agentz/internal/controller/ctrlutil"
	"github.com/accuknox/agentz/internal/inference"
	"github.com/accuknox/agentz/internal/scope"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// ReconcilerConfig configures provider runtime and credential cleanup.
type ReconcilerConfig struct {
	CustomerCluster        bool
	Destinations           networkpolicy.Destinations
	StoreName              string
	RefreshInterval        time.Duration
	OpenBaoSecretMountPath string
}

// Reconciler reconciles InferenceProvider runtime resources.
type Reconciler struct {
	client.Client
	Bao      *baoapi.Client
	Scheme   *runtime.Scheme
	Config   ReconcilerConfig
	Recorder events.EventRecorder
}

// +kubebuilder:rbac:groups=agentz.accuknox.com,resources=inferenceproviders,verbs=get;list;watch;patch;delete
// +kubebuilder:rbac:groups=agentz.accuknox.com,resources=inferenceproviders/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=agentz.accuknox.com,resources=inferenceproviders/finalizers,verbs=update
// +kubebuilder:rbac:groups=agentz.accuknox.com,resources=sandboxes,verbs=get;list;watch
// +kubebuilder:rbac:groups=agentz.accuknox.com,resources=inferencepools,verbs=get;list;watch
// +kubebuilder:rbac:groups=agentz.accuknox.com,resources=workspaces,verbs=get;list;watch
// +kubebuilder:rbac:groups=external-secrets.io,resources=externalsecrets,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=agentgateway.dev,resources=agentgatewaybackends,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=agentgateway.dev,resources=agentgatewaypolicies,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups="",resources=secrets,verbs=get;list;watch;delete
// +kubebuilder:rbac:groups=events.k8s.io,resources=events,verbs=create;patch

// Reconcile moves one provider's credentials and backend toward readiness.
func (r *Reconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	provider := &agentzv1alpha1.InferenceProvider{}
	if err := r.Get(ctx, req.NamespacedName, provider); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if configuration.Staged(provider) {
		// A sealed credential can remain in transit while its cluster is offline.
		cfg := inference.Compatible(provider.Spec)
		if r.Config.CustomerCluster && !provider.Spec.Kind.IsSubscription() && (cfg == nil || cfg.AuthMode != agentzv1alpha1.CompatibleProviderAuthModeNone) {
			return ctrl.Result{}, nil
		}
		return ctrlutil.CollectStage(ctx, r.Client, provider)
	}
	if !provider.DeletionTimestamp.IsZero() {
		return r.reconcileDelete(ctx, provider)
	}
	err := ctrlutil.AddFinalizer(ctx, r.Client, provider, agentzv1alpha1.InferenceProviderFinalizer)
	if err != nil {
		return ctrl.Result{}, err
	}

	issues := inference.ValidateProviderOnTarget(provider.Spec, r.Config.Destinations)
	if len(issues) > 0 {
		err := fmt.Errorf("provider configuration is invalid: %s", issues[0].Message)
		statusErr := r.updateStatus(ctx, provider, inference.Runtime{}, err)
		r.Recorder.Eventf(provider, nil, corev1.EventTypeWarning, "InvalidConfiguration", "Reconcile", "%s", err.Error())
		return ctrl.Result{}, statusErr
	}
	resources, err := inference.RenderRuntime(provider, r.Config.StoreName, r.Config.RefreshInterval)
	if err != nil {
		return ctrl.Result{}, errors.Join(err, r.updateStatus(ctx, provider, resources, err))
	}
	currentBackend := &agentgatewayv1alpha1.AgentgatewayBackend{
		ObjectMeta: metav1.ObjectMeta{Name: provider.Name, Namespace: provider.Namespace},
	}
	_, err = controllerutil.CreateOrPatch(ctx, r.Client, currentBackend, func() error {
		if currentBackend.UID != "" && !metav1.IsControlledBy(currentBackend, provider) {
			return errors.New("inference backend name is already in use")
		}
		currentBackend.Labels = resources.Backend.Labels
		currentBackend.Spec = resources.Backend.Spec
		return controllerutil.SetControllerReference(provider, currentBackend, r.Scheme)
	})
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("reconcile inference backend: %w", err)
	}
	resources.Backend = currentBackend
	if resources.AuthPolicy != nil {
		currentPolicy := &agentgatewayv1alpha1.AgentgatewayPolicy{
			ObjectMeta: metav1.ObjectMeta{
				Name:      resources.AuthPolicy.Name,
				Namespace: provider.Namespace,
			},
		}
		_, err = controllerutil.CreateOrPatch(ctx, r.Client, currentPolicy, func() error {
			if currentPolicy.UID != "" && !metav1.IsControlledBy(currentPolicy, provider) {
				return errors.New("provider auth policy name is already in use")
			}
			currentPolicy.Spec = resources.AuthPolicy.Spec
			return controllerutil.SetControllerReference(provider, currentPolicy, r.Scheme)
		})
		if err != nil {
			return ctrl.Result{}, fmt.Errorf("reconcile provider auth policy: %w", err)
		}
		resources.AuthPolicy = currentPolicy
	}

	switch {
	case resources.ExternalSecret != nil:
		currentExternalSecret := &externalsecretsv1.ExternalSecret{
			ObjectMeta: metav1.ObjectMeta{Name: provider.Name, Namespace: provider.Namespace},
		}
		_, err = controllerutil.CreateOrPatch(ctx, r.Client, currentExternalSecret, func() error {
			if currentExternalSecret.UID != "" && !metav1.IsControlledBy(currentExternalSecret, provider) {
				return errors.New("provider external secret name is already in use")
			}
			currentExternalSecret.Labels = resources.ExternalSecret.Labels
			currentExternalSecret.Spec = resources.ExternalSecret.Spec
			return controllerutil.SetControllerReference(provider, currentExternalSecret, r.Scheme)
		})
		if err != nil {
			return ctrl.Result{}, fmt.Errorf("reconcile provider external secret: %w", err)
		}
		resources.ExternalSecret = currentExternalSecret
	default:
		if err := r.deleteCredentialResources(ctx, provider); err != nil {
			return ctrl.Result{}, err
		}
	}
	credentialsReady := resources.ExternalSecret == nil || inference.ExternalSecretReady(resources.ExternalSecret)
	if !credentialsReady {
		r.Recorder.Eventf(
			provider,
			nil,
			corev1.EventTypeWarning,
			"CredentialsNotReady",
			"Reconcile",
			"ExternalSecret has not materialized the expected credential keys",
		)
	}
	if !backendAccepted(resources.Backend) {
		r.Recorder.Eventf(
			provider,
			nil,
			corev1.EventTypeWarning,
			"BackendNotReady",
			"Reconcile",
			"AgentGateway has not accepted the provider backend",
		)
	}
	if credentialsReady && backendAccepted(resources.Backend) && provider.Annotations[inference.SupersededCredentialsAnnotation] != "" {
		if resources.ExternalSecret != nil {
			secret := &corev1.Secret{}
			err := r.Get(ctx, client.ObjectKeyFromObject(provider), secret)
			if err != nil && !apierrors.IsNotFound(err) {
				return ctrl.Result{}, err
			}
			if err != nil || !projectedCredentials(secret, resources) {
				return ctrl.Result{}, r.updateStatus(ctx, provider, resources, nil)
			}
		}
		if err := r.deleteSupersededCredentials(ctx, provider); err != nil {
			return ctrl.Result{}, err
		}
		patch := client.MergeFromWithOptions(provider.DeepCopy(), client.MergeFromWithOptimisticLock{})
		delete(provider.Annotations, inference.SupersededCredentialsAnnotation)
		if err := r.Patch(ctx, provider, patch); err != nil {
			return ctrl.Result{}, fmt.Errorf("clear superseded credentials: %w", err)
		}
	}
	return ctrl.Result{}, r.updateStatus(ctx, provider, resources, nil)
}

func (r *Reconciler) reconcileDelete(ctx context.Context, provider *agentzv1alpha1.InferenceProvider) (ctrl.Result, error) {
	if !controllerutil.ContainsFinalizer(provider, agentzv1alpha1.InferenceProviderFinalizer) {
		return ctrl.Result{}, nil
	}
	sandboxes, err := ctrlutil.ProviderSandboxes(ctx, r.Client, provider)
	if err != nil {
		err = fmt.Errorf("list provider references before deletion: %w", err)
		return ctrl.Result{}, errors.Join(err, r.blockDeletion(ctx, provider, "ReferenceCheckFailed", err))
	}
	if len(sandboxes) > 0 {
		err := fmt.Errorf("provider is still referenced by sandbox %q", sandboxes[0].Name)
		err = r.blockDeletion(ctx, provider, "DeletionBlocked", err)
		return ctrl.Result{RequeueAfter: 5 * time.Second}, err
	}
	pools := &agentzv1alpha1.InferencePoolList{}
	err = r.List(ctx, pools, client.MatchingFields{inference.PoolByProviderIndex: provider.Name})
	if err != nil {
		err = fmt.Errorf("list pool references before deletion: %w", err)
		return ctrl.Result{}, errors.Join(err, r.blockDeletion(ctx, provider, "ReferenceCheckFailed", err))
	}
	for i := range pools.Items {
		for _, ref := range pools.Items[i].Spec.Members {
			if ref.Provider != provider.Name {
				continue
			}
			ns, resolveErr := scope.SelectedNamespace(ctx, r.Client, pools.Items[i].Namespace, scope.Selection{
				Scope: ref.Scope,
				Kind:  agentzv1alpha1.OrganizationResourceKindInferenceProvider,
				Name:  ref.Provider,
			})
			if resolveErr != nil {
				if errors.Is(resolveErr, scope.ErrNotSelected) || errors.Is(resolveErr, scope.ErrInvalidScope) {
					continue
				}
				err := fmt.Errorf("resolve pool reference before deletion: %w", resolveErr)
				return ctrl.Result{}, errors.Join(err, r.blockDeletion(ctx, provider, "ReferenceCheckFailed", err))
			}
			if ns == provider.Namespace {
				err := fmt.Errorf("provider is still referenced by pool %q", pools.Items[i].Name)
				err = r.blockDeletion(ctx, provider, "DeletionBlocked", err)
				return ctrl.Result{RequeueAfter: 5 * time.Second}, err
			}
		}
	}
	if err := r.deleteCredentialResources(ctx, provider); err != nil {
		return ctrl.Result{}, errors.Join(err, r.blockDeletion(ctx, provider, "FinalizerCleanupFailed", err))
	}
	backend := &agentgatewayv1alpha1.AgentgatewayBackend{
		ObjectMeta: metav1.ObjectMeta{Name: provider.Name, Namespace: provider.Namespace},
	}
	err = r.Get(ctx, client.ObjectKeyFromObject(backend), backend)
	switch {
	case apierrors.IsNotFound(err):
	case err != nil:
		err = fmt.Errorf("read inference backend for cleanup: %w", err)
		return ctrl.Result{}, errors.Join(err, r.blockDeletion(ctx, provider, "FinalizerCleanupFailed", err))
	case !metav1.IsControlledBy(backend, provider):
		err := errors.New("inference backend name is owned by another resource")
		return ctrl.Result{}, errors.Join(err, r.blockDeletion(ctx, provider, "FinalizerCleanupFailed", err))
	default:
		if err := r.Delete(ctx, backend, client.Preconditions{UID: &backend.UID}); err != nil && !apierrors.IsNotFound(err) {
			err = fmt.Errorf("delete inference backend: %w", err)
			return ctrl.Result{}, errors.Join(err, r.blockDeletion(ctx, provider, "FinalizerCleanupFailed", err))
		}
	}
	controlled := []client.Object{
		&externalsecretsv1.ExternalSecret{},
		&corev1.Secret{},
		&agentgatewayv1alpha1.AgentgatewayBackend{},
	}
	for _, obj := range controlled {
		err := r.Get(ctx, client.ObjectKeyFromObject(provider), obj)
		if err == nil {
			return ctrl.Result{RequeueAfter: 500 * time.Millisecond}, nil
		}
		if !apierrors.IsNotFound(err) {
			err = fmt.Errorf("confirm provider runtime cleanup: %w", err)
			return ctrl.Result{}, errors.Join(err, r.blockDeletion(ctx, provider, "FinalizerCleanupFailed", err))
		}
	}
	if provider.Spec.CredentialRevision != "" {
		path := inference.CredentialPath(provider.Namespace, provider.Name, provider.Spec.Kind, provider.Spec.CredentialRevision)
		err = custody.Remover(r.Bao.KVv2(r.Config.OpenBaoSecretMountPath), r.Config.CustomerCluster)(ctx, path)
		if err != nil && !errors.Is(err, baoapi.ErrSecretNotFound) {
			err = fmt.Errorf("delete inference credential metadata: %w", err)
			return ctrl.Result{}, errors.Join(err, r.blockDeletion(ctx, provider, "FinalizerOpenBaoFailed", err))
		}
	}
	if err := r.deleteSupersededCredentials(ctx, provider); err != nil {
		return ctrl.Result{}, err
	}
	return ctrl.Result{}, ctrlutil.RemoveFinalizer(ctx, r.Client, provider, agentzv1alpha1.InferenceProviderFinalizer)
}

func (r *Reconciler) deleteSupersededCredentials(ctx context.Context, provider *agentzv1alpha1.InferenceProvider) error {
	paths := strings.Fields(provider.Annotations[inference.SupersededCredentialsAnnotation])
	for _, revision := range paths {
		if _, err := uuid.Parse(revision); err != nil || revision == provider.Spec.CredentialRevision {
			return errors.New("invalid superseded inference revision")
		}
		path := inference.CredentialPath(provider.Namespace, provider.Name, provider.Spec.Kind, revision)
		err := custody.Remover(r.Bao.KVv2(r.Config.OpenBaoSecretMountPath), r.Config.CustomerCluster)(ctx, path)
		if err != nil && !errors.Is(err, baoapi.ErrSecretNotFound) {
			return fmt.Errorf("delete superseded provider credentials: %w", err)
		}
	}
	return nil
}

func (r *Reconciler) blockDeletion(ctx context.Context, provider *agentzv1alpha1.InferenceProvider, reason string, reconcileErr error) error {
	message := "Provider cleanup is blocked"
	if reason == "DeletionBlocked" {
		message = reconcileErr.Error()
	}
	r.Recorder.Eventf(provider, nil, corev1.EventTypeWarning, reason, "Delete", "%s", message)
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		current := &agentzv1alpha1.InferenceProvider{}
		if err := r.Get(ctx, client.ObjectKeyFromObject(provider), current); err != nil {
			return client.IgnoreNotFound(err)
		}
		current.Status.State = agentzv1alpha1.InferenceProviderStateDegraded
		current.Status.ObservedGeneration = current.Generation
		readyType := string(agentzv1alpha1.InferenceProviderConditionReady)
		condition := ctrlutil.Condition(current.Generation, readyType, metav1.ConditionFalse, reason, message)
		meta.SetStatusCondition(&current.Status.Conditions, condition)
		return r.Status().Update(ctx, current)
	})
}

func (r *Reconciler) deleteCredentialResources(ctx context.Context, provider *agentzv1alpha1.InferenceProvider) error {
	externalSecret := &externalsecretsv1.ExternalSecret{
		ObjectMeta: metav1.ObjectMeta{Name: provider.Name, Namespace: provider.Namespace},
	}
	err := r.Get(ctx, client.ObjectKeyFromObject(externalSecret), externalSecret)
	var externalSecretUID types.UID
	switch {
	case apierrors.IsNotFound(err):
	case err != nil:
		return fmt.Errorf("read provider external secret for cleanup: %w", err)
	case !metav1.IsControlledBy(externalSecret, provider):
		return errors.New("provider external secret name is owned by another resource")
	default:
		externalSecretUID = externalSecret.UID
	}
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: provider.Name, Namespace: provider.Namespace},
	}
	err = r.Get(ctx, client.ObjectKeyFromObject(secret), secret)
	switch {
	case err == nil:
		owner := metav1.GetControllerOf(secret)
		projected := externalSecretUID != "" && owner != nil &&
			owner.UID == externalSecretUID && owner.Kind == externalsecretsv1.ExtSecretKind
		if !projected {
			return errors.New("provider target secret name is owned by another resource")
		}
		if err := r.Delete(ctx, secret, client.Preconditions{UID: &secret.UID}); err != nil && !apierrors.IsNotFound(err) {
			return fmt.Errorf("delete stale provider target secret: %w", err)
		}
	case !apierrors.IsNotFound(err):
		return fmt.Errorf("read provider target secret for cleanup: %w", err)
	}
	if externalSecretUID != "" {
		err := r.Delete(ctx, externalSecret, client.Preconditions{UID: &externalSecret.UID})
		if err != nil && !apierrors.IsNotFound(err) {
			return fmt.Errorf("delete stale provider external secret: %w", err)
		}
	}
	return nil
}

func (r *Reconciler) updateStatus(ctx context.Context, provider *agentzv1alpha1.InferenceProvider, resources inference.Runtime, reconcileErr error) error {
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		current := &agentzv1alpha1.InferenceProvider{}
		if err := r.Get(ctx, client.ObjectKeyFromObject(provider), current); err != nil {
			return client.IgnoreNotFound(err)
		}
		if current.UID != provider.UID || current.Generation != provider.Generation || configuration.Staged(current) {
			return nil
		}
		status := current.Status
		status.ObservedGeneration = current.Generation
		status.ModelCount = len(current.Spec.Models)
		acceptedStatus := metav1.ConditionTrue
		acceptedReason := "Accepted"
		acceptedMessage := "Provider settings are valid"
		if reconcileErr != nil {
			acceptedStatus = metav1.ConditionFalse
			acceptedReason = "InvalidConfiguration"
			acceptedMessage = "Check the provider settings and try again"
		}
		acceptedType := string(agentzv1alpha1.InferenceProviderConditionAccepted)
		accepted := ctrlutil.Condition(current.Generation, acceptedType, acceptedStatus, acceptedReason, acceptedMessage)
		meta.SetStatusCondition(&status.Conditions, accepted)

		credentialsReady := reconcileErr == nil && resources.ExternalSecret == nil
		credentialsMessage := "Authentication is not required"
		if current.Spec.Kind.IsSubscription() {
			credentialsMessage = "Subscription is connected"
		}
		if reconcileErr != nil {
			credentialsMessage = "Authentication setup is incomplete"
		}
		if resources.ExternalSecret != nil {
			credentialsReady = inference.ExternalSecretReady(resources.ExternalSecret)
			credentialsMessage = "Authentication is still being prepared"
			secret := &corev1.Secret{}
			secretKey := types.NamespacedName{Name: current.Name, Namespace: current.Namespace}
			err := r.Get(ctx, secretKey, secret)
			switch {
			case err == nil:
				keysReady := projectedCredentials(secret, resources)
				credentialsReady = credentialsReady && keysReady
				if !keysReady {
					r.Recorder.Eventf(
						current,
						nil,
						corev1.EventTypeWarning,
						"CredentialKeysMissing",
						"Reconcile",
						"Target Secret is missing one or more expected credential keys",
					)
				}
			case !apierrors.IsNotFound(err):
				return fmt.Errorf("read provider target secret status: %w", err)
			default:
				credentialsReady = false
			}
			if credentialsReady {
				credentialsMessage = "Authentication is ready"
			}
		}
		setReadyCondition(
			&status.Conditions,
			string(agentzv1alpha1.InferenceProviderConditionCredentialsReady),
			credentialsReady,
			credentialsMessage,
			current.Generation,
		)

		backendReady := backendAccepted(resources.Backend)
		backendMessage := "Provider connection is still being prepared"
		if backendReady {
			backendMessage = "Provider connection is ready"
		}
		setReadyCondition(
			&status.Conditions,
			string(agentzv1alpha1.InferenceProviderConditionBackendReady),
			backendReady,
			backendMessage,
			current.Generation,
		)
		ready := reconcileErr == nil && credentialsReady && backendReady
		message := "Provider is ready"
		if !ready {
			message = "Provider setup is still in progress"
		}
		setReadyCondition(&status.Conditions, string(agentzv1alpha1.InferenceProviderConditionReady), ready, message, current.Generation)
		status.State = agentzv1alpha1.InferenceProviderStateAccepted
		if ready {
			status.State = agentzv1alpha1.InferenceProviderStateReady
		}
		if reconcileErr != nil {
			status.State = agentzv1alpha1.InferenceProviderStateDegraded
		}
		if reflect.DeepEqual(current.Status, status) {
			return nil
		}
		current.Status = status
		return r.Status().Update(ctx, current)
	})
}

func backendAccepted(backend *agentgatewayv1alpha1.AgentgatewayBackend) bool {
	if backend == nil || !backend.DeletionTimestamp.IsZero() {
		return false
	}
	condition := meta.FindStatusCondition(backend.Status.Conditions, "Accepted")
	return condition != nil && condition.Status == metav1.ConditionTrue && condition.Reason != "PartiallyValid" && condition.ObservedGeneration == backend.Generation
}

func projectedCredentials(secret *corev1.Secret, resources inference.Runtime) bool {
	if resources.ExternalSecret.UID == "" || !metav1.IsControlledBy(secret, resources.ExternalSecret) || !secret.DeletionTimestamp.IsZero() {
		return false
	}
	for _, key := range resources.SecretKeys {
		if _, exists := secret.Data[key]; !exists {
			return false
		}
	}
	return true
}

func setReadyCondition(conditions *[]metav1.Condition, conditionType string, ready bool, message string, generation int64) {
	status := metav1.ConditionFalse
	reason := "Pending"
	if ready {
		status = metav1.ConditionTrue
		reason = "Ready"
	}
	meta.SetStatusCondition(conditions, ctrlutil.Condition(generation, conditionType, status, reason, message))
}

// SetupWithManager registers provider and owned-resource watches.
func (r *Reconciler) SetupWithManager(mgr ctrl.Manager) error {
	if r.Config.StoreName == "" {
		return errors.New("inference provider secret store name is required")
	}
	if r.Config.RefreshInterval <= 0 {
		return errors.New("inference provider secret refresh interval is required")
	}
	return ctrl.NewControllerManagedBy(mgr).
		For(&agentzv1alpha1.InferenceProvider{}).
		Owns(&externalsecretsv1.ExternalSecret{}).
		Owns(&agentgatewayv1alpha1.AgentgatewayBackend{}).
		Owns(&agentgatewayv1alpha1.AgentgatewayPolicy{}).
		Watches(&corev1.Secret{}, handler.EnqueueRequestsFromMapFunc(r.providerForSecret)).
		Watches(&agentzv1alpha1.Sandbox{}, handler.EnqueueRequestsFromMapFunc(r.providersForSandbox)).
		Named("inference-provider").
		Complete(r)
}

func (r *Reconciler) providersForSandbox(_ context.Context, obj client.Object) []reconcile.Request {
	sandbox := obj.(*agentzv1alpha1.Sandbox)
	providers := make(map[string]struct{}, len(sandbox.Spec.Inference.Models))
	requests := make([]reconcile.Request, 0, len(sandbox.Spec.Inference.Models))
	for _, model := range sandbox.Spec.Inference.Models {
		if _, exists := providers[model.Provider]; exists {
			continue
		}
		providers[model.Provider] = struct{}{}
		requests = append(requests, reconcile.Request{
			NamespacedName: types.NamespacedName{Namespace: sandbox.Namespace, Name: model.Provider},
		})
	}
	return requests
}

func (r *Reconciler) providerForSecret(ctx context.Context, obj client.Object) []reconcile.Request {
	providerName := obj.GetLabels()[inference.ProviderLabel]
	if providerName == "" {
		return nil
	}
	provider := &agentzv1alpha1.InferenceProvider{}
	key := types.NamespacedName{Name: providerName, Namespace: obj.GetNamespace()}
	if err := r.Get(ctx, key, provider); err != nil {
		if !apierrors.IsNotFound(err) {
			slog.ErrorContext(ctx, "resolve provider target secret", slog.Any("err", err))
		}
		return nil
	}
	return []reconcile.Request{{NamespacedName: key}}
}
