package server

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/johnbuluba/stonksnitch/internal/source"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/johnbuluba/stonksnitch/internal/engine"
	"github.com/johnbuluba/stonksnitch/internal/logging"
	"github.com/johnbuluba/stonksnitch/internal/sink"
	"github.com/johnbuluba/stonksnitch/internal/store"
)

const (
	readToken  = "read-token-value"
	adminToken = "admin-token-value"
)

type fakeEngine struct {
	mu       sync.Mutex
	statuses []engine.Status
	err      error
	panics   bool
	synced   chan string
	// What Import was given.
	imported   map[string]bool
	importedAs string
}

func (f *fakeEngine) Statuses(context.Context) ([]engine.Status, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.panics {
		panic("boom")
	}
	return f.statuses, f.err
}

func (f *fakeEngine) SyncInBackground(_ context.Context, name string) { f.synced <- name }

// Import accepts files that begin with "statement" for the connection
// etoro; ibkr reads no files.
func (f *fakeEngine) Import(_ context.Context, name, filename string, content []byte) (int64, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch {
	case name == "ibkr":
		return 0, false, engine.ErrNoImport
	case name != "etoro":
		return 0, false, engine.ErrUnknownConnection
	case !strings.HasPrefix(string(content), "statement"):
		return 0, false, source.Classify(source.ClassBadResponse, errors.New("not an eToro account statement: no sheet"))
	}
	isNew := !f.imported[string(content)]
	if f.imported == nil {
		f.imported = map[string]bool{}
	}
	f.imported[string(content)], f.importedAs = true, filename
	return 42, isNew, nil
}

type fakeRaw struct {
	pingErr error
	docs    []store.RawDocument
}

func (f *fakeRaw) Ping(context.Context) error { return f.pingErr }
func (f *fakeRaw) ListRaw(_ context.Context, connection, endpoint string, limit int) ([]store.RawDocument, error) {
	var out []store.RawDocument
	for _, d := range f.docs {
		if (connection == "" || d.Connection == connection) && (endpoint == "" || d.Endpoint == endpoint) && len(out) < limit {
			d.Content = nil
			out = append(out, d)
		}
	}
	return out, nil
}
func (f *fakeRaw) GetRaw(_ context.Context, id int64) (*store.RawDocument, error) {
	for _, d := range f.docs {
		if d.ID == id {
			return &d, nil
		}
	}
	return nil, nil
}
func (f *fakeRaw) RawBytes(_ context.Context, connection string) (int64, error) {
	var n int64
	for _, d := range f.docs {
		if d.Connection == connection {
			n += int64(len(d.Content))
		}
	}
	return n, nil
}

type fakeData struct {
	allocationBy  []string
	moverDays     []int
	rebuilding    bool
	overviewCalls int
	overview      []store.OverviewRow
	cash          []store.CashRow
	stats         map[string]store.NormaliseStat
	filter        store.TransactionFilter
	from, to      time.Time
	base          string
	baseUnrated   bool
	more          bool
}

func (d *fakeData) BaseCurrency(context.Context) (string, error) {
	if d.base == "" {
		return "EUR", nil
	}
	return d.base, nil
}

func (d *fakeData) BaseCurrencyHasRates(context.Context) (bool, error) { return !d.baseUnrated, nil }

func sp(s string) *string { return &s }

func (d *fakeData) Overview(context.Context, *time.Time) ([]store.OverviewRow, error) {
	d.overviewCalls++
	return d.overview, nil
}
func (d *fakeData) Positions(context.Context, *time.Time) ([]store.PositionRow, error) {
	return []store.PositionRow{
		{Connection: "etoro", Account: "trading", Day: "2026-12-17", Symbol: "ACME, Inc", Name: `He said "hi"`, AssetClass: "STOCK", Side: "long", Leverage: 1,
			Quantity: "2.5", Price: "44.2", PriceCurrency: "GBX", Currency: "USD", Equity: "110.5", Exposure: "110.5", Cost: sp("100"), EquityBase: sp("100.45"), ExposureBase: sp("100.45")},
		{Connection: "etoro", Account: "trading", Day: "2026-12-17", Symbol: "COIN", AssetClass: "CRYPTO", Side: "long", Leverage: 1,
			Quantity: "1", Price: "5", Currency: "XYZ", Equity: "5", Exposure: "5"},
	}, nil
}
func (d *fakeData) Cash(context.Context, *time.Time) ([]store.CashRow, error) {
	if d.cash != nil {
		return d.cash, nil
	}
	return []store.CashRow{}, nil
}
func (d *fakeData) ValueHistory(_ context.Context, from, to time.Time) ([]store.ValueRow, error) {
	d.from, d.to = from, to
	return []store.ValueRow{}, nil
}
func (d *fakeData) Transactions(_ context.Context, f store.TransactionFilter) ([]store.TransactionRow, bool, error) {
	d.filter = f
	return []store.TransactionRow{{Time: "2026-12-18T15:00:00Z", Connection: "ibkr", ExternalID: "1", Type: "BUY", Copied: true}}, d.more, nil
}
func (d *fakeData) Holdings(context.Context) ([]store.HoldingRow, error) {
	rows := []store.HoldingRow{{Symbol: "WRLD", Name: "World ETF", AssetClass: "ETF", Brokers: "etoro, freedom24", Positions: 2, Quantity: "25", MatchedBy: "ticker",
		EquityBase: sp("9000.00"), ExposureBase: sp("9000.00"), Share: sp("0.5625")}}
	for i := 0; i < 24; i++ {
		rows = append(rows, store.HoldingRow{Symbol: "S" + strconv.Itoa(i), AssetClass: "STOCK", Brokers: "etoro", EquityBase: sp("10.00"), Share: sp("0.0100")})
	}
	return rows, nil
}
func (d *fakeData) Allocation(_ context.Context, by string) ([]store.AllocationRow, error) {
	d.allocationBy = append(d.allocationBy, by)
	if by == "broker" {
		return []store.AllocationRow{{Bucket: "etoro", ValueBase: sp("16350.33"), Share: sp("0.9135")}}, nil
	}
	return []store.AllocationRow{{Bucket: "STOCK", ValueBase: sp("12000.00"), Share: sp("0.6704")}, {Bucket: "CASH", ValueBase: sp("1057.59"), Share: sp("0.0591")}}, nil
}
func (d *fakeData) Changes(context.Context) ([]store.ChangeRow, error) {
	return []store.ChangeRow{
		{Connection: "etoro", Account: "trading", Day: "2026-12-17", TotalBase: sp("16350.33"), Change1D: sp("-150.33"), Pct1D: sp("-0.0091"), Change7D: sp("350.33")},
		{Connection: "ibkr", Account: "U0000000", Day: "2026-12-16", TotalBase: sp("148.52"), Change1D: sp("0.52")},
		{Connection: "freedom24", Account: "freedom24", Day: "2026-12-17", TotalBase: sp("1400.67")},
	}, nil
}
func (d *fakeData) Movers(_ context.Context, days int) ([]store.MoverRow, error) {
	d.moverDays = append(d.moverDays, days)
	return []store.MoverRow{
		{Symbol: "GAIN", Name: "Gainer Inc", Brokers: "etoro", Positions: 1, Compared: 1, PriceChange: sp("0.1000"), ValueChangeBase: sp("120.00")},
		{Symbol: "FLAT", Brokers: "etoro", Positions: 1, Compared: 1, PriceChange: sp("0.0000"), ValueChangeBase: sp("0.00")},
		{Symbol: "LOSS", Name: "Loser Plc", Brokers: "ibkr", Positions: 1, Compared: 1, PriceChange: sp("-0.0500"), ValueChangeBase: sp("-80.00")},
	}, nil
}
func (d *fakeData) Returns(context.Context) ([]store.ReturnRow, error) {
	return []store.ReturnRow{
		{Since: "2020-03-02", AsOf: "2026-12-17", InvestedBase: sp("15000.00"), WithdrawnBase: sp("1000.00"), ValueBase: sp("16500.00"),
			GainBase: sp("2500.00"), AnnualReturn: sp("0.0712"), Note: "Leaves out ibkr/U0000000."},
		{Connection: "etoro", Account: "trading", Since: "2020-03-02", AsOf: "2026-12-17", InvestedBase: sp("15000.00"),
			WithdrawnBase: sp("1000.00"), ValueBase: sp("16500.00"), GainBase: sp("2500.00"), AnnualReturn: sp("0.0712")},
		{Connection: "ibkr", Account: "U0000000", AsOf: "2026-12-16", ValueBase: sp("148.52"),
			Note: "Its history does not start with money paid in: deposits before it were not read."},
	}, nil
}
func (d *fakeData) Rebuilding(context.Context) (bool, error) { return d.rebuilding, nil }
func (d *fakeData) NormaliseStats(context.Context) (map[string]store.NormaliseStat, error) {
	return d.stats, nil
}

