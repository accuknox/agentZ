package gateway

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	gatewaydb "github.com/accuknox/agentz/internal/gateway/db"
	observerdb "github.com/accuknox/agentz/internal/observer/db"
	api "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// Use an idle, migrated test database as the template. The test role needs CREATEDB.
func deletionDatabase(t testing.TB) *pgxpool.Pool {
	t.Helper()
	dsn := os.Getenv("AGENTZ_TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("set AGENTZ_TEST_POSTGRES_DSN to run PostgreSQL deletion tests")
	}
	ctx := t.Context()
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	adminCfg := cfg.ConnConfig.Copy()
	adminCfg.Database = "postgres"
	admin, err := pgx.ConnectConfig(ctx, adminCfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { admin.Close(context.Background()) })
	name := "deletion_" + uuid.NewString()
	db := pgx.Identifier{name}.Sanitize()
	template := pgx.Identifier{cfg.ConnConfig.Database}.Sanitize()
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+db+" TEMPLATE "+template); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := admin.Exec(context.Background(), "DROP DATABASE "+db); err != nil {
			t.Error(err)
		}
	})
	cfg.ConnConfig.Database = name
	cfg.MaxConns = max(2, cfg.MaxConns)
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	deletionSQL(t, pool, `
		INSERT INTO organizations (id, name, slug, created_at) VALUES ('org', 'org', 'org', now());
		INSERT INTO users (id, name, email) VALUES ('owner', 'owner', 'owner@example.test');
		INSERT INTO workspaces (id, organization_id, name, slug, namespace)
		VALUES ('ws', 'org', 'ws', 'ws', 'ns');
		INSERT INTO agents (tenant_namespace, agent_name) VALUES ('ns', 'other');
		INSERT INTO chat_sessions (workspace_id, agent_name, session_id, title, source_created_at, source_updated_at)
		VALUES ('ws', 'other', '1', 'chat', now(), now());
	`)
	return pool
}

func deletionSQL(t testing.TB, db gatewaydb.DBTX, query string, args ...any) {
	t.Helper()
	if _, err := db.Exec(t.Context(), query, args...); err != nil {
		t.Fatal(err)
	}
}

func seedChatInputs(t testing.TB, pool *pgxpool.Pool, count int) {
	t.Helper()
	deletionSQL(t, pool, `
		INSERT INTO chat_inputs (id, workspace_id, agent_name, session_id, organization_id,
			author_id, author_name, directory, content, delivery)
		SELECT gen_random_uuid(), 'ws', 'other', '1', 'org', 'owner', 'owner', '/', '{}', 'queue'
		FROM generate_series(1, $1::int)`, count)
	deletionSQL(t, pool, "ANALYZE chat_inputs")
}

func TestAgentChatDeletionSkipsUnrelatedInputs(t *testing.T) {
	pool := deletionDatabase(t)
	seedChatInputs(t, pool, 5000)
	ctx := t.Context()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	deletionSQL(t, tx, `
		INSERT INTO chat_sessions (workspace_id, agent_name, session_id, title, source_created_at, source_updated_at)
		VALUES ('ws', 'target', '1', 'chat', now(), now());
		INSERT INTO chat_inputs (id, workspace_id, agent_name, session_id, organization_id,
			author_id, author_name, directory, content, delivery, origin, source_id)
		VALUES (gen_random_uuid(), 'ws', 'target', '1', 'org', 'owner', 'owner', '/', '{}', 'queue', 'user', NULL),
		       (gen_random_uuid(), 'ws', 'target', '1', 'org', 'owner', 'owner', '/', '{}', 'queue', 'workflow_result', 'run')`)
	err = gatewaydb.New(tx).GatewayDeleteAgentChatSessions(ctx, gatewaydb.GatewayDeleteAgentChatSessionsParams{
		WorkspaceID: "ws", AgentName: "target",
	})
	if err != nil {
		t.Fatal(err)
	}
	var scanned, deleted int
	err = tx.QueryRow(ctx, `
		SELECT seq_tup_read, n_tup_del FROM pg_stat_xact_user_tables
		WHERE relid = 'chat_inputs'::regclass`).Scan(&scanned, &deleted)
	if err != nil {
		t.Fatal(err)
	}
	if scanned != 0 || deleted != 2 {
		t.Fatalf("chat cascade scanned %d rows sequentially and deleted %d inputs, want 0 and 2", scanned, deleted)
	}
}

