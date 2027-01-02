package gateway

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"time"

	"github.com/accuknox/agentz/internal/agentexec"
	"github.com/accuknox/agentz/internal/authorization"
	"github.com/accuknox/agentz/internal/gateway/apiutil"
	gatewaydb "github.com/accuknox/agentz/internal/gateway/db"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	"github.com/accuknox/agentz/internal/native"
	"github.com/accuknox/agentz/internal/runtime"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

func (s *Service) execution() agentexec.Local {
	return agentexec.Local{
		Leases:    s.kube.clientset.CoordinationV1(),
		Resources: s.kube.client,
		Activity:  &s.agents.activity,
		Open:      s.openChatAgent,
	}
}

func (s *Service) wakeAgent(ctx context.Context, namespace, agent string) error {
	return s.renewAgent(ctx, namespace, agent, false)
}

func (s *Service) renewAgent(ctx context.Context, namespace, agent string, retryFailed bool) error {
	err := s.execution().Wake(ctx, namespace, agent, retryFailed)
	if errors.Is(err, agentexec.ErrAsleep) {
		return agentNotReadyError()
	}
	if errors.Is(err, agentexec.ErrActivity) {
		slog.WarnContext(ctx, "renew Agent activity", "namespace", namespace, "agent", agent, "error", err)
		return apiutil.NewError(http.StatusBadGateway, apiutil.AgentUnreachableCode, "Could not confirm Agent availability", err)
	}
	return err
}

// externalWakeWait bounds how long an external client's request waits for
// its Agent to wake.
const externalWakeWait = 2 * time.Minute

// awaitAgent holds an external OpenCode client's request until its Agent can
// serve it. Such a client has no wake call of its own, so every request but
// its event stream wakes the Agent. An attached client that only listens
// lets its Agent sleep.
func (s *Service) awaitAgent(ctx context.Context, namespace, agent string, wake bool) error {
	ctx, cancel := context.WithTimeout(ctx, externalWakeWait)
	defer cancel()
	changed := make(chan struct{}, 1)
	s.kube.resolver.agents.notify(
		ctx,
		namespace,
		func(agt *agentzv1alpha1.Agent) bool {
			return agt.Name == agent
		},
		changed,
	)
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
	if access.installationID != "" {
		if apiErr := s.wakePlacedAgent(r.Context(), access, agentName); apiErr != nil {
			apiutil.WriteError(w, r, apiErr)
			return
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}
	err := s.renewAgent(r.Context(), access.namespace, agentName, true)
	if err != nil && !agentNotReady(err) {
		apiutil.WriteError(w, r, mapGatewayStoreError("wake agent", err))
		return
	}
	w.WriteHeader(http.StatusNoContent)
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
	return ptyFrames{Conn: conn, input: &native.TerminalInput{Reader: conn, Wake: w.wake}}, rw, nil
}

type ptyFrames struct {
	net.Conn
	input *native.TerminalInput
}

// Read reads the client's frames, waking the Agent for each data frame.
func (c ptyFrames) Read(p []byte) (int, error) {
	return c.input.Read(p)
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

// agentInFlight reports a queued or sending prompt, a turn the Agent reports
// not idle, or a browser in use. The Agent is the authority on turns: the
// mirror marks every turn the gateway starts busy but can see it end a minute
// late. An Agent that cannot answer is an error, so its controller keeps it
// awake.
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
		return s.browserInFlight(ctx, access.namespace, agent)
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
	if len(active.JSON200.Data) > 0 {
		return true, nil
	}
	return s.browserInFlight(ctx, access.namespace, agent)
}

func (s *Service) browserInFlight(ctx context.Context, namespace, agent string) (bool, error) {
	agt, err := s.kube.resolver.getAgent(ctx, namespace, agent)
	if err != nil || !agt.Spec.Browser.Enabled {
		return false, err
	}
	if agentStatus(agt) != gatewayapi.IDLE {
		return false, agentNotReadyError()
	}
	return runtime.BrowserInFlight(ctx, s.kube.client, agt, s.agents.http.Transport, s.cfg.BrowserTargetOverride)
}
