// Package etoro reads an eToro account through eToro's public API with a
// key created for the Real environment with Read permission. It only ever
// sends GET requests to the five paths listed below.
package etoro

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/johnbuluba/stonksnitch/internal/logging"
	"github.com/johnbuluba/stonksnitch/internal/source"
)

const (
	kind        = "etoro"
	defaultBase = "https://public-api.etoro.com"

	pathPortfolio      = "/api/v1/trading/info/real/pnl"
	pathTradeHistory   = "/api/v1/trading/info/trade/history"
	pathBalances       = "/api/v1/balances"
	pathBalanceHistory = "/api/v1/balances/trading/history"
	pathInstruments    = "/api/v2/market-data/instruments"

	// overlapDays are re-read on every sync.
	overlapDays = 7
	// firstRunDays is how far back the first sync reads: the API accepts a
	// start date less than a year ago.
	firstRunDays    = 364
	historyPageSize = 500
	instrumentBatch = 50
	// maxPages stops a paging loop that the API never ends.
	maxPages = 2000
	// errorBodyLimit is how much of an error answer goes into the message.
	errorBodyLimit = 200
)

// Replaced in tests.
var (
	now   = time.Now
	sleep = source.Sleep
)

func init() { source.Register(etoro{}) }

type etoro struct{}

func (etoro) Kind() string { return kind }
func (etoro) Name() string { return "eToro" }

func (etoro) Schema() source.Schema {
	return source.Schema{
		Settings: []source.Field{{Name: "base_url", Help: "API address, for testing"}},
		Secrets: []source.Field{
			{Name: "api_key", Required: true, Help: "public API key (x-api-key)"},
			{Name: "user_key", Required: true, Help: "user key created for the Real environment with Read permission (x-user-key)"},
		},
	}
}

func newClient(conn source.Connection) (*source.Client, error) {
	base := conn.Settings["base_url"]
	if base == "" {
		base = defaultBase
	}
	basePath := ""
	if u, err := url.Parse(base); err == nil {
		basePath = strings.TrimSuffix(u.Path, "/")
	}
	var rules []source.Rule
	for _, p := range []string{pathPortfolio, pathTradeHistory, pathBalances, pathBalanceHistory, pathInstruments} {
		rules = append(rules, source.Rule{Method: http.MethodGet, Path: basePath + p})
	}
	client, err := source.NewClient(kind, base, rules, logging.NewRedactor(conn.Secrets["api_key"], conn.Secrets["user_key"]), nil)
	if err != nil {
		return nil, err
	}
	client.SetSleep(sleep)
	return client, nil
}

type session struct {
	client  *source.Client
	apiKey  string
	userKey string
	redact  *logging.Redactor
	store   source.RawStore
}

func (etoro) Collect(ctx context.Context, conn source.Connection, since time.Time, st source.RawStore) error {
	client, err := newClient(conn)
	if err != nil {
		return err
	}
	s := &session{
		client: client, apiKey: conn.Secrets["api_key"], userKey: conn.Secrets["user_key"],
		redact: logging.NewRedactor(conn.Secrets["api_key"], conn.Secrets["user_key"]), store: st,
	}
	from := now().UTC().AddDate(0, 0, -firstRunDays)
	if !since.IsZero() {
		from = since.UTC().AddDate(0, 0, -overlapDays)
	}
	fromDate := from.Format(time.DateOnly)

	ids := map[int64]bool{}

	portfolio, err := s.fetch(ctx, "portfolio", pathPortfolio, nil, nil)
	if err != nil {
		return err
	}
	collectInstrumentIDs(portfolio, ids)

	if _, err := s.fetch(ctx, "balances", pathBalances, url.Values{"expand": {"equityDetails"}}, nil); err != nil {
		return err
	}
	if err := s.tradeHistory(ctx, fromDate, ids); err != nil {
		return err
	}
	// The two below add detail but are not what the overview stands on: an
	// endpoint eToro changed or removed must not fail a sync whose
	// positions and balances arrived.
	if _, err := s.fetch(ctx, "balance_history", pathBalanceHistory, url.Values{"fromDate": {fromDate}}, nil); err != nil {
		if !optional(ctx, "balance_history", err) {
			return err
		}
	}
	if err := s.instruments(ctx, ids); err != nil {
		if !optional(ctx, "instruments", err) {
			return err
		}
	}
	return nil
}

// optional reports whether a failure of an extra endpoint may be skipped,
// and logs it when so.
func optional(ctx context.Context, endpoint string, err error) bool {
	if source.ClassOf(err) != source.ClassBadResponse {
		return false
	}
	logging.From(ctx).Warn("endpoint not available, continuing without it", "endpoint", endpoint, "err", err)
	return true
}

