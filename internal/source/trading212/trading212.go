// Package trading212 reads a Trading 212 Invest or Stocks ISA account
// through Trading 212's public API (v0, which Trading 212 calls beta) with
// a key that has read permissions. It only ever sends GET requests to the
// six paths listed below.
//
// It is written from the published description of the API, which gives no
// example answers and leaves signs and ordering unsaid; where it is silent
// this package refuses to guess: see normalise.go.
package trading212

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/johnbuluba/stonksnitch/internal/logging"
	"github.com/johnbuluba/stonksnitch/internal/source"
)

const (
	kind        = "trading212"
	defaultBase = "https://live.trading212.com"

	pathSummary      = "/api/v0/equity/account/summary"
	pathPositions    = "/api/v0/equity/positions"
	pathOrders       = "/api/v0/equity/history/orders"
	pathDividends    = "/api/v0/equity/history/dividends"
	pathTransactions = "/api/v0/equity/history/transactions"
	pathInstruments  = "/api/v0/equity/metadata/instruments"

	// pageSize is the most a history page may hold.
	pageSize = "50"
	// overlapDays are re-read on every sync.
	overlapDays = 7
	// maxPages stops a paging loop that the API never ends.
	maxPages = 5000
	// maxPause is the longest wait for a rate limit to start again.
	maxPause = 2 * time.Minute
	// errorBodyLimit is how much of an error answer goes into the message.
	errorBodyLimit = 200
)

// Replaced in tests.
var (
	now   = time.Now
	sleep = source.Sleep
)

func init() { source.Register(trading212{}) }

type trading212 struct{}

func (trading212) Kind() string { return kind }
func (trading212) Name() string { return "Trading 212" }

func (trading212) Schema() source.Schema {
	return source.Schema{
		Settings: []source.Field{{Name: "base_url", Help: "API address: https://demo.trading212.com for a practice account"}},
		Secrets: []source.Field{
			{Name: "api_key", Required: true, Help: "API key id, created with read permissions only"},
			{Name: "api_secret", Help: "secret shown once beside the key; leave out for an older key that has none"},
		},
	}
}

// authorization is the header Trading 212 wants: Basic with the key and
// its secret, or the bare key for a key made before secrets existed.
func authorization(conn source.Connection) string {
	key, secret := conn.Secrets["api_key"], conn.Secrets["api_secret"]
	if secret == "" {
		return key
	}
	return "Basic " + base64.StdEncoding.EncodeToString([]byte(key+":"+secret))
}

func redactor(conn source.Connection) *logging.Redactor {
	auth := authorization(conn)
	return logging.NewRedactor(conn.Secrets["api_key"], conn.Secrets["api_secret"], auth, strings.TrimPrefix(auth, "Basic "))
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
	for _, p := range []string{pathSummary, pathPositions, pathOrders, pathDividends, pathTransactions, pathInstruments} {
		rules = append(rules, source.Rule{Method: http.MethodGet, Path: basePath + p})
	}
	client, err := source.NewClient(kind, base, rules, redactor(conn), nil)
	if err != nil {
		return nil, err
	}
	client.SetSleep(sleep)
	return client, nil
}

type session struct {
	client *source.Client
	auth   string
	redact *logging.Redactor
	store  source.RawStore
	// notBefore is when the next request to a path may go: Trading 212
	// counts requests per path.
	notBefore map[string]time.Time
	// list is the instrument list once asked for; listed says it was asked
	// for, so that a list that did not come is not asked for again.
	list   []json.RawMessage
	listed bool
	// traded are the tickers the history names.
	traded map[string]bool
}

func (trading212) Collect(ctx context.Context, conn source.Connection, since time.Time, st source.RawStore) error {
	client, err := newClient(conn)
	if err != nil {
		return err
	}
	s := &session{client: client, auth: authorization(conn), redact: redactor(conn), store: st, notBefore: map[string]time.Time{}, traded: map[string]bool{}}

	// Cash and positions are two answers but one picture of the account:
	// both must arrive, and they are stored as one document.
	summary, err := s.get(ctx, pathSummary, nil)
	if err != nil {
		return err
	}
	positions, err := s.get(ctx, pathPositions, nil)
	if err != nil {
		return err
	}
	held, err := tickers(positions)
	if err != nil {
		return source.Errorf(source.ClassBadResponse, "Trading 212 %s: the answer is not a list of positions", pathPositions)
	}
	// The instrument list only says what kind of thing each instrument
	// is. It is stored first so that the snapshot is read with it; a key
	// without that permission, or a list that does not come, costs the
	// kind and nothing else.
	if err := s.describe(ctx, held); err != nil {
		return err
	}
	snapshot := bytes.Join([][]byte{[]byte(`{"summary":`), summary, []byte(`,"positions":`), positions, []byte(`}`)}, nil)
	if err := s.add(ctx, "snapshot", snapshot); err != nil {
		return err
	}

	var cutoff time.Time
	if !since.IsZero() {
		cutoff = since.UTC().AddDate(0, 0, -overlapDays)
	}
	// Orders are read to the end every time: an order has two times, when
	// it was placed and when it was filled, and Trading 212 does not say
	// which one the list is sorted by, so a page that looks old may be
	// followed by an order filled yesterday.
	if err := s.history(ctx, "orders", pathOrders, time.Time{}); err != nil {
		return err
	}
	if err := s.history(ctx, "dividends", pathDividends, cutoff); err != nil {
		return err
	}
	if err := s.history(ctx, "transactions", pathTransactions, cutoff); err != nil {
		return err
	}
	// What was traded but is no longer held: its trades are shown with
	// the kind learned here.
	gone := map[string]bool{}
	for ticker := range s.traded {
		if !held[ticker] {
			gone[ticker] = true
		}
	}
	return s.describe(ctx, gone)
}

