package gateway

import (
	"context"
	"fmt"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// deleteAgentResources reports whether Kubernetes cleanup is still pending.
func (s *Service) deleteAgentResources(ctx context.Context, namespace, name string, uid types.UID) (bool, error) {
	live := s.kube.authorityReader()
	scope := client.InNamespace(namespace)

	// Secrets belong to the Tenant and reference the Agent by name. Snapshot
	// their UIDs before checking the Agent so a retry cannot follow a replacement.
	var secrets agentzv1alpha1.SecretList
	if err := live.List(ctx, &secrets, scope); err != nil {
		return false, err
	}
	var agent agentzv1alpha1.Agent
	key := client.ObjectKey{Namespace: namespace, Name: name}
	err := live.Get(ctx, key, &agent)
	if err != nil && !apierrors.IsNotFound(err) {
		return false, err
	}
	pending := err == nil
	if pending {
		if uid == "" || agent.UID != uid {
			return false, fmt.Errorf("agent %s has a different UID", key)
		}
		if agent.DeletionTimestamp.IsZero() {
			policy := client.PropagationPolicy(metav1.DeletePropagationForeground)
			err = s.kube.client.Delete(ctx, &agent, client.Preconditions{UID: &uid}, policy)
			if err != nil && !apierrors.IsNotFound(err) {
				return false, err
			}
		}
	}
	for i := range secrets.Items {
		secret := &secrets.Items[i]
		if secret.Spec.AgentRef.Name != name {
			continue
		}
		pending = true
		if !secret.DeletionTimestamp.IsZero() {
			continue
		}
		err = s.kube.client.Delete(ctx, secret, client.Preconditions{UID: &secret.UID})
		if err != nil && !apierrors.IsNotFound(err) {
			return false, err
		}
	}
	if pending {
		return true, nil
	}

	// Schedules and runs have controller references. An Agent deleted outside
	// the gateway can disappear before garbage collection reaches its children.
	var schedules agentzv1alpha1.WorkflowScheduleList
	if err := live.List(ctx, &schedules, scope); err != nil {
		return false, err
	}
	for i := range schedules.Items {
		if schedules.Items[i].Spec.AgentName == name {
			return true, nil
		}
	}
	var runs agentzv1alpha1.WorkflowRunList
	if err := live.List(ctx, &runs, scope); err != nil {
		return false, err
	}
	for i := range runs.Items {
		if runs.Items[i].Spec.AgentName == name {
			return true, nil
		}
	}
	return false, nil
}
