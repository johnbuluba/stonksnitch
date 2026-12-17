package store

import (
	"context"
	"database/sql"
	"errors"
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

const maxLoggedQuery = 300

var (
	// stringLiteral matches a quoted SQL string, with '' as an escaped quote.
	stringLiteral = regexp.MustCompile(`'(?:[^']|'')*'`)
	numberLiteral = regexp.MustCompile(`\b\d+(?:\.\d+)?\b`)
)

// sanitise returns the statement on one line with every literal replaced by
// a question mark. Bun hands hooks the statement with its arguments already
// written in, and those are broker data.
func sanitise(query string) string {
	text := stringLiteral.ReplaceAllString(query, "?")
	text = numberLiteral.ReplaceAllString(text, "?")
	return strings.Join(strings.Fields(text), " ")
}

func (q *queryLog) BeforeQuery(ctx context.Context, _ *bun.QueryEvent) context.Context { return ctx }

func (q *queryLog) AfterQuery(ctx context.Context, e *bun.QueryEvent) {
	d := time.Since(e.StartTime)
	text := sanitise(e.Query)
	if len(text) > maxLoggedQuery {
		text = text[:maxLoggedQuery] + "…"
	}
	log := logging.From(ctx)
	switch {
	case e.Err != nil && !errors.Is(e.Err, sql.ErrNoRows) && !errors.Is(e.Err, context.Canceled):
		log.Error("query failed", "query", text, "duration", d.String(), "err", e.Err)
	case q.slow > 0 && d >= q.slow:
		log.Warn("slow query", "query", text, "duration", d.String())
	default:
		log.Debug("query", "query", text, "duration", d.String())
	}
}