// describe stores the instrument list's entries for these tickers. A key
// without that permission, or a list that does not come, costs the kind
// and nothing else.
func (s *session) describe(ctx context.Context, tickers map[string]bool) error {
	if len(tickers) == 0 {
		return nil
	}
	if err := s.instruments(ctx, tickers); err != nil {
		if ctx.Err() != nil {
			return err
		}
		logging.From(ctx).Warn("instrument list not available, continuing without it", "endpoint", "instruments", "err", err)
	}
	return nil
}

// get makes one request and returns the body when it is a 200 with JSON.
func (s *session) get(ctx context.Context, path string, query url.Values) ([]byte, error) {
	if wait := s.notBefore[path].Sub(now()); wait > 0 {
		if err := sleep(ctx, wait); err != nil {
			return nil, err
		}
	}
	resp, err := s.client.Do(ctx, source.Request{
		Method: http.MethodGet, Path: path, Query: query, Header: http.Header{"Authorization": {s.auth}},
	})
	if err != nil {
		return nil, err
	}
	s.pace(path, resp.Header)
	switch {
	case resp.Status == http.StatusUnauthorized:
		return nil, source.Errorf(source.ClassAuth, "Trading 212 refused the key (HTTP 401)")
	case resp.Status == http.StatusForbidden:
		return nil, source.Errorf(source.ClassAuth, "the Trading 212 key lacks the permission for %s (HTTP 403)", path)
	case resp.Status == http.StatusRequestTimeout:
		return nil, source.Errorf(source.ClassUnavailable, "Trading 212 %s: timed out (HTTP 408)", path)
	case resp.Status != http.StatusOK:
		return nil, source.Errorf(source.ClassifyStatus(resp.Status), "Trading 212 %s: HTTP %d: %s", path, resp.Status, s.excerpt(resp.Body))
	case !json.Valid(resp.Body):
		return nil, source.Errorf(source.ClassBadResponse, "Trading 212 returned something that is not JSON (%s)", path)
	}
	return resp.Body, nil
}

// pace notes when the next request to path may go. Every answer says how
// many requests are left in the current period and when it ends.
func (s *session) pace(path string, h http.Header) {
	if h.Get("x-ratelimit-remaining") != "0" {
		return
	}
	reset, err := strconv.ParseInt(h.Get("x-ratelimit-reset"), 10, 64)
	if err != nil {
		return
	}
	at := time.Unix(reset, 0).Add(time.Second)
	if limit := now().Add(maxPause); at.After(limit) {
		at = limit
	}
	s.notBefore[path] = at
}

// excerpt returns the start of a broker answer for an error message: valid
// text, with the keys removed before it is cut.
func (s *session) excerpt(body []byte) string {
	text := strings.TrimSpace(s.redact.String(strings.ToValidUTF8(string(body), "?")))
	if runes := []rune(text); len(runes) > errorBodyLimit {
		text = string(runes[:errorBodyLimit]) + "…"
	}
	return text
}

func (s *session) add(ctx context.Context, endpoint string, content []byte) error {
	isNew, err := s.store.Add(ctx, source.RawDocument{Endpoint: endpoint, ContentType: "application/json", Content: content})
	if err != nil {
		return err
	}
	added := 0
	if isNew {
		added = 1
	}
	logging.From(ctx).Info("fetched", "endpoint", endpoint, "documents", 1, "new", added)
	return nil
}

// tickers returns the tickers of the positions in an answer.
func tickers(positions []byte) (map[string]bool, error) {
	var list []struct {
		Instrument struct {
			Ticker string `json:"ticker"`
		} `json:"instrument"`
	}
	if err := json.Unmarshal(positions, &list); err != nil {
		return nil, err
	}
	out := map[string]bool{}
	for _, p := range list {
		if p.Instrument.Ticker != "" {
			out[p.Instrument.Ticker] = true
		}
	}
	return out, nil
}

