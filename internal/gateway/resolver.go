package gateway

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/cache"
	ctrlcache "sigs.k8s.io/controller-runtime/pkg/cache"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/accuknox/agentz/internal/gateway/apiutil"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

type resolvedAgent struct {
	Target string
	Agent  *agentzv1alpha1.Agent
}

// resolver reads Agents from the gateway's Kubernetes cache, and tells
// streams about changes to the objects they show.
type resolver struct {
	targetOverride string
	cache          ctrlclient.Reader
	agents         broadcaster[*agentzv1alpha1.Agent]
	runs           broadcaster[*agentzv1alpha1.WorkflowRun]
	secrets        broadcaster[*agentzv1alpha1.Secret]
	mcpConnections broadcaster[*agentzv1alpha1.MCPConnection]
	providers      broadcaster[*agentzv1alpha1.InferenceProvider]
	pools          broadcaster[*agentzv1alpha1.InferencePool]
	sandboxes      broadcaster[*agentzv1alpha1.Sandbox]
	scheduleEvents topicEvents
	deletedAgents  chan types.NamespacedName
}

// newResolver registers its watches with kube, which must sync before the
// resolver serves.
func newResolver(ctx context.Context, kube ctrlcache.Cache, targetOverride string) (*resolver, error) {
	r := &resolver{
		targetOverride: strings.TrimSpace(targetOverride),
		cache:          kube,
		deletedAgents:  make(chan types.NamespacedName, 256),
	}
	err := errors.Join(
		broadcast(ctx, kube, &r.agents),
		broadcast(ctx, kube, &r.runs),
		broadcast(ctx, kube, &r.secrets),
		broadcast(ctx, kube, &r.mcpConnections),
		broadcast(ctx, kube, &r.providers),
		broadcast(ctx, kube, &r.pools),
		broadcast(ctx, kube, &r.sandboxes),
	)
	if err != nil {
		return nil, err
	}
	agents, err := kube.GetInformer(ctx, &agentzv1alpha1.Agent{})
	if err != nil {
		return nil, fmt.Errorf("watch Agents: %w", err)
	}
	_, err = agents.AddEventHandler(cache.ResourceEventHandlerFuncs{
		DeleteFunc: func(obj any) {
			agent, ok := informerObject[*agentzv1alpha1.Agent](obj)
			if !ok {
				return
			}
			select {
			case r.deletedAgents <- types.NamespacedName{Namespace: agent.Namespace, Name: agent.Name}:
			default: // Periodic repair covers missed deletes without blocking watch delivery.
			}
		},
	})
	if err != nil {
		return nil, fmt.Errorf("register Agent deletion handler: %w", err)
	}
	schedules, err := kube.GetInformer(ctx, &agentzv1alpha1.WorkflowSchedule{})
	if err != nil {
		return nil, fmt.Errorf("watch WorkflowSchedules: %w", err)
	}
	// Coalesced invalidations follow the same cache that serves thread rows.
	invalidateSchedule := func(obj any) {
		if schedule, ok := informerObject[*agentzv1alpha1.WorkflowSchedule](obj); ok {
			r.scheduleEvents.publish(schedule.Namespace)
		}
	}
	_, err = schedules.AddEventHandler(cache.ResourceEventHandlerFuncs{
		AddFunc: invalidateSchedule,
		UpdateFunc: func(oldObj, newObj any) {
			old := oldObj.(*agentzv1alpha1.WorkflowSchedule)
			next := newObj.(*agentzv1alpha1.WorkflowSchedule)
			same := old.UID == next.UID && old.Generation == next.Generation
			if same && old.DeletionTimestamp.Equal(next.DeletionTimestamp) {
				return
			}
			invalidateSchedule(next)
		},
		DeleteFunc: invalidateSchedule,
	})
	if err != nil {
		return nil, fmt.Errorf("register WorkflowSchedule handler: %w", err)
	}
	return r, nil
}

// getAgent reads an Agent's configuration. Traffic to its pod must use resolveAgent.
func (r *resolver) getAgent(ctx context.Context, namespace, name string) (*agentzv1alpha1.Agent, error) {
	agt := &agentzv1alpha1.Agent{}
	err := r.cache.Get(ctx, types.NamespacedName{Namespace: namespace, Name: name}, agt)
	if apierrors.IsNotFound(err) {
		return nil, errAgentNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get Agent %q: %w", name, err)
	}
	return agt, nil
}