// fakeSinks reports the sinks' statuses.
type fakeSinks struct{ list []sink.Status }

func (f *fakeSinks) Statuses() []sink.Status { return f.list }

type fixture struct {
	sinks   *fakeSinks
	data    *fakeData
	eng     *fakeEngine
	raw     *fakeRaw
	metrics *Metrics
	handler http.Handler
	log     *bytes.Buffer
	now     time.Time
}

func boolp(b bool) *bool { return &b }

func timep(t time.Time) *time.Time { return &t }

func newFixture(t *testing.T, read, admin string, statuses ...engine.Status) *fixture {
	t.Helper()
	f := &fixture{
		eng:   &fakeEngine{statuses: statuses, synced: make(chan string, 8)},
		raw:   &fakeRaw{},
		sinks: &fakeSinks{},
		log:   &bytes.Buffer{},
		now:   time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC),
	}
	reg := prometheus.NewRegistry()
	f.metrics = NewMetrics(reg, "test")
	logger := slog.New(slog.NewTextHandler(f.log, &slog.HandlerOptions{Level: slog.LevelDebug}))
	f.data = &fakeData{}
	f.handler = New(Deps{
		Engine: f.eng, Raw: f.raw, Data: f.data, Sinks: f.sinks, ReadToken: read, AdminToken: admin, Version: "test",
		Registry: reg, Metrics: f.metrics, Log: logger,
		Background: logging.Into(context.Background(), logger),
		Now:        func() time.Time { return f.now },
	})
	return f
}

func (f *fixture) do(method, target, token string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, nil)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	f.handler.ServeHTTP(rec, req)
	return rec
}

func okStatus(name string) engine.Status {
	started := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	ended := started.Add(time.Second)
	return engine.Status{
		Name: name, Kind: "ibkr", KindName: "Interactive Brokers", RawCount: 3,
		LastRun: &store.Run{ID: 1, Connection: name, StartedAt: started, EndedAt: &ended, OK: boolp(true), DocumentsNew: 3, DocumentsSeen: 3},
		LastOK:  &started, NextDue: timep(started.Add(6 * time.Hour)),
	}
}

func failedStatus(name, class, msg string) engine.Status {
	st := okStatus(name)
	st.LastRun.OK, st.LastRun.ErrorClass, st.LastRun.Error = boolp(false), class, msg
	st.ErrorClass, st.ConsecutiveFailures = class, 2
	return st
}

func TestHealthAndReady(t *testing.T) {
	f := newFixture(t, readToken, adminToken)
	if rec := f.do("GET", "/healthz", ""); rec.Code != 200 {
		t.Errorf("/healthz %d", rec.Code)
	}
	if rec := f.do("GET", "/readyz", ""); rec.Code != 200 {
		t.Errorf("/readyz %d", rec.Code)
	}
	f.raw.pingErr = errors.New("down")
	if rec := f.do("GET", "/readyz", ""); rec.Code != 503 {
		t.Errorf("/readyz with the database down: %d", rec.Code)
	}
	if rec := f.do("GET", "/healthz", ""); rec.Code != 200 {
		t.Errorf("/healthz with the database down: %d", rec.Code)
	}
}

func TestAuthMatrix(t *testing.T) {
	f := newFixture(t, readToken, adminToken, okStatus("x"))
	f.raw.docs = []store.RawDocument{{ID: 1, Connection: "x", Endpoint: "flex", ContentType: "application/xml", Content: []byte("<a/>")}}
	routes := []struct {
		method, target string
		readOK         bool
		okCode         int
	}{
		{"GET", "/api/v1/connections", true, 200},
		{"GET", "/api/v1/health", true, 200},
		{"POST", "/api/v1/sync?connection=x", false, 202},
		{"GET", "/api/v1/raw", false, 200},
		{"GET", "/api/v1/raw/1", false, 200},
	}
	for _, r := range routes {
		cases := map[string]int{"": 401, "wrong-token": 401, readToken: 401, adminToken: r.okCode}
		if r.readOK {
			cases[readToken] = r.okCode
		}
		for token, want := range cases {
			rec := f.do(r.method, r.target, token)
			if rec.Code != want {
				t.Errorf("%s %s with token %q: %d, want %d", r.method, r.target, token, rec.Code, want)
			}
			if want == 401 && rec.Header().Get("WWW-Authenticate") != "Bearer" {
				t.Errorf("%s %s: no WWW-Authenticate on 401", r.method, r.target)
			}
		}
	}
}

func TestAPIClosedWithoutTokens(t *testing.T) {
	f := newFixture(t, "", "", okStatus("x"))
	for _, target := range []string{"/api/v1/connections", "/api/v1/health", "/api/v1/raw", "/api/v1/raw/1"} {
		for _, header := range []string{"", "Bearer ", "Bearer", "bearer  "} {
			req := httptest.NewRequest("GET", target, nil)
			if header != "" {
				req.Header.Set("Authorization", header)
			}
			rec := httptest.NewRecorder()
			f.handler.ServeHTTP(rec, req)
			if rec.Code != 401 {
				t.Errorf("GET %s with Authorization %q: %d", target, header, rec.Code)
			}
		}
	}
	if rec := f.do("POST", "/api/v1/sync", ""); rec.Code != 401 {
		t.Errorf("POST sync: %d", rec.Code)
	}
}

func TestConnectionsJSON(t *testing.T) {
	st := failedStatus("x", "auth", "token expired")
	st.KeyExpiresOn = timep(time.Date(2027, 1, 31, 0, 0, 0, 0, time.UTC))
	f := newFixture(t, readToken, adminToken, st)
	rec := f.do("GET", "/api/v1/connections", readToken)
	var got []map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || len(got) != 1 {
		t.Fatalf("body %s: %v", rec.Body.String(), err)
	}
	c := got[0]
	for key, want := range map[string]any{
		"name": "x", "kind": "ibkr", "kind_name": "Interactive Brokers", "state": "key problem",
		"error_class": "auth", "error": "token expired", "consecutive_failures": float64(2),
		"raw_documents": float64(3), "key_expires_on": "2027-01-31", "running": false,
		"last_success": "2026-12-17T10:00:00Z",
	} {
		if c[key] != want {
			t.Errorf("%s = %v, want %v", key, c[key], want)
		}
	}
}

