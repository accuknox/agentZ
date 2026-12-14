package gateway

import (
	"context"
	"testing"

	gatewaydb "github.com/accuknox/agentz/internal/gateway/db"
)

type apiKeyRevocationCase struct {
	name        string
	active      bool
	wantRevoked int
}

type apiKeyQueries struct {
	sandboxQueries
	revoked int
}

// GatewayGetAgentOwner reports every fixture Agent as owned by the creator.
func (q *apiKeyQueries) GatewayGetAgentOwner(_ context.Context, arg gatewaydb.GatewayGetAgentOwnerParams) (gatewaydb.AgentOwner, error) {
	return gatewaydb.AgentOwner{
		OrganizationID: arg.OrganizationID,
		WorkspaceID:    arg.WorkspaceID,
		AgentName:      arg.AgentName,
		OwnerUserID:    testUserID,
	}, nil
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
