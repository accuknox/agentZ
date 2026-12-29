// Package guardrail reconciles reusable detector connections and policy validation status.
package guardrail

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	agw "github.com/agentgateway/agentgateway/controller/api/v1alpha1/agentgateway"
	eso "github.com/external-secrets/external-secrets/apis/externalsecrets/v1"
	baoapi "github.com/openbao/openbao/api/v2"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/accuknox/agentz/internal/controller/ctrlutil"
	"github.com/accuknox/agentz/internal/custody"
	"github.com/accuknox/agentz/internal/guardrails"
	"github.com/accuknox/agentz/internal/networkpolicy"
	"github.com/accuknox/agentz/internal/runtime/configuration"
	api "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

type guardrailCredentialKeys struct {
	Data guardrailCredentialKeyList `json:"data"`
}

type guardrailCredentialKeyList struct {
	Keys []string `json:"keys"`
}

// ConnectionReconciler materializes reusable detector credentials and transports.
type ConnectionReconciler struct {
	client.Client
	StoreName              string
	Bao                    *baoapi.Client
	OpenBaoSecretMountPath string
	// CustomerCluster is set where credentials arrive encrypted.
	CustomerCluster bool
	// Destinations limits the detectors this cluster may call.
	Destinations networkpolicy.Destinations
}

// +kubebuilder:rbac:groups=agentz.accuknox.com,resources=guardrailconnections;guardrailpolicies;tenants,verbs=get;list;watch
// +kubebuilder:rbac:groups=agentz.accuknox.com,resources=guardrailconnections;guardrailpolicies,verbs=delete
// +kubebuilder:rbac:groups=agentz.accuknox.com,resources=guardrailconnections/status;guardrailpolicies/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=agentz.accuknox.com,resources=guardrailconnections;guardrailconnections/finalizers,verbs=update;patch
// +kubebuilder:rbac:groups=external-secrets.io,resources=externalsecrets,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=agentgateway.dev,resources=agentgatewaybackends,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups="",resources=secrets,verbs=get;list;delete

// Reconcile validates and projects one detector connection.
func (r *ConnectionReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	connection := &api.GuardrailConnection{}
	if err := r.Get(ctx, req.NamespacedName, connection); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if !connection.DeletionTimestamp.IsZero() {
		return r.reconcileDelete(ctx, connection)
	}
	if configuration.Staged(connection) {
		if r.CustomerCluster {
			// An encrypted credential, which any provider may have, can take days
			// to arrive. The control plane deletes the connection if it gives up.
			return ctrl.Result{}, nil
		}
		return ctrlutil.CollectStage(ctx, r.Client, connection)
	}
	err := ctrlutil.AddFinalizer(ctx, r.Client, connection, api.GuardrailConnectionFinalizer)
	if err != nil {
		return ctrl.Result{}, err
	}
	var projectErr error
	err = guardrails.ValidateConnection(connection.Spec, r.Destinations)
	missing := guardrails.CheckCredentials(connection.Spec)
	if err == nil && missing == nil {
		bundle := &guardrails.Bundle{Connections: []*api.GuardrailConnection{connection}}
		_, projectErr = bundle.ProjectConnections(ctx, r.Client, connection.Namespace, r.StoreName)
	}
	status := api.GuardrailResourceStatus{
		ObservedGeneration: connection.Generation,
		State:              "Ready",
		Message:            guardrailAccepted,
	}
	switch {
	case err != nil:
		status.State = "Error"
		status.Message = err.Error()
	case missing != nil:
		status.State = "Pending"
		status.Message = "Waiting for credentials."
	case projectErr != nil:
		slog.ErrorContext(ctx, "project guardrail connection", slog.Any("error", projectErr))
		status.State = "Error"
		status.Message = guardrailRetrying
	}
	data, marshalErr := json.Marshal(connection.Spec)
	if marshalErr != nil {
		return ctrl.Result{}, marshalErr
	}
	sum := sha256.Sum256(data)
	status.Revision = hex.EncodeToString(sum[:])
	if !reflect.DeepEqual(connection.Status, status) {
		patch := client.MergeFrom(connection.DeepCopy())
		connection.Status = status
		if err := r.Status().Patch(ctx, connection, patch); err != nil {
			return ctrl.Result{}, err
		}
	}
	if status.State != "Ready" {
		return ctrl.Result{RequeueAfter: time.Minute}, nil
	}
	settled, err := r.retireSuperseded(ctx, connection)
	if err != nil {
		return ctrl.Result{}, err
	}
	if !settled {
		return ctrl.Result{RequeueAfter: 5 * time.Second}, nil
	}
	return ctrl.Result{RequeueAfter: time.Minute}, nil
}

