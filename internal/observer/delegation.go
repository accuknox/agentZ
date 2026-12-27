package observer

import (
	"context"

	"github.com/google/uuid"

	observerdb "github.com/accuknox/agentz/internal/observer/db"
	api "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

type grantTarget struct{ grant, target string }

func filterAppOperations(ctx context.Context, q *observerdb.Queries, installation uuid.UUID, ops []observerdb.InsertAppOperationParams) ([]observerdb.InsertAppOperationParams, error) {
	if len(ops) == 0 {
		return ops, nil
	}
	params := observerdb.ListAppObservationTargetsParams{InstallationID: installation}
	for _, op := range ops {
		params.GrantIds = append(params.GrantIds, op.GrantID)
	}
	rows, err := q.ListAppObservationTargets(ctx, params)
	if err != nil {
		return nil, err
	}
	targets := make(map[grantTarget]*observerdb.ListAppObservationTargetsRow, len(rows))
	for i := range rows {
		targets[grantTarget{rows[i].GrantID, rows[i].TargetID}] = &rows[i]
	}
	valid := ops[:0]
	for _, op := range ops {
		t := targets[grantTarget{op.GrantID, op.TargetID}]
		mismatch := t == nil || t.ClientID != op.ClientID || t.UserID != op.UserID || t.AgentKind != op.AgentKind ||
			t.OrganizationID != op.OrganizationID || t.WorkspaceID != op.WorkspaceID || t.ApiKeyID != op.ApiKeyID ||
			t.ResourceKind != op.ResourceKind || t.ResourceUid != op.ResourceUid || t.ResourceName != op.ResourceName ||
			op.StartTime.Before(t.ApprovedAt.Time) || t.RevokedAt.Valid && !op.StartTime.Before(t.RevokedAt.Time) ||
			t.ExpiresAt.Valid && !op.StartTime.Before(t.ExpiresAt.Time)
		if mismatch {
			continue
		}
		scope := api.ResourceScope(t.Scope)
		id := t.WorkspaceID
		if scope == api.ResourceScopeOrganisation {
			id = t.OrganizationID
		} else if scope != api.ResourceScopeWorkspace {
			continue
		}
		if op.ResourceNamespace != api.ScopeNamespace(scope, id) {
			continue
		}
		op.AppName = t.AppName
		valid = append(valid, op)
	}
	return valid, nil
}
