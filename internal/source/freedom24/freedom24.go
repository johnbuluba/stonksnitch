// Package freedom24 reads Freedom24 accounts through the Tradernet API with
// a signed key pair. The key pair is not read-only at the broker, so this
// package can only ever send the four reading commands listed below.
package freedom24

import (
	"context"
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
	kind        = "freedom24"
	defaultBase = "https://tradernet.com/api"

	cmdPositions = "getPositionJson"
	cmdTrades    = "getTradesHistory"
	cmdCashFlows = "getUserCashFlows"
	cmdReport    = "getBrokerReport"

	// overlapDays are re-read on every sync, for late bookings.
	overlapDays = 7
	cashPage    = 1000
	// maxPages stops a paging loop that the API never ends.
	maxPages = 2000
)

// Replaced in tests.
var (
	now   = time.Now
	sleep = source.Sleep
)

func init() { source.Register(freedom24{}) }

type freedom24 struct{}

func (freedom24) Kind() string { return kind }
func (freedom24) Name() string { return "Freedom24" }

func (freedom24) Schema() source.Schema {
	return source.Schema{
		Settings: []source.Field{{Name: "base_url", Help: "Tradernet API address (any of the broker's domains)"}},
		Secrets: []source.Field{
			{Name: "public_key", Required: true, Help: "public API key"},
			{Name: "private_key", Required: true, Help: "private API key, used only to sign requests"},
		},
	}
}

type session struct {
	client     *source.Client
	publicKey  string
	privateKey string
	redact     *logging.Redactor
	store      source.RawStore
}

func (freedom24) Collect(ctx context.Context, conn source.Connection, since time.Time, st source.RawStore) error {
	base := conn.Settings["base_url"]
	if base == "" {
		base = defaultBase
	}
	basePath := ""
	if u, err := url.Parse(base); err == nil {
		basePath = strings.TrimSuffix(u.Path, "/")
	}
	redact := logging.NewRedactor(conn.Secrets["public_key"], conn.Secrets["private_key"])
	client, err := source.NewClient(kind, base, []source.Rule{
		{Method: http.MethodGet, Path: basePath + "/" + cmdPositions},
		{Method: http.MethodPost, Path: basePath + "/" + cmdTrades},
		{Method: http.MethodPost, Path: basePath + "/" + cmdCashFlows},
		{Method: http.MethodPost, Path: basePath + "/" + cmdReport},
	}, redact, nil)
	if err != nil {
		return err
	}
	client.SetSleep(sleep)
	s := &session{client: client, publicKey: conn.Secrets["public_key"], privateKey: conn.Secrets["private_key"], redact: redact, store: st}

	from := ""
	if !since.IsZero() {
		from = since.UTC().AddDate(0, 0, -overlapDays).Format(time.DateOnly)
	}
	if err := s.positions(ctx); err != nil {
		return err
	}
	if err := s.trades(ctx, from); err != nil {
		return err
	}
	if err := s.cashFlows(ctx, from); err != nil {
		return err
	}
	return s.report(ctx)
}

// call sends one command and returns the answer when it is JSON without an
// error. body nil means a GET without parameters.
func (s *session) call(ctx context.Context, command string, body any) ([]byte, error) {
	req := source.Request{Method: http.MethodGet, Path: "/" + command, Header: http.Header{}}
	if body != nil {
		payload, err := json.Marshal(body)
		if err != nil {
			return nil, source.Classify(source.ClassInternal, err)
		}
		req.Method, req.Body = http.MethodPost, payload
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("X-NtApi-PublicKey", s.publicKey)
	// The broker wants a current timestamp on every request, so a retry
	// is signed again.
	payload := req.Body
	req.HeaderFunc = func() http.Header {
		timestamp := strconv.FormatInt(now().Unix(), 10)
		return http.Header{
			"X-NtApi-Timestamp": {timestamp},
			"X-NtApi-Sig":       {sign(s.privateKey, payload, timestamp)},
		}
	}

	resp, err := s.client.Do(ctx, req)
	if err != nil {
		return nil, err
	}
	var fields map[string]json.RawMessage
	isObject := json.Unmarshal(resp.Body, &fields) == nil
	message := ""
	if isObject {
		message = errorText(fields["error"])
	}
	switch {
	case resp.Status != http.StatusOK:
		if message == "" {
			message = "HTTP " + strconv.Itoa(resp.Status)
		}
		return nil, source.Errorf(source.ClassifyStatus(resp.Status), "Freedom24 %s: %s", command, s.redact.String(message))
	case !isObject:
		return nil, source.Errorf(source.ClassBadResponse, "Freedom24 %s: the answer is not JSON", command)
	case message != "":
		return nil, source.Errorf(source.ClassBadResponse, "Freedom24 %s: %s", command, s.redact.String(message))
	}
	return resp.Body, nil
}

// errorText returns the text of an "error" field; "" when it is absent,
// null or empty.
func errorText(raw json.RawMessage) string {
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return text
	}
	return string(raw)
}

