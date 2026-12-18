package store

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"time"

	"github.com/uptrace/bun"

	"github.com/johnbuluba/stonksnitch/internal/logging"
)

// RawDocument is one broker response or imported file, exactly as received.
type RawDocument struct {
	ID          int64
	Connection  string
	Endpoint    string // source-defined label, e.g. "flex", "positions"
	AccountID   string // "" when the response is not per account
	ContentType string
	PeriodStart *time.Time // date range the document covers, when it has one
	PeriodEnd   *time.Time
	Content     []byte
	Meta        map[string]string
	SHA256      []byte    // set by AddRaw
	FetchedAt   time.Time // first time seen
	// LastSeenAt is the last time a sync received this exact content; set
	// by GetRaw. An answer that does not change is stored once and seen
	// many times.
	LastSeenAt time.Time
}

// rawRow is the shape of a raw_documents row without its content.
type rawRow struct {
	ID          int64      `bun:"id"`
	Connection  string     `bun:"connection"`
	Endpoint    string     `bun:"endpoint"`
	AccountID   string     `bun:"account_id"`
	ContentType string     `bun:"content_type"`
	PeriodStart *time.Time `bun:"period_start"`
	PeriodEnd   *time.Time `bun:"period_end"`
	SHA256      []byte     `bun:"sha256"`
	Meta        string     `bun:"meta"`
	FetchedAt   time.Time  `bun:"fetched_at"`
	LastSeenAt  *time.Time `bun:"last_seen_at"`
	Content     []byte     `bun:"content"`
}

const rawColumns = `id, connection, endpoint, account_id, content_type, period_start, period_end, sha256, meta::text AS meta, fetched_at`

func (r rawRow) document() (RawDocument, error) {
	d := RawDocument{
		ID: r.ID, Connection: r.Connection, Endpoint: r.Endpoint, AccountID: r.AccountID,
		ContentType: r.ContentType, PeriodStart: utcPtr(r.PeriodStart), PeriodEnd: utcPtr(r.PeriodEnd),
		SHA256: r.SHA256, FetchedAt: r.FetchedAt.UTC(), Content: r.Content,
	}
	d.LastSeenAt = d.FetchedAt
	if r.LastSeenAt != nil && r.LastSeenAt.After(d.FetchedAt) {
		d.LastSeenAt = r.LastSeenAt.UTC()
	}
	if r.Meta != "" && r.Meta != "{}" {
		if err := json.Unmarshal([]byte(r.Meta), &d.Meta); err != nil {
			return d, fmt.Errorf("store: raw document %d: meta: %w", r.ID, err)
		}
	}
	return d, nil
}

func utcPtr(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	u := t.UTC()
	return &u
}

// dateArg formats a date for a date column; nil stays NULL.
func dateArg(t *time.Time) any {
	if t == nil {
		return nil
	}
	return t.Format(time.DateOnly)
}

// AddRaw stores doc unless a document with the same connection, endpoint
// and content exists, and records that runID received it; runID 0 is for a
// file that no sync fetched. It returns the document's id and whether it
// was new.
func (s *Store) AddRaw(ctx context.Context, runID int64, doc RawDocument) (id int64, isNew bool, err error) {
	sum := sha256.Sum256(doc.Content)
	meta := "{}"
	if len(doc.Meta) > 0 {
		b, err := json.Marshal(doc.Meta)
		if err != nil {
			return 0, false, fmt.Errorf("store: add raw: meta: %w", err)
		}
		meta = string(b)
	}
	content := doc.Content
	if content == nil {
		content = []byte{}
	}
	at := now()
	err = s.db.RunInTx(ctx, nil, func(ctx context.Context, tx bun.Tx) error {
		// This one statement goes to the driver with real parameters
		// instead of through Bun, which writes every argument into the
		// SQL text: a statement of tens of megabytes would be copied
		// several times over as hexadecimal.
		err := tx.Tx.QueryRowContext(ctx, `
			INSERT INTO raw_documents
				(connection, endpoint, account_id, content_type, period_start, period_end, sha256, content, meta, fetched_at)
			VALUES ($1, $2, $3, $4, $5::date, $6::date, $7, $8, $9::jsonb, $10)
			ON CONFLICT (connection, endpoint, sha256) DO NOTHING
			RETURNING id`,
			doc.Connection, doc.Endpoint, doc.AccountID, doc.ContentType,
			dateArg(doc.PeriodStart), dateArg(doc.PeriodEnd), sum[:], content, meta, at,
		).Scan(&id)
		switch {
		case err == nil:
			isNew = true
		case noRows(err):
			err = tx.NewRaw(`SELECT id FROM raw_documents WHERE connection = ? AND endpoint = ? AND sha256 = ?`,
				doc.Connection, doc.Endpoint, sum[:]).Scan(ctx, &id)
			if err != nil {
				return err
			}
			// The same answer on a later day is that day's answer too:
			// make the document due for reading again.
			if _, err := tx.ExecContext(ctx, `DELETE FROM normalised_documents WHERE raw_id = ?`, id); err != nil {
				return err
			}
		default:
			return err
		}
		if runID == 0 {
			return nil
		}
		_, err = tx.ExecContext(ctx, `
			INSERT INTO raw_sightings (raw_id, run_id, seen_at) VALUES (?, ?, ?)
			ON CONFLICT DO NOTHING`, id, runID, at)
		return err
	})
	if err != nil {
		return 0, false, fmt.Errorf("store: add raw: %w", err)
	}
	logging.From(ctx).Debug("raw document", "endpoint", doc.Endpoint, "bytes", len(content), "new", isNew)
	return id, isNew, nil
}

