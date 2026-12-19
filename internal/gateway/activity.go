package gateway

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"sync"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/util/retry"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/accuknox/agentz/internal/authorization"
	"github.com/accuknox/agentz/internal/gateway/apiutil"
	gatewaydb "github.com/accuknox/agentz/internal/gateway/db"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// agentWake serializes an Agent's renewals: a caller that arrives during a
// write waits for its result, and renews itself if that write failed.
type agentWake struct {
	mu      sync.Mutex
	renewed time.Time
}

// wakeAgent renews the Agent's activity Lease for a user-initiated call, at
// most once per AgentActivityRenewInterval. The Agent controller wakes a
// sleeping Agent when the Lease moves. A caller that sends work needs this to
// succeed: its cached Agent status may still show Ready after scale-down begins.
func (s *Service) wakeAgent(ctx context.Context, namespace, agent string) error {
	key := types.NamespacedName{Namespace: namespace, Name: agent}
	value, _ := s.agents.wakes.LoadOrStore(key, &agentWake{})
	wake := value.(*agentWake)
	wake.mu.Lock()
	defer wake.mu.Unlock()
	now := time.Now()
	if now.Sub(wake.renewed) < agentzv1alpha1.AgentActivityRenewInterval {
		return nil
	}
	asleep, err := s.renewActivity(ctx, key, now, "")
	if err != nil {
		slog.WarnContext(ctx, "renew Agent activity", "namespace", namespace, "agent", agent, "error", err)
		return apiutil.NewError(http.StatusBadGateway, apiutil.AgentUnreachableCode, "Could not confirm Agent availability", err)
	}
	if asleep {
		return agentNotReadyError()
	}
	wake.renewed = now
	return nil
}

// externalWakeWait bounds how long an external client's request waits for
// its Agent to wake.
const externalWakeWait = 2 * time.Minute

// awaitAgent holds an external OpenCode client's request until its Agent can
// serve it. Such a client has no wake call of its own, so every request but
// its event stream wakes the Agent; an attached client that only listens
// lets its Agent sleep.
func (s *Service) awaitAgent(ctx context.Context, namespace, agent string, wake bool) error {
	ctx, cancel := context.WithTimeout(ctx, externalWakeWait)
	defer cancel()
	changed := make(chan struct{}, 1)
	s.kube.resolver.agents.notify(ctx, namespace, func(agt *agentzv1alpha1.Agent) bool {
		return agt.Name == agent
	}, changed)
	for {
		agt, err := s.kube.resolver.getAgent(ctx, namespace, agent)
		if err != nil {
			return err
		}
		status := agentStatus(agt)
		if status == gatewayapi.DEGRADED {
			return agentNotReadyError()
		}
		ready := status == gatewayapi.IDLE
		if wake && (ready || status == gatewayapi.SLEEPING) {
			err := s.wakeAgent(ctx, namespace, agent)
			if err != nil && !agentNotReady(err) {
				return err
			}
			ready = ready && err == nil
		}
		if ready {
			return nil
		}
		select {
		case <-ctx.Done():
			return agentNotReadyError()
		case <-changed:
		}
	}
}