// resolveAgent is the single gate for gateway traffic to an Agent pod.
func (r *resolver) resolveAgent(ctx context.Context, namespace, agentName string) (*resolvedAgent, error) {
	agt, err := r.getAgent(ctx, namespace, agentName)
	if err != nil {
		return nil, err
	}
	if status, _ := agentStatus(agt); status != gatewayapi.IDLE {
		return nil, agentNotReadyError()
	}
	return &resolvedAgent{Target: r.agentTarget(agt), Agent: agt}, nil
}

// agentTransport carries traffic to Agent pods. An Agent's Service starts
// routing to a new pod a moment after the pod turns ready and refuses
// connections until then. A refused dial sent nothing, so it is retried
// briefly for any request.
func agentTransport() *http.Transport {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.MaxIdleConnsPerHost = 32
	dial := transport.DialContext
	transport.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		for wait := 50 * time.Millisecond; ; wait *= 2 {
			conn, err := dial(ctx, network, addr)
			if !errors.Is(err, syscall.ECONNREFUSED) || wait > time.Second {
				return conn, err
			}
			select {
			case <-ctx.Done():
				return nil, err
			case <-time.After(wait):
			}
		}
	}
	return transport
}

func agentNotReadyError() *apiutil.APIError {
	return apiutil.NewError(http.StatusConflict, apiutil.AgentNotReadyCode, "Agent is not ready", nil)
}

// agentNotReady reports whether the gateway refused traffic to an Agent that
// is not ready. Background work skips such Agents and retries on its own cadence.
func agentNotReady(err error) bool {
	apiErr, ok := errors.AsType[*apiutil.APIError](err)
	return ok && apiErr.Code == apiutil.AgentNotReadyCode
}

func (r *resolver) agentTarget(agt *agentzv1alpha1.Agent) string {
	if r.targetOverride != "" {
		return r.targetOverride
	}
	svcName := strings.TrimSpace(agt.Status.ServiceName)
	if svcName == "" {
		svcName = agt.Name
	}
	return fmt.Sprintf("%s.%s.svc.cluster.local:%d", svcName, agt.Namespace, 4096)
}

// agentStatus reports an Agent's API status and the message explaining it.
func agentStatus(agt *agentzv1alpha1.Agent) (gatewayapi.AgentStatus, string) {
	conditions := agt.Status.Conditions
	ready := apimeta.FindStatusCondition(conditions, agentzv1alpha1.ConditionTypeReady.String())
	degraded := apimeta.FindStatusCondition(conditions, agentzv1alpha1.ConditionTypeDegraded.String())
	switch {
	case ready != nil && ready.Status == metav1.ConditionTrue:
		return gatewayapi.IDLE, ready.Message
	case ready != nil && ready.Reason == agentzv1alpha1.ReasonAsleep:
		return gatewayapi.SLEEPING, ready.Message
	case degraded != nil && degraded.Status == metav1.ConditionTrue:
		return gatewayapi.DEGRADED, degraded.Message
	case ready != nil && ready.Reason == agentzv1alpha1.ReasonWaking:
		return gatewayapi.WAKING, ready.Message
	}
	progressing := apimeta.FindStatusCondition(conditions, agentzv1alpha1.ConditionTypeProgressing.String())
	if progressing != nil {
		return gatewayapi.PROGRESSING, progressing.Message
	}
	return gatewayapi.PROGRESSING, "Agent status is unknown"
}

var wakeStages = map[string]gatewayapi.AgentWakeStage{
	agentzv1alpha1.ReasonScheduling: gatewayapi.AgentWakeStageSCHEDULING,
	agentzv1alpha1.ReasonLoading:    gatewayapi.AgentWakeStageLOADING,
	agentzv1alpha1.ReasonStarting:   gatewayapi.AgentWakeStageSTARTING,
}

// agentStatusDetail reports when an Agent's WAKING, PROGRESSING or DEGRADED
// status began, and how far a waking Agent has come.
func agentStatusDetail(agt *agentzv1alpha1.Agent, status gatewayapi.AgentStatus) (*time.Time, *gatewayapi.AgentWakeStage) {
	conditionType := agentzv1alpha1.ConditionTypeProgressing
	switch status {
	case gatewayapi.DEGRADED:
		conditionType = agentzv1alpha1.ConditionTypeDegraded
	case gatewayapi.WAKING, gatewayapi.PROGRESSING:
	default:
		return nil, nil
	}
	condition := apimeta.FindStatusCondition(agt.Status.Conditions, conditionType.String())
	if condition == nil || condition.Status != metav1.ConditionTrue {
		return nil, nil
	}
	since := condition.LastTransitionTime.Time
	stage, ok := wakeStages[condition.Reason]
	if status != gatewayapi.WAKING || !ok {
		return &since, nil
	}
	return &since, &stage
}