// get makes one request and returns the body when it is a 200 with JSON.
func (s *session) get(ctx context.Context, path string, query url.Values) ([]byte, error) {
	id, err := uuidV4()
	if err != nil {
		return nil, source.Classify(source.ClassInternal, err)
	}
	_ = id
	resp, err := s.client.Do(ctx, source.Request{
		Method: http.MethodGet, Path: path, Query: query,
		Header: http.Header{"x-api-key": {s.apiKey}, "x-user-key": {s.userKey}},
		// eToro wants a new request id on every call, retries included.
		HeaderFunc: func() http.Header {
			fresh, err := uuidV4()
			if err != nil {
				fresh = id
			}
			return http.Header{"x-request-id": {fresh}}
		},
	})
	if err != nil {
		return nil, err
	}
	switch {
	case resp.Status == http.StatusUnauthorized || resp.Status == http.StatusForbidden:
		return nil, source.Errorf(source.ClassAuth, "eToro refused the keys (HTTP %d)", resp.Status)
	case resp.Status != http.StatusOK:
		return nil, source.Errorf(source.ClassifyStatus(resp.Status), "eToro %s: HTTP %d: %s",
			path, resp.Status, s.excerpt(resp.Body))
	case !json.Valid(resp.Body):
		return nil, source.Errorf(source.ClassBadResponse, "eToro returned something that is not JSON (%s)", path)
	}
	if message := errorObject(resp.Body); message != "" {
		return nil, source.Errorf(source.ClassBadResponse, "eToro %s: the answer is an error: %s", path, s.excerpt([]byte(message)))
	}
	return resp.Body, nil
}

// excerpt returns the start of a broker answer for an error message: valid
// text, with the keys removed before it is cut so that no part of one
// survives at the cut.
func (s *session) excerpt(body []byte) string {
	text := s.redact.String(strings.ToValidUTF8(string(body), "?"))
	text = strings.TrimSpace(text)
	if runes := []rune(text); len(runes) > errorBodyLimit {
		text = string(runes[:errorBodyLimit]) + "…"
	}
	return text
}

// errorObject returns the error an answer carries when it is a JSON object
// whose "error" or "errors" field is set, and "" otherwise. eToro can
// answer 200 with such an object.
func errorObject(body []byte) string {
	var fields map[string]json.RawMessage
	if json.Unmarshal(body, &fields) != nil {
		return ""
	}
	for _, key := range []string{"error", "errors"} {
		raw := strings.TrimSpace(string(fields[key]))
		switch raw {
		case "", "null", `""`, "[]", "{}", "false":
			continue
		}
		return raw
	}
	return ""
}

// fetch gets one document and stores it.
func (s *session) fetch(ctx context.Context, endpoint, path string, query url.Values, meta map[string]string) ([]byte, error) {
	body, err := s.get(ctx, path, query)
	if err != nil {
		return nil, err
	}
	isNew, err := s.store.Add(ctx, source.RawDocument{Endpoint: endpoint, ContentType: "application/json", Content: body, Meta: meta})
	if err != nil {
		return nil, err
	}
	added := 0
	if isNew {
		added = 1
	}
	logging.From(ctx).Info("fetched", "endpoint", endpoint, "documents", 1, "new", added)
	return body, nil
}

func (s *session) tradeHistory(ctx context.Context, fromDate string, ids map[int64]bool) error {
	documents, added := 0, 0
	for page := 1; page <= maxPages; page++ {
		body, err := s.get(ctx, pathTradeHistory, url.Values{
			"minDate": {fromDate}, "page": {strconv.Itoa(page)}, "pageSize": {strconv.Itoa(historyPageSize)},
		})
		if err != nil {
			return err
		}
		var trades []json.RawMessage
		isList := json.Unmarshal(body, &trades) == nil
		if isList && len(trades) == 0 {
			break
		}
		isNew, err := s.store.Add(ctx, source.RawDocument{
			Endpoint: "trade_history", ContentType: "application/json", Content: body,
			Meta: map[string]string{"page": strconv.Itoa(page), "min_date": fromDate},
		})
		if err != nil {
			return err
		}
		documents++
		if isNew {
			added++
		}
		collectInstrumentIDs(body, ids)
		// An answer that is not a list cannot be paged: keep it and stop.
		if !isList || len(trades) < historyPageSize {
			break
		}
	}
	logging.From(ctx).Info("fetched", "endpoint", "trade_history", "documents", documents, "new", added)
	return nil
}

func (s *session) instruments(ctx context.Context, ids map[int64]bool) error {
	sorted := make([]int64, 0, len(ids))
	for id := range ids {
		sorted = append(sorted, id)
	}
	sort.Slice(sorted, func(i, j int) bool { return sorted[i] < sorted[j] })
	for start := 0; start < len(sorted); start += instrumentBatch {
		batch := sorted[start:min(start+instrumentBatch, len(sorted))]
		parts := make([]string, len(batch))
		for i, id := range batch {
			parts[i] = strconv.FormatInt(id, 10)
		}
		if _, err := s.fetch(ctx, "instruments", pathInstruments, url.Values{"instrumentsIds": {strings.Join(parts, ",")}}, nil); err != nil {
			return err
		}
	}
	return nil
}

// collectInstrumentIDs adds every instrument id found anywhere in a JSON
// document. The API's documentation spells the field both instrumentID and
// instrumentId, so the match ignores case.
func collectInstrumentIDs(body []byte, ids map[int64]bool) {
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var doc any
	if dec.Decode(&doc) != nil {
		return
	}
	var walk func(v any)
	walk = func(v any) {
		switch x := v.(type) {
		case map[string]any:
			for key, value := range x {
				if strings.EqualFold(key, "instrumentid") {
					if n, ok := value.(json.Number); ok {
						if id, err := n.Int64(); err == nil && id > 0 {
							ids[id] = true
						}
					}
				}
				walk(value)
			}
		case []any:
			for _, item := range x {
				walk(item)
			}
		}
	}
	walk(doc)
}

// uuidV4 returns a random UUID; eToro wants a new one on every request.
func uuidV4() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16]), nil
}