func TestSyncTrigger(t *testing.T) {
	pending := engine.Status{Name: "pending", Kind: "etoro", Problem: "secret api_key: environment variable X is not set"}
	running := okStatus("busy")
	running.Running = true
	f := newFixture(t, readToken, adminToken, okStatus("x"), pending, running)

	rec := f.do("POST", "/api/v1/sync?connection=x", adminToken)
	if rec.Code != 202 || !strings.Contains(rec.Body.String(), `"started":["x"]`) {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
	select {
	case name := <-f.eng.synced:
		if name != "x" {
			t.Errorf("synced %s", name)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("engine was not asked to sync")
	}
	if rec := f.do("POST", "/api/v1/sync?connection=nope", adminToken); rec.Code != 404 {
		t.Errorf("unknown connection: %d", rec.Code)
	}
	if rec := f.do("POST", "/api/v1/sync?connection=busy", adminToken); rec.Code != 409 {
		t.Errorf("running connection: %d", rec.Code)
	}
	if rec := f.do("POST", "/api/v1/sync?connection=pending", adminToken); rec.Code != 409 {
		t.Errorf("unconfigured connection: %d", rec.Code)
	}
	// Without a name: every usable connection that is not running.
	rec = f.do("POST", "/api/v1/sync", adminToken)
	if rec.Code != 202 || !strings.Contains(rec.Body.String(), `"started":["x"]`) {
		t.Errorf("all: %d %s", rec.Code, rec.Body.String())
	}
	<-f.eng.synced
	if rec := f.do("GET", "/api/v1/sync", adminToken); rec.Code != 405 {
		t.Errorf("GET sync: %d", rec.Code)
	}
}

func TestRawListHasNoContent(t *testing.T) {
	f := newFixture(t, readToken, adminToken)
	fetched := time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)
	f.raw.docs = []store.RawDocument{
		{ID: 2, Connection: "x", Endpoint: "flex", ContentType: "application/xml", Content: []byte("<secret-content/>"), SHA256: []byte{0xab, 0xcd}, FetchedAt: fetched},
		{ID: 1, Connection: "y", Endpoint: "positions", ContentType: "application/json", Content: []byte(`{}`), FetchedAt: fetched},
	}
	rec := f.do("GET", "/api/v1/raw?connection=x", adminToken)
	if rec.Code != 200 || strings.Contains(rec.Body.String(), "secret-content") {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
	var got []map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || len(got) != 1 {
		t.Fatalf("body %s", rec.Body.String())
	}
	if got[0]["id"] != float64(2) || got[0]["endpoint"] != "flex" || got[0]["sha256"] != "abcd" || got[0]["fetched_at"] != "2026-12-17T09:00:00Z" {
		t.Errorf("entry %v", got[0])
	}
	if rec := f.do("GET", "/api/v1/raw?limit=abc", adminToken); rec.Code != 400 {
		t.Errorf("bad limit: %d", rec.Code)
	}
	if rec := f.do("GET", "/api/v1/raw?limit=100000", adminToken); rec.Code != 200 {
		t.Errorf("large limit: %d", rec.Code)
	}
}

func TestRawGetReturnsBytes(t *testing.T) {
	f := newFixture(t, readToken, adminToken)
	content := []byte{'<', 'a', 0x00, '>'}
	f.raw.docs = []store.RawDocument{{ID: 7, Connection: "x", Endpoint: "flex", ContentType: "application/xml", Content: content}}
	rec := f.do("GET", "/api/v1/raw/7", adminToken)
	body, _ := io.ReadAll(rec.Body)
	if rec.Code != 200 || !bytes.Equal(body, content) || rec.Header().Get("Content-Type") != "application/xml" {
		t.Errorf("%d %q %s", rec.Code, body, rec.Header().Get("Content-Type"))
	}
	if rec.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Error("no nosniff header on stored content")
	}
	if rec := f.do("GET", "/api/v1/raw/8", adminToken); rec.Code != 404 {
		t.Errorf("missing id: %d", rec.Code)
	}
	if rec := f.do("GET", "/api/v1/raw/abc", adminToken); rec.Code != 400 {
		t.Errorf("non-numeric id: %d", rec.Code)
	}
}

func TestStatusPageEscapes(t *testing.T) {
	f := newFixture(t, readToken, adminToken, failedStatus("x", "internal", "<script>alert(1)</script>"))
	rec := getWithCookie(f, "/", cookieFor(readToken))
	if rec.Code != 200 || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/html") {
		t.Fatalf("%d %s", rec.Code, rec.Header().Get("Content-Type"))
	}
	body := rec.Body.String()
	if strings.Contains(body, "<script>alert(1)</script>") || !strings.Contains(body, "&lt;script&gt;") {
		t.Errorf("error text not escaped: %s", body)
	}
	if strings.Contains(body, "<script") {
		t.Error("the page contains a script tag")
	}
}

func TestStatusPageShowsProblem(t *testing.T) {
	pending := engine.Status{Name: "pending", Kind: "etoro", KindName: "eToro", Problem: "secret api_key: environment variable X is not set"}
	f := newFixture(t, readToken, adminToken, pending)
	body := f.do("GET", "/", "").Body.String()
	if !strings.Contains(body, "not configured") || !strings.Contains(body, "environment variable X is not set") {
		t.Errorf("page: %s", body)
	}
}