func prepareAgentDeletion(t testing.TB, pool *pgxpool.Pool, hooks interceptor.Funcs) func() {
	t.Helper()
	deletionSQL(t, pool, `
		INSERT INTO agents (tenant_namespace, agent_name) VALUES ('ns', 'target');
		INSERT INTO agent_owners (organization_id, workspace_id, agent_name, creator_user_id, owner_user_id)
		VALUES ('org', 'ws', 'target', 'owner', 'owner');
	`)
	scheme := runtime.NewScheme()
	if err := api.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	agent := &api.Agent{ObjectMeta: metav1.ObjectMeta{Namespace: "ns", Name: "target"}}
	kube := fake.NewClientBuilder().WithScheme(scheme).WithObjects(agent).WithInterceptorFuncs(hooks).Build()
	s := Service{
		db:   database{workflows: pool},
		kube: kubeClients{client: kube, resolver: &resolver{cache: kube}},
	}
	ctx := context.WithValue(t.Context(), authContextKey{}, requestAuth{
		actorType: requestActorSystem, userID: "owner", organizationID: "org", workspaceID: "ws", tenantNamespace: "ns",
	})
	req := httptest.NewRequestWithContext(ctx, http.MethodDelete, "/api/agent/target", nil)
	return func() {
		rec := httptest.NewRecorder()
		s.DeleteAgent(rec, req, "target")
		if rec.Code != http.StatusNoContent {
			t.Fatalf("delete agent: %d %s", rec.Code, rec.Body)
		}
	}
}

func TestAgentDeletionObserverContention(t *testing.T) {
	pool := deletionDatabase(t)
	var probed bool
	remove := prepareAgentDeletion(t, pool, interceptor.Funcs{
		Delete: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.DeleteOption) error {
			probed = true
			tx, err := pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			deletionSQL(t, tx, "SET LOCAL lock_timeout = '100ms'")
			now := time.Now()
			span := func(agent string) observerdb.InsertTraceSpanParams {
				return observerdb.InsertTraceSpanParams{
					TenantNamespace: "ns", AgentName: agent, StartTime: now, EndTime: now,
					TraceID: []byte(agent), SpanID: []byte{1}, ParentSpanID: []byte{},
					ResourceAttributes: []byte("{}"), SpanAttributes: []byte("{}"),
				}
			}
			spans := []observerdb.InsertTraceSpanParams{span("other"), span("target")}
			observerdb.New(tx).InsertTraceSpan(ctx, spans).Exec(func(i int, err error) {
				if i == 0 {
					if err != nil {
						t.Errorf("unrelated span: %v", err)
					}
					return
				}
				if pgErr, ok := errors.AsType[*pgconn.PgError](err); !ok || pgErr.Code != "55P03" {
					t.Errorf("target span: got %v, want lock timeout", err)
				}
			})
			return c.Delete(ctx, obj, opts...)
		},
	})
	remove()
	if !probed {
		t.Fatal("gateway never attempted Kubernetes deletion")
	}
}

func BenchmarkAgentDeletion(b *testing.B) {
	b.Run("250Chats", func(b *testing.B) {
		pool := deletionDatabase(b)
		seedChatInputs(b, pool, 50000)
		for b.Loop() {
			b.StopTimer()
			remove := prepareAgentDeletion(b, pool, interceptor.Funcs{})
			deletionSQL(b, pool, `
				INSERT INTO chat_sessions (workspace_id, agent_name, session_id, title, source_created_at, source_updated_at)
				SELECT 'ws', 'target', i::text, 'chat', now(), now() FROM generate_series(1, 250) i`)
			b.StartTimer()
			remove()
		}
	})
	b.Run("2MTraces", func(b *testing.B) {
		pool := deletionDatabase(b)
		for b.Loop() {
			b.StopTimer()
			remove := prepareAgentDeletion(b, pool, interceptor.Funcs{})
			for range 200 {
				deletionSQL(b, pool, `
					WITH traces AS (
						INSERT INTO observer_traces (trace_id, tenant_namespace, agent_name, started_at, ended_at,
							duration_ns, span_count, error_count, tool_count, model_count)
						SELECT uuid_send(gen_random_uuid()), 'ns', 'target', now(), now(), 0, 1, 0, 0, 0
						FROM generate_series(1, 10000) RETURNING trace_id
					), sessions AS (
						INSERT INTO observer_trace_sessions (trace_id, session_id, tenant_namespace, agent_name,
							started_at, ended_at, duration_ns, span_count, error_count, tool_count, model_count)
						SELECT trace_id, '1', 'ns', 'target', now(), now(), 0, 1, 0, 0, 0 FROM traces
					), spans AS (
						INSERT INTO observer_trace_spans (trace_id, span_id, tenant_namespace, agent_name,
							session_id, start_time, end_time, duration_ns, name)
						SELECT trace_id, int8send(1), 'ns', 'target', '1', now(), now(), 0, 'span' FROM traces
						RETURNING trace_id, span_id, start_time
					)
					INSERT INTO observer_trace_span_payloads (trace_id, span_id, start_time)
					SELECT trace_id, span_id, start_time FROM spans`)
			}
			b.StartTimer()
			remove()
		}
	})
}
