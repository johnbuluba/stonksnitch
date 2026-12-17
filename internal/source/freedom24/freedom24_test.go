package freedom24

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/johnbuluba/stonksnitch/internal/source"
	"github.com/johnbuluba/stonksnitch/internal/source/sourcetest"
)

const (
	publicKey  = "public-key-value"
	privateKey = "private-key-value"
)

var fixedNow = time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)

func expectedSig(key, data string) string {
	m := hmac.New(sha256.New, []byte(key))
	m.Write([]byte(data))
	return hex.EncodeToString(m.Sum(nil))
}

func TestSignPOST(t *testing.T) {
	body := `{"a":10,"b":"foo"}`
	if got, want := sign("secret", []byte(body), "1700000000"), expectedSig("secret", body+"1700000000"); got != want {
		t.Errorf("sign = %s, want %s", got, want)
	}
}

func TestSignGET(t *testing.T) {
	if got, want := sign("secret", nil, "1700000000"), expectedSig("secret", "1700000000"); got != want {
		t.Errorf("sign = %s, want %s", got, want)
	}
}

type call struct {
	method, command string
	body            map[string]any
	header          http.Header
	raw             string
}

type api struct {
	t     *testing.T
	mu    sync.Mutex
	calls []call
	// answer returns status and body for a call; nil or "" body means default.
	answer func(c call, n int) (int, string)
}

const (
	positionsOK = `{"result":{"ps":{"key":"user@example.com","acc":[{"curr":"USD","currval":1,"s":100.5}],"pos":[{"i":"ACME.US","q":10,"mkt_price":13,"market_value":130,"curr":"USD","issue_nb":"US0000000001"}]}}}`
	tradesEmpty = `{"trades":{"trade":[]},"max_trade_id":{"@text":null}}`
	cashEmpty   = `{"total":0,"cashflow":[]}`
	reportOK    = `{"report":{"date_start":"2026-11-01 23:59:59","date_end":"2026-11-30 23:59:59","account_at_end":{"account":{"net_assets":1000}}}}`
)

func (a *api) count(command string) int {
	a.mu.Lock()
	defer a.mu.Unlock()
	n := 0
	for _, c := range a.calls {
		if c.command == command {
			n++
		}
	}
	return n
}

func (a *api) of(command string) []call {
	a.mu.Lock()
	defer a.mu.Unlock()
	var out []call
	for _, c := range a.calls {
		if c.command == command {
			out = append(out, c)
		}
	}
	return out
}

func (a *api) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	c := call{method: r.Method, command: strings.TrimPrefix(r.URL.Path, "/api/"), header: r.Header, raw: string(raw)}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &c.body); err != nil {
			a.t.Errorf("%s: body is not JSON: %s", c.command, raw)
		}
	}
	// Every request must be signed over exactly the bytes that were sent.
	ts := r.Header.Get("X-NtApi-Timestamp")
	if r.Header.Get("X-NtApi-PublicKey") != publicKey || ts == "" {
		a.t.Errorf("%s: missing key or timestamp header", c.command)
	}
	if got, want := r.Header.Get("X-NtApi-Sig"), expectedSig(privateKey, string(raw)+ts); got != want {
		a.t.Errorf("%s: signature %s, want %s", c.command, got, want)
	}
	if r.Method == http.MethodPost && r.Header.Get("Content-Type") != "application/json" {
		a.t.Errorf("%s: content type %q", c.command, r.Header.Get("Content-Type"))
	}
	a.mu.Lock()
	n := 0
	for _, prev := range a.calls {
		if prev.command == c.command {
			n++
		}
	}
	a.calls = append(a.calls, c)
	answer := a.answer
	a.mu.Unlock()

	status, body := http.StatusOK, ""
	if answer != nil {
		status, body = answer(c, n)
	}
	if body == "" {
		body = map[string]string{"getPositionJson": positionsOK, "getTradesHistory": tradesEmpty,
			"getUserCashFlows": cashEmpty, "getBrokerReport": reportOK}[c.command]
	}
	if status == 0 {
		status = http.StatusOK
	}
	w.WriteHeader(status)
	_, _ = w.Write([]byte(body))
}

type env struct {
	api    *api
	store  *sourcetest.Store
	sleeps *sourcetest.Sleeps
	conn   source.Connection
}

