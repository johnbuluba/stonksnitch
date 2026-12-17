package store

import (
	"context"
	"fmt"
	"time"
)

// Run is one sync of one connection.
type Run struct {
	ID            int64
	Connection    string
	StartedAt     time.Time
	EndedAt       *time.Time
	OK            *bool // nil while the run is open
	DocumentsNew  int
	DocumentsSeen int
	ErrorClass    string // "" for an ok or open run
	Error         string
	// Fingerprint is a digest of the settings and keys the run started
	// with; "" for a run from before it was kept.
	Fingerprint string
}

type runRow struct {
	ID            int64      `bun:"id"`
	Connection    string     `bun:"connection"`
	StartedAt     time.Time  `bun:"started_at"`
	EndedAt       *time.Time `bun:"ended_at"`
	OK            *bool      `bun:"ok"`
	DocumentsNew  int        `bun:"documents_new"`
	DocumentsSeen int        `bun:"documents_seen"`
	ErrorClass    string     `bun:"error_class"`
	Error         string     `bun:"error"`
	Fingerprint   string     `bun:"config_fingerprint"`
}

// lockClass keeps stonksnitch's advisory locks apart from anything else in
// the database.
const lockClass = 0x736e6974 // "snit"

// LockConnection takes the lock that says "this connection is being
// synced", so that two processes (the service, and a sync run by hand) never
// sync one connection at once. ok is false when another process holds it.
// The lock belongs to a database session of its own: it is released by
// unlock, and by the database itself if the process dies.
func (s *Store) LockConnection(ctx context.Context, connection string) (unlock func(), ok bool, err error) {
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return nil, false, fmt.Errorf("store: lock connection: %w", err)
	}
	err = conn.NewRaw(`SELECT pg_try_advisory_lock(?, hashtext(?))`, lockClass, connection).Scan(ctx, &ok)
	if err != nil || !ok {
		_ = conn.Close()
		if err != nil {
			return nil, false, fmt.Errorf("store: lock connection: %w", err)
		}
		return nil, false, nil
	}
	return func() {
		_, _ = conn.ExecContext(context.WithoutCancel(ctx), `SELECT pg_advisory_unlock(?, hashtext(?))`, lockClass, connection)
		_ = conn.Close()
	}, true, nil
}

// classInternal is the class of failures that are not the broker's doing.
const classInternal = "internal"

// StartRun opens a run and returns its id. fingerprint is a digest of what
// the connection is configured with, to tell later whether that changed.
func (s *Store) StartRun(ctx context.Context, connection, fingerprint string) (int64, error) {
	var id int64
	err := s.db.NewRaw(`INSERT INTO runs (connection, started_at, config_fingerprint) VALUES (?, ?, ?) RETURNING id`,
		connection, now(), fingerprint).Scan(ctx, &id)
	if err != nil {
		return 0, fmt.Errorf("store: start run: %w", err)
	}
	return id, nil
}

// FinishRun closes a run with its outcome.
func (s *Store) FinishRun(ctx context.Context, id int64, ok bool, docsNew, docsSeen int, errClass, errText string) error {
	_, err := s.db.ExecContext(ctx, `
		UPDATE runs SET ended_at = ?, ok = ?, documents_new = ?, documents_seen = ?, error_class = ?, error = ?
		WHERE id = ?`, now(), ok, docsNew, docsSeen, errClass, errText, id)
	if err != nil {
		return fmt.Errorf("store: finish run: %w", err)
	}
	return nil
}

// CloseOpenRuns marks every run that never finished as failed and returns
// how many there were. Called at start-up: an open run then means the
// process died in the middle of it.
func (s *Store) CloseOpenRuns(ctx context.Context, errText string) (int, error) {
	res, err := s.db.ExecContext(ctx, `
		UPDATE runs SET ended_at = ?, ok = false, error_class = ?, error = ?
		WHERE ended_at IS NULL`, now(), classInternal, errText)
	if err != nil {
		return 0, fmt.Errorf("store: close open runs: %w", err)
	}
	n, _ := res.RowsAffected()
	return int(n), nil
}

// LastRun returns a connection's most recent run, or nil.
func (s *Store) LastRun(ctx context.Context, connection string) (*Run, error) {
	var row runRow
	err := s.db.NewRaw(`
		SELECT id, connection, started_at, ended_at, ok, documents_new, documents_seen, error_class, error, config_fingerprint
		FROM runs WHERE connection = ? ORDER BY id DESC LIMIT 1`, connection).Scan(ctx, &row)
	if noRows(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("store: last run: %w", err)
	}
	return &Run{
		ID: row.ID, Connection: row.Connection, StartedAt: row.StartedAt.UTC(), EndedAt: utcPtr(row.EndedAt),
		OK: row.OK, DocumentsNew: row.DocumentsNew, DocumentsSeen: row.DocumentsSeen,
		ErrorClass: row.ErrorClass, Error: row.Error, Fingerprint: row.Fingerprint,
	}, nil
}

// LastOK returns when a connection's most recent successful run started,
// or nil when it never had one.
func (s *Store) LastOK(ctx context.Context, connection string) (*time.Time, error) {
	var at time.Time
	err := s.db.NewRaw(`SELECT started_at FROM runs WHERE connection = ? AND ok ORDER BY id DESC LIMIT 1`,
		connection).Scan(ctx, &at)
	if noRows(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("store: last ok: %w", err)
	}
	at = at.UTC()
	return &at, nil
}

// ConsecutiveFailures counts a connection's failed runs since its last
// successful one.
func (s *Store) ConsecutiveFailures(ctx context.Context, connection string) (int, error) {
	var n int
	err := s.db.NewRaw(`
		SELECT count(*) FROM runs
		WHERE connection = ? AND ok = false
		  AND id > coalesce((SELECT max(id) FROM runs WHERE connection = ? AND ok), 0)`,
		connection, connection).Scan(ctx, &n)
	if err != nil {
		return 0, fmt.Errorf("store: consecutive failures: %w", err)
	}
	return n, nil
}

// LastFinishedRun returns a connection's most recent run that has ended,
// or nil.
func (s *Store) LastFinishedRun(ctx context.Context, connection string) (*Run, error) {
	var row runRow
	err := s.db.NewRaw(`
		SELECT id, connection, started_at, ended_at, ok, documents_new, documents_seen, error_class, error, config_fingerprint
		FROM runs WHERE connection = ? AND ok IS NOT NULL ORDER BY id DESC LIMIT 1`, connection).Scan(ctx, &row)
	if noRows(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("store: last finished run: %w", err)
	}
	return &Run{
		ID: row.ID, Connection: row.Connection, StartedAt: row.StartedAt.UTC(), EndedAt: utcPtr(row.EndedAt),
		OK: row.OK, DocumentsNew: row.DocumentsNew, DocumentsSeen: row.DocumentsSeen,
		ErrorClass: row.ErrorClass, Error: row.Error, Fingerprint: row.Fingerprint,
	}, nil
}
