package gateway

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	apimeta "k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/client-go/tools/cache"
	ctrl "sigs.k8s.io/controller-runtime"

	"github.com/accuknox/agentz/internal/gateway/apiutil"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
	clientset "github.com/accuknox/agentz/pkg/controller/clientset/versioned"
	informers "github.com/accuknox/agentz/pkg/controller/informers/externalversions"
	listersv1alpha1 "github.com/accuknox/agentz/pkg/controller/listers/agentz/v1alpha1"
)

const agentNotReadyCode = "agent_not_ready"

type resolvedAgent struct {
	Target string
	Agent  *agentzv1alpha1.Agent
}

type agentWatchEventType string

const (
	agentWatchEventChanged agentWatchEventType = "changed"
	agentWatchEventDeleted agentWatchEventType = "deleted"
)

type agentWatchEvent struct {
	Type  agentWatchEventType
	Agent *agentzv1alpha1.Agent
}

type workflowRunWatchEventType string

const (
	workflowRunWatchEventChanged workflowRunWatchEventType = "changed"
	workflowRunWatchEventDeleted workflowRunWatchEventType = "deleted"
)

type workflowRunWatchEvent struct {
	Type workflowRunWatchEventType
	Run  *agentzv1alpha1.WorkflowRun
}

type secretWatchEventType string

const (
	secretWatchEventChanged secretWatchEventType = "changed"
	secretWatchEventDeleted secretWatchEventType = "deleted"
)

type secretWatchEvent struct {
	Type   secretWatchEventType
	Secret *agentzv1alpha1.Secret
}

type mcpConnectionWatchEventType string

const (
	mcpConnectionWatchEventChanged mcpConnectionWatchEventType = "changed"
	mcpConnectionWatchEventDeleted mcpConnectionWatchEventType = "deleted"
)

type mcpConnectionWatchEvent struct {
	Type       mcpConnectionWatchEventType
	Connection *agentzv1alpha1.MCPConnection
}

type resolver struct {
	targetOverride string
	client         clientset.Interface
	agents         listersv1alpha1.AgentLister
	secrets        listersv1alpha1.SecretLister
	mcpConnections listersv1alpha1.MCPConnectionLister
	schedules      listersv1alpha1.WorkflowScheduleLister
	scheduleEvents chatSessionEvents
	stopCh         chan struct{}
	stopOnce       sync.Once
	watchMu        sync.Mutex
	agentWatchers  map[chan agentWatchEvent]struct{}
	runWatchers    map[chan workflowRunWatchEvent]struct{}
	secretWatchers map[chan secretWatchEvent]struct{}
	mcpWatchers    map[chan mcpConnectionWatchEvent]struct{}
}

