package gateway

import (
	"context"
	"fmt"
	"sync"

	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/sync/semaphore"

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
	// placed counts the control connections that customer clusters keep waiting.
	placed *clusterPlaces
}

// clusterPlaces limits how many calls keep a connection while customer clusters
// answer. There is one more place than a single cluster can hold, so if one
// stalls, calls to the others continue.
type clusterPlaces struct {
	all   *semaphore.Weighted
	share int64

	mu sync.Mutex
	// clusters has an entry only while a cluster has calls.
	clusters map[string]*clusterCalls
}

type clusterCalls struct {
	places *semaphore.Weighted
	count  int
}

func newClusterPlaces(share int64) *clusterPlaces {
	return &clusterPlaces{
		all:      semaphore.NewWeighted(share + 1),
		share:    share,
		clusters: make(map[string]*clusterCalls),
	}
}

// enter waits for a place. The caller must leave it exactly once.
func (p *clusterPlaces) enter(ctx context.Context, installation string) (leave func(), err error) {
	p.mu.Lock()
	calls := p.clusters[installation]
	if calls == nil {
		calls = &clusterCalls{places: semaphore.NewWeighted(p.share)}
		p.clusters[installation] = calls
	}
	calls.count++
	p.mu.Unlock()
	end := func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		calls.count--
		if calls.count == 0 {
			delete(p.clusters, installation)
		}
	}
	// A cluster at its limit waits here, where it cannot delay the others.
	if err := calls.places.Acquire(ctx, 1); err != nil {
		end()
		return nil, err
	}
	if err := p.all.Acquire(ctx, 1); err != nil {
		calls.places.Release(1)
		end()
		return nil, err
	}
	return func() {
		p.all.Release(1)
		calls.places.Release(1)
		end()
	}, nil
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
	controlCfg := lockCfg.Copy()
	controlCfg.MaxConns++ // For the place that one customer cluster cannot hold.
	d.control, err = pgxpool.NewWithConfig(ctx, controlCfg)
	if err != nil {
		return fmt.Errorf("create postgres control pool: %w", err)
	}
	d.placed = newClusterPlaces(int64(lockCfg.MaxConns - lockCfg.MaxConns/4))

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
