package store

import (
	"context"
	"embed"
	"fmt"
	"io/fs"

	"github.com/uptrace/bun/migrate"
)

//go:embed migrations/*.sql
var migrationFiles embed.FS

// migrationSource is where migrations are read from; tests swap it.
var migrationSource fs.FS = migrationFiles

// migrateLockKey is the advisory lock id for migrations ("stonks").
const migrateLockKey = 0x73746f6e6b73

func (s *Store) migrator() (*migrate.Migrator, error) {
	ms := migrate.NewMigrations()
	if err := ms.Discover(migrationSource); err != nil {
		return nil, err
	}
	// Recorded only once it has run: by default Bun marks a migration
	// applied before running it, so one that failed would be skipped on
	// the next start.
	return migrate.NewMigrator(s.db, ms, migrate.WithMarkAppliedOnSuccess(true)), nil
}

// MigrateUp applies pending migrations and returns their names.
func (s *Store) MigrateUp(ctx context.Context) ([]string, error) {
	return s.withMigrator(ctx, func(m *migrate.Migrator) (*migrate.MigrationGroup, error) {
		return m.Migrate(ctx)
	})
}

// MigrateDown rolls back the last applied group and returns its names.
func (s *Store) MigrateDown(ctx context.Context) ([]string, error) {
	return s.withMigrator(ctx, func(m *migrate.Migrator) (*migrate.MigrationGroup, error) {
		return m.Rollback(ctx)
	})
}

// MigrationStatus lists applied and pending migrations.
func (s *Store) MigrationStatus(ctx context.Context) (applied, pending []string, err error) {
	m, err := s.migrator()
	if err != nil {
		return nil, nil, err
	}
	if err := m.Init(ctx); err != nil {
		return nil, nil, fmt.Errorf("store: init migrations: %w", err)
	}
	all, err := m.MigrationsWithStatus(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("store: migration status: %w", err)
	}
	for _, mg := range all.Applied() {
		applied = append(applied, mg.Name)
	}
	for _, mg := range all.Unapplied() {
		pending = append(pending, mg.Name)
	}
	return applied, pending, nil
}

func (s *Store) withMigrator(ctx context.Context, fn func(*migrate.Migrator) (*migrate.MigrationGroup, error)) ([]string, error) {
	m, err := s.migrator()
	if err != nil {
		return nil, err
	}
	// One migration at a time, by a session advisory lock on a connection
	// of its own: the database drops it with the connection, so a process
	// killed mid-run cannot leave it behind (Bun's own lock is a table row
	// that only Unlock removes).
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return nil, fmt.Errorf("store: lock migrations: %w", err)
	}
	defer func() { _ = conn.Close() }()
	if _, err := conn.ExecContext(ctx, `SELECT pg_advisory_lock(?)`, int64(migrateLockKey)); err != nil {
		return nil, fmt.Errorf("store: lock migrations: %w", err)
	}
	defer func() {
		_, _ = conn.ExecContext(context.WithoutCancel(ctx), `SELECT pg_advisory_unlock(?)`, int64(migrateLockKey))
	}()

	// Inside the lock: two first starts must not both create the tables.
	if err := m.Init(ctx); err != nil {
		return nil, fmt.Errorf("store: init migrations: %w", err)
	}
	group, err := fn(m)
	if err != nil {
		return nil, fmt.Errorf("store: migrate: %w", err)
	}
	names := make([]string, 0, len(group.Migrations))
	for _, mg := range group.Migrations {
		names = append(names, mg.Name)
	}
	return names, nil
}