func (s *session) add(ctx context.Context, endpoint string, content []byte, meta map[string]string, from, to *time.Time) (bool, error) {
	return s.store.Add(ctx, source.RawDocument{
		Endpoint: endpoint, ContentType: "application/json", Content: content, Meta: meta,
		PeriodStart: from, PeriodEnd: to,
	})
}

func logFetched(ctx context.Context, endpoint string, documents, added int) {
	logging.From(ctx).Info("fetched", "endpoint", endpoint, "documents", documents, "new", added)
}

func (s *session) positions(ctx context.Context) error {
	body, err := s.call(ctx, cmdPositions, nil)
	if err != nil {
		return err
	}
	var parsed struct {
		Result struct {
			PS json.RawMessage `json:"ps"`
		} `json:"result"`
	}
	if json.Unmarshal(body, &parsed) != nil || len(parsed.Result.PS) == 0 || string(parsed.Result.PS) == "null" {
		return source.Errorf(source.ClassBadResponse, "Freedom24 returned no portfolio section")
	}
	isNew, err := s.add(ctx, "positions", body, nil, nil, nil)
	if err != nil {
		return err
	}
	logFetched(ctx, "positions", 1, count(isNew))
	return nil
}

func count(b bool) int {
	if b {
		return 1
	}
	return 0
}

// tradesPage is the part of a trade history answer needed for paging. A
// single trade can arrive as an object instead of a list, and the id as a
// number or a string.
type tradesPage struct {
	Trades struct {
		Trade json.RawMessage `json:"trade"`
	} `json:"trades"`
	MaxTradeID struct {
		Text json.RawMessage `json:"@text"`
	} `json:"max_trade_id"`
}

func (p tradesPage) trades() int {
	raw := strings.TrimSpace(string(p.Trades.Trade))
	switch {
	case raw == "" || raw == "null":
		return 0
	case strings.HasPrefix(raw, "["):
		var items []json.RawMessage
		_ = json.Unmarshal(p.Trades.Trade, &items)
		return len(items)
	default:
		return 1
	}
}

func (p tradesPage) maxID() int64 {
	raw := strings.Trim(strings.TrimSpace(string(p.MaxTradeID.Text)), `"`)
	id, _ := strconv.ParseInt(raw, 10, 64)
	return id
}

func (s *session) trades(ctx context.Context, from string) error {
	documents, added := 0, 0
	var after int64
	for page := 0; page < maxPages; page++ {
		// Times in the trading system's own zone: without the flag they
		// are converted to "the client's zone", which the answer does
		// not name.
		request := map[string]any{"sort": 0, "isServerTime": true}
		if from != "" {
			request["beginDate"] = from
		}
		if after != 0 {
			request["tradeId"] = after
		}
		body, err := s.call(ctx, cmdTrades, request)
		if err != nil {
			return err
		}
		var parsed tradesPage
		if err := json.Unmarshal(body, &parsed); err != nil {
			return source.Errorf(source.ClassBadResponse, "Freedom24 %s: unexpected answer", cmdTrades)
		}
		next := parsed.maxID()
		// An answer without the documented trades section is kept once,
		// as it is: it shows what the broker really sends.
		unrecognised := len(parsed.Trades.Trade) == 0
		if unrecognised && page == 0 {
			isNew, err := s.add(ctx, "trades", body, map[string]string{"shape": "unrecognised"}, nil, nil)
			if err != nil {
				return err
			}
			logging.From(ctx).Warn("trade history answer has no trades section; stored as it is")
			documents, added = 1, count(isNew)
			break
		}
		if parsed.trades() == 0 || (page > 0 && next <= after) {
			break
		}
		isNew, err := s.add(ctx, "trades", body, map[string]string{"after_trade_id": strconv.FormatInt(after, 10), metaServerTime: "1"}, nil, nil)
		if err != nil {
			return err
		}
		documents, added = documents+1, added+count(isNew)
		if next == 0 {
			break
		}
		after = next
	}
	logFetched(ctx, "trades", documents, added)
	return nil
}

