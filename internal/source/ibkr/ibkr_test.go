package ibkr

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/johnbuluba/stonksnitch/internal/source"
	"github.com/johnbuluba/stonksnitch/internal/source/sourcetest"
)

const token = "supersecretflextoken"

var fixedNow = time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC) // yesterday in New York: 2026-12-16

func failBody(code, msg string) string {
	return fmt.Sprintf(`<FlexStatementResponse timestamp="x"><Status>Fail</Status><ErrorCode>%s</ErrorCode><ErrorMessage>%s</ErrorMessage></FlexStatementResponse>`, code, msg)
}

const sendOK = `<FlexStatementResponse timestamp="x"><Status>Success</Status><ReferenceCode>REF1</ReferenceCode><Url>https://ignored.example/GetStatement</Url></FlexStatementResponse>`

type flex struct {
	mu        sync.Mutex
	sends     []url.Values
	gets      []url.Values
	userAgent string
	// send and get return the body for the n-th call (from 0); nil means default.
	send func(n int) string
	get  func(n int) string
}

func (f *flex) handler(statement string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.userAgent = r.Header.Get("User-Agent")
		switch r.URL.Path {
		case "/flex/SendRequest":
			n := len(f.sends)
			f.sends = append(f.sends, r.URL.Query())
			if f.send != nil {
				_, _ = w.Write([]byte(f.send(n)))
				return
			}
			_, _ = w.Write([]byte(sendOK))
		case "/flex/GetStatement":
			n := len(f.gets)
			f.gets = append(f.gets, r.URL.Query())
			if f.get != nil {
				_, _ = w.Write([]byte(f.get(n)))
				return
			}
			_, _ = w.Write([]byte(statement))
		default:
			http.NotFound(w, r)
		}
	})
}

type env struct {
	flex   *flex
	store  *sourcetest.Store
	sleeps *sourcetest.Sleeps
	conn   source.Connection
	srv    *httptest.Server
}

func setup(t *testing.T) *env {
	t.Helper()
	statement, err := os.ReadFile("testdata/statement.xml")
	if err != nil {
		t.Fatal(err)
	}
	e := &env{flex: &flex{}, store: &sourcetest.Store{}, sleeps: &sourcetest.Sleeps{}}
	e.srv = httptest.NewServer(e.flex.handler(string(statement)))
	t.Cleanup(e.srv.Close)
	e.conn = source.Connection{
		Name: "ibkr-test", Kind: "ibkr",
		Settings: map[string]string{"query_id": "123456", "base_url": e.srv.URL + "/flex"},
		Secrets:  map[string]string{"token": token},
	}
	oldNow, oldSleep := now, sleep
	now, sleep = func() time.Time { return fixedNow }, e.sleeps.Sleep
	t.Cleanup(func() { now, sleep = oldNow, oldSleep })
	return e
}

func (e *env) collect(since time.Time) error {
	src, _ := source.Get("ibkr")
	return src.Collect(context.Background(), e.conn, since, e.store)
}

func day(y int, m time.Month, d int) time.Time { return time.Date(y, m, d, 0, 0, 0, 0, time.UTC) }

func TestRegisteredAndSchema(t *testing.T) {
	src, ok := source.Get("ibkr")
	if !ok {
		t.Fatal("ibkr not registered")
	}
	if src.Name() != "Interactive Brokers" {
		t.Errorf("name %q", src.Name())
	}
	e := setup(t)
	if err := source.Validate(src, e.conn); err != nil {
		t.Errorf("valid connection rejected: %v", err)
	}
}

