package etoro

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/johnbuluba/stonksnitch/internal/source"
	"github.com/johnbuluba/stonksnitch/internal/source/sourcetest"
)

const (
	apiKey  = "api-key-value-1234"
	userKey = "user-key-value-5678"
)

var fixedNow = time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)

// The paths as the test server sees them; kept apart from the package's
// own constants so that a typo there fails a test.
const (
	pathHistory     = "/api/v1/trading/info/trade/history"
	pathBalanceHist = "/api/v1/balances/trading/history"
)

func TestPaths(t *testing.T) {
	want := map[string]string{
		pathPortfolio:      "/api/v1/trading/info/real/pnl",
		pathTradeHistory:   pathHistory,
		pathBalances:       "/api/v1/balances",
		pathBalanceHistory: pathBalanceHist,
		pathInstruments:    "/api/v2/market-data/instruments",
	}
	for got, w := range want {
		if got != w {
			t.Errorf("path %q, want %q", got, w)
		}
	}
}

type call struct {
	method, path string
	query        map[string]string
	header       http.Header
}

type api struct {
	t     *testing.T
	mu    sync.Mutex
	calls []call
	// answer returns status and body; status 0 means 200, "" means default.
	answer func(c call, n int) (int, string)
}

func (a *api) of(path string) []call {
	a.mu.Lock()
	defer a.mu.Unlock()
	var out []call
	for _, c := range a.calls {
		if c.path == path {
			out = append(out, c)
		}
	}
	return out
}

func (a *api) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	c := call{method: r.Method, path: r.URL.Path, header: r.Header, query: map[string]string{}}
	for k, v := range r.URL.Query() {
		c.query[k] = v[0]
	}
	a.mu.Lock()
	n := 0
	for _, prev := range a.calls {
		if prev.path == c.path {
			n++
		}
	}
	a.calls = append(a.calls, c)
	answer := a.answer
	a.mu.Unlock()
	status, body := 0, ""
	if answer != nil {
		status, body = answer(c, n)
	}
	if body == "" {
		body = map[string]string{
			pathPortfolio:   `{"clientPortfolio":{"credit":100.5,"positions":[],"mirrors":[]}}`,
			pathHistory:     `[]`,
			pathBalances:    `{"gcid":1,"totalBalance":100.5,"balances":[]}`,
			pathBalanceHist: `{"gcid":1,"snapshots":[]}`,
			pathInstruments: `{"results":[],"pagination":{"hasNext":false}}`,
		}[c.path]
	}
	if status == 0 {
		status = http.StatusOK
	}
	w.WriteHeader(status)
	_, _ = w.Write([]byte(body))
}

type env struct {
	api   *api
	store *sourcetest.Store
	conn  source.Connection
}

func setup(t *testing.T) *env {
	t.Helper()
	e := &env{api: &api{t: t}, store: &sourcetest.Store{}}
	srv := httptest.NewServer(e.api)
	t.Cleanup(srv.Close)
	e.conn = source.Connection{
		Name: "etoro-test", Kind: "etoro",
		Settings: map[string]string{"base_url": srv.URL},
		Secrets:  map[string]string{"api_key": apiKey, "user_key": userKey},
	}
	sleeps := &sourcetest.Sleeps{}
	oldNow, oldSleep := now, sleep
	now, sleep = func() time.Time { return fixedNow }, sleeps.Sleep
	t.Cleanup(func() { now, sleep = oldNow, oldSleep })
	return e
}

func (e *env) collect(since time.Time) error {
	src, _ := source.Get("etoro")
	return src.Collect(context.Background(), e.conn, since, e.store)
}

// items returns a JSON array of n trades whose instrument ids start at first.
func items(n, first int, key string) string {
	parts := make([]string, n)
	for i := range parts {
		parts[i] = fmt.Sprintf(`{"positionId":%d,"%s":%d}`, 9000+first+i, key, first+i)
	}
	return "[" + strings.Join(parts, ",") + "]"
}

func TestRegisteredAndSchema(t *testing.T) {
	src, ok := source.Get("etoro")
	if !ok {
		t.Fatal("etoro not registered")
	}
	if src.Name() != "eToro" {
		t.Errorf("name %q", src.Name())
	}
	if err := source.Validate(src, setup(t).conn); err != nil {
		t.Errorf("valid connection rejected: %v", err)
	}
}

func TestCollectOrderAndStoredEndpoints(t *testing.T) {
	e := setup(t)
	if err := e.collect(time.Time{}); err != nil {
		t.Fatal(err)
	}
	var paths []string
	for _, c := range e.api.calls {
		paths = append(paths, c.path)
		if c.method != http.MethodGet {
			t.Errorf("%s %s", c.method, c.path)
		}
	}
	want := []string{pathPortfolio, pathBalances, pathHistory, pathBalanceHist}
	if fmt.Sprint(paths) != fmt.Sprint(want) {
		t.Errorf("calls %v, want %v", paths, want)
	}
	if got := fmt.Sprint(e.store.Endpoints()); got != "[portfolio balances balance_history]" {
		t.Errorf("stored %s", got)
	}
	if q := e.api.of(pathBalances)[0].query; q["expand"] != "equityDetails" {
		t.Errorf("balances query %v", q)
	}
}

