package trading212

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/johnbuluba/stonksnitch/internal/source"
	"github.com/johnbuluba/stonksnitch/internal/source/sourcetest"
)

const (
	apiKey    = "key-id-value"
	apiSecret = "secret-value"
)

var fixedNow = time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)

const (
	summaryOK     = `{"cash":{"availableToTrade":100.5,"inPies":0,"reservedForOrders":0},"currency":"EUR","id":1,"investments":{"currentValue":130,"realizedProfitLoss":0,"totalCost":120,"unrealizedProfitLoss":10},"totalValue":130}`
	positionsOK   = `[{"averagePricePaid":12,"createdAt":"2026-01-05T10:00:00Z","currentPrice":13,"instrument":{"currency":"USD","isin":"US0000000001","name":"Acme Inc","ticker":"ACME_US_EQ"},"quantity":10,"quantityAvailableForTrading":10,"quantityInPies":0,"walletImpact":{"currency":"EUR","currentValue":120,"fxImpact":-1,"totalCost":110,"unrealizedProfitLoss":10}}]`
	emptyPage     = `{"items":[],"nextPagePath":null}`
	instrumentsOK = `[{"ticker":"ACME_US_EQ","type":"STOCK","shortName":"ACME","name":"Acme Inc","isin":"US0000000001","currencyCode":"USD"},{"ticker":"OTHER_US_EQ","type":"ETF","shortName":"OTHR","name":"Other","isin":"US0000000002","currencyCode":"USD"}]`
)

type call struct {
	path, query string
	header      http.Header
}

