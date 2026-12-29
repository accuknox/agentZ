package gateway

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	gatewaydb "github.com/accuknox/agentz/internal/gateway/db"
)

type apiKeyRevocationCase struct {
	name        string
	active      bool
	wantRevoked int
}

type apiKeyTargetDateCase struct {
	name         string
	agentCreated time.Time
	wantRevoked  int
}

type apiKeyQueries struct {
	sandboxQueries
	revoked      int
	agentCreated time.Time
}

// GatewayGetAgentOwner reports every fixture Agent as owned by the creator.
func (q *apiKeyQueries) GatewayGetAgentOwner(_ context.Context, arg gatewaydb.GatewayGetAgentOwnerParams) (gatewaydb.AgentOwner, error) {
	return gatewaydb.AgentOwner{
		OrganizationID: arg.OrganizationID,
		WorkspaceID:    arg.WorkspaceID,
		AgentName:      arg.AgentName,
		OwnerUserID:    testUserID,
		CreatedAt:      pgtype.Timestamptz{Time: q.agentCreated, Valid: true},
	}, nil
}

// GatewayListAgentRelationships returns the fixture relationships.
func (q *apiKeyQueries) GatewayListAgentRelationships(_ context.Context, arg gatewaydb.GatewayListAgentRelationshipsParams) ([]gatewaydb.GatewayListAgentRelationshipsRow, error) {
	return []gatewaydb.GatewayListAgentRelationshipsRow{{AgentName: arg.AgentName.String, OwnerUserID: testUserID}}, nil
}

// GatewayRevokeScopedAPIKey counts revocations.
func (q *apiKeyQueries) GatewayRevokeScopedAPIKey(context.Context, gatewaydb.GatewayRevokeScopedAPIKeyParams) (int64, error) {
	q.revoked++
	return 1, nil
}

func TestAPIKeyOfDisabledCreatorIsRejectedWithoutRevocation(t *testing.T) {
	tests := []apiKeyRevocationCase{
		{name: "disabled Membership", active: false, wantRevoked: 0},
		{name: "active Membership without access", active: true, wantRevoked: 1},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			queries := &apiKeyQueries{
				sandboxQueries: sandboxQueries{
					permissions: []gatewaydb.GatewayResolvePermissionsRow{{Active: test.active}},
				},
			}
			service := sandboxTestService(t, queries)
			scope := apiKeyScope{
				GatewayGetAPIKeyScopeByKeyRow: gatewaydb.GatewayGetAPIKeyScopeByKeyRow{
					ApiKeyID:       "key-1",
					CreatorUserID:  testUserID,
					OrganizationID: testOrganizationID,
					WorkspaceID:    testWorkspaceID,
				},
			}
			targets := []gatewaydb.GatewayListAPIKeyTargetsRow{{
				TargetType: gatewaydb.ApiKeyTargetTypeAgent,
				AgentName:  "agent-1",
			}}

			if err := service.validateAPIKeyTargets(t.Context(), scope, targets); err == nil {
				t.Fatal("validateAPIKeyTargets() error = nil, want rejection")
			}
			if queries.revoked != test.wantRevoked {
				t.Fatalf("revocations = %d, want %d", queries.revoked, test.wantRevoked)
			}
		})
	}
}

// TestAPIKeyTargetDatesFromWhenItWasAdded checks that a key can reach an Agent
// created after the key, but not an Agent recreated after it was added.
func TestAPIKeyTargetDatesFromWhenItWasAdded(t *testing.T) {
	keyCreated := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	targetAdded := keyCreated.Add(48 * time.Hour)
	tests := []apiKeyTargetDateCase{
		{
			name:         "Agent created before it was added",
			agentCreated: keyCreated.Add(24 * time.Hour),
		},
		{
			name:         "Agent recreated after it was added",
			agentCreated: targetAdded.Add(time.Hour),
			wantRevoked:  1,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			queries := &apiKeyQueries{
				sandboxQueries: sandboxQueries{
					permissions: []gatewaydb.GatewayResolvePermissionsRow{{Active: true, Superadmin: true}},
				},
				agentCreated: test.agentCreated,
			}
			service := sandboxTestService(t, queries)
			scope := apiKeyScope{
				GatewayGetAPIKeyScopeByKeyRow: gatewaydb.GatewayGetAPIKeyScopeByKeyRow{
					ApiKeyID:       "key-1",
					CreatorUserID:  testUserID,
					OrganizationID: testOrganizationID,
					WorkspaceID:    testWorkspaceID,
					CreatedAt:      pgtype.Timestamptz{Time: keyCreated, Valid: true},
				},
			}
			targets := []gatewaydb.GatewayListAPIKeyTargetsRow{{
				TargetType: gatewaydb.ApiKeyTargetTypeAgent,
				AgentName:  "agent-1",
				CreatedAt:  pgtype.Timestamptz{Time: targetAdded, Valid: true},
			}}

			err := service.validateAPIKeyTargets(t.Context(), scope, targets)
			if (err != nil) != (test.wantRevoked > 0) || queries.revoked != test.wantRevoked {
				t.Fatalf("validateAPIKeyTargets() error = %v, revocations = %d, want %d", err, queries.revoked, test.wantRevoked)
			}
		})
	}
}