// instruments stores what Trading 212 says about the instruments that are
// held. The whole list is many thousands of entries; the entries that are
// kept are kept as received.
func (s *session) instruments(ctx context.Context, held map[string]bool) error {
	if !s.listed {
		s.listed = true
		body, err := s.get(ctx, pathInstruments, nil)
		if err != nil {
			return err
		}
		if err := json.Unmarshal(body, &s.list); err != nil {
			return source.Errorf(source.ClassBadResponse, "Trading 212 %s: the answer is not a list", pathInstruments)
		}
	}
	var kept [][]byte
	for _, raw := range s.list {
		var ins struct {
			Ticker string `json:"ticker"`
		}
		if json.Unmarshal(raw, &ins) == nil && held[ins.Ticker] {
			kept = append(kept, raw)
		}
	}
	if len(kept) == 0 {
		return nil
	}
	content := append(append([]byte("["), bytes.Join(kept, []byte(","))...), ']')
	return s.add(ctx, "instruments", content)
}

type historyPage struct {
	Items []json.RawMessage `json:"items"`
	Next  *string           `json:"nextPagePath"`
}

// history reads one history list page by page, following the path each
// page gives for the next. With a cutoff it stops at the first page that
// is wholly older, but only once the list has been seen to run from new to
// old: Trading 212 does not say in which order it answers.
func (s *session) history(ctx context.Context, endpoint, path string, cutoff time.Time) error {
	query := url.Values{"limit": {pageSize}}
	seen := map[string]bool{}
	var prev time.Time
	ordered, descends := true, false
	documents := 0
	for range maxPages {
		body, err := s.get(ctx, path, query)
		if err != nil {
			return err
		}
		var page historyPage
		if err := json.Unmarshal(body, &page); err != nil {
			return source.Errorf(source.ClassBadResponse, "Trading 212 %s: the answer is not a page of items", path)
		}
		var first time.Time
		for i, raw := range page.Items {
			if ticker := itemTicker(endpoint, raw); ticker != "" {
				s.traded[ticker] = true
			}
			t := itemTime(endpoint, raw)
			if i == 0 {
				first = t
			}
			switch {
			case t.IsZero(), !prev.IsZero() && t.After(prev):
				ordered = false
			case !prev.IsZero() && t.Before(prev):
				descends = true
			}
			prev = t
		}
		if len(page.Items) > 0 {
			if err := s.add(ctx, endpoint, body); err != nil {
				return err
			}
			documents++
		}
		if page.Next == nil || *page.Next == "" {
			return nil
		}
		if !cutoff.IsZero() && ordered && descends && len(page.Items) > 0 && first.Before(cutoff) {
			logging.From(ctx).Debug("older pages left unread", "endpoint", endpoint, "pages", documents)
			return nil
		}
		next, err := url.Parse(*page.Next)
		if err != nil || next.Scheme != "" || next.Host != "" || next.Path != path {
			return source.Errorf(source.ClassBadResponse, "Trading 212 %s: the next page is somewhere else: %s", path, s.excerpt([]byte(*page.Next)))
		}
		if seen[next.RawQuery] {
			return source.Errorf(source.ClassBadResponse, "Trading 212 %s: the next page is one already read", path)
		}
		seen[next.RawQuery] = true
		query = next.Query()
	}
	return source.Errorf(source.ClassBadResponse, "Trading 212 %s: more than %d pages", path, maxPages)
}

// itemTicker returns the ticker an order or a dividend names, or "".
func itemTicker(endpoint string, raw json.RawMessage) string {
	type named struct {
		Ticker     string `json:"ticker"`
		Instrument struct {
			Ticker string `json:"ticker"`
		} `json:"instrument"`
	}
	var item struct {
		named
		Order named `json:"order"`
	}
	if json.Unmarshal(raw, &item) != nil {
		return ""
	}
	n := item.named
	if endpoint == "orders" {
		n = item.Order
	}
	if n.Ticker != "" {
		return n.Ticker
	}
	return n.Instrument.Ticker
}

// itemTime returns when a dividend or a transaction happened, or the zero
// time when that cannot be read.
func itemTime(endpoint string, raw json.RawMessage) time.Time {
	var item struct {
		PaidOn   string `json:"paidOn"`
		DateTime string `json:"dateTime"`
	}
	if json.Unmarshal(raw, &item) != nil {
		return time.Time{}
	}
	text := item.DateTime
	if endpoint == "dividends" {
		text = item.PaidOn
	}
	t, err := parseTime(text)
	if err != nil {
		return time.Time{}
	}
	return t
}

func parseTime(text string) (time.Time, error) {
	t, err := time.Parse(time.RFC3339Nano, text)
	if err != nil {
		return time.Time{}, err
	}
	return t.UTC(), nil
}