func TestCollectIncremental(t *testing.T) {
	e := setup(t)
	if err := e.collect(time.Date(2026, 12, 10, 5, 0, 0, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}
	if len(e.flex.sends) != 1 || len(e.flex.gets) != 1 {
		t.Fatalf("%d SendRequest, %d GetStatement", len(e.flex.sends), len(e.flex.gets))
	}
	q := e.flex.sends[0]
	if q.Get("t") != token || q.Get("q") != "123456" || q.Get("v") != "3" || q.Get("fd") != "20261203" || q.Get("td") != "20261216" {
		t.Errorf("SendRequest query %v", q)
	}
	g := e.flex.gets[0]
	if g.Get("t") != token || g.Get("q") != "REF1" || g.Get("v") != "3" {
		t.Errorf("GetStatement query %v", g)
	}
	if !strings.HasPrefix(e.flex.userAgent, "stonksnitch/") {
		t.Errorf("User-Agent %q", e.flex.userAgent)
	}
	if len(e.store.Docs) != 1 {
		t.Fatalf("%d documents stored", len(e.store.Docs))
	}
	d := e.store.Docs[0]
	if d.Endpoint != "flex" || d.ContentType != "application/xml" || !strings.Contains(string(d.Content), "<FlexQueryResponse") {
		t.Errorf("document %+v", d)
	}
	if d.PeriodStart == nil || !d.PeriodStart.Equal(day(2026, 12, 3)) || d.PeriodEnd == nil || !d.PeriodEnd.Equal(day(2026, 12, 16)) {
		t.Errorf("period %v – %v", d.PeriodStart, d.PeriodEnd)
	}
}

func TestCollectFirstRunWithoutOpenedOn(t *testing.T) {
	e := setup(t)
	if err := e.collect(time.Time{}); err != nil {
		t.Fatal(err)
	}
	if len(e.flex.sends) != 1 {
		t.Fatalf("%d windows", len(e.flex.sends))
	}
	q := e.flex.sends[0]
	if q.Get("fd") != "20251217" || q.Get("td") != "20261216" {
		t.Errorf("window %s – %s, want 20251217 – 20261216 (365 days)", q.Get("fd"), q.Get("td"))
	}
}

func TestCollectFirstRunBackfillsFromOpenedOn(t *testing.T) {
	e := setup(t)
	yesterday := day(2026, 12, 16)
	opened := yesterday.AddDate(0, 0, -799) // 800 days including yesterday
	e.conn.Settings["opened_on"] = opened.Format(time.DateOnly)
	if err := e.collect(time.Time{}); err != nil {
		t.Fatal(err)
	}
	if len(e.flex.sends) != 3 || len(e.store.Docs) != 3 {
		t.Fatalf("%d windows, %d documents; want 3", len(e.flex.sends), len(e.store.Docs))
	}
	next := opened
	for i, q := range e.flex.sends {
		from, _ := time.Parse("20060102", q.Get("fd"))
		to, _ := time.Parse("20060102", q.Get("td"))
		if !from.Equal(next) {
			t.Errorf("window %d starts %s, want %s", i, q.Get("fd"), next.Format("20060102"))
		}
		if days := int(to.Sub(from).Hours()/24) + 1; days > 365 || days < 1 {
			t.Errorf("window %d has %d days", i, days)
		}
		next = to.AddDate(0, 0, 1)
	}
	if !next.Equal(yesterday.AddDate(0, 0, 1)) {
		t.Errorf("windows end at %s, want yesterday", next.AddDate(0, 0, -1).Format(time.DateOnly))
	}
}

func TestCollectBackfillsBeforeTheOldestStatement(t *testing.T) {
	// opened_on was set after the first sync had read only the last year:
	// what lies between the day the account was opened and the oldest
	// stored statement is read, newest first, so what is stored never has
	// a hole even when a request fails half-way.
	e := setup(t)
	oldest := day(2025, 12, 17)
	opened := oldest.AddDate(0, 0, -800)
	e.conn.Settings["opened_on"] = opened.Format(time.DateOnly)
	e.store.Earliest = map[string]time.Time{"flex": oldest}
	if err := e.collect(time.Date(2026, 12, 10, 5, 0, 0, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}
	want := [][2]string{
		{oldest.AddDate(0, 0, -365).Format("20060102"), oldest.AddDate(0, 0, -1).Format("20060102")},
		{oldest.AddDate(0, 0, -730).Format("20060102"), oldest.AddDate(0, 0, -366).Format("20060102")},
		{opened.Format("20060102"), oldest.AddDate(0, 0, -731).Format("20060102")},
		{"20261203", "20261216"}, // the sync's own window
	}
	if len(e.flex.sends) != len(want) {
		t.Fatalf("%d requests, want %d: %v", len(e.flex.sends), len(want), e.flex.sends)
	}
	for i, w := range want {
		if q := e.flex.sends[i]; q.Get("fd") != w[0] || q.Get("td") != w[1] {
			t.Errorf("request %d: %s – %s, want %s – %s", i, q.Get("fd"), q.Get("td"), w[0], w[1])
		}
	}
}

func TestCollectNoBackfillWhenTheStatementsReachOpenedOn(t *testing.T) {
	for name, earliest := range map[string]map[string]time.Time{
		"stored from opened_on": {"flex": day(2025, 4, 29)},
		"nothing stored yet":    nil,
	} {
		e := setup(t)
		e.conn.Settings["opened_on"] = "2025-04-29"
		e.store.Earliest = earliest
		if err := e.collect(time.Date(2026, 12, 10, 5, 0, 0, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}
		if len(e.flex.sends) != 1 || e.flex.sends[0].Get("fd") != "20261203" {
			t.Errorf("%s: requests %v, want only the sync's own window", name, e.flex.sends)
		}
	}
}

func TestBadOpenedOn(t *testing.T) {
	e := setup(t)
	e.conn.Settings["opened_on"] = "last year"
	err := e.collect(time.Time{})
	if err == nil || source.ClassOf(err) != source.ClassConfig || len(e.flex.sends) != 0 {
		t.Errorf("err %v class %s, %d requests", err, source.ClassOf(err), len(e.flex.sends))
	}
}

func TestGetStatementPollsOn1019(t *testing.T) {
	e := setup(t)
	statement, _ := os.ReadFile("testdata/statement.xml")
	e.flex.get = func(n int) string {
		if n < 2 {
			return failBody("1019", "Statement generation in progress. Please try again shortly.")
		}
		return string(statement)
	}
	if err := e.collect(day(2026, 12, 10)); err != nil {
		t.Fatal(err)
	}
	if got := e.sleeps.Count(10 * time.Second); got != 2 || len(e.sleeps.D) != 2 {
		t.Errorf("sleeps %v, want two of 10s", e.sleeps.D)
	}
	if len(e.store.Docs) != 1 {
		t.Errorf("%d documents", len(e.store.Docs))
	}
}

func TestFatalErrorCode(t *testing.T) {
	e := setup(t)
	e.flex.send = func(int) string { return failBody("1012", "Token has expired.") }
	err := e.collect(day(2026, 12, 10))
	if err == nil || !strings.Contains(err.Error(), "1012") || !strings.Contains(err.Error(), "expired") {
		t.Fatalf("err = %v", err)
	}
	if len(e.store.Docs) != 0 || len(e.flex.gets) != 0 {
		t.Errorf("%d documents, %d GetStatement calls", len(e.store.Docs), len(e.flex.gets))
	}
}

func TestErrorClasses(t *testing.T) {
	cases := []struct {
		name  string
		send  func(int) string
		get   func(int) string
		class source.Class
	}{
		{"1012", func(int) string { return failBody("1012", "expired") }, nil, source.ClassAuth},
		{"1015", func(int) string { return failBody("1015", "invalid") }, nil, source.ClassAuth},
		{"1013", func(int) string { return failBody("1013", "ip") }, nil, source.ClassAuth},
		{"1011", func(int) string { return failBody("1011", "inactive") }, nil, source.ClassAuth},
		{"1025", func(int) string { return failBody("1025", "blocked") }, nil, source.ClassAuth},
		{"1014", func(int) string { return failBody("1014", "query") }, nil, source.ClassConfig},
		{"1010", func(int) string { return failBody("1010", "legacy") }, nil, source.ClassConfig},
		{"endless 1019", nil, func(int) string { return failBody("1019", "wait") }, source.ClassUnavailable},
		{"endless 1018", func(int) string { return failBody("1018", "slow down") }, nil, source.ClassRateLimited},
		{"unknown code", func(int) string { return failBody("1999", "new") }, nil, source.ClassBadResponse},
		{"try again later", func(int) string {
			return failBody("1004", "Statement is incomplete at this time. Please try again shortly.")
		}, nil, source.ClassUnavailable},
		{"server busy", func(int) string { return failBody("1009", "The server is under heavy load.") }, nil, source.ClassUnavailable},
		{"html", nil, func(int) string { return "<html>maintenance</html>" }, source.ClassBadResponse},
		{"not xml", func(int) string { return "Service Unavailable" }, nil, source.ClassBadResponse},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := setup(t)
			e.flex.send, e.flex.get = tc.send, tc.get
			err := e.collect(day(2026, 12, 10))
			if err == nil || source.ClassOf(err) != tc.class {
				t.Errorf("err %v, class %q, want %q", err, source.ClassOf(err), tc.class)
			}
			if len(e.store.Docs) != 0 {
				t.Errorf("%d documents stored", len(e.store.Docs))
			}
			if tc.name == "endless 1019" && e.sleeps.Count(10*time.Second) != 12 {
				t.Errorf("1019 waited %d times, want 12", e.sleeps.Count(10*time.Second))
			}
			if tc.name == "endless 1018" && e.sleeps.Count(10*time.Second) != 6 {
				t.Errorf("1018 waited %d times, want 6", e.sleeps.Count(10*time.Second))
			}
		})
	}
}

func TestHTTPStatusIsClassified(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusForbidden)
	}))
	defer srv.Close()
	e := setup(t)
	e.conn.Settings["base_url"] = srv.URL
	err := e.collect(day(2026, 12, 10))
	if source.ClassOf(err) != source.ClassAuth {
		t.Errorf("err %v class %s", err, source.ClassOf(err))
	}
}