func setup(t *testing.T) *env {
	t.Helper()
	e := &env{api: &api{t: t}, store: &sourcetest.Store{}, sleeps: &sourcetest.Sleeps{}}
	srv := httptest.NewServer(e.api)
	t.Cleanup(srv.Close)
	e.conn = source.Connection{
		Name: "f24-test", Kind: "freedom24",
		Settings: map[string]string{"base_url": srv.URL + "/api"},
		Secrets:  map[string]string{"public_key": publicKey, "private_key": privateKey},
	}
	oldNow, oldSleep := now, sleep
	now, sleep = func() time.Time { return fixedNow }, e.sleeps.Sleep
	t.Cleanup(func() { now, sleep = oldNow, oldSleep })
	return e
}

func (e *env) collect(since time.Time) error {
	src, _ := source.Get("freedom24")
	return src.Collect(context.Background(), e.conn, since, e.store)
}

func TestRegisteredAndSchema(t *testing.T) {
	src, ok := source.Get("freedom24")
	if !ok {
		t.Fatal("freedom24 not registered")
	}
	if src.Name() != "Freedom24" {
		t.Errorf("name %q", src.Name())
	}
	if err := source.Validate(src, setup(t).conn); err != nil {
		t.Errorf("valid connection rejected: %v", err)
	}
}

func TestCollectSendsSignedRequests(t *testing.T) {
	e := setup(t)
	if err := e.collect(time.Time{}); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"getPositionJson": "GET", "getTradesHistory": "POST", "getUserCashFlows": "POST", "getBrokerReport": "POST"}
	for command, method := range want {
		calls := e.api.of(command)
		if len(calls) != 1 || calls[0].method != method {
			t.Errorf("%s: %d calls, method %v", command, len(calls), calls)
		}
	}
	// Positions and the report are stored; the empty trade and cash pages are not.
	if got := fmt.Sprint(e.store.Endpoints()); got != "[positions broker_report]" {
		t.Errorf("stored %s", got)
	}
	for _, d := range e.store.Docs {
		if d.ContentType != "application/json" {
			t.Errorf("%s content type %q", d.Endpoint, d.ContentType)
		}
	}
}

func TestFirstRunHasNoDateFilters(t *testing.T) {
	e := setup(t)
	if err := e.collect(time.Time{}); err != nil {
		t.Fatal(err)
	}
	trades := e.api.of("getTradesHistory")[0].body
	if _, has := trades["beginDate"]; has || trades["sort"] != float64(0) {
		t.Errorf("trades body %v", trades)
	}
	cash := e.api.of("getUserCashFlows")[0].body
	if filters, has := cash["filters"]; has && len(filters.([]any)) != 0 {
		t.Errorf("cash body has filters: %v", cash)
	}
	if cash["includeTrades"] != false || cash["hide_limits"] != true {
		t.Errorf("cash body %v", cash)
	}
	page := cash["page"].(map[string]any)
	if page["take"] != float64(1000) || page["skip"] != float64(0) {
		t.Errorf("cash page %v", page)
	}
}