// retireSuperseded removes replaced credentials after every projected copy has
// synchronized the current one. It reports false while a copy is behind.
func (r *ConnectionReconciler) retireSuperseded(ctx context.Context, connection *api.GuardrailConnection) (bool, error) {
	revisions := custody.Superseded(connection)
	if len(revisions) == 0 {
		return true, nil
	}
	path := connection.CredentialPath()
	copies := &eso.ExternalSecretList{}
	owned := client.MatchingLabels{guardrails.ConnectionUIDLabel: string(connection.UID)}
	if err := r.List(ctx, copies, owned); err != nil {
		return false, err
	}
	settled := true
	for i := range copies.Items {
		item := &copies.Items[i]
		if len(item.Spec.DataFrom) != 1 || item.Spec.DataFrom[0].Extract == nil {
			return false, fmt.Errorf("credential projection %s/%s has an unexpected source", item.Namespace, item.Name)
		}
		if item.Spec.DataFrom[0].Extract.Key != path {
			patch := client.MergeFromWithOptions(item.DeepCopy(), client.MergeFromWithOptimisticLock{})
			item.Spec.DataFrom[0].Extract.Key = path
			if err := r.Patch(ctx, item, patch); err != nil {
				return false, fmt.Errorf("move credential projection: %w", err)
			}
			settled = false
			continue
		}
		settled = settled && synchronized(item)
	}
	if !settled {
		return false, nil
	}
	prefix := api.GuardrailCredentialPrefix(connection.Namespace, connection.Name)
	remove := custody.Remover(r.Bao.KVv2(r.OpenBaoSecretMountPath), r.CustomerCluster)
	for _, revision := range revisions {
		if err := remove(ctx, prefix+"/"+revision); err != nil {
			return false, fmt.Errorf("retire guardrail credential: %w", err)
		}
	}
	patch := client.MergeFromWithOptions(connection.DeepCopy(), client.MergeFromWithOptimisticLock{})
	custody.ForgetSuperseded(connection)
	if err := r.Patch(ctx, connection, patch); err != nil {
		return false, fmt.Errorf("record retired guardrail credentials: %w", err)
	}
	return true, nil
}

// synchronized reports whether the copy holds the source its spec names. The
// operator prefixes the synchronized version with the generation it read.
func synchronized(item *eso.ExternalSecret) bool {
	generation := strconv.FormatInt(item.Generation, 10) + "-"
	if !strings.HasPrefix(item.Status.SyncedResourceVersion, generation) {
		return false
	}
	return slices.ContainsFunc(item.Status.Conditions, func(condition eso.ExternalSecretStatusCondition) bool {
		return condition.Type == eso.ExternalSecretReady && condition.Status == corev1.ConditionTrue
	})
}