func TestHeadersOnEveryRequest(t *testing.T) {
	e := setup(t)
	if err := e.collect(time.Time{}); err != nil {
		t.Fatal(err)
	}
	uuid := regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)
	seen := map[string]bool{}
	for _, c := range e.api.calls {
		if c.header.Get("x-api-key") != apiKey || c.header.Get("x-user-key") != userKey {
			t.Errorf("%s: keys missing", c.path)
		}
		id := c.header.Get("x-request-id")
		if !uuid.MatchString(id) {
			t.Errorf("%s: x-request-id %q is not a UUID v4", c.path, id)
		}
		if seen[id] {
			t.Errorf("x-request-id %s used twice", id)
		}
		seen[id] = true
	}
}

func TestTradeHistoryPaging(t *testing.T) {
	e := setup(t)
	e.api.answer = func(c call, n int) (int, string) {
		if c.path != pathHistory {
			return 0, ""
		}
		return 0, items([]int{500, 500, 12}[n], 1, "instrumentId")
	}
	if err := e.collect(time.Time{}); err != nil {
		t.Fatal(err)
	}
	calls := e.api.of(pathHistory)
	if len(calls) != 3 {
		t.Fatalf("%d history requests, want 3", len(calls))
	}
	for i, c := range calls {
		if c.query["page"] != strconv.Itoa(i+1) || c.query["pageSize"] != "500" {
			t.Errorf("request %d query %v", i, c.query)
		}
	}
	n := 0
	for _, ep := range e.store.Endpoints() {
		if ep == "trade_history" {
			n++
		}
	}
	if n != 3 {
		t.Errorf("%d trade_history documents, want 3", n)
	}
}

func TestFirstRunMinDate(t *testing.T) {
	e := setup(t)
	if err := e.collect(time.Time{}); err != nil {
		t.Fatal(err)
	}
	if got := e.api.of(pathHistory)[0].query["minDate"]; got != "2025-12-18" {
		t.Errorf("minDate %q, want 2025-12-18", got)
	}
	if got := e.api.of(pathBalanceHist)[0].query["fromDate"]; got != "2025-12-18" {
		t.Errorf("fromDate %q, want 2025-12-18", got)
	}
}