func TestStatusPageWording(t *testing.T) {
	expiring := okStatus("expiring")
	expiring.KeyExpiresOn = timep(time.Date(2026, 12, 22, 0, 0, 0, 0, time.UTC))
	expired := okStatus("expired")
	expired.KeyExpiresOn = timep(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC))
	running := okStatus("busy")
	running.Running = true
	f := newFixture(t, readToken, adminToken,
		failedStatus("a", "auth", "token expired"),
		failedStatus("b", "unavailable", "connection refused"),
		failedStatus("c", "rate_limited", "slow down"),
		failedStatus("d", "bad_response", "html"),
		failedStatus("e", "config", "unknown query id"),
		expiring, expired, running)
	body := f.do("GET", "/", "").Body.String()
	for _, want := range []string{"key problem", "broker unavailable", "unexpected answer", "settings problem",
		"in 5 days", "expired", "running", "2 runs", "Interactive Brokers", "test"} {
		if !strings.Contains(body, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	if rec := f.do("GET", "/nope", ""); rec.Code != 404 {
		t.Errorf("unknown path: %d", rec.Code)
	}
}

func TestHealthEndpoint(t *testing.T) {
	get := func(f *fixture) (string, []any) {
		rec := f.do("GET", "/api/v1/health", readToken)
		var got struct {
			Status   string `json:"status"`
			Problems []any  `json:"problems"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatalf("body %s", rec.Body.String())
		}
		return got.Status, got.Problems
	}
	if status, problems := get(newFixture(t, readToken, adminToken, okStatus("x"))); status != "ok" || len(problems) != 0 {
		t.Errorf("all ok: %s %v", status, problems)
	}
	status, problems := get(newFixture(t, readToken, adminToken, okStatus("x"), failedStatus("y", "auth", "token expired")))
	if status != "degraded" || len(problems) != 1 {
		t.Fatalf("auth failure: %s %v", status, problems)
	}
	p := problems[0].(map[string]any)
	if p["connection"] != "y" || p["class"] != "auth" || p["message"] != "token expired" {
		t.Errorf("problem %v", p)
	}
	expiring := okStatus("x")
	expiring.KeyExpiresOn = timep(time.Date(2026, 12, 27, 0, 0, 0, 0, time.UTC)) // in 10 days
	if status, problems := get(newFixture(t, readToken, adminToken, expiring)); status != "degraded" || len(problems) != 1 {
		t.Errorf("expiring key: %s %v", status, problems)
	}
	far := okStatus("x")
	far.KeyExpiresOn = timep(time.Date(2027, 6, 1, 0, 0, 0, 0, time.UTC))
	if status, _ := get(newFixture(t, readToken, adminToken, far)); status != "ok" {
		t.Errorf("far expiry: %s", status)
	}
	pending := engine.Status{Name: "pending", Kind: "etoro", Problem: "not set"}
	if status, _ := get(newFixture(t, readToken, adminToken, pending)); status != "degraded" {
		t.Errorf("unconfigured: %s", status)
	}
}

func metricsBody(f *fixture) string { return f.do("GET", "/metrics", "").Body.String() }

func TestMetricsAfterRun(t *testing.T) {
	f := newFixture(t, readToken, adminToken, okStatus("x"))
	f.metrics.Hooks().RunFinished("x", "ibkr", true, "", 1500*time.Millisecond, 3)
	f.metrics.Hooks().Tick(f.now)
	body := metricsBody(f)
	for _, want := range []string{
		`stonksnitch_sync_last_run_ok{connection="x"} 1`,
		`stonksnitch_sync_runs_total{connection="x",result="ok"} 1`,
		`stonksnitch_raw_documents_new_total{connection="x"} 3`,
		`stonksnitch_sync_duration_seconds_count{connection="x"} 1`,
		`stonksnitch_raw_documents{connection="x"} 3`,
		`stonksnitch_sync_consecutive_failures{connection="x"} 0`,
		`stonksnitch_sync_running{connection="x"} 0`,
		`stonksnitch_connection_configured{connection="x",kind="ibkr"} 1`,
		`stonksnitch_build_info{version="test"} 1`,
		`stonksnitch_sync_last_success_timestamp_seconds{connection="x"} 1.7975016e+09`,
		`stonksnitch_scheduler_last_tick_timestamp_seconds 1.7975088e+09`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("metrics lack %s", want)
		}
	}
}

func TestMetricsFailureClass(t *testing.T) {
	f := newFixture(t, readToken, adminToken, failedStatus("x", "auth", "token expired"))
	f.metrics.Hooks().RunFinished("x", "ibkr", false, "auth", time.Second, 0)
	body := metricsBody(f)
	for _, want := range []string{
		`stonksnitch_sync_failing{class="auth",connection="x"} 1`,
		`stonksnitch_sync_last_run_ok{connection="x"} 0`,
		`stonksnitch_sync_consecutive_failures{connection="x"} 2`,
		`stonksnitch_sync_runs_total{connection="x",result="auth"} 1`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("metrics lack %s", want)
		}
	}
	f.eng.mu.Lock()
	f.eng.statuses = []engine.Status{okStatus("x")}
	f.eng.mu.Unlock()
	if body := metricsBody(f); strings.Contains(body, "stonksnitch_sync_failing{") {
		t.Error("failing series still present after recovery")
	}
}

func TestMetricsKeyExpiryAndConfigured(t *testing.T) {
	st := okStatus("x")
	st.KeyExpiresOn = timep(time.Date(2027, 1, 31, 0, 0, 0, 0, time.UTC))
	pending := engine.Status{Name: "pending", Kind: "etoro", Problem: "not set"}
	f := newFixture(t, readToken, adminToken, st, pending)
	body := metricsBody(f)
	for _, want := range []string{
		`stonksnitch_connection_key_expiry_timestamp_seconds{connection="x"} 1.8013536e+09`,
		`stonksnitch_connection_configured{connection="pending",kind="etoro"} 0`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("metrics lack %s", want)
		}
	}
	if strings.Contains(body, `key_expiry_timestamp_seconds{connection="pending"}`) {
		t.Error("expiry series for a connection without key_expires_on")
	}
	if strings.Contains(body, `stonksnitch_sync_last_success_timestamp_seconds{connection="pending"}`) {
		t.Error("last-success series for a connection that never synced")
	}
}

func TestMetricsBrokerRequests(t *testing.T) {
	f := newFixture(t, readToken, adminToken)
	f.metrics.BrokerRequest("etoro", "GET", 429, 100*time.Millisecond)
	f.metrics.BrokerRequest("etoro", "GET", 0, 100*time.Millisecond)
	f.metrics.BrokerRetry("etoro", "429")
	body := metricsBody(f)
	for _, want := range []string{
		`stonksnitch_broker_requests_total{kind="etoro",method="GET",status="429"} 1`,
		`stonksnitch_broker_requests_total{kind="etoro",method="GET",status="error"} 1`,
		`stonksnitch_broker_retries_total{kind="etoro",reason="429"} 1`,
		`stonksnitch_broker_request_duration_seconds_count{kind="etoro"} 2`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("metrics lack %s", want)
		}
	}
}

func TestMetricsNoHighCardinalityLabels(t *testing.T) {
	st := failedStatus("x", "auth", "boom")
	st.KeyExpiresOn = timep(time.Date(2027, 1, 31, 0, 0, 0, 0, time.UTC))
	f := newFixture(t, readToken, adminToken, st)
	f.metrics.Hooks().RunFinished("x", "ibkr", false, "auth", time.Second, 1)
	f.metrics.BrokerRequest("ibkr", "GET", 200, time.Millisecond)
	f.metrics.BrokerRetry("ibkr", "5xx")
	f.do("GET", "/api/v1/raw/12345?x=1", adminToken)
	f.do("GET", "/some/unknown/path", "")
	body := metricsBody(f)
	allowed := map[string]bool{"connection": true, "kind": true, "class": true, "result": true, "method": true,
		"status": true, "reason": true, "route": true, "version": true, "le": true}
	label := regexp.MustCompile(`([a-zA-Z_]+)="`)
	seen := 0
	for _, line := range strings.Split(body, "\n") {
		if !strings.HasPrefix(line, "stonksnitch_") {
			continue
		}
		seen++
		for _, m := range label.FindAllStringSubmatch(line, -1) {
			if !allowed[m[1]] {
				t.Errorf("label %s in %s", m[1], line)
			}
		}
		if strings.Contains(line, "12345") || strings.Contains(line, "unknown/path") {
			t.Errorf("raw path in a label: %s", line)
		}
	}
	if seen < 15 {
		t.Errorf("only %d stonksnitch_ series", seen)
	}
	if !strings.Contains(body, `stonksnitch_http_requests_total{route="GET /api/v1/raw/{id}",status="404"} 1`) {
		t.Error("no http request counter by route pattern")
	}
	if !strings.Contains(body, `stonksnitch_http_requests_total{route="other",status="404"} 1`) {
		t.Error("unmatched paths are not counted as route other")
	}
}

func TestAccessLog(t *testing.T) {
	f := newFixture(t, readToken, adminToken, okStatus("x"))
	rec := f.do("GET", "/api/v1/connections?x=supersecret", "wrong-token-value")
	out := f.log.String()
	if strings.Contains(out, "supersecret") || strings.Contains(out, "wrong-token-value") {
		t.Errorf("query or token logged: %s", out)
	}
	id := rec.Header().Get("X-Request-Id")
	if id == "" {
		t.Fatal("no X-Request-Id")
	}
	for _, want := range []string{"level=WARN", "status=401", "path=/api/v1/connections", "request_id=" + id, "method=GET", "auth=refused"} {
		if !strings.Contains(out, want) {
			t.Errorf("access log lacks %s: %s", want, out)
		}
	}
	f.log.Reset()
	f.do("GET", "/api/v1/connections", readToken)
	if out := f.log.String(); !strings.Contains(out, "level=INFO") || !strings.Contains(out, "status=200") {
		t.Errorf("no info access line: %s", out)
	}
	f.log.Reset()
	f.do("GET", "/healthz", "")
	f.do("GET", "/metrics", "")
	if out := f.log.String(); strings.Contains(out, "level=INFO") || !strings.Contains(out, "level=DEBUG") {
		t.Errorf("probe requests not at debug: %s", out)
	}
}

func TestPanicRecovered(t *testing.T) {
	f := newFixture(t, readToken, adminToken)
	f.eng.panics = true
	rec := f.do("GET", "/api/v1/connections", readToken)
	if rec.Code != 500 {
		t.Errorf("status %d", rec.Code)
	}
	if out := f.log.String(); !strings.Contains(out, "level=ERROR") || !strings.Contains(out, "panic") {
		t.Errorf("panic not logged: %s", out)
	}
}

func TestStatusesErrorIs500(t *testing.T) {
	f := newFixture(t, readToken, adminToken)
	f.eng.err = errors.New("database is down")
	if rec := f.do("GET", "/api/v1/connections", readToken); rec.Code != 500 || strings.Contains(rec.Body.String(), "database is down") {
		t.Errorf("%d %s", rec.Code, rec.Body.String())
	}
	if rec := f.do("GET", "/", ""); rec.Code != 500 {
		t.Errorf("page: %d", rec.Code)
	}
}

func TestOpenRunIsShownAsFailed(t *testing.T) {
	st := okStatus("x")
	st.LastRun.OK, st.LastRun.EndedAt = nil, nil
	st.ErrorClass = "internal"
	f := newFixture(t, readToken, adminToken, st)
	body := f.do("GET", "/", "").Body.String()
	if !strings.Contains(body, "failed") || !strings.Contains(body, "did not finish") {
		t.Errorf("page does not say the sync did not finish")
	}
	if !strings.Contains(metricsBody(f), `stonksnitch_sync_failing{class="internal",connection="x"} 1`) {
		t.Error("no failing series for an unfinished run")
	}
}

func TestBearerPrefixIsRequired(t *testing.T) {
	f := newFixture(t, readToken, adminToken, okStatus("x"))
	req := httptest.NewRequest("GET", "/api/v1/connections", nil)
	req.Header.Set("Authorization", adminToken)
	rec := httptest.NewRecorder()
	f.handler.ServeHTTP(rec, req)
	if rec.Code != 401 {
		t.Errorf("token without the Bearer prefix: %d", rec.Code)
	}
}

func TestMoneyEndpointsNeedAToken(t *testing.T) {
	f := newFixture(t, readToken, adminToken)
	for _, path := range []string{"/api/v1/overview", "/api/v1/positions", "/api/v1/cash", "/api/v1/value-history", "/api/v1/transactions"} {
		if rec := f.do("GET", path, ""); rec.Code != 401 {
			t.Errorf("%s without a token: %d", path, rec.Code)
		}
		if rec := f.do("GET", path, readToken); rec.Code != 200 {
			t.Errorf("%s with the read token: %d", path, rec.Code)
		}
		if rec := f.do("GET", path+"?format=xml", readToken); rec.Code != 400 {
			t.Errorf("%s with an unknown format: %d", path, rec.Code)
		}
	}
	if rec := f.do("GET", "/api/v1/positions?date=yesterday", readToken); rec.Code != 400 {
		t.Errorf("bad date: %d", rec.Code)
	}
}

func TestCSVSaysWhatTheJSONSays(t *testing.T) {
	f := newFixture(t, readToken, adminToken)
	var rows []map[string]any
	if err := json.Unmarshal(f.do("GET", "/api/v1/positions", readToken).Body.Bytes(), &rows); err != nil || len(rows) != 2 {
		t.Fatalf("json: %v", err)
	}
	if rows[0]["price_currency"] != "GBX" || rows[0]["currency"] != "USD" {
		t.Errorf("a price quoted in pence, valued in dollars: %v", rows[0])
	}
	rec := f.do("GET", "/api/v1/positions?format=csv", readToken)
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/csv") {
		t.Errorf("content type %q", ct)
	}
	records, err := csv.NewReader(rec.Body).ReadAll()
	if err != nil || len(records) != 3 {
		t.Fatalf("csv: %d records, %v", len(records), err)
	}
	header := records[0]
	if header[0] != "connection" || header[1] != "account" || header[2] != "as_of" || len(header) != len(rows[0]) {
		t.Errorf("header %v", header)
	}
	for i, record := range records[1:] {
		for j, name := range header {
			want := ""
			switch v := rows[i][name].(type) {
			case string:
				want = v
			case float64:
				want = strconv.FormatFloat(v, 'f', -1, 64)
			}
			if record[j] != want {
				t.Errorf("row %d column %s: csv %q, json %q", i, name, record[j], want)
			}
		}
	}
	// A value with a comma and quotes survives; a missing euro value is an empty cell, not 0.
	if records[1][3] != "ACME, Inc" || records[1][5] != `He said "hi"` || records[2][len(header)-1] != "" || records[2][len(header)-2] != "" {
		t.Errorf("records %v", records[1:])
	}
	again := f.do("GET", "/api/v1/positions?format=csv", readToken).Body.String()
	if again != f.do("GET", "/api/v1/positions?format=csv", readToken).Body.String() {
		t.Error("csv output is not stable")
	}
	if tx := f.do("GET", "/api/v1/transactions?format=csv", readToken).Body.String(); !strings.Contains(tx, ",true\n") {
		t.Errorf("booleans in csv: %q", tx)
	}
}

func TestQueryParametersReachTheData(t *testing.T) {
	f := newFixture(t, readToken, adminToken)
	f.do("GET", "/api/v1/transactions?connection=ibkr&from=2026-12-01&to=2026-12-10&limit=5", readToken)
	if f.data.filter.Connection != "ibkr" || f.data.filter.Limit != 5 || f.data.filter.From.Format(time.DateOnly) != "2026-12-01" ||
		f.data.filter.To.Format(time.DateOnly) != "2026-12-11" {
		t.Errorf("filter %+v", f.data.filter)
	}
	f.do("GET", "/api/v1/value-history", readToken)
	if f.data.to.Format(time.DateOnly) != "2026-12-17" || f.data.from.Format(time.DateOnly) != "2025-12-17" {
		t.Errorf("default range %s – %s", f.data.from.Format(time.DateOnly), f.data.to.Format(time.DateOnly))
	}
}

func overviewRows() []store.OverviewRow {
	return []store.OverviewRow{
		{Connection: "etoro", Account: "trading", Day: "2026-12-17", Positions: 557, PositionsBase: sp("15610.20"), CashBase: sp("740.13"), TotalBase: sp("16350.33"),
			BrokerTotalBase: sp("16351.15"), DifferenceRatio: sp("-0.000050")},
		{Connection: "freedom24", Account: "freedom24", Day: "2026-12-17", Positions: 7, PositionsBase: sp("1100.00"), CashBase: sp("300.67"), TotalBase: sp("1400.67"), Unpriced: 1},
		{Connection: "ibkr", Account: "U0000000", Day: "2026-12-16", Positions: 2, PositionsBase: sp("131.73"), CashBase: sp("16.79"), TotalBase: sp("148.52"),
			BrokerTotalBase: sp("140.00"), DifferenceRatio: sp("0.060857")},
	}
}

func TestPageShowsMoneyOnlyAfterLogin(t *testing.T) {
	f := newFixture(t, readToken, adminToken, okStatus("etoro"))
	f.data.overview = overviewRows()
	body := f.do("GET", "/", "").Body.String()
	for _, amount := range []string{"16,350.33", "17,899.52", "1,400.67"} {
		if strings.Contains(body, amount) {
			t.Errorf("the page shows %s without a login", amount)
		}
	}
	if !strings.Contains(body, `action="/login"`) {
		t.Error("no login form")
	}

	login := func(token string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("POST", "/login", strings.NewReader("token="+token))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		f.handler.ServeHTTP(rec, req)
		return rec
	}
	if rec := login("wrong"); rec.Code != 303 || len(rec.Result().Cookies()) != 0 || !strings.Contains(rec.Header().Get("Location"), "login=failed") {
		t.Errorf("wrong token: %d %v", rec.Code, rec.Header())
	}
	rec := login(readToken)
	cookies := rec.Result().Cookies()
	if rec.Code != 303 || len(cookies) != 1 || !cookies[0].HttpOnly || cookies[0].SameSite != http.SameSiteStrictMode {
		t.Fatalf("login: %d %+v", rec.Code, cookies)
	}
	req := httptest.NewRequest("GET", "/", nil)
	req.AddCookie(cookies[0])
	page := httptest.NewRecorder()
	f.handler.ServeHTTP(page, req)
	body = page.Body.String()
	// 16350.33 + 1400.67 + 148.52
	for _, want := range []string{"16,350.33", "1,400.67", "17,899.52", "-0.01 %", "6.09 %", "1 holdings are in a currency", `action="/logout"`} {
		if !strings.Contains(body, want) {
			t.Errorf("logged-in page lacks %q", want)
		}
	}
	if page.Header().Get("Cache-Control") != "no-store" {
		t.Error("the page may be cached")
	}
	bad := httptest.NewRequest("GET", "/", nil)
	bad.AddCookie(&http.Cookie{Name: sessionCookie, Value: "forged"})
	forged := httptest.NewRecorder()
	f.handler.ServeHTTP(forged, bad)
	if strings.Contains(forged.Body.String(), "16,350.33") {
		t.Error("a forged cookie shows the money")
	}
}

func TestDataMetricsCarryNoMoney(t *testing.T) {
	f := newFixture(t, readToken, adminToken)
	f.data.overview = overviewRows()
	f.data.stats = map[string]store.NormaliseStat{"etoro": {Errors: 2, Unknown: 3}}
	body := metricsBody(f)
	for _, want := range []string{
		`stonksnitch_normalise_errors{connection="etoro"} 2`,
		`stonksnitch_unknown_rows{connection="etoro"} 3`,
		`stonksnitch_reconciliation_difference_ratio{connection="ibkr"} 0.060857`,
		`stonksnitch_reconciliation_difference_ratio{connection="etoro"} -5e-05`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("metrics lack %s", want)
		}
	}
	for _, amount := range []string{"16350", "1400.67", "148.52"} {
		if strings.Contains(body, amount) {
			t.Errorf("an amount (%s) is in the metrics", amount)
		}
	}
	if strings.Contains(body, `reconciliation_difference_ratio{connection="freedom24"`) {
		t.Error("a ratio for a connection without a broker total")
	}
	// Account numbers identify a person: they are never a label.
	if strings.Contains(body, "U0000000") || strings.Contains(body, `account="`) {
		t.Error("an account id is in the metrics")
	}
}

func TestMoney(t *testing.T) {
	for in, want := range map[string]string{"17545.51": "17,545.51", "999.00": "999.00", "1000": "1,000", "-1234567.8": "-1,234,567.8", "0.00": "0.00"} {
		if got := money(in); got != want {
			t.Errorf("money(%s) = %s, want %s", in, got, want)
		}
	}
}

// cookieFor returns the session cookie a browser gets after logging in.
func cookieFor(token string) *http.Cookie {
	return &http.Cookie{Name: sessionCookie, Value: sessionValue(token)}
}

func getWithCookie(f *fixture, target string, c *http.Cookie) *httptest.ResponseRecorder {
	req := httptest.NewRequest("GET", target, nil)
	if c != nil {
		req.AddCookie(c)
	}
	rec := httptest.NewRecorder()
	f.handler.ServeHTTP(rec, req)
	return rec
}

// The cookie must not be the token: whoever reads the cookie jar must not
// get API access with it.
func TestSessionCookieIsNotTheToken(t *testing.T) {
	f := newFixture(t, readToken, adminToken, okStatus("etoro"))
	f.data.overview = overviewRows()
	req := httptest.NewRequest("POST", "/login", strings.NewReader("token="+readToken))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	f.handler.ServeHTTP(rec, req)
	c := rec.Result().Cookies()[0]
	if c.Value == readToken || strings.Contains(c.Value, readToken) || len(c.Value) < 32 {
		t.Errorf("cookie value %q", c.Value)
	}
	if rec := f.do("GET", "/api/v1/overview", c.Value); rec.Code != 401 {
		t.Errorf("the cookie value works as an API token: %d", rec.Code)
	}
	if !strings.Contains(getWithCookie(f, "/", c).Body.String(), "16,350.33") {
		t.Error("the session does not show the overview")
	}
	// The raw token as a cookie is not a session, and the admin token
	// does not log in to the page: it would sit in a browser for weeks.
	if strings.Contains(getWithCookie(f, "/", &http.Cookie{Name: sessionCookie, Value: readToken}).Body.String(), "16,350.33") {
		t.Error("the raw token works as a session cookie")
	}
	admin := httptest.NewRequest("POST", "/login", strings.NewReader("token="+adminToken))
	admin.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	arec := httptest.NewRecorder()
	f.handler.ServeHTTP(arec, admin)
	if len(arec.Result().Cookies()) != 0 {
		t.Error("the admin token opened a page session")
	}
}

// What a broker wrote in an error is for the owner, not for whoever can
// reach the page.
func TestBrokerErrorTextNeedsALogin(t *testing.T) {
	f := newFixture(t, readToken, adminToken, failedStatus("x", "bad_response", "eToro said: account 12345 of Some Person"))
	out := f.do("GET", "/", "").Body.String()
	if strings.Contains(out, "Some Person") || !strings.Contains(out, "unexpected answer") {
		t.Errorf("logged-out page: has the broker text or lacks the class")
	}
	if in := getWithCookie(f, "/", cookieFor(readToken)).Body.String(); !strings.Contains(in, "Some Person") {
		t.Error("logged-in page lacks the broker text")
	}
}

func TestCSVCellsCannotBecomeFormulas(t *testing.T) {
	for in, want := range map[string]string{"=SUM(A1)": "'=SUM(A1)", "+1+1": "'+1+1", "@cmd": "'@cmd", "-oops": "'-oops",
		"-110.5": "-110.5", "+5": "+5", "ACME": "ACME", "": "", "-": "'-",
		// A tab or carriage return first is also read as the start of a formula.
		"\t=1+1": "'\t=1+1", "\r=1+1": "'\r=1+1"} {
		if got := csvCell(in); got != want {
			t.Errorf("csvCell(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestRebuildingIsSaid(t *testing.T) {
	f := newFixture(t, readToken, adminToken, okStatus("etoro"))
	f.data.overview = overviewRows()
	if h := f.do("GET", "/api/v1/positions", readToken).Header().Get("X-Stonksnitch-Rebuilding"); h != "" {
		t.Errorf("header %q although nothing is being rebuilt", h)
	}
	f.data.rebuilding = true
	if h := f.do("GET", "/api/v1/positions", readToken).Header().Get("X-Stonksnitch-Rebuilding"); h != "true" {
		t.Errorf("header %q during a rebuild", h)
	}
	if !strings.Contains(getWithCookie(f, "/", cookieFor(readToken)).Body.String(), "being rebuilt") {
		t.Error("the page does not say the figures are being rebuilt")
	}
}

func TestScrapesDoNotRunTheOverviewEveryTime(t *testing.T) {
	f := newFixture(t, readToken, adminToken)
	f.data.overview = overviewRows()
	for i := 0; i < 5; i++ {
		metricsBody(f)
	}
	if f.data.overviewCalls != 1 {
		t.Errorf("%d overview queries for 5 scrapes in a row", f.data.overviewCalls)
	}
}

func TestInsightEndpoints(t *testing.T) {
	f := newFixture(t, readToken, adminToken)
	for _, path := range []string{"/api/v1/holdings", "/api/v1/allocation", "/api/v1/allocation?by=broker", "/api/v1/changes", "/api/v1/holdings?format=csv",
		"/api/v1/movers", "/api/v1/movers?days=7", "/api/v1/movers?format=csv", "/api/v1/returns", "/api/v1/returns?format=csv"} {
		if rec := f.do("GET", path, ""); rec.Code != 401 {
			t.Errorf("%s without a token: %d", path, rec.Code)
		}
		if rec := f.do("GET", path, readToken); rec.Code != 200 {
			t.Errorf("%s: %d", path, rec.Code)
		}
	}
	if rec := f.do("GET", "/api/v1/allocation?by=name", readToken); rec.Code != 400 {
		t.Errorf("unknown dimension: %d", rec.Code)
	}
	for _, bad := range []string{"2", "x", "-1"} {
		if rec := f.do("GET", "/api/v1/movers?days="+bad, readToken); rec.Code != 400 {
			t.Errorf("movers over %s days: %d", bad, rec.Code)
		}
	}
	csv := f.do("GET", "/api/v1/returns?format=csv", readToken).Body.String()
	if !strings.HasPrefix(csv, "connection,account,since,as_of,invested_base,withdrawn_base,value_base,gain_base,annual_return,note\n,,2020-03-02,") {
		t.Errorf("returns as CSV:\n%s", csv)
	}
	if got := fmt.Sprint(f.data.moverDays); got != "[1 7 1]" {
		t.Errorf("periods asked for: %s", got)
	}
	if got := strings.Join(f.data.allocationBy, ","); got != "asset_class,broker" {
		t.Errorf("dimensions asked for: %s", got)
	}
}

func TestPageShowsChangesHoldingsAndAllocation(t *testing.T) {
	f := newFixture(t, readToken, adminToken, okStatus("etoro"))
	f.data.overview = overviewRows()
	out := f.do("GET", "/", "").Body.String()
	for _, hidden := range []string{"Largest holdings", "WRLD", "9,000.00", "Where it is", "Moved most", "GAIN", "Since the first deposit", "2,500.00"} {
		if strings.Contains(out, hidden) {
			t.Errorf("the page shows %q without a login", hidden)
		}
	}
	in := getWithCookie(f, "/", cookieFor(readToken)).Body.String()
	// 1 day: -150.33 + 0.52 = -149.81 over the two accounts that have a
	// figure, against 16500.66 + 148.00 before: -0.90 %. 7 days: one account.
	for _, want := range []string{"Largest holdings", "WRLD", "World ETF", "etoro, freedom24", "9,000.00", "56.3 %", `width: 100%`, `width: 2%`,
		"and 5 smaller holdings", "matched by ticker only",
		"Moved most in a day", "GAIN", "Gainer Inc", "&#43;120.00", "&#43;10.00 %", "LOSS", "−80.00", "−5.00 %", "Where it is", "stock", "67.0 %", "cash", "91.4 %",
		"1 day (2 of 3 accounts)", "−149.81", "(−0.90 %)", "7 days (1 of 3 accounts)", "&#43;350.33",
		// Returns: the total first, then each account; one without figures says why.
		"Since the first deposit", "All with figures", "15,000.00", "1,000.00", "16,500.00", "&#43;2,500.00", "&#43;7.12 %",
		"since 2020-03-02", "U0000000", "deposits before it were not read", "Leaves out ibkr/U0000000."} {
		if !strings.Contains(in, want) {
			t.Errorf("logged-in page lacks %q", want)
		}
	}
	if strings.Contains(in, "FLAT") {
		t.Error("a holding that did not move is listed as a mover")
	}
	if strings.Contains(in, "30 days") {
		t.Error("a 30-day change is shown although no account has one")
	}
}

func TestStatementUpload(t *testing.T) {
	f := newFixture(t, readToken, adminToken)
	post := func(target, token, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("POST", target, strings.NewReader(body))
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		rec := httptest.NewRecorder()
		f.handler.ServeHTTP(rec, req)
		return rec
	}
	const path = "/api/v1/connections/etoro/statements"
	if rec := post(path, "", "statement"); rec.Code != 401 {
		t.Errorf("without a token: %d", rec.Code)
	}
	if rec := post(path, readToken, "statement"); rec.Code != 401 {
		t.Errorf("with the read token: %d", rec.Code)
	}
	rec := post(path+"?filename=../../my%20statement.xlsx", adminToken, "statement 2026")
	if rec.Code != 201 || !strings.Contains(rec.Body.String(), `"id":42`) || !strings.Contains(rec.Body.String(), `"new":true`) {
		t.Errorf("upload: %d %s", rec.Code, rec.Body)
	}
	if f.eng.importedAs != "my statement.xlsx" {
		t.Errorf("stored under the name %q", f.eng.importedAs)
	}
	if rec := post(path, adminToken, "statement 2026"); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"new":false`) {
		t.Errorf("the same file again: %d %s", rec.Code, rec.Body)
	}
	for target, want := range map[string]int{
		"/api/v1/connections/nobody/statements": 404,
		"/api/v1/connections/ibkr/statements":   400,
	} {
		if rec := post(target, adminToken, "statement"); rec.Code != want {
			t.Errorf("%s: %d, want %d", target, rec.Code, want)
		}
	}
	if rec := post(path, adminToken, "holiday photos"); rec.Code != 400 || !strings.Contains(rec.Body.String(), "not an eToro account statement") {
		t.Errorf("another file: %d %s", rec.Code, rec.Body)
	}
	if rec := post(path, adminToken, ""); rec.Code != 400 {
		t.Errorf("an empty upload: %d", rec.Code)
	}
	if rec := post(path, adminToken, "statement"+strings.Repeat("x", maxUpload)); rec.Code != 413 {
		t.Errorf("a file over the limit: %d", rec.Code)
	}
}

// cashRows is cash at three brokers in three currencies; one has no rate.
func cashRows() []store.CashRow {
	return []store.CashRow{
		{Connection: "etoro", Account: "trading", Day: "2026-12-17", Currency: "USD", Bucket: "available", Amount: "1000.5", AmountBase: sp("920.46")},
		{Connection: "etoro", Account: "trading", Day: "2026-12-17", Currency: "USD", Bucket: "copy:someone", CopiedFrom: "someone", Amount: "200", AmountBase: sp("184.00")},
		{Connection: "etoro", Account: "money", Day: "2026-12-17", Currency: "EUR", Bucket: "available", Amount: "50", AmountBase: sp("50.00")},
		{Connection: "freedom24", Account: "F1", Day: "2026-12-16", Currency: "USD", Bucket: "available", Amount: "300", AmountBase: sp("276.00")},
		{Connection: "freedom24", Account: "F1", Day: "2026-12-16", Currency: "EUR", Bucket: "available", Amount: "2500", AmountBase: sp("2500.00")},
		{Connection: "freedom24", Account: "F1", Day: "2026-12-16", Currency: "XYZ", Bucket: "available", Amount: "7"},
		{Connection: "ibkr", Account: "U1", Day: "2026-12-16", Currency: "USD", Bucket: "available", Amount: "-20", AmountBase: sp("-18.40")},
	}
}

func TestCashByCurrency(t *testing.T) {
	f := newFixture(t, readToken, adminToken)
	f.data.cash = cashRows()
	rec := f.do("GET", "/api/v1/cash?by=currency", readToken)
	var got []map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || rec.Code != 200 {
		t.Fatalf("%d %v: %s", rec.Code, err, rec.Body)
	}
	// Largest in euro first; what has no rate last.
	want := []map[string]any{
		{"currency": "EUR", "amount": "2550", "amount_base": "2550.00", "brokers": "etoro, freedom24"},
		{"currency": "USD", "amount": "1480.5", "amount_base": "1362.06", "brokers": "etoro, freedom24, ibkr"},
		{"currency": "XYZ", "amount": "7", "amount_base": nil, "brokers": "freedom24"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v", got)
	}
	if csv := f.do("GET", "/api/v1/cash?by=currency&format=csv", readToken).Body.String(); !strings.HasPrefix(csv, "currency,amount,amount_base,brokers\nEUR,2550,2550.00,\"etoro, freedom24\"\n") {
		t.Errorf("csv %q", csv)
	}
	if rec := f.do("GET", "/api/v1/cash?by=colour", readToken); rec.Code != 400 {
		t.Errorf("an unknown split: %d", rec.Code)
	}
	// Without a split: the rows as they are.
	if rec := f.do("GET", "/api/v1/cash", readToken); !strings.Contains(rec.Body.String(), `"bucket":"copy:someone"`) {
		t.Errorf("plain cash: %s", rec.Body)
	}
}

func TestPageShowsCashInItsOwnCurrency(t *testing.T) {
	f := newFixture(t, readToken, adminToken, okStatus("etoro"))
	f.data.overview = overviewRows()
	f.data.cash = cashRows()
	if out := f.do("GET", "/", "").Body.String(); strings.Contains(out, "Cash by currency") || strings.Contains(out, "1,480.50") {
		t.Error("the page shows cash without a login")
	}
	in := getWithCookie(f, "/", cookieFor(readToken)).Body.String()
	for _, want := range []string{"Cash by currency", "USD", "1,480.50", "1,362.06", "etoro 1,200.50", "freedom24 300.00", "ibkr −20.00",
		"EUR", "2,550.00", "XYZ", "7.00", "of which 200.00 in copied portfolios"} {
		if !strings.Contains(in, want) {
			t.Errorf("logged-in page lacks %q", want)
		}
	}
}

func TestPageAndAnswersNameTheBaseCurrency(t *testing.T) {
	f := newFixture(t, readToken, adminToken, okStatus("etoro"))
	f.data.overview = overviewRows()
	f.data.cash = cashRows()
	f.data.base = "USD"
	in := getWithCookie(f, "/", cookieFor(readToken)).Body.String()
	for _, want := range []string{"Total (USD)", "Broker's total (USD)", "In USD"} {
		if !strings.Contains(in, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	if strings.Contains(in, "(EUR)") || strings.Contains(in, "euro") {
		t.Error("the page still speaks of the euro")
	}
	for _, target := range []string{"/api/v1/overview", "/api/v1/cash?by=currency&format=csv"} {
		if got := f.do("GET", target, readToken).Header().Get("X-Stonksnitch-Base-Currency"); got != "USD" {
			t.Errorf("%s says its base currency is %q", target, got)
		}
	}
}

func TestHealthSaysWhenTheBaseCurrencyHasNoRates(t *testing.T) {
	f := newFixture(t, readToken, adminToken, okStatus("etoro"))
	f.data.base, f.data.baseUnrated = "XYZ", true
	body := f.do("GET", "/api/v1/health", readToken).Body.String()
	if !strings.Contains(body, `"degraded"`) || !strings.Contains(body, `"base_currency"`) || !strings.Contains(body, "XYZ") {
		t.Errorf("health %s", body)
	}
	f.data.baseUnrated = false
	if body := f.do("GET", "/api/v1/health", readToken).Body.String(); !strings.Contains(body, `"ok"`) {
		t.Errorf("health %s", body)
	}
}

// A parameter given without a value counts as not given, and of one given
// twice the first counts: what the hand-written handlers did.
func TestEmptyAndRepeatedParameters(t *testing.T) {
	f := newFixture(t, readToken, adminToken, okStatus("etoro"))
	for _, target := range []string{"/api/v1/overview?date=", "/api/v1/transactions?limit=&from=&to=&connection=", "/api/v1/movers?days=&format=",
		"/api/v1/transactions?limit=5&limit=6", "/api/v1/value-history?from=&to="} {
		if rec := f.do("GET", target, readToken); rec.Code != 200 {
			t.Errorf("%s: %d %s", target, rec.Code, rec.Body)
		}
	}
	if f.data.filter.Limit != 5 {
		t.Errorf("of limit=5&limit=6 the first counts, got %d", f.data.filter.Limit)
	}
	if got := f.data.moverDays; len(got) != 1 || got[0] != 1 {
		t.Errorf("days= means one day, got %v", got)
	}
	if rec := f.do("GET", "/api/v1/raw?limit=", adminToken); rec.Code != 200 {
		t.Errorf("raw?limit=: %d", rec.Code)
	}
}

// A list cut off at the limit must say so, in JSON and in CSV alike.
func TestTransactionsSayThereAreMore(t *testing.T) {
	f := newFixture(t, readToken, adminToken)
	for _, target := range []string{"/api/v1/transactions", "/api/v1/transactions?format=csv"} {
		f.data.more = false
		if got := f.do("GET", target, readToken).Header().Get("X-Stonksnitch-More"); got != "" {
			t.Errorf("%s: a complete list says more=%q", target, got)
		}
		f.data.more = true
		if got := f.do("GET", target, readToken).Header().Get("X-Stonksnitch-More"); got != "true" {
			t.Errorf("%s: a cut-off list says more=%q", target, got)
		}
	}
}

// The alerts need to know when the database is away (the gauges keep their
// last values then) and how often each connection syncs.
func TestMetricsSayWhetherTheDatabaseAnswersAndTheIntervals(t *testing.T) {
	st := okStatus("x")
	st.Interval = 6 * time.Hour
	f := newFixture(t, readToken, adminToken, st)
	body := metricsBody(f)
	for _, want := range []string{
		`stonksnitch_database_up 1`,
		`stonksnitch_sync_interval_seconds{connection="x"} 21600`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("metrics lack %s", want)
		}
	}
	f.raw.pingErr = errors.New("connection refused")
	if body := metricsBody(f); !strings.Contains(body, `stonksnitch_database_up 0`) {
		t.Error("metrics do not say the database is away")
	}
}

func sinkStatuses(now time.Time) []sink.Status {
	return []sink.Status{
		{Name: "budget", Kind: "actual", LastRun: now.Add(-time.Hour), LastSuccess: now.Add(-time.Hour), OK: true, Written: 2,
			Note: "Left out: ibkr has no value yet."},
		{Name: "folio", Kind: "ghostfolio", LastRun: now.Add(-time.Minute), LastSuccess: now.Add(-7 * time.Hour), Error: "connection refused"},
		{Name: "broken", Kind: "ghostfolio", Problem: "the secret GHOSTFOLIO_TOKEN is not set"},
		{Name: "fresh", Kind: "actual"},
	}
}

// Sinks were only visible in metrics and logs: the API lists them and the
// health answer names those that need the owner.
func TestSinksAreListedAndTheirProblemsInHealth(t *testing.T) {
	f := newFixture(t, readToken, adminToken, okStatus("x"))
	f.sinks.list = sinkStatuses(f.now)
	rec := f.do("GET", "/api/v1/sinks", readToken)
	var sinks []map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &sinks); err != nil || rec.Code != 200 || len(sinks) != 4 {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
	states := []string{}
	for _, s := range sinks {
		states = append(states, s["state"].(string))
	}
	if strings.Join(states, ",") != "ok,failed,not configured,waiting for the first run" ||
		sinks[1]["error"] != "connection refused" || sinks[0]["note"] != "Left out: ibkr has no value yet." ||
		sinks[0]["written"] != float64(2) || sinks[3]["last_run"] != nil {
		t.Errorf("sinks %v", sinks)
	}
	if rec := f.do("GET", "/api/v1/sinks", ""); rec.Code != 401 {
		t.Errorf("without a token: %d", rec.Code)
	}

	rec = f.do("GET", "/api/v1/health", readToken)
	var health struct {
		Status   string `json:"status"`
		Problems []struct {
			Sink, Class, Message string
		} `json:"problems"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &health); err != nil {
		t.Fatal(err)
	}
	if health.Status != "degraded" || len(health.Problems) != 2 ||
		health.Problems[0].Sink != "folio" || health.Problems[0].Class != "sink_failing" || health.Problems[0].Message != "connection refused" ||
		health.Problems[1].Sink != "broken" || health.Problems[1].Class != "not_configured" {
		t.Errorf("health %+v", health)
	}
}

// The status page shows the sinks too; like a broker's message, a sink's
// error is for a logged-in browser only.
func TestStatusPageShowsTheSinks(t *testing.T) {
	f := newFixture(t, readToken, adminToken, okStatus("x"))
	f.sinks.list = sinkStatuses(f.now)
	body := f.do("GET", "/", "").Body.String()
	for _, want := range []string{"Sinks", "budget", "folio", "failed", "the secret GHOSTFOLIO_TOKEN is not set", "waiting for the first run"} {
		if !strings.Contains(body, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	if strings.Contains(body, "connection refused") {
		t.Error("a sink's error is shown without logging in")
	}
}