// WakeAgent warms up an Agent before its user sends anything, and asks the
// Agent controller to retry a failed wake. The Agent is read from the API
// server because the informer may not have seen the failure being retried.
func (s *Service) WakeAgent(w http.ResponseWriter, r *http.Request, agentName gatewayapi.AgentNamePath) {
	access, apiErr := s.resolveAgentAccess(r.Context(), agentName, authorization.OperationUseSharedAgent)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	key := types.NamespacedName{Namespace: access.namespace, Name: agentName}
	agt := &agentzv1alpha1.Agent{}
	if err := s.kube.client.Get(r.Context(), key, agt); ctrlclient.IgnoreNotFound(err) != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	var err error
	switch failed := agt.Status.FailedWake(); failed {
	case "":
		err = s.wakeAgent(r.Context(), access.namespace, agentName)
	default:
		_, err = s.renewActivity(r.Context(), key, time.Now(), failed)
	}
	if err != nil && !agentNotReady(err) {
		apiutil.WriteError(w, r, mapGatewayStoreError("wake agent", err))
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// renewActivity moves the Agent's activity Lease forward to now and, given a
// failed wake, records a request to retry it. It reports whether the Agent
// controller is stopping the Agent.
func (s *Service) renewActivity(ctx context.Context, agent types.NamespacedName, now time.Time, failedWake string) (bool, error) {
	leases := s.kube.clientset.CoordinationV1().Leases(agent.Namespace)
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
		last := lease.Spec.RenewTime
		renewed := last != nil && !last.Time.Before(now)
		switch {
		case failedWake == "":
			// While the controller holds the sleep mark, keep checking it
			// on every request but avoid competing with its write to clear it.
			recent := last != nil && now.Sub(last.Time) < agentzv1alpha1.AgentActivityRenewInterval
			if renewed || (asleep && recent) {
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

// ptyInput wakes the Agent for each WebSocket data frame a terminal client
// sends. Control frames, such as automatic pongs, let an idle terminal sleep.
type ptyInput struct {
	http.ResponseWriter
	wake func() error
}

// Unwrap exposes the underlying writer to http.ResponseController.
func (w ptyInput) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

// Hijack takes over the connection and watches the frames the client sends.
func (w ptyInput) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	conn, rw, err := http.NewResponseController(w.ResponseWriter).Hijack()
	if err != nil {
		return nil, nil, err
	}
	return &ptyFrames{Conn: conn, wake: w.wake}, rw, nil
}

// ptyFrames follows client WebSocket framing (RFC 6455 section 5.2) across reads.
type ptyFrames struct {
	net.Conn
	wake    func() error
	header  []byte
	payload uint64
}

// Read wakes the Agent once per client data frame header it reads.
func (c *ptyFrames) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	for b := p[:n]; len(b) > 0; {
		if c.payload > 0 {
			skipped := min(c.payload, uint64(len(b)))
			c.payload -= skipped
			b = b[skipped:]
			continue
		}
		c.header = append(c.header, b[0])
		b = b[1:]
		size, payload := frameHeader(c.header)
		if len(c.header) < size {
			continue
		}
		// Opcodes 0x8 and above are control frames.
		if c.header[0]&0x08 == 0 {
			if wakeErr := c.wake(); wakeErr != nil {
				return 0, wakeErr
			}
		}
		c.header, c.payload = c.header[:0], payload
	}
	return n, err
}

// frameHeader returns the size of the frame header that starts h and, once h
// holds all of it, the frame's payload length.
func frameHeader(h []byte) (int, uint64) {
	if len(h) < 2 {
		return 2, 0
	}
	length := h[1] & 0x7f
	size := 2
	switch length {
	case 126:
		size += 2
	case 127:
		size += 8
	}
	if h[1]&0x80 != 0 {
		size += 4
	}
	if len(h) < size {
		return size, 0
	}
	switch length {
	case 126:
		return size, uint64(binary.BigEndian.Uint16(h[2:]))
	case 127:
		return size, binary.BigEndian.Uint64(h[2:])
	}
	return size, uint64(length)
}

// GetAgentActivity tells the Agent controller whether anything is in flight,
// so an Agent never sleeps mid-turn or with a prompt waiting.
func (s *Service) GetAgentActivity(w http.ResponseWriter, r *http.Request, agentName gatewayapi.AgentNamePath) {
	auth, _ := requestAuthState(r.Context())
	if auth.actorType != requestActorSystem {
		apiutil.WriteError(w, r, resourceForbidden(errors.New("agent activity is internal to the Agent controller")))
		return
	}
	access, apiErr := s.resolveAgentAccess(r.Context(), agentName, authorization.OperationUseSharedAgent)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	coding := auth.workspaceType == agentzv1alpha1.WorkspaceTypeCoding
	inFlight, err := s.agentInFlight(r.Context(), access, agentName, coding)
	if err != nil {
		apiutil.WriteError(w, r, mapGatewayStoreError("check agent activity", err))
		return
	}
	apiutil.WriteJSON(w, http.StatusOK, gatewayapi.AgentActivity{InFlight: inFlight})
}

// agentInFlight reports a queued or sending prompt, or a turn the Agent
// reports not idle. The Agent is the authority on turns: the mirror marks
// every turn the gateway starts busy but can see it end a minute late. An
// Agent that cannot answer is an error, so its controller keeps it awake.
func (s *Service) agentInFlight(ctx context.Context, access resourceAccess, agent string, coding bool) (bool, error) {
	activity, err := s.db.queries.GatewayAgentActivity(ctx, gatewaydb.GatewayAgentActivityParams{
		WorkspaceID: access.workspaceID,
		AgentName:   agent,
	})
	if err != nil {
		return false, err
	}
	if activity.PendingInputs {
		return true, nil
	}
	// A Coding Agent runs turns only in checkouts the mirror shows busy.
	if coding && len(activity.BusyCheckouts) == 0 {
		return false, nil
	}
	client, err := s.agentClient(ctx, access.namespace, agent, s.agents.http)
	if err != nil {
		return false, err
	}
	active, err := client.SessionActiveWithResponse(ctx, agent)
	if err != nil {
		return false, err
	}
	if active.JSON200 == nil {
		return false, fmt.Errorf("read active sessions: %s", active.Status())
	}
	return len(active.JSON200.Data) > 0, nil
}
