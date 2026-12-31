// Package agentexec runs scoped agent operations against local Kubernetes and OpenCode.
package agentexec

import (
	"context"
	"errors"
	"sync"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	coordination "k8s.io/client-go/kubernetes/typed/coordination/v1"
	"k8s.io/client-go/util/retry"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"

	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// Local owns the Kubernetes and native clients on the execution target.
type Local struct {
	Leases    coordination.LeasesGetter
	Resources ctrlclient.Client
	Activity  *Activity
	Open      func(context.Context, Target) (gatewayapi.ClientWithResponsesInterface, error)
}

// Activity coalesces wake requests across callers in this process.
type Activity struct {
	wakes sync.Map
}

// ErrAsleep prevents work from reaching an agent during scale-down.
var ErrAsleep = errors.New("agent is stopping")

// ErrActivity means availability could not be confirmed before sending work.
var ErrActivity = errors.New("could not renew agent activity")

// agentWake serializes an Agent's renewals: a caller that arrives during a
// write waits for its result, and renews itself if that write failed.
type agentWake struct {
	mu      sync.Mutex
	renewed time.Time
}

// Wake coalesces activity renewals. Only an explicit retry acknowledges a failed wake.
func (l Local) Wake(ctx context.Context, namespace, agent string, retryFailed bool) error {
	key := types.NamespacedName{Namespace: namespace, Name: agent}
	if retryFailed {
		agt := &agentzv1alpha1.Agent{}
		if err := l.Resources.Get(ctx, key, agt); ctrlclient.IgnoreNotFound(err) != nil {
			return err
		}
		if failed := agt.Status.FailedWake(); failed != "" {
			_, err := l.renewActivity(ctx, key, time.Now(), failed)
			return err
		}
	}
	value, _ := l.Activity.wakes.LoadOrStore(key, &agentWake{})
	wake := value.(*agentWake)
	wake.mu.Lock()
	defer wake.mu.Unlock()
	now := time.Now()
	if now.Sub(wake.renewed) < agentzv1alpha1.AgentActivityRenewInterval {
		return nil
	}
	asleep, err := l.renewActivity(ctx, key, now, "")
	if err != nil {
		return errors.Join(ErrActivity, err)
	}
	if asleep {
		return ErrAsleep
	}
	wake.renewed = now
	return nil
}

// renewActivity moves the Agent's activity Lease forward to now and, given a
// failed wake, records a request to retry it. It reports whether the Agent
// controller is stopping the Agent.
func (l Local) renewActivity(ctx context.Context, agent types.NamespacedName, now time.Time, failedWake string) (bool, error) {
	leases := l.Leases.Leases(agent.Namespace)
	asleep := false
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		lease, err := leases.Get(ctx, agent.Name+agentzv1alpha1.AgentActivityLeaseSuffix, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			// The Agent controller creates the Lease renewed.
			return nil
		}
		if err != nil {
			return err
		}
		_, asleep = lease.Annotations[agentzv1alpha1.AgentAsleepAnnotation]
		renewed := lease.Spec.RenewTime != nil && !lease.Spec.RenewTime.Time.Before(now)
		switch {
		case failedWake == "":
			if renewed {
				return nil
			}
		case lease.Annotations[agentzv1alpha1.AgentWakeRetryAnnotation] == failedWake:
			return nil
		default:
			metav1.SetMetaDataAnnotation(&lease.ObjectMeta, agentzv1alpha1.AgentWakeRetryAnnotation, failedWake)
		}
		if !renewed {
			lease.Spec.RenewTime = &metav1.MicroTime{Time: now}
		}
		_, err = leases.Update(ctx, lease, metav1.UpdateOptions{})
		return err
	})
	return asleep, err
}