func TestIncrementalDates(t *testing.T) {
	e := setup(t)
	if err := e.collect(time.Date(2026, 12, 10, 5, 0, 0, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}
	if got := e.api.of("getTradesHistory")[0].body["beginDate"]; got != "2026-12-03" {
		t.Errorf("beginDate %v", got)
	}
	filters := e.api.of("getUserCashFlows")[0].body["filters"].([]any)
	f := filters[0].(map[string]any)
	if len(filters) != 1 || f["field"] != "date" || f["operator"] != "eqormore" || f["value"] != "2026-12-03" {
		t.Errorf("cash filters %v", filters)
	}
}

func TestTradesPaging(t *testing.T) {
	e := setup(t)
	e.api.answer = func(c call, n int) (int, string) {
		if c.command != "getTradesHistory" {
			return 0, ""
		}
		switch n {
		case 0:
			return 0, `{"trades":{"trade":[{"id":9},{"id":10}]},"max_trade_id":{"@text":10}}`
		case 1:
			// A single trade arrives as an object, and the id as a string.
			return 0, `{"trades":{"trade":{"id":20}},"max_trade_id":{"@text":"20"}}`
		}
		return 0, tradesEmpty
	}
	if err := e.collect(time.Time{}); err != nil {
		t.Fatal(err)
	}
	calls := e.api.of("getTradesHistory")
	if len(calls) != 3 {
		t.Fatalf("%d trade requests, want 3", len(calls))
	}
	if _, has := calls[0].body["tradeId"]; has {
		t.Errorf("first request has tradeId: %v", calls[0].body)
	}
	if calls[1].body["tradeId"] != float64(10) || calls[2].body["tradeId"] != float64(20) {
		t.Errorf("tradeId of pages: %v, %v", calls[1].body["tradeId"], calls[2].body["tradeId"])
	}
	n := 0
	for _, ep := range e.store.Endpoints() {
		if ep == "trades" {
			n++
		}
	}
	if n != 2 {
		t.Errorf("%d trade documents stored, want 2 (the empty page is not stored)", n)
	}
}

func TestTradesPagingStopsWhenIdDoesNotAdvance(t *testing.T) {
	e := setup(t)
	e.api.answer = func(c call, _ int) (int, string) {
		if c.command == "getTradesHistory" {
			return 0, `{"trades":{"trade":[{"id":10}]},"max_trade_id":{"@text":10}}`
		}
		return 0, ""
	}
	if err := e.collect(time.Time{}); err != nil {
		t.Fatal(err)
	}
	if n := e.api.count("getTradesHistory"); n != 2 {
		t.Errorf("%d trade requests, want 2", n)
	}
}

func TestCashflowsPaging(t *testing.T) {
	e := setup(t)
	e.api.answer = func(c call, _ int) (int, string) {
		if c.command == "getUserCashFlows" {
			return 0, `{"total":2300,"cashflow":[{"id":"a"}]}`
		}
		return 0, ""
	}
	if err := e.collect(time.Time{}); err != nil {
		t.Fatal(err)
	}
	var skips []any
	for _, c := range e.api.of("getUserCashFlows") {
		skips = append(skips, c.body["page"].(map[string]any)["skip"])
	}
	if fmt.Sprint(skips) != "[0 1000 2000]" {
		t.Errorf("skips %v", skips)
	}
}

func TestBrokerReportPeriodAndOncePerMonth(t *testing.T) {
	e := setup(t)
	if err := e.collect(time.Time{}); err != nil {
		t.Fatal(err)
	}
	body := e.api.of("getBrokerReport")[0].body
	if body["date_start"] != "2026-11-01" || body["date_end"] != "2026-11-30" || body["time_period"] != "23:59:59" || body["format"] != "json" {
		t.Errorf("report body %v", body)
	}
	var report source.RawDocument
	for _, d := range e.store.Docs {
		if d.Endpoint == "broker_report" {
			report = d
		}
	}
	if report.PeriodStart == nil || report.PeriodStart.Format(time.DateOnly) != "2026-11-01" || report.PeriodEnd.Format(time.DateOnly) != "2026-11-30" {
		t.Errorf("report period %v – %v", report.PeriodStart, report.PeriodEnd)
	}

	e2 := setup(t)
	e2.store.HasEndpoints = map[string]bool{"broker_report": true}
	if err := e2.collect(time.Time{}); err != nil {
		t.Fatal(err)
	}
	if n := e2.api.count("getBrokerReport"); n != 0 {
		t.Errorf("%d report requests although the month is stored", n)
	}
}

func TestBrokerReportBusinessErrorDoesNotFailTheRun(t *testing.T) {
	e := setup(t)
	e.api.answer = func(c call, _ int) (int, string) {
		if c.command == "getBrokerReport" {
			return 200, `{"error":"The report is not available for this office","code":0}`
		}
		return 0, ""
	}
	if err := e.collect(time.Time{}); err != nil {
		t.Fatalf("run failed: %v", err)
	}
	if got := fmt.Sprint(e.store.Endpoints()); got != "[positions]" {
		t.Errorf("stored %s", got)
	}
}

func TestErrorBodyFailsAndStoresNothing(t *testing.T) {
	for _, status := range []int{401, 200} {
		e := setup(t)
		e.api.answer = func(call, int) (int, string) {
			return status, `{"error":"Authorization error","code":null}`
		}
		err := e.collect(time.Time{})
		if err == nil || !strings.Contains(err.Error(), "Freedom24 getPositionJson: Authorization error") {
			t.Errorf("status %d: err = %v", status, err)
		}
		if len(e.store.Docs) != 0 {
			t.Errorf("status %d: %d documents stored", status, len(e.store.Docs))
		}
	}
}

func TestMissingPortfolioSection(t *testing.T) {
	e := setup(t)
	e.api.answer = func(c call, _ int) (int, string) {
		if c.command == "getPositionJson" {
			return 0, `{"result":{}}`
		}
		return 0, ""
	}
	err := e.collect(time.Time{})
	if err == nil || !strings.Contains(err.Error(), "Freedom24 returned no portfolio section") || source.ClassOf(err) != source.ClassBadResponse {
		t.Errorf("err %v class %s", err, source.ClassOf(err))
	}
	if len(e.store.Docs) != 0 {
		t.Errorf("%d documents stored", len(e.store.Docs))
	}
}

func TestEmptyPortfolioIsStored(t *testing.T) {
	e := setup(t)
	e.api.answer = func(c call, _ int) (int, string) {
		if c.command == "getPositionJson" {
			return 0, `{"result":{"ps":{"key":"u","acc":[],"pos":[]}}}`
		}
		return 0, ""
	}
	if err := e.collect(time.Time{}); err != nil {
		t.Fatal(err)
	}
	if e.store.Endpoints()[0] != "positions" {
		t.Errorf("stored %v", e.store.Endpoints())
	}
}

func TestErrorClasses(t *testing.T) {
	cases := []struct {
		status int
		body   string
		class  source.Class
	}{
		{401, `{"error":"Authorization error","code":null}`, source.ClassAuth},
		{403, `{"error":"Forbidden","code":null}`, source.ClassAuth},
		{429, `{"error":"The request limit is exceeded","code":null}`, source.ClassRateLimited},
		{500, `{"error":"Internal server error","code":null}`, source.ClassUnavailable},
		{503, `upstream down`, source.ClassUnavailable},
		{200, `{"error":"Something","code":0}`, source.ClassBadResponse},
		{400, `{"error":"Bad parameter","code":null}`, source.ClassBadResponse},
		{200, `<html>maintenance</html>`, source.ClassBadResponse},
	}
	for _, tc := range cases {
		t.Run(fmt.Sprintf("%d %s", tc.status, tc.class), func(t *testing.T) {
			e := setup(t)
			e.api.answer = func(call, int) (int, string) { return tc.status, tc.body }
			err := e.collect(time.Time{})
			if err == nil || source.ClassOf(err) != tc.class {
				t.Errorf("err %v, class %q, want %q", err, source.ClassOf(err), tc.class)
			}
			if len(e.store.Docs) != 0 {
				t.Errorf("%d documents stored", len(e.store.Docs))
			}
		})
	}
}

func TestKeysNeverInError(t *testing.T) {
	e := setup(t)
	e.api.answer = func(call, int) (int, string) {
		return 400, `{"error":"bad key ` + privateKey + ` / ` + publicKey + `","code":null}`
	}
	err := e.collect(time.Time{})
	if err == nil || strings.Contains(err.Error(), privateKey) || strings.Contains(err.Error(), publicKey) {
		t.Errorf("keys in error: %v", err)
	}
}

// Stage 0 exists to capture what the broker really sends: an answer in a
// shape we do not recognise is kept, not counted as "nothing there".
func TestUnrecognisedShapesAreStoredOnce(t *testing.T) {
	e := setup(t)
	e.api.answer = func(c call, _ int) (int, string) {
		switch c.command {
		case "getTradesHistory":
			return 0, `{"result":{"rows":[{"id":1}]}}`
		case "getUserCashFlows":
			return 0, `{"data":[{"id":"a"}]}`
		}
		return 0, ""
	}
	if err := e.collect(time.Time{}); err != nil {
		t.Fatal(err)
	}
	if got := fmt.Sprint(e.store.Endpoints()); got != "[positions trades cashflows broker_report]" {
		t.Errorf("stored %s", got)
	}
	if e.api.count("getTradesHistory") != 1 || e.api.count("getUserCashFlows") != 1 {
		t.Errorf("paged an unrecognised answer: %d trade, %d cash requests", e.api.count("getTradesHistory"), e.api.count("getUserCashFlows"))
	}
}

func TestCashflowsPageOnWhenTotalIsMissing(t *testing.T) {
	e := setup(t)
	full := `{"cashflow":[` + strings.TrimSuffix(strings.Repeat(`{"id":"a"},`, 1000), ",") + `]}`
	e.api.answer = func(c call, n int) (int, string) {
		if c.command != "getUserCashFlows" {
			return 0, ""
		}
		if n == 0 {
			return 0, full
		}
		return 0, `{"cashflow":[{"id":"last"}]}`
	}
	if err := e.collect(time.Time{}); err != nil {
		t.Fatal(err)
	}
	if n := e.api.count("getUserCashFlows"); n != 2 {
		t.Errorf("%d cash requests, want 2", n)
	}
}

func TestSignatureIsFreshOnRetries(t *testing.T) {
	e := setup(t)
	tick := fixedNow
	now = func() time.Time { tick = tick.Add(time.Minute); return tick }
	e.api.answer = func(c call, n int) (int, string) {
		if c.command == "getPositionJson" && n == 0 {
			return 503, "busy"
		}
		return 0, ""
	}
	if err := e.collect(time.Time{}); err != nil {
		t.Fatal(err)
	}
	calls := e.api.of("getPositionJson")
	if len(calls) != 2 || calls[0].header.Get("X-NtApi-Timestamp") == calls[1].header.Get("X-NtApi-Timestamp") {
		t.Errorf("timestamp reused on the retry (%d calls)", len(calls))
	}
}
