package gateway

import (
	"context"
	"crypto/sha256"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/accuknox/agentz/internal/gateway/apiutil"
	gatewaydb "github.com/accuknox/agentz/internal/gateway/db"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
)

// OpenCode clients open terminals with a single-use ticket, since browsers
// cannot set headers on WebSocket upgrades. The gateway records which key
// requested each ticket and authenticates the upgrade as that key.

// openCodeTicketLifetime caps a ticket at OpenCode's own lifetime.
const openCodeTicketLifetime = 60

// openCodeTicketConnects maps each ticket route to the connect it unlocks.
var openCodeTicketConnects = map[string]string{
	"pty.connect.token":                       "pty.connect",
	"experimental.persistentPty.connectToken": "experimental.persistentPty.connect",
}

// recordOpenCodeTicket remembers the key that requested a ticket.
func (s *Service) recordOpenCodeTicket(ctx context.Context, resp *http.Response, route *opencodeRouteMatch, auth requestAuth, agentName string) error {
	body, err := decodeOpenCodeResponse[struct {
		Data gatewayapi.OpencodePtyTicketConnectToken `json:"data"`
	}](resp)
	if err != nil {
		return err
	}
	token := body.Data
	if token.Ticket == "" || token.ExpiresIn <= 0 {
		return errors.New("OpenCode returned an invalid terminal ticket")
	}
	hash := sha256.Sum256([]byte(token.Ticket))
	return s.db.queries.GatewayCreateOpenCodeTicket(ctx, gatewaydb.GatewayCreateOpenCodeTicketParams{
		TicketHash:      hash[:],
		ApiKeyID:        auth.apiKeyID,
		AgentName:       agentName,
		ConnectRoute:    openCodeTicketConnects[route.ID],
		PtyID:           route.Params["ptyID"],
		LifetimeSeconds: int32(min(token.ExpiresIn, openCodeTicketLifetime)),
	})
}

// openCodeTicket returns the route and ticket of a terminal upgrade that
// carries a ticket instead of a credential. Upgrades with a credential, like
// the AgentZ web app's, authenticate with it as usual.
func openCodeTicket(r *http.Request) (*opencodeRouteMatch, string, bool) {
	ticket := r.URL.Query().Get("ticket")
	credential := r.Header.Get("Authorization") != "" || strings.Contains(r.Header.Get("Sec-WebSocket-Protocol"), "agentz.bearer.")
	if ticket == "" || credential || r.Method != http.MethodGet || !strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
		return nil, "", false
	}
	path := r.URL.Path
	if agentName := chi.URLParam(r, "agentName"); agentName != "" {
		path = strings.TrimPrefix(path, opencodePrefix+"/"+agentName)
	}
	route, _ := matchOpenCodeRoute(r.Method, path)
	if route == nil {
		return nil, "", false
	}
	for _, connect := range openCodeTicketConnects {
		if route.ID == connect {
			return route, ticket, true
		}
	}
	return nil, "", false
}

// withOpenCodeTicket authenticates a credential-less terminal upgrade by its
// ticket, and any other request with resolve.
func (s *Service) withOpenCodeTicket(resolve func(*http.Request) (requestAuth, error)) func(*http.Request) (requestAuth, error) {
	return func(r *http.Request) (requestAuth, error) {
		route, ticket, ok := openCodeTicket(r)
		if !ok {
			return resolve(r)
		}
		hash := sha256.Sum256([]byte(ticket))
		spent, err := s.db.queries.GatewayConsumeOpenCodeTicket(r.Context(), gatewaydb.GatewayConsumeOpenCodeTicketParams{
			TicketHash:   hash[:],
			ConnectRoute: route.ID,
			PtyID:        route.Params["ptyID"],
			ConfigID:     openCodeAPIKeyConfigID,
			NowAt:        pgtype.Timestamp{Time: time.Now().UTC(), Valid: true},
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return requestAuth{}, invalidAPIKeyAuthError(errors.New("terminal ticket is unknown, spent or expired"))
		}
		if err != nil {
			return requestAuth{}, apiutil.Internal("unexpected server error", err)
		}
		key := gatewaydb.GatewayGetAPIKeyByHashRow{
			ID:          spent.ID,
			ReferenceID: spent.ReferenceID,
			Name:        spent.Name,
			ExpiresAt:   spent.ExpiresAt,
		}
		return s.openCodeKeyAuth(r.Context(), key, func([]gatewaydb.GatewayListAPIKeyTargetsRow) (string, error) {
			if agentName := chi.URLParam(r, "agentName"); agentName != "" && agentName != spent.AgentName {
				return "", invalidAPIKeyAuthError(errors.New("terminal ticket belongs to another Agent"))
			}
			return spent.AgentName, nil
		})
	}
}