func TestNonStatementBodyIsNotStored(t *testing.T) {
	e := setup(t)
	e.flex.get = func(int) string { return "<html>maintenance</html>" }
	err := e.collect(day(2026, 12, 10))
	if err == nil || !strings.Contains(err.Error(), "IBKR returned something that is not a Flex statement") {
		t.Fatalf("err = %v", err)
	}
	if len(e.store.Docs) != 0 {
		t.Errorf("%d documents stored", len(e.store.Docs))
	}
}

func TestTokenNeverInError(t *testing.T) {
	e := setup(t)
	e.srv.Close() // every request now fails at the network level
	err := e.collect(day(2026, 12, 10))
	if err == nil {
		t.Fatal("no error")
	}
	if strings.Contains(err.Error(), token) {
		t.Errorf("token in error: %v", err)
	}
	if source.ClassOf(err) != source.ClassUnavailable {
		t.Errorf("class %s", source.ClassOf(err))
	}
	e2 := setup(t)
	e2.flex.send = func(int) string { return failBody("1015", "Token "+token+" is invalid.") }
	if err := e2.collect(day(2026, 12, 10)); err == nil || strings.Contains(err.Error(), token) {
		t.Errorf("token echoed by the broker reached the error: %v", err)
	}
}

// A complete HTTP answer can still carry a cut-off statement.
func TestTruncatedStatementIsNotStored(t *testing.T) {
	e := setup(t)
	statement, _ := os.ReadFile("testdata/statement.xml")
	cut := string(statement[:len(statement)/2])
	e.flex.get = func(int) string { return cut }
	err := e.collect(day(2026, 12, 10))
	if err == nil || !strings.Contains(err.Error(), "not a Flex statement") || source.ClassOf(err) != source.ClassBadResponse {
		t.Fatalf("err %v", err)
	}
	if len(e.store.Docs) != 0 {
		t.Errorf("%d documents stored", len(e.store.Docs))
	}
}

// A backfill that failed part-way must not ask again for years it has.
func TestBackfillSkipsStoredWindows(t *testing.T) {
	e := setup(t)
	yesterday := day(2026, 12, 16)
	e.conn.Settings["opened_on"] = yesterday.AddDate(0, 0, -799).Format(time.DateOnly)
	e.store.HasEndpoints = map[string]bool{"flex": true}
	if err := e.collect(time.Time{}); err != nil {
		t.Fatal(err)
	}
	// Three windows; the first two are stored, the last one (still open:
	// it ends yesterday and grows every day) is always fetched.
	if len(e.flex.sends) != 1 || e.flex.sends[0].Get("td") != "20261216" {
		t.Errorf("%d requests, want only the last window: %v", len(e.flex.sends), e.flex.sends)
	}
}