// HasRaw reports whether a document of that endpoint covering exactly that
// period is stored.
func (s *Store) HasRaw(ctx context.Context, connection, endpoint string, periodStart, periodEnd time.Time) (bool, error) {
	var found bool
	err := s.db.NewRaw(`
		SELECT EXISTS (
			SELECT 1 FROM raw_documents
			WHERE connection = ? AND endpoint = ? AND period_start = ?::date AND period_end = ?::date)`,
		connection, endpoint, dateArg(&periodStart), dateArg(&periodEnd)).Scan(ctx, &found)
	if err != nil {
		return false, fmt.Errorf("store: has raw: %w", err)
	}
	return found, nil
}

// EarliestRaw is the first day a stored document of that endpoint covers,
// nil when none covers a period.
func (s *Store) EarliestRaw(ctx context.Context, connection, endpoint string) (*time.Time, error) {
	var day *time.Time
	err := s.db.NewRaw(`
		SELECT min(period_start) FROM raw_documents WHERE connection = ? AND endpoint = ?`,
		connection, endpoint).Scan(ctx, &day)
	if err != nil {
		return nil, fmt.Errorf("store: earliest raw: %w", err)
	}
	if day != nil {
		d := time.Date(day.Year(), day.Month(), day.Day(), 0, 0, 0, 0, time.UTC)
		day = &d
	}
	return day, nil
}

// ListRaw returns stored documents without their content, newest first.
// An empty connection or endpoint matches all.
func (s *Store) ListRaw(ctx context.Context, connection, endpoint string, limit int) ([]RawDocument, error) {
	var rows []rawRow
	err := s.db.NewRaw(`
		SELECT `+rawColumns+` FROM raw_documents
		WHERE (? = '' OR connection = ?) AND (? = '' OR endpoint = ?)
		ORDER BY id DESC LIMIT ?`,
		connection, connection, endpoint, endpoint, limit).Scan(ctx, &rows)
	if err != nil {
		return nil, fmt.Errorf("store: list raw: %w", err)
	}
	docs := make([]RawDocument, 0, len(rows))
	for _, r := range rows {
		d, err := r.document()
		if err != nil {
			return nil, err
		}
		docs = append(docs, d)
	}
	return docs, nil
}

// GetRaw returns one document with its content, or nil when there is none.
func (s *Store) GetRaw(ctx context.Context, id int64) (*RawDocument, error) {
	var row rawRow
	err := s.db.NewRaw(`SELECT `+rawColumns+`, content,
		(SELECT max(seen_at) FROM raw_sightings WHERE raw_id = raw_documents.id) AS last_seen_at
		FROM raw_documents WHERE id = ?`, id).Scan(ctx, &row)
	if noRows(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("store: get raw: %w", err)
	}
	d, err := row.document()
	if err != nil {
		return nil, err
	}
	return &d, nil
}

// RawCount is the number of stored documents of a connection.
func (s *Store) RawCount(ctx context.Context, connection string) (int, error) {
	var n int
	if err := s.db.NewRaw(`SELECT count(*) FROM raw_documents WHERE connection = ?`, connection).Scan(ctx, &n); err != nil {
		return 0, fmt.Errorf("store: raw count: %w", err)
	}
	return n, nil
}

// RawBytes is the total content size of a connection's stored documents.
func (s *Store) RawBytes(ctx context.Context, connection string) (int64, error) {
	var n int64
	err := s.db.NewRaw(`SELECT coalesce(sum(octet_length(content)), 0)::bigint FROM raw_documents WHERE connection = ?`,
		connection).Scan(ctx, &n)
	if err != nil {
		return 0, fmt.Errorf("store: raw bytes: %w", err)
	}
	return n, nil
}
