package gateway

import (
	"context"
	"errors"
	"os"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	gatewaydb "github.com/accuknox/agentz/internal/gateway/db"
)

func TestPurgeAgentResumesAfterLockedTrace(t *testing.T) {
	dsn := os.Getenv("AGENTZ_TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("set AGENTZ_TEST_POSTGRES_DSN to a migrated test database")
	}
	ctx := t.Context()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()

	ns := uuid.NewString()
	_, err = pool.Exec(ctx, `
		INSERT INTO organizations (id, name, slug, created_at) VALUES ($1, $1, $1, now());
		INSERT INTO workspaces (id, organization_id, name, slug, namespace) VALUES ($1, $1, $1, $1, $1);`,
		pgx.QueryExecModeSimpleProtocol, ns)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		_, err := pool.Exec(context.Background(), `
			DELETE FROM agents WHERE tenant_namespace = $1;
			DELETE FROM workspaces WHERE id = $1;
			DELETE FROM organizations WHERE id = $1;`, pgx.QueryExecModeSimpleProtocol, ns)
		if err != nil {
			t.Error(err)
		}
	}()

	q := gatewaydb.New(pool)
	key := gatewaydb.GatewayCreateAgentParams{TenantNamespace: ns, AgentName: "agent"}
	agent, err := q.GatewayCreateAgent(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	_, err = pool.Exec(ctx, `
		INSERT INTO observer_traces (trace_id, tenant_namespace, agent_name, started_at, ended_at,
			duration_ns, span_count, error_count, tool_count, model_count)
		SELECT uuid_send(gen_random_uuid()), $1, 'agent', now(), now(), 0, 0, 0, 0, 0
		FROM generate_series(1, $2::int)`, ns, purgeBatchSize+1)
	if err != nil {
		t.Fatal(err)
	}

	lock, err := pgx.ConnectConfig(ctx, pool.Config().ConnConfig)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close(context.Background())
	tx, err := lock.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	_, err = tx.Exec(ctx, `
		SELECT trace_id FROM observer_traces WHERE tenant_namespace = $1
		ORDER BY trace_id LIMIT 1 FOR UPDATE`, ns)
	if err != nil {
		t.Fatal(err)
	}
	err = PurgeAgent(ctx, pool, agent)
	if pgErr, ok := errors.AsType[*pgconn.PgError](err); !ok || pgErr.Code != "55P03" {
		t.Fatalf("expected a lock timeout, got %v", err)
	}
	var remaining int
	if err := tx.QueryRow(ctx, "SELECT count(*) FROM observer_traces WHERE tenant_namespace = $1", ns).Scan(&remaining); err != nil {
		t.Fatal(err)
	}
	if remaining != 1 {
		t.Fatalf("got %d traces after interruption, want only the locked trace", remaining)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := PurgeAgent(ctx, pool, agent); err != nil {
		t.Fatal(err)
	}
	if _, err := q.GatewayCreateAgent(ctx, key); err != nil {
		t.Fatal(err)
	}
	if err := PurgeAgent(ctx, pool, agent); err != nil {
		t.Fatal(err)
	}
	exists, err := q.GatewayAgentExists(ctx, gatewaydb.GatewayAgentExistsParams(key))
	if err != nil || !exists {
		t.Fatalf("retry must leave the replacement agent intact: exists=%v, err=%v", exists, err)
	}
}