func (s *session) cashFlows(ctx context.Context, from string) error {
	documents, added := 0, 0
	for skip := 0; skip < maxPages*cashPage; skip += cashPage {
		request := map[string]any{
			"page":          map[string]int{"take": cashPage, "skip": skip},
			"sort":          map[string]string{"field": "datetime", "dir": "ASC"},
			"includeTrades": false,
			"hide_limits":   true,
		}
		if from != "" {
			request["filters"] = []map[string]string{{"field": "date", "operator": "eqormore", "value": from}}
		}
		body, err := s.call(ctx, cmdCashFlows, request)
		if err != nil {
			return err
		}
		var parsed struct {
			Total    *int              `json:"total"`
			Cashflow []json.RawMessage `json:"cashflow"`
		}
		var fields map[string]json.RawMessage
		_ = json.Unmarshal(body, &fields)
		if err := json.Unmarshal(body, &parsed); err != nil {
			return source.Errorf(source.ClassBadResponse, "Freedom24 %s: unexpected answer", cmdCashFlows)
		}
		if _, has := fields["cashflow"]; !has && skip == 0 {
			// Not the documented shape: keep it once, as it is.
			isNew, err := s.add(ctx, "cashflows", body, map[string]string{"shape": "unrecognised"}, nil, nil)
			if err != nil {
				return err
			}
			logging.From(ctx).Warn("cash flow answer has no cashflow list; stored as it is")
			documents, added = 1, count(isNew)
			break
		}
		if len(parsed.Cashflow) > 0 {
			isNew, err := s.add(ctx, "cashflows", body, map[string]string{"skip": strconv.Itoa(skip)}, nil, nil)
			if err != nil {
				return err
			}
			documents, added = documents+1, added+count(isNew)
		}
		// Without a total, a full page means there may be more.
		more := len(parsed.Cashflow) == cashPage
		if parsed.Total != nil {
			more = skip+cashPage < *parsed.Total
		}
		if len(parsed.Cashflow) == 0 || !more {
			break
		}
	}
	logFetched(ctx, "cashflows", documents, added)
	return nil
}

// report fetches the broker report of the previous calendar month once. It
// carries corporate actions and the account's net assets at month end.
func (s *session) report(ctx context.Context) error {
	today := now().UTC()
	firstOfThisMonth := time.Date(today.Year(), today.Month(), 1, 0, 0, 0, 0, time.UTC)
	from, to := firstOfThisMonth.AddDate(0, -1, 0), firstOfThisMonth.AddDate(0, 0, -1)
	stored, err := s.store.Has(ctx, "broker_report", from, to)
	if err != nil {
		return err
	}
	if stored {
		return nil
	}
	body, err := s.call(ctx, cmdReport, map[string]string{
		"date_start": from.Format(time.DateOnly), "date_end": to.Format(time.DateOnly),
		"time_period": "23:59:59", "format": "json",
	})
	if err != nil {
		// The report is extra: an account that cannot have one (the office
		// does not publish it, the account is younger than the month) must
		// not fail the positions and movements that were just stored.
		if source.ClassOf(err) == source.ClassBadResponse {
			logging.From(ctx).Warn("broker report not available, continuing without it", "err", err)
			return nil
		}
		return err
	}
	isNew, err := s.add(ctx, "broker_report", body, nil, &from, &to)
	if err != nil {
		return err
	}
	logFetched(ctx, "broker_report", 1, count(isNew))
	return nil
}