func TestIncrementalMinDate(t *testing.T) {
	e := setup(t)
	if err := e.collect(time.Date(2026, 12, 10, 5, 0, 0, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}
	if got := e.api.of(pathHistory)[0].query["minDate"]; got != "2026-12-03" {
		t.Errorf("minDate %q", got)
	}
}

func TestInstrumentIdsFromBothSpellings(t *testing.T) {
	e := setup(t)
	e.api.answer = func(c call, _ int) (int, string) {
		switch c.path {
		case pathPortfolio:
			// 70 ids (1..70) under "instrumentID", nested in positions and mirrors.
			return 0, `{"clientPortfolio":{"positions":` + items(40, 1, "instrumentID") +
				`,"mirrors":[{"mirrorID":5,"positions":` + items(30, 41, "instrumentID") + `}]}}`
		case pathHistory:
			// 70 ids (51..120) under "instrumentId": 20 overlap with the portfolio.
			return 0, items(70, 51, "instrumentId")
		}
		return 0, ""
	}
	if err := e.collect(time.Time{}); err != nil {
		t.Fatal(err)
	}
	calls := e.api.of(pathInstruments)
	if len(calls) != 3 {
		t.Fatalf("%d instrument requests, want 3", len(calls))
	}
	var all []int
	sizes := []int{}
	for _, c := range calls {
		ids := strings.Split(c.query["instrumentsIds"], ",")
		sizes = append(sizes, len(ids))
		for _, s := range ids {
			n, err := strconv.Atoi(s)
			if err != nil {
				t.Errorf("id %q", s)
			}
			all = append(all, n)
		}
	}
	if fmt.Sprint(sizes) != "[50 50 20]" {
		t.Errorf("batch sizes %v", sizes)
	}
	sort.Ints(all)
	for i, id := range all {
		if id != i+1 {
			t.Fatalf("ids are not 1..120 without repeats: %v", all)
		}
	}
}

func TestNoInstrumentsNoRequest(t *testing.T) {
	e := setup(t)
	if err := e.collect(time.Time{}); err != nil {
		t.Fatal(err)
	}
	if n := len(e.api.of(pathInstruments)); n != 0 {
		t.Errorf("%d instrument requests", n)
	}
}

func TestRefusedKeys(t *testing.T) {
	e := setup(t)
	e.api.answer = func(c call, _ int) (int, string) {
		if c.path == pathBalances {
			return 401, `{"error":"unauthorized"}`
		}
		return 0, ""
	}
	err := e.collect(time.Time{})
	if err == nil || !strings.Contains(err.Error(), "eToro refused the keys (HTTP 401)") || source.ClassOf(err) != source.ClassAuth {
		t.Fatalf("err %v class %s", err, source.ClassOf(err))
	}
	if got := fmt.Sprint(e.store.Endpoints()); got != "[portfolio]" {
		t.Errorf("stored %s, want only what came before the failure", got)
	}
}

func TestErrorClassesAndRedaction(t *testing.T) {
	cases := []struct {
		status int
		class  source.Class
	}{{403, source.ClassAuth}, {429, source.ClassRateLimited}, {500, source.ClassUnavailable}, {404, source.ClassBadResponse}}
	for _, tc := range cases {
		e := setup(t)
		e.api.answer = func(call, int) (int, string) { return tc.status, `{"message":"key ` + apiKey + ` rejected"}` }
		err := e.collect(time.Time{})
		if err == nil || source.ClassOf(err) != tc.class {
			t.Errorf("status %d: err %v class %q, want %q", tc.status, err, source.ClassOf(err), tc.class)
		}
		if err != nil && strings.Contains(err.Error(), apiKey) {
			t.Errorf("status %d: key in error: %v", tc.status, err)
		}
	}
}

func TestHTMLBodyIsNotStored(t *testing.T) {
	e := setup(t)
	e.api.answer = func(call, int) (int, string) { return 200, "<html>maintenance</html>" }
	err := e.collect(time.Time{})
	if err == nil || !strings.Contains(err.Error(), "eToro returned something that is not JSON") || source.ClassOf(err) != source.ClassBadResponse {
		t.Fatalf("err %v", err)
	}
	if len(e.store.Docs) != 0 {
		t.Errorf("%d documents stored", len(e.store.Docs))
	}
}

func TestExtrasDoNotFailTheRun(t *testing.T) {
	e := setup(t)
	e.api.answer = func(c call, _ int) (int, string) {
		switch c.path {
		case pathPortfolio:
			return 0, `{"clientPortfolio":{"positions":[{"instrumentId":7}]}}`
		case pathBalanceHist, pathInstruments:
			return 404, `{"message":"not found"}`
		}
		return 0, ""
	}
	if err := e.collect(time.Time{}); err != nil {
		t.Fatalf("run failed: %v", err)
	}
	if got := fmt.Sprint(e.store.Endpoints()); got != "[portfolio balances]" {
		t.Errorf("stored %s", got)
	}
}

func TestOnlyGET(t *testing.T) {
	e := setup(t)
	c, err := newClient(e.conn)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range []source.Request{
		{Method: http.MethodPost, Path: pathPortfolio},
		{Method: http.MethodDelete, Path: pathHistory},
		{Method: http.MethodGet, Path: "/api/v2/trading/execution/orders"},
		{Method: http.MethodPost, Path: "/api/v2/trading/execution/orders"},
	} {
		if _, err := c.Do(context.Background(), r); err == nil || !strings.Contains(err.Error(), source.ErrNotAllowed.Error()) {
			t.Errorf("%s %s: err = %v", r.Method, r.Path, err)
		}
	}
	if len(e.api.calls) != 0 {
		t.Errorf("%d requests reached the server", len(e.api.calls))
	}
}

// eToro can answer 200 with an error object.
func TestErrorObjectWith200IsNotStored(t *testing.T) {
	for _, body := range []string{`{"error":"Unauthorized","message":"bad key"}`, `{"errors":[{"code":"X"}]}`} {
		e := setup(t)
		e.api.answer = func(c call, _ int) (int, string) {
			if c.path == pathPortfolio {
				return 200, body
			}
			return 0, ""
		}
		err := e.collect(time.Time{})
		if err == nil || source.ClassOf(err) != source.ClassBadResponse || !strings.Contains(err.Error(), "eToro") {
			t.Errorf("%s: err %v", body, err)
		}
		if len(e.store.Docs) != 0 {
			t.Errorf("%s: %d documents stored", body, len(e.store.Docs))
		}
	}
	// "error": null beside real content is not an error.
	e := setup(t)
	e.api.answer = func(c call, _ int) (int, string) {
		if c.path == pathPortfolio {
			return 200, `{"error":null,"clientPortfolio":{"positions":[]}}`
		}
		return 0, ""
	}
	if err := e.collect(time.Time{}); err != nil {
		t.Errorf("null error field failed the run: %v", err)
	}
}

func TestErrorBodyIsRedactedBeforeItIsCut(t *testing.T) {
	e := setup(t)
	// The key starts before byte 200 of the body and ends after it.
	e.api.answer = func(call, int) (int, string) { return 400, strings.Repeat("x", 190) + apiKey + " tail" }
	err := e.collect(time.Time{})
	if err == nil || strings.Contains(err.Error(), apiKey[:8]) {
		t.Errorf("part of the key in the error: %v", err)
	}
}

func TestRequestIDIsFreshOnRetries(t *testing.T) {
	e := setup(t)
	e.api.answer = func(c call, n int) (int, string) {
		if c.path == pathPortfolio && n == 0 {
			return 503, "busy"
		}
		return 0, ""
	}
	if err := e.collect(time.Time{}); err != nil {
		t.Fatal(err)
	}
	calls := e.api.of(pathPortfolio)
	if len(calls) != 2 || calls[0].header.Get("x-request-id") == calls[1].header.Get("x-request-id") {
		t.Errorf("request id reused on the retry (%d calls)", len(calls))
	}
}
