package gateway

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	gatewaydb "github.com/accuknox/agentz/internal/gateway/db"
)

// stepInputQueries admits the inputs it knows, authored by someone who has
// since lost access to every Agent.
type stepInputQueries struct {
	gatewaydb.Querier
	admitted map[uuid.UUID]gatewaydb.ChatInput
}

func (q stepInputQueries) GatewayStepInput(_ context.Context, arg gatewaydb.GatewayStepInputParams) (gatewaydb.ChatInput, error) {
	row, ok := q.admitted[arg.ID]
	if !ok || row.SessionID != arg.SessionID {
		return gatewaydb.ChatInput{}, pgx.ErrNoRows
	}
	return row, nil
}

func (stepInputQueries) GatewayResolvePermissions(context.Context, gatewaydb.GatewayResolvePermissionsParams) ([]gatewaydb.GatewayResolvePermissionsRow, error) {
	return nil, nil
}

type agentReadCase struct {
	name    string
	url     string
	session string
	input   string
	want    int
}

type stepReadRequest struct {
	method string
	path   string
	body   string
}

// TestAgentReadsActForAParticipant lets an Agent read a saved run's steps from
// the run's own session. Any other read acts for the participant whose
// admitted input its root chat answers, and needs that participant's access.
func TestAgentReadsActForAParticipant(t *testing.T) {
	t.Parallel()
	revoked := gatewaydb.ChatInput{
		ID:        uuid.New(),
		SessionID: "ses_chat",
		AuthorID:  "revoked",
		Origin:    gatewaydb.ChatInputOriginUser,
	}
	chatURL := "/api/agent/helper/steps/chat/ses_chat"
	tests := []agentReadCase{
		{
			name:    "the run's own session",
			url:     stepsURL,
			session: runSession,
			want:    http.StatusOK,
		},
		{
			name:    "another session without an input",
			url:     stepsURL,
			session: "ses_chat",
			want:    http.StatusForbidden,
		},
		{
			name:    "an input that was never admitted",
			url:     stepsURL,
			session: "ses_chat",
			input:   uuid.NewString(),
			want:    http.StatusForbidden,
		},
		{
			name:    "another chat's input",
			url:     stepsURL,
			session: "ses_other",
			input:   revoked.ID.String(),
			want:    http.StatusForbidden,
		},
		{
			name:    "a participant without access to the run",
			url:     stepsURL,
			session: "ses_chat",
			input:   revoked.ID.String(),
			want:    http.StatusForbidden,
		},
		{
			name:    "a chat without an input",
			url:     chatURL,
			session: "ses_chat",
			want:    http.StatusForbidden,
		},
		{
			name:    "a sibling chat",
			url:     chatURL,
			session: "ses_other",
			input:   revoked.ID.String(),
			want:    http.StatusForbidden,
		},
		{
			name:    "a participant without access to the chat",
			url:     chatURL,
			session: "ses_chat",
			input:   revoked.ID.String(),
			want:    http.StatusForbidden,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			g := newStepsGateway(t, helperAgent)
			g.svc.db.queries = stepInputQueries{
				admitted: map[uuid.UUID]gatewaydb.ChatInput{revoked.ID: revoked},
			}
			reads := []stepReadRequest{
				{method: http.MethodGet},
				{
					method: http.MethodPost,
					path:   "/artifacts/download",
					body:   `{"upload":"` + uploadDigest + `"}`,
				},
			}
			for _, read := range reads {
				req := httptest.NewRequest(read.method, tt.url+read.path, strings.NewReader(read.body))
				req.Header.Set("Content-Type", "application/json")
				req.Header.Set("X-AgentZ-Session-ID", tt.session)
				if tt.input != "" {
					req.Header.Set("X-AgentZ-Input-ID", tt.input)
				}
				res := httptest.NewRecorder()
				g.router.ServeHTTP(res, req)
				if res.Code != tt.want {
					t.Errorf("%s %s = %d %s, want %d", read.method, tt.url+read.path, res.Code, res.Body, tt.want)
				}
			}
		})
	}
}
