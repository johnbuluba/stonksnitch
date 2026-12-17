package store

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"regexp"
	"strings"
	"time"

	"github.com/uptrace/bun"

	"github.com/johnbuluba/stonksnitch/internal/logging"
)

// queryLog logs every statement through the context's logger: debug
// normally, warn when slow, error when it failed. Arguments are never
// logged: they hold broker data.
type queryLog struct {
	slow time.Duration
}

const (
	maxLoggedQuery = 300
	// maxSanitised is the longest statement whose literals are replaced
	// one by one.
	maxSanitised = 8 << 10
)

var (
	// stringLiteral matches a quoted SQL string, with '' as an escaped quote.
	stringLiteral = regexp.MustCompile(`'(?:[^']|'')*'`)
	numberLiteral = regexp.MustCompile(`\b\d+(?:\.\d+)?\b`)
)

// sanitise returns the statement on one line with every literal replaced by
// a question mark. Bun hands hooks the statement with its arguments already
// written in, and those are broker data.
func sanitise(query string) string {
	// A very long statement carries a large literal. Cut it before the
	// first one instead of running the patterns over megabytes.
	if len(query) > maxSanitised {
		if i := strings.IndexByte(query, '\''); i >= 0 {
			query = query[:i]
		} else {
			query = query[:maxSanitised]
		}
		return strings.Join(strings.Fields(query), " ") + " …"
	}
	text := stringLiteral.ReplaceAllString(query, "?")
	text = numberLiteral.ReplaceAllString(text, "?")
	return strings.Join(strings.Fields(text), " ")
}

func (q *queryLog) BeforeQuery(ctx context.Context, _ *bun.QueryEvent) context.Context { return ctx }

func (q *queryLog) AfterQuery(ctx context.Context, e *bun.QueryEvent) {
	d := time.Since(e.StartTime)
	log := logging.From(ctx)
	level, msg := slog.LevelDebug, "query"
	switch {
	case e.Err != nil && !errors.Is(e.Err, sql.ErrNoRows) && !errors.Is(e.Err, context.Canceled):
		level, msg = slog.LevelError, "query failed"
	case q.slow > 0 && d >= q.slow:
		level, msg = slog.LevelWarn, "slow query"
	}
	// The statement is only prepared for the log when it will be written.
	if !log.Enabled(ctx, level) {
		return
	}
	text := sanitise(e.Query)
	if len(text) > maxLoggedQuery {
		text = text[:maxLoggedQuery] + "…"
	}
	attrs := []any{"query", text, "duration", d.String()}
	if level == slog.LevelError {
		attrs = append(attrs, "err", e.Err)
	}
	log.Log(ctx, level, msg, attrs...)
}