func (r *ConnectionReconciler) reconcileDelete(ctx context.Context, connection *api.GuardrailConnection) (ctrl.Result, error) {
	if !controllerutil.ContainsFinalizer(connection, api.GuardrailConnectionFinalizer) {
		return ctrl.Result{}, nil
	}
	selector := client.MatchingLabels{guardrails.ConnectionUIDLabel: string(connection.UID)}
	backends := &agw.AgentgatewayBackendList{}
	if err := r.List(ctx, backends, selector); err != nil {
		return ctrl.Result{}, err
	}
	for i := range backends.Items {
		if err := r.Delete(ctx, &backends.Items[i]); client.IgnoreNotFound(err) != nil {
			return ctrl.Result{}, err
		}
	}
	externalSecrets := &eso.ExternalSecretList{}
	if err := r.List(ctx, externalSecrets, selector); err != nil {
		return ctrl.Result{}, err
	}
	for i := range externalSecrets.Items {
		if err := r.Delete(ctx, &externalSecrets.Items[i]); client.IgnoreNotFound(err) != nil {
			return ctrl.Result{}, err
		}
	}
	secrets := &corev1.SecretList{}
	if err := r.List(ctx, secrets, selector); err != nil {
		return ctrl.Result{}, err
	}
	for i := range secrets.Items {
		if err := r.Delete(ctx, &secrets.Items[i]); client.IgnoreNotFound(err) != nil {
			return ctrl.Result{}, err
		}
	}
	if len(backends.Items)+len(externalSecrets.Items)+len(secrets.Items) > 0 {
		return ctrl.Result{RequeueAfter: time.Second}, nil
	}
	// A credential can be stored without ever being used, so its spec cannot
	// say whether there is one.
	path := api.GuardrailCredentialPrefix(connection.Namespace, connection.Name)
	request := r.Bao.NewRequest("LIST", "/v1/"+r.OpenBaoSecretMountPath+"/metadata/"+path)
	response, err := r.Bao.RawRequestWithContext(ctx, request)
	if response != nil {
		defer response.Body.Close()
	}
	var responseError *baoapi.ResponseError
	missing := errors.As(err, &responseError) && responseError.StatusCode == http.StatusNotFound
	if err != nil && !missing {
		return ctrl.Result{}, fmt.Errorf("list guardrail credential revisions: %w", err)
	}
	var keys guardrailCredentialKeys
	if err == nil {
		if err := response.DecodeJSON(&keys); err != nil {
			return ctrl.Result{}, fmt.Errorf("decode guardrail credential revisions: %w", err)
		}
	}
	remove := custody.Remover(r.Bao.KVv2(r.OpenBaoSecretMountPath), r.CustomerCluster)
	for _, key := range keys.Data.Keys {
		// Hosted stores a credential before its connection, so another creation
		// waiting for this name may already have one here.
		staged := !r.CustomerCluster && configuration.Staged(connection)
		if staged && key != connection.Spec.CredentialRevision {
			continue
		}
		if err := remove(ctx, path+"/"+key); err != nil {
			return ctrl.Result{}, fmt.Errorf("retire guardrail credential: %w", err)
		}
	}
	return ctrl.Result{}, ctrlutil.RemoveFinalizer(ctx, r.Client, connection, api.GuardrailConnectionFinalizer)
}

const (
	guardrailAccepted = "Configuration accepted. Workloads report enforcement rollout separately."
	guardrailRetrying = "Configuration could not be applied. It is retried automatically."
)

// SetupWithManager registers detector connection reconciliation.
func (r *ConnectionReconciler) SetupWithManager(manager ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(manager).
		For(&api.GuardrailConnection{}).
		Named("guardrail-connection").
		Complete(r)
}

// PolicyReconciler validates resolved policy capabilities as dependencies change.
type PolicyReconciler struct{ client.Client }

// Reconcile validates the complete detector configuration for one reusable policy.
func (r *PolicyReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	policy := &api.GuardrailPolicy{}
	if err := r.Get(ctx, req.NamespacedName, policy); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if !policy.DeletionTimestamp.IsZero() {
		return ctrl.Result{}, nil
	}
	if configuration.Staged(policy) {
		return ctrlutil.CollectStage(ctx, r.Client, policy)
	}
	bundle, err := guardrails.CompilePolicy(ctx, r.Client, policy.Namespace, policy)
	status := api.GuardrailResourceStatus{
		ObservedGeneration: policy.Generation,
		State:              "Ready",
		Message:            guardrailAccepted,
	}
	var apiErr apierrors.APIStatus
	switch {
	case errors.As(err, &apiErr):
		slog.ErrorContext(ctx, "compile guardrail policy", slog.Any("error", err))
		status.State = "Error"
		status.Message = guardrailRetrying
	case err != nil:
		status.State = "Error"
		status.Message = err.Error()
	default:
		status.Revision = bundle.Revision
	}
	if !reflect.DeepEqual(policy.Status, status) {
		patch := client.MergeFrom(policy.DeepCopy())
		policy.Status = status
		if err := r.Status().Patch(ctx, policy, patch); err != nil {
			return ctrl.Result{}, err
		}
	}
	return ctrl.Result{RequeueAfter: time.Minute}, nil
}

// SetupWithManager registers policy and detector dependency watches.
func (r *PolicyReconciler) SetupWithManager(manager ctrl.Manager) error {
	dependencies := handler.EnqueueRequestsFromMapFunc(func(ctx context.Context, _ client.Object) []reconcile.Request {
		list := &api.GuardrailPolicyList{}
		if err := r.List(ctx, list); err != nil {
			slog.ErrorContext(ctx, "list guardrail policies for connection change", "err", err)
			return nil
		}
		requests := make([]reconcile.Request, 0, len(list.Items))
		for _, policy := range list.Items {
			requests = append(requests, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(&policy)})
		}
		return requests
	})
	return ctrl.NewControllerManagedBy(manager).
		For(&api.GuardrailPolicy{}).
		Watches(&api.GuardrailConnection{}, dependencies).
		Named("guardrail-policy").
		Complete(r)
}