// change is the latest state of a watched object. The object is shared with
// the cache and must not be modified.
type change[T ctrlclient.Object] struct {
	object  T
	deleted bool
}

// broadcaster tells the streams watching a namespace about changes to its
// objects of one kind.
type broadcaster[T ctrlclient.Object] struct {
	mu       sync.Mutex
	watchers map[string]map[*watcher[T]]struct{}
}

// watcher coalesces the changes a stream wants. A burst signals wake once,
// and only each object's latest change waits to be taken.
type watcher[T ctrlclient.Object] struct {
	match   func(T) bool
	wake    chan<- struct{}
	mu      sync.Mutex
	changes map[string]change[T]
}

// broadcast publishes kube's changes to objects of b's kind.
func broadcast[O any, T interface {
	*O
	ctrlclient.Object
}](ctx context.Context, kube ctrlcache.Cache, b *broadcaster[T]) error {
	informer, err := kube.GetInformer(ctx, T(new(O)))
	if err != nil {
		return fmt.Errorf("watch %T: %w", T(nil), err)
	}
	publish := func(obj any, deleted bool) {
		if object, ok := informerObject[T](obj); ok {
			b.publish(object, deleted)
		}
	}
	_, err = informer.AddEventHandler(cache.ResourceEventHandlerFuncs{
		AddFunc:    func(obj any) { publish(obj, false) },
		UpdateFunc: func(_, obj any) { publish(obj, false) },
		DeleteFunc: func(obj any) { publish(obj, true) },
	})
	if err != nil {
		return fmt.Errorf("register %T handler: %w", T(nil), err)
	}
	return nil
}

// notify signals wake on every change to a matching object in namespace
// until ctx ends. A nil match matches every object.
func (b *broadcaster[T]) notify(ctx context.Context, namespace string, match func(T) bool, wake chan<- struct{}) {
	b.add(ctx, namespace, &watcher[T]{match: match, wake: wake})
}

// watch is notify for a stream that also takes the changes.
func (b *broadcaster[T]) watch(ctx context.Context, namespace string, match func(T) bool, wake chan<- struct{}) *watcher[T] {
	return b.add(ctx, namespace, &watcher[T]{match: match, wake: wake, changes: map[string]change[T]{}})
}

func (b *broadcaster[T]) add(ctx context.Context, namespace string, w *watcher[T]) *watcher[T] {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.watchers == nil {
		b.watchers = map[string]map[*watcher[T]]struct{}{}
	}
	if b.watchers[namespace] == nil {
		b.watchers[namespace] = map[*watcher[T]]struct{}{}
	}
	b.watchers[namespace][w] = struct{}{}
	context.AfterFunc(ctx, func() {
		b.mu.Lock()
		defer b.mu.Unlock()
		delete(b.watchers[namespace], w)
		if len(b.watchers[namespace]) == 0 {
			delete(b.watchers, namespace)
		}
	})
	return w
}

func (b *broadcaster[T]) publish(object T, deleted bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for w := range b.watchers[object.GetNamespace()] {
		if w.match != nil && !w.match(object) {
			continue
		}
		if w.changes != nil {
			w.mu.Lock()
			w.changes[object.GetName()] = change[T]{object: object, deleted: deleted}
			w.mu.Unlock()
		}
		nudge(w.wake)
	}
}

// take returns the changes since the last take.
func (w *watcher[T]) take() []change[T] {
	w.mu.Lock()
	defer w.mu.Unlock()
	changes := slices.Collect(maps.Values(w.changes))
	clear(w.changes)
	return changes
}

// informerObject unwraps an informer event's object, including the tombstone
// of a missed deletion.
func informerObject[T any](obj any) (T, bool) {
	if tombstone, ok := obj.(cache.DeletedFinalStateUnknown); ok {
		obj = tombstone.Obj
	}
	item, ok := obj.(T)
	return item, ok
}
