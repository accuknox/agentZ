package gateway

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5/pgxpool"

	dashboarddb "github.com/accuknox/agentz/internal/gateway/dashboard/db"
	gatewaydb "github.com/accuknox/agentz/internal/gateway/db"
)

type database struct {
	queries    gatewaydb.Querier
	dashboards dashboarddb.Querier
	pool       *pgxpool.Pool
	locks      *pgxpool.Pool
	control    *pgxpool.Pool
	workflows  *pgxpool.Pool
}

func (d *database) open(ctx context.Context, dsn string) error {
	db, err := pgxpool.New(ctx, dsn)
	if err != nil {
		return fmt.Errorf("create postgres pool: %w", err)
	}
	d.pool = db

	if err := db.Ping(ctx); err != nil {
		return fmt.Errorf("ping postgres: %w", err)
	}
	// Lock waiters must leave query connections available to lock holders.
	lockCfg := db.Config()
	lockCfg.MaxConns = min(16, max(8, lockCfg.MaxConns))
	lockCfg.MinConns = 0
	lockCfg.MinIdleConns = 0
	d.locks, err = pgxpool.NewWithConfig(ctx, lockCfg)
	if err != nil {
		return fmt.Errorf("create postgres lock pool: %w", err)
	}
	if err := d.locks.Ping(ctx); err != nil {
		return fmt.Errorf("ping postgres lock pool: %w", err)
	}

	// Cancellation and event persistence must remain available when long
	// executions occupy every project-lock connection.
	d.control, err = pgxpool.NewWithConfig(ctx, lockCfg.Copy())
	if err != nil {
		return fmt.Errorf("create postgres control pool: %w", err)
	}

	// Prompts hold execution connections while waiting for workflow tools.
	// Mutation lock waiters must also leave query connections available.
	d.workflows, err = pgxpool.NewWithConfig(ctx, lockCfg.Copy())
	if err != nil {
		return fmt.Errorf("create postgres workflow pool: %w", err)
	}

	d.queries = gatewaydb.New(db)
	d.dashboards = dashboarddb.New(db)
	return nil
}

func (d *database) close() {
	for _, pool := range []*pgxpool.Pool{d.workflows, d.control, d.locks, d.pool} {
		if pool != nil {
			pool.Close()
		}
	}
}
