package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/johnbuluba/stonksnitch/internal/engine"
	"github.com/johnbuluba/stonksnitch/internal/logging"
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

type fixture struct {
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
		eng: &fakeEngine{statuses: statuses, synced: make(chan string, 8)},
		raw: &fakeRaw{},
		log: &bytes.Buffer{},
		now: time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC),
	}
	reg := prometheus.NewRegistry()
	f.metrics = NewMetrics(reg, "test")
	logger := slog.New(slog.NewTextHandler(f.log, &slog.HandlerOptions{Level: slog.LevelDebug}))
	f.handler = New(Deps{
		Engine: f.eng, Raw: f.raw, ReadToken: read, AdminToken: admin, Version: "test",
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
	rec := f.do("GET", "/", "")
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