type api struct {
	t     *testing.T
	mu    sync.Mutex
	calls []call
	// answer returns status, extra headers and body; "" body means default.
	answer func(c call, n int) (int, http.Header, string)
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
	c := call{path: r.URL.Path, query: r.URL.RawQuery, header: r.Header}
	if r.Method != http.MethodGet {
		a.t.Errorf("%s: method %s", c.path, r.Method)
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

	status, body := http.StatusOK, ""
	var header http.Header
	if answer != nil {
		status, header, body = answer(c, n)
	}
	if body == "" {
		body = map[string]string{pathSummary: summaryOK, pathPositions: positionsOK, pathOrders: emptyPage,
			pathDividends: emptyPage, pathTransactions: emptyPage, pathInstruments: instrumentsOK}[c.path]
	}
	if status == 0 {
		status = http.StatusOK
	}
	for k, v := range header {
		w.Header()[k] = v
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
		Name: "t212", Kind: "trading212",
		Settings: map[string]string{"base_url": srv.URL},
		Secrets:  map[string]string{"api_key": apiKey, "api_secret": apiSecret},
	}
	oldNow, oldSleep := now, sleep
	now, sleep = func() time.Time { return fixedNow }, e.sleeps.Sleep
	t.Cleanup(func() { now, sleep = oldNow, oldSleep })
	return e
}

func (e *env) collect(since time.Time) error {
	src, _ := source.Get("trading212")
	return src.Collect(context.Background(), e.conn, since, e.store)
}

func (e *env) doc(endpoint string) []source.RawDocument {
	var out []source.RawDocument
	for _, d := range e.store.Docs {
		if d.Endpoint == endpoint {
			out = append(out, d)
		}
	}
	return out
}

func TestRegisteredAndSchema(t *testing.T) {
	src, ok := source.Get("trading212")
	if !ok {
		t.Fatal("trading212 not registered")
	}
	if src.Name() != "Trading 212" {
		t.Errorf("name %q", src.Name())
	}
	e := setup(t)
	if err := source.Validate(src, e.conn); err != nil {
		t.Errorf("valid connection rejected: %v", err)
	}
	// An older key has no secret.
	delete(e.conn.Secrets, "api_secret")
	if err := source.Validate(src, e.conn); err != nil {
		t.Errorf("key without secret rejected: %v", err)
	}
	delete(e.conn.Secrets, "api_key")
	if err := source.Validate(src, e.conn); err == nil {
		t.Error("connection without a key accepted")
	}
}

func TestCollectAuthenticatesEveryRequest(t *testing.T) {
	e := setup(t)
	if err := e.collect(time.Time{}); err != nil {
		t.Fatal(err)
	}
	want := "Basic " + base64.StdEncoding.EncodeToString([]byte(apiKey+":"+apiSecret))
	for _, p := range []string{pathSummary, pathPositions, pathOrders, pathDividends, pathTransactions, pathInstruments} {
		calls := e.api.of(p)
		if len(calls) != 1 {
			t.Errorf("%s: %d calls", p, len(calls))
			continue
		}
		if got := calls[0].header.Get("Authorization"); got != want {
			t.Errorf("%s: Authorization %q", p, got)
		}
	}
}

func TestCollectSendsBareLegacyKey(t *testing.T) {
	e := setup(t)
	delete(e.conn.Secrets, "api_secret")
	if err := e.collect(time.Time{}); err != nil {
		t.Fatal(err)
	}
	if got := e.api.of(pathSummary)[0].header.Get("Authorization"); got != apiKey {
		t.Errorf("Authorization %q", got)
	}
}

// Positions and cash come in two answers but are one snapshot: they are
// stored as one document holding both bodies as received, after the
// instruments it needs.
func TestCollectStoresOneSnapshotDocument(t *testing.T) {
	e := setup(t)
	if err := e.collect(time.Time{}); err != nil {
		t.Fatal(err)
	}
	if got := fmt.Sprint(e.store.Endpoints()); got != "[instruments snapshot]" {
		t.Fatalf("stored %s", got)
	}
	var snap struct{ Summary, Positions json.RawMessage }
	if err := json.Unmarshal(e.doc("snapshot")[0].Content, &snap); err != nil {
		t.Fatal(err)
	}
	if string(snap.Summary) != summaryOK || string(snap.Positions) != positionsOK {
		t.Errorf("snapshot does not hold the answers as received:\n%s\n%s", snap.Summary, snap.Positions)
	}
	// Only the instruments that are held are kept, as received.
	ins := string(e.doc("instruments")[0].Content)
	if !strings.Contains(ins, `"ticker":"ACME_US_EQ","type":"STOCK","shortName":"ACME"`) || strings.Contains(ins, "OTHER_US_EQ") {
		t.Errorf("instruments document: %s", ins)
	}
}

func TestCollectStoresNoSnapshotWhenPositionsFail(t *testing.T) {
	e := setup(t)
	e.api.answer = func(c call, _ int) (int, http.Header, string) {
		if c.path == pathPositions {
			return 500, nil, "down"
		}
		return 0, nil, ""
	}
	err := e.collect(time.Time{})
	if source.ClassOf(err) != source.ClassUnavailable {
		t.Fatalf("class %q: %v", source.ClassOf(err), err)
	}
	if len(e.store.Docs) != 0 {
		t.Errorf("stored %v", e.store.Endpoints())
	}
}

// The instrument list only adds the kind of an instrument: a key without
// that permission must still give a snapshot.
func TestCollectContinuesWithoutInstruments(t *testing.T) {
	for _, status := range []int{403, 404} {
		e := setup(t)
		e.api.answer = func(c call, _ int) (int, http.Header, string) {
			if c.path == pathInstruments {
				return status, nil, `{"code":"no"}`
			}
			return 0, nil, ""
		}
		if err := e.collect(time.Time{}); err != nil {
			t.Fatalf("%d: %v", status, err)
		}
		if got := fmt.Sprint(e.store.Endpoints()); got != "[snapshot]" {
			t.Errorf("%d: stored %s", status, got)
		}
	}
}

// What was bought or sold but is no longer held is described too, after
// the history that names it, so that its trades say what kind of thing it
// is. The list is asked for once.
func TestCollectDescribesWhatWasTradedButIsNotHeld(t *testing.T) {
	e := setup(t)
	sold := `{"order":{"id":7,"createdAt":"2026-06-01T10:00:00Z","side":"SELL","ticker":"OTHER_US_EQ"},"fill":{"id":8,"filledAt":"2026-06-01T10:00:00Z","type":"TRADE","quantity":1,"price":10}}`
	e.api.answer = func(c call, _ int) (int, http.Header, string) {
		if c.path == pathOrders {
			return 0, nil, page("", orderItem(1, "2026-01-05T10:00:00Z"), sold)
		}
		return 0, nil, ""
	}
	if err := e.collect(time.Time{}); err != nil {
		t.Fatal(err)
	}
	if got := fmt.Sprint(e.store.Endpoints()); got != "[instruments snapshot orders instruments]" {
		t.Fatalf("stored %s", got)
	}
	traded := string(e.doc("instruments")[1].Content)
	if !strings.Contains(traded, `"ticker":"OTHER_US_EQ","type":"ETF"`) || strings.Contains(traded, "ACME_US_EQ") {
		t.Errorf("second instruments document: %s", traded)
	}
	if n := len(e.api.of(pathInstruments)); n != 1 {
		t.Errorf("instrument list asked for %d times", n)
	}
}

func TestCollectDescribesTradedInstrumentsWhenNothingIsHeld(t *testing.T) {
	e := setup(t)
	e.api.answer = func(c call, _ int) (int, http.Header, string) {
		switch c.path {
		case pathPositions:
			return 0, nil, "[]"
		case pathOrders:
			return 0, nil, page("", orderItem(1, "2026-01-05T10:00:00Z"))
		}
		return 0, nil, ""
	}
	if err := e.collect(time.Time{}); err != nil {
		t.Fatal(err)
	}
	if got := fmt.Sprint(e.store.Endpoints()); got != "[snapshot orders instruments]" {
		t.Errorf("stored %s", got)
	}
}

func orderItem(id int, at string) string {
	return fmt.Sprintf(`{"order":{"id":%d,"createdAt":%q,"side":"BUY","ticker":"ACME_US_EQ"},"fill":{"id":%d,"filledAt":%q,"type":"TRADE","quantity":1,"price":10}}`, id, at, id+1000, at)
}

func page(next string, items ...string) string {
	n := "null"
	if next != "" {
		n = strconv.Quote(next)
	}
	return `{"items":[` + strings.Join(items, ",") + `],"nextPagePath":` + n + `}`
}

func TestCollectFollowsNextPagePath(t *testing.T) {
	e := setup(t)
	e.api.answer = func(c call, n int) (int, http.Header, string) {
		if c.path != pathOrders {
			return 0, nil, ""
		}
		if n == 0 {
			return 0, nil, page(pathOrders+"?limit=50&cursor=1700", orderItem(2, "2026-12-10T10:00:00Z"))
		}
		return 0, nil, page("", orderItem(1, "2026-12-01T10:00:00Z"))
	}
	if err := e.collect(time.Time{}); err != nil {
		t.Fatal(err)
	}
	calls := e.api.of(pathOrders)
	if len(calls) != 2 || calls[0].query != "limit=50" || calls[1].query != "cursor=1700&limit=50" {
		t.Fatalf("calls %+v", calls)
	}
	if n := len(e.doc("orders")); n != 2 {
		t.Errorf("%d order documents", n)
	}
}

func TestCollectRefusesNextPageElsewhere(t *testing.T) {
	for _, next := range []string{"/api/v0/equity/orders?cursor=1", "https://example.com" + pathOrders + "?cursor=1"} {
		e := setup(t)
		e.api.answer = func(c call, _ int) (int, http.Header, string) {
			if c.path == pathOrders {
				return 0, nil, page(next, orderItem(2, "2026-12-10T10:00:00Z"))
			}
			return 0, nil, ""
		}
		if err := e.collect(time.Time{}); source.ClassOf(err) != source.ClassBadResponse {
			t.Errorf("%s: class %q: %v", next, source.ClassOf(err), err)
		}
	}
}

func TestCollectStopsOnRepeatedPage(t *testing.T) {
	e := setup(t)
	e.api.answer = func(c call, _ int) (int, http.Header, string) {
		if c.path == pathOrders {
			return 0, nil, page(pathOrders+"?limit=50&cursor=7", orderItem(2, "2026-12-10T10:00:00Z"))
		}
		return 0, nil, ""
	}
	if err := e.collect(time.Time{}); source.ClassOf(err) != source.ClassBadResponse {
		t.Fatalf("class %q: %v", source.ClassOf(err), err)
	}
	if n := len(e.api.of(pathOrders)); n != 2 {
		t.Errorf("%d calls", n)
	}
}

// A later sync stops reading dividends and transactions once a whole page is
// older than the last good sync less the overlap, but only while the list
// is seen to run newest first.
func TestCollectStopsAtOldPagesWhenNewestFirst(t *testing.T) {
	since := time.Date(2026, 12, 16, 0, 0, 0, 0, time.UTC)
	item := func(n int, at string) string {
		return fmt.Sprintf(`{"amount":1,"currency":"EUR","dateTime":%q,"reference":"r%d","type":"DEPOSIT"}`, at, n)
	}
	pages := func(times ...string) func(c call, n int) (int, http.Header, string) {
		return func(c call, n int) (int, http.Header, string) {
			if c.path != pathTransactions {
				return 0, nil, ""
			}
			next := ""
			if n+1 < len(times) {
				next = pathTransactions + "?limit=50&cursor=" + strconv.Itoa(n+1)
			}
			return 0, nil, page(next, item(n, times[n]))
		}
	}
	for _, tc := range []struct {
		name  string
		since time.Time
		times []string
		want  int
	}{
		{"newest first", since, []string{"2026-12-15T10:00:00Z", "2026-11-01T10:00:00Z", "2026-10-01T10:00:00Z"}, 2},
		// Oldest first: nothing can be skipped.
		{"oldest first", since, []string{"2026-10-01T10:00:00Z", "2026-11-01T10:00:00Z", "2026-12-15T10:00:00Z"}, 3},
		{"first sync", time.Time{}, []string{"2026-12-15T10:00:00Z", "2026-11-01T10:00:00Z", "2026-10-01T10:00:00Z"}, 3},
	} {
		e := setup(t)
		e.api.answer = pages(tc.times...)
		if err := e.collect(tc.since); err != nil {
			t.Fatal(err)
		}
		if n := len(e.api.of(pathTransactions)); n != tc.want {
			t.Errorf("%s: %d calls, want %d", tc.name, n, tc.want)
		}
	}
}

// Orders are always read to the end: an order has two times, when it was
// placed and when it was filled, and Trading 212 does not say which one
// the list is sorted by. An order placed long ago and filled yesterday can
// sit behind a page that looks old.
func TestCollectReadsAllOrdersOnEverySync(t *testing.T) {
	e := setup(t)
	old := `{"order":{"id":1,"createdAt":"2026-10-01T10:00:00Z","side":"BUY"},"fill":{"id":11,"filledAt":"2026-12-16T10:00:00Z","type":"TRADE","quantity":1}}`
	e.api.answer = func(c call, n int) (int, http.Header, string) {
		if c.path != pathOrders {
			return 0, nil, ""
		}
		switch n {
		case 0:
			return 0, nil, page(pathOrders+"?limit=50&cursor=1", orderItem(3, "2026-12-15T10:00:00Z"))
		case 1:
			return 0, nil, page(pathOrders+"?limit=50&cursor=2", orderItem(2, "2026-11-01T10:00:00Z"))
		}
		return 0, nil, page("", old)
	}
	if err := e.collect(time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}
	if n := len(e.doc("orders")); n != 3 {
		t.Errorf("%d order pages stored, want 3", n)
	}
}

// Trading 212 says on every answer how many requests are left and when the
// count starts again; the next request to that path waits for it.
func TestCollectWaitsForTheRateLimit(t *testing.T) {
	e := setup(t)
	e.api.answer = func(c call, n int) (int, http.Header, string) {
		if c.path != pathOrders {
			return 0, nil, ""
		}
		if n == 0 {
			h := http.Header{"X-Ratelimit-Remaining": {"0"}, "X-Ratelimit-Reset": {strconv.FormatInt(fixedNow.Add(30*time.Second).Unix(), 10)}}
			return 0, h, page(pathOrders+"?limit=50&cursor=1", orderItem(2, "2026-12-10T10:00:00Z"))
		}
		return 0, nil, page("", orderItem(1, "2026-12-01T10:00:00Z"))
	}
	if err := e.collect(time.Time{}); err != nil {
		t.Fatal(err)
	}
	if e.sleeps.Count(31*time.Second) != 1 || len(e.sleeps.D) != 1 {
		t.Errorf("waits %v", e.sleeps.D)
	}
}

func TestCollectClassifiesFailures(t *testing.T) {
	cases := []struct {
		path   string
		status int
		want   source.Class
		text   string
	}{
		{pathSummary, 401, source.ClassAuth, "refused the key"},
		{pathOrders, 403, source.ClassAuth, "permission"},
		{pathSummary, 408, source.ClassUnavailable, ""},
		{pathSummary, 400, source.ClassBadResponse, ""},
	}
	for _, tc := range cases {
		e := setup(t)
		e.api.answer = func(c call, _ int) (int, http.Header, string) {
			if c.path == tc.path {
				return tc.status, nil, `{"detail":"` + apiKey + " " + apiSecret + `"}`
			}
			return 0, nil, ""
		}
		err := e.collect(time.Time{})
		if source.ClassOf(err) != tc.want {
			t.Errorf("%s %d: class %q: %v", tc.path, tc.status, source.ClassOf(err), err)
			continue
		}
		basic := base64.StdEncoding.EncodeToString([]byte(apiKey + ":" + apiSecret))
		for _, secret := range []string{apiKey, apiSecret, basic} {
			if strings.Contains(err.Error(), secret) {
				t.Errorf("%s %d: the error holds a key: %v", tc.path, tc.status, err)
			}
		}
		if !strings.Contains(err.Error(), tc.text) {
			t.Errorf("%s %d: %v", tc.path, tc.status, err)
		}
	}
}

func TestCollectRejectsWhatIsNotJSON(t *testing.T) {
	e := setup(t)
	e.api.answer = func(c call, _ int) (int, http.Header, string) {
		if c.path == pathPositions {
			return 0, nil, "<html>maintenance</html>"
		}
		return 0, nil, ""
	}
	if err := e.collect(time.Time{}); source.ClassOf(err) != source.ClassBadResponse {
		t.Fatalf("class %q: %v", source.ClassOf(err), err)
	}
}