func newResolver(ctx context.Context, targetOverride string) (*resolver, error) {
	cfg, err := ctrl.GetConfig()
	if err != nil {
		return nil, fmt.Errorf("load kube config: %w", err)
	}

	cs, err := clientset.NewForConfig(cfg)
	if err != nil {
		return nil, fmt.Errorf("create agent clientset: %w", err)
	}

	factory := informers.NewSharedInformerFactoryWithOptions(cs, 30*time.Second)
	agentInformer := factory.Agentz().V1alpha1().Agents()
	workflowRunInformer := factory.Agentz().V1alpha1().WorkflowRuns()
	scheduleInformer := factory.Agentz().V1alpha1().WorkflowSchedules()
	secretInformer := factory.Agentz().V1alpha1().Secrets()
	mcpInformer := factory.Agentz().V1alpha1().MCPConnections()

	r := &resolver{
		targetOverride: strings.TrimSpace(targetOverride),
		client:         cs,
		agents:         agentInformer.Lister(),
		secrets:        secretInformer.Lister(),
		mcpConnections: mcpInformer.Lister(),
		schedules:      scheduleInformer.Lister(),
		stopCh:         make(chan struct{}),
		agentWatchers:  make(map[chan agentWatchEvent]struct{}),
		runWatchers:    make(map[chan workflowRunWatchEvent]struct{}),
		secretWatchers: make(map[chan secretWatchEvent]struct{}),
		mcpWatchers:    make(map[chan mcpConnectionWatchEvent]struct{}),
	}
	_, err = agentInformer.Informer().AddEventHandler(cache.ResourceEventHandlerFuncs{
		AddFunc: func(obj any) {
			r.broadcastAgentEvent(agentWatchEventChanged, agentFromInformerObject(obj))
		},
		UpdateFunc: func(_, newObj any) {
			r.broadcastAgentEvent(agentWatchEventChanged, agentFromInformerObject(newObj))
		},
		DeleteFunc: func(obj any) {
			r.broadcastAgentEvent(agentWatchEventDeleted, agentFromInformerObject(obj))
		},
	})
	if err != nil {
		r.Close()
		return nil, fmt.Errorf("register agent informer handler: %w", err)
	}
	_, err = workflowRunInformer.Informer().AddEventHandler(cache.ResourceEventHandlerFuncs{
		AddFunc: func(obj any) {
			r.broadcastWorkflowRunEvent(workflowRunWatchEventChanged, workflowRunFromInformerObject(obj))
		},
		UpdateFunc: func(_, newObj any) {
			r.broadcastWorkflowRunEvent(workflowRunWatchEventChanged, workflowRunFromInformerObject(newObj))
		},
		DeleteFunc: func(obj any) {
			r.broadcastWorkflowRunEvent(workflowRunWatchEventDeleted, workflowRunFromInformerObject(obj))
		},
	})
	if err != nil {
		r.Close()
		return nil, fmt.Errorf("register workflow run informer handler: %w", err)
	}
	// Coalesced invalidations follow the same cache that serves thread rows.
	// Deletion handlers also receive tombstones after a missed watch event.
	invalidateSchedule := func(obj any) {
		key, err := cache.DeletionHandlingMetaNamespaceKeyFunc(obj)
		if err != nil {
			return
		}
		namespace, _, err := cache.SplitMetaNamespaceKey(key)
		if err != nil {
			return
		}
		r.scheduleEvents.publish(namespace)
	}
	_, err = scheduleInformer.Informer().AddEventHandler(cache.ResourceEventHandlerFuncs{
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
		r.Close()
		return nil, fmt.Errorf("register workflow schedule informer handler: %w", err)
	}
	_, err = secretInformer.Informer().AddEventHandler(cache.ResourceEventHandlerFuncs{
		AddFunc: func(obj any) {
			r.broadcastSecretEvent(secretWatchEventChanged, secretFromInformerObject(obj))
		},
		UpdateFunc: func(_, newObj any) {
			r.broadcastSecretEvent(secretWatchEventChanged, secretFromInformerObject(newObj))
		},
		DeleteFunc: func(obj any) {
			r.broadcastSecretEvent(secretWatchEventDeleted, secretFromInformerObject(obj))
		},
	})
	if err != nil {
		r.Close()
		return nil, fmt.Errorf("register secret informer handler: %w", err)
	}
	_, err = mcpInformer.Informer().AddEventHandler(cache.ResourceEventHandlerFuncs{
		AddFunc: func(obj any) {
			r.broadcastMCPConnectionEvent(
				mcpConnectionWatchEventChanged,
				mcpConnectionFromInformerObject(obj),
			)
		},
		UpdateFunc: func(_, newObj any) {
			r.broadcastMCPConnectionEvent(
				mcpConnectionWatchEventChanged,
				mcpConnectionFromInformerObject(newObj),
			)
		},
		DeleteFunc: func(obj any) {
			r.broadcastMCPConnectionEvent(
				mcpConnectionWatchEventDeleted,
				mcpConnectionFromInformerObject(obj),
			)
		},
	})
	if err != nil {
		r.Close()
		return nil, fmt.Errorf("register mcp connection informer handler: %w", err)
	}
	go func() {
		select {
		case <-ctx.Done():
			r.Close()
		case <-r.stopCh:
		}
	}()

	factory.Start(r.stopCh)

	ok := cache.WaitForCacheSync(
		r.stopCh,
		agentInformer.Informer().HasSynced,
		workflowRunInformer.Informer().HasSynced,
		scheduleInformer.Informer().HasSynced,
		secretInformer.Informer().HasSynced,
		mcpInformer.Informer().HasSynced,
	)
	if !ok {
		r.Close()
		return nil, fmt.Errorf("gateway informer cache did not sync")
	}
	return r, nil
}

// Close closes subscriber channels and signals the informers to stop.
func (r *resolver) Close() {
	if r == nil || r.stopCh == nil {
		return
	}
	r.stopOnce.Do(func() {
		r.watchMu.Lock()
		for ch := range r.agentWatchers {
			close(ch)
		}
		clear(r.agentWatchers)
		for ch := range r.runWatchers {
			close(ch)
		}
		clear(r.runWatchers)
		for ch := range r.secretWatchers {
			close(ch)
		}
		clear(r.secretWatchers)
		for ch := range r.mcpWatchers {
			close(ch)
		}
		clear(r.mcpWatchers)
		r.watchMu.Unlock()
		close(r.stopCh)
	})
}

func (r *resolver) watchAgents() (<-chan agentWatchEvent, func()) {
	ch := make(chan agentWatchEvent, 16)
	r.watchMu.Lock()
	r.agentWatchers[ch] = struct{}{}
	r.watchMu.Unlock()

	cancel := func() {
		r.watchMu.Lock()
		if _, ok := r.agentWatchers[ch]; ok {
			delete(r.agentWatchers, ch)
			close(ch)
		}
		r.watchMu.Unlock()
	}
	return ch, cancel
}

func (r *resolver) watchWorkflowRuns() (<-chan workflowRunWatchEvent, func()) {
	ch := make(chan workflowRunWatchEvent, 16)
	r.watchMu.Lock()
	r.runWatchers[ch] = struct{}{}
	r.watchMu.Unlock()

	cancel := func() {
		r.watchMu.Lock()
		if _, ok := r.runWatchers[ch]; ok {
			delete(r.runWatchers, ch)
			close(ch)
		}
		r.watchMu.Unlock()
	}
	return ch, cancel
}

func (r *resolver) watchSecrets() (<-chan secretWatchEvent, func()) {
	ch := make(chan secretWatchEvent, 16)
	r.watchMu.Lock()
	r.secretWatchers[ch] = struct{}{}
	r.watchMu.Unlock()

	cancel := func() {
		r.watchMu.Lock()
		if _, ok := r.secretWatchers[ch]; ok {
			delete(r.secretWatchers, ch)
			close(ch)
		}
		r.watchMu.Unlock()
	}
	return ch, cancel
}

func (r *resolver) watchMCPConnections() (<-chan mcpConnectionWatchEvent, func()) {
	ch := make(chan mcpConnectionWatchEvent, 16)
	r.watchMu.Lock()
	r.mcpWatchers[ch] = struct{}{}
	r.watchMu.Unlock()

	cancel := func() {
		r.watchMu.Lock()
		if _, ok := r.mcpWatchers[ch]; ok {
			delete(r.mcpWatchers, ch)
			close(ch)
		}
		r.watchMu.Unlock()
	}
	return ch, cancel
}

func (r *resolver) broadcastAgentEvent(typ agentWatchEventType, agt *agentzv1alpha1.Agent) {
	if agt == nil {
		return
	}
	evt := agentWatchEvent{
		Type:  typ,
		Agent: agt.DeepCopy(),
	}

	r.watchMu.Lock()
	defer r.watchMu.Unlock()
	for ch := range r.agentWatchers {
		select {
		case ch <- evt:
		default:
		}
	}
}

func (r *resolver) broadcastWorkflowRunEvent(typ workflowRunWatchEventType, run *agentzv1alpha1.WorkflowRun) {
	if run == nil {
		return
	}
	evt := workflowRunWatchEvent{
		Type: typ,
		Run:  run.DeepCopy(),
	}

	r.watchMu.Lock()
	defer r.watchMu.Unlock()
	for ch := range r.runWatchers {
		select {
		case ch <- evt:
		default:
		}
	}
}

func (r *resolver) broadcastSecretEvent(typ secretWatchEventType, secret *agentzv1alpha1.Secret) {
	if secret == nil {
		return
	}
	evt := secretWatchEvent{
		Type:   typ,
		Secret: secret.DeepCopy(),
	}

	r.watchMu.Lock()
	defer r.watchMu.Unlock()
	for ch := range r.secretWatchers {
		select {
		case ch <- evt:
		default:
		}
	}
}

func (r *resolver) broadcastMCPConnectionEvent(typ mcpConnectionWatchEventType, conn *agentzv1alpha1.MCPConnection) {
	if conn == nil {
		return
	}
	evt := mcpConnectionWatchEvent{
		Type:       typ,
		Connection: conn.DeepCopy(),
	}

	r.watchMu.Lock()
	defer r.watchMu.Unlock()
	for ch := range r.mcpWatchers {
		select {
		case ch <- evt:
		default:
		}
	}
}

// getAgent reads an Agent's configuration. Traffic to its pod must use resolveAgent.
func (r *resolver) getAgent(namespace, name string) (*agentzv1alpha1.Agent, error) {
	agt, err := r.agents.Agents(namespace).Get(name)
	if err != nil {
		return nil, errAgentNotFound
	}
	return agt.DeepCopy(), nil
}

// resolveAgent is the single gate for gateway traffic to an Agent pod.
func (r *resolver) resolveAgent(_ context.Context, namespace, agentName string) (*resolvedAgent, error) {
	agt, err := r.getAgent(namespace, agentName)
	if err != nil {
		return nil, err
	}
	if view := statusFromAgent(agt); view.Phase != agentPhaseReady {
		status := statusFromView(view)
		return nil, &apiutil.APIError{
			Status:      http.StatusConflict,
			Code:        agentNotReadyCode,
			Message:     "Agent is not ready",
			AgentStatus: &status,
		}
	}
	return &resolvedAgent{Target: r.agentTarget(agt), Agent: agt}, nil
}

// agentNotReady reports whether resolveAgent refused traffic to an Agent that
// is not ready. Background work skips such Agents and retries on its own cadence.
func agentNotReady(err error) bool {
	apiErr, ok := errors.AsType[*apiutil.APIError](err)
	return ok && apiErr.Code == agentNotReadyCode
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

func agentFromInformerObject(obj any) *agentzv1alpha1.Agent {
	switch item := obj.(type) {
	case *agentzv1alpha1.Agent:
		return item
	case cache.DeletedFinalStateUnknown:
		if agt, ok := item.Obj.(*agentzv1alpha1.Agent); ok {
			return agt
		}
	default:
		return nil
	}
	return nil
}

func workflowRunFromInformerObject(obj any) *agentzv1alpha1.WorkflowRun {
	switch item := obj.(type) {
	case *agentzv1alpha1.WorkflowRun:
		return item
	case cache.DeletedFinalStateUnknown:
		if run, ok := item.Obj.(*agentzv1alpha1.WorkflowRun); ok {
			return run
		}
	default:
		return nil
	}
	return nil
}

func secretFromInformerObject(obj any) *agentzv1alpha1.Secret {
	switch item := obj.(type) {
	case *agentzv1alpha1.Secret:
		return item
	case cache.DeletedFinalStateUnknown:
		if secret, ok := item.Obj.(*agentzv1alpha1.Secret); ok {
			return secret
		}
	default:
		return nil
	}
	return nil
}

func mcpConnectionFromInformerObject(obj any) *agentzv1alpha1.MCPConnection {
	switch item := obj.(type) {
	case *agentzv1alpha1.MCPConnection:
		return item
	case cache.DeletedFinalStateUnknown:
		if conn, ok := item.Obj.(*agentzv1alpha1.MCPConnection); ok {
			return conn
		}
	default:
		return nil
	}
	return nil
}

type agentPhase int

const (
	agentPhaseReady agentPhase = iota + 1
	agentPhaseProgressing
	agentPhaseDegraded
	agentPhaseNotFound
)

type agentStatusView struct {
	Name      string
	Namespace string
	Phase     agentPhase
	Reason    string
	Message   string
}

func statusFromAgent(agt *agentzv1alpha1.Agent) *agentStatusView {
	view := &agentStatusView{
		Name:      agt.Name,
		Namespace: agt.Namespace,
		Phase:     agentPhaseProgressing,
		Reason:    "Unknown",
		Message:   "Agent status is unknown",
	}

	cond := apimeta.FindStatusCondition(
		agt.Status.Conditions,
		agentzv1alpha1.ConditionTypeReady.String(),
	)
	if cond != nil && cond.Status == "True" {
		view.Phase = agentPhaseReady
		view.Reason = cond.Reason
		view.Message = cond.Message
		return view
	}

	cond = apimeta.FindStatusCondition(
		agt.Status.Conditions,
		agentzv1alpha1.ConditionTypeDegraded.String(),
	)
	if cond != nil && cond.Status == "True" {
		view.Phase = agentPhaseDegraded
		view.Reason = cond.Reason
		view.Message = cond.Message
		return view
	}

	cond = apimeta.FindStatusCondition(
		agt.Status.Conditions,
		agentzv1alpha1.ConditionTypeProgressing.String(),
	)
	if cond != nil {
		view.Phase = agentPhaseProgressing
		view.Reason = cond.Reason
		view.Message = cond.Message
	}
	return view
}
