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

// agentWakes remembers each Agent's last renewal so a busy user costs at most
// one Lease write per AgentActivityRenewInterval.
type agentWakes struct {
	mu     sync.Mutex
	agents map[types.NamespacedName]*agentWake
}

// agentWake serializes an Agent's renewals: a caller that arrives during a
// write waits for it, and renews itself if that write failed.
type agentWake struct {
	mu      sync.Mutex
	renewed time.Time
}

// wakeAgent records a user-initiated call by renewing the Agent's activity
// Lease, at most once per AgentActivityRenewInterval per Agent. Waking a
// sleeping Agent is the same renewal: the Agent controller scales the Agent up
// when the Lease moves.
// Streams, polls, background work and Agent-originated calls never wake.
// A caller that sends work to the Agent must have a successful renewal, since
// its cached Agent status may still show Ready after scale-down begins.
func (s *Service) wakeAgent(ctx context.Context, namespace, agent string) error {
	key := types.NamespacedName{Namespace: namespace, Name: agent}
	s.wakes.mu.Lock()
	wake := s.wakes.agents[key]
	if wake == nil {
		if s.wakes.agents == nil {
			s.wakes.agents = map[types.NamespacedName]*agentWake{}
		}
		wake = &agentWake{}
		s.wakes.agents[key] = wake
	}
	s.wakes.mu.Unlock()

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
		// Not remembering the renewal makes the next call look again.
		status := gatewayapi.SLEEPING
		return &apiutil.APIError{
			Status:      http.StatusConflict,
			Code:        apiutil.AgentNotReadyCode,
			Message:     "Agent is not ready",
			AgentStatus: &status,
		}
	}
	wake.renewed = now
	return nil
}

// WakeAgent lets a client warm up an Agent before its user sends anything,
// such as when a chat opens. On an Agent whose wake failed it is Try again:
// it asks the Agent controller to retry that failure. The Agent is read from
// the API server because this gateway's informer may not have seen the
// failure the client is retrying.
func (s *Service) WakeAgent(w http.ResponseWriter, r *http.Request, agentName gatewayapi.AgentNamePath) {
	access, apiErr := s.resolveAgentAccess(r.Context(), agentName, authorization.OperationUseSharedAgent)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	key := types.NamespacedName{Namespace: access.namespace, Name: agentName}
	agt := &agentzv1alpha1.Agent{}
	if err := s.k8sClient.Get(r.Context(), key, agt); ctrlclient.IgnoreNotFound(err) != nil {
		apiutil.WriteInternalError(w, r, err)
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
// failed wake, records the request to retry it. It reports whether the Agent
// controller is stopping the Agent, as of this renewal.
func (s *Service) renewActivity(ctx context.Context, agent types.NamespacedName, now time.Time, failedWake string) (bool, error) {
	leases := s.k8s.CoordinationV1().Leases(agent.Namespace)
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

// ptyInput wakes the Agent for each WebSocket data frame a terminal client
// sends. Control frames, such as a browser's automatic pongs, are not
// activity, so an idle terminal tab lets its Agent sleep.
type ptyInput struct {
	http.ResponseWriter
	wake func() error
}

func (w ptyInput) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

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

// GetAgentActivity tells the Agent controller whether anything is in flight
// for an Agent past its idle timeout, so it never sleeps mid-turn or with a
// prompt waiting.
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

// agentInFlight reports a queued or sending prompt, or a turn the Agent itself
// reports busy or retrying. A pending permission or question keeps its turn
// busy. The Agent, not the mirrored session status, is the authority on turns:
// the mirror marks every turn the gateway starts, but only sees one end while
// someone reads it. An Agent that cannot answer is an error, so its controller
// keeps it awake.
func (s *Service) agentInFlight(ctx context.Context, access resourceAccess, agent string, coding bool) (bool, error) {
	activity, err := s.queries.GatewayAgentActivity(ctx, gatewaydb.GatewayAgentActivityParams{
		WorkspaceID: access.workspaceID,
		AgentName:   agent,
	})
	if err != nil {
		return false, err
	}
	if activity.PendingInputs {
		return true, nil
	}
	// Coding turns run in checkouts; asking the Agent about a checkout would
	// start an engine instance there, so only ask where the mirror shows work.
	var directories []*string
	if !coding {
		directories = append(directories, nil)
	}
	for _, checkout := range activity.BusyCheckouts {
		directories = append(directories, new("/home/agentz/"+checkout))
	}
	if len(directories) == 0 {
		return false, nil
	}
	client, err := s.agentClient(ctx, access.namespace, agent, s.agentHTTP)
	if err != nil {
		return false, err
	}
	for _, directory := range directories {
		statuses, err := client.SessionStatusWithResponse(ctx, agent, &gatewayapi.SessionStatusParams{Directory: directory})
		if err != nil {
			return false, err
		}
		if statuses.JSON200 == nil {
			return false, fmt.Errorf("read session status: %s", statuses.Status())
		}
		for _, status := range *statuses.JSON200 {
			state, err := status.Discriminator()
			if err != nil {
				return false, err
			}
			if state != string(gatewayapi.Idle) {
				return true, nil
			}
		}
	}
	return false, nil
}
