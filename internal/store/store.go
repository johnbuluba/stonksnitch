// Package store is stonksnitch's PostgreSQL storage: Bun as a thin layer
// over raw SQL.
package store

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/uptrace/bun"
	"github.com/uptrace/bun/dialect/pgdialect"

	"github.com/johnbuluba/stonksnitch/internal/config"
	"github.com/johnbuluba/stonksnitch/internal/logging"
)

// Store is the database handle.
type Store struct {
	db *bun.DB
}

// Open connects to PostgreSQL and checks the connection, retrying for up to
// cfg.ConnectWait while the database is not up yet. Sessions run in UTC. It
// does not migrate.
func Open(ctx context.Context, cfg config.DatabaseConfig) (*Store, error) {
	pc, err := pgx.ParseConfig(cfg.URL)
	if err != nil {
		// The parse error can quote the URL, password included.
		return nil, fmt.Errorf("store: the database URL is not valid")
	}
	pc.RuntimeParams["timezone"] = "UTC"
	pc.RuntimeParams["application_name"] = "stonksnitch"

	sqldb := stdlib.OpenDB(*pc)
	sqldb.SetMaxOpenConns(cfg.MaxOpenConns)
	sqldb.SetMaxIdleConns(cfg.MaxIdleConns)
	sqldb.SetConnMaxLifetime(cfg.ConnMaxLifetime)

	db := bun.NewDB(sqldb, pgdialect.New())
	db.AddQueryHook(&queryLog{slow: cfg.SlowQuery})
	if err := pingUntil(ctx, db.PingContext, cfg.ConnectWait, time.Second); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("store: connect: %w", err)
	}
	return &Store{db: db}, nil
}

// pingAttempt bounds one try, so that a dial that hangs does not use up the
// whole wait.
const pingAttempt = 5 * time.Second

// pingUntil calls ping until it succeeds or wait has passed, backing off
// from first up to 10s between tries. With wait 0 it tries once.
func pingUntil(ctx context.Context, ping func(context.Context) error, wait, first time.Duration) error {
	log := logging.From(ctx)
	deadline := time.Now().Add(wait)
	backoff := first
	for attempt := 1; ; attempt++ {
		actx, cancel := context.WithTimeout(ctx, pingAttempt)
		err := ping(actx)
		cancel()
		if err == nil {
			if attempt > 1 {
				log.Info("database is up", "attempts", attempt)
			}
			return nil
		}
		if ctx.Err() != nil || time.Now().Add(backoff).After(deadline) {
			return err
		}
		log.Warn("database not up yet, retrying", "attempt", attempt, "in", backoff.String(), "err", err)
		select {
		case <-ctx.Done():
			return err
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, 10*time.Second)
	}
}

// Close closes the pool.
func (s *Store) Close() error { return s.db.Close() }

// Ping checks the database (readiness probe).
func (s *Store) Ping(ctx context.Context) error { return s.db.PingContext(ctx) }

// noRows reports whether err means "no such row".
func noRows(err error) bool { return err == sql.ErrNoRows }

// now is the clock of the store, in UTC with the precision PostgreSQL keeps.
func now() time.Time { return time.Now().UTC().Truncate(time.Microsecond) }
