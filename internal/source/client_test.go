package source

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/johnbuluba/stonksnitch/internal/logging"
)

var ctx = context.Background()

// testClient returns a client for srv whose waits are recorded, not slept.
func testClient(t *testing.T, base string, allow []Rule, redact *logging.Redactor) (*Client, *[]time.Duration) {
	t.Helper()
	c, err := NewClient("testkind", base, allow, redact, nil)
	if err != nil {
		t.Fatal(err)
	}
	var sleeps []time.Duration
	c.sleep = func(_ context.Context, d time.Duration) error {
		sleeps = append(sleeps, d)
		return nil
	}
	return c, &sleeps
}

func TestDoRefusesOutsideAllowlist(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { calls.Add(1) }))
	defer srv.Close()
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { calls.Add(1) }))
	defer other.Close()

	c, _ := testClient(t, srv.URL, []Rule{{Method: "GET", Path: "/a"}}, nil)
	for _, r := range []Request{
		{Method: "POST", Path: "/a"},
		{Method: "GET", Path: "/b"},
		{Method: "GET", Path: "/a/../b"},
		{Method: "GET", Path: "/a/x"},
		{Method: "GET", Path: other.URL + "/a"},
		{Method: "GET", Path: "//" + strings.TrimPrefix(other.URL, "http://") + "/a"},
	} {
		_, err := c.Do(ctx, r)
		if !errors.Is(err, ErrNotAllowed) {
			t.Errorf("%s %s: err = %v, want ErrNotAllowed", r.Method, r.Path, err)
		}
		if ClassOf(err) != ClassInternal {
			t.Errorf("%s %s: class %s", r.Method, r.Path, ClassOf(err))
		}
	}
	if n := calls.Load(); n != 0 {
		t.Errorf("%d requests reached a server", n)
	}
	if _, err := c.Do(ctx, Request{Method: "GET", Path: "/a"}); err != nil {
		t.Errorf("allowed request failed: %v", err)
	}
	if n := calls.Load(); n != 1 {
		t.Errorf("allowed request: %d calls", n)
	}
}

func TestDoBasePathAndWildcardRule(t *testing.T) {
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { got = append(got, r.URL.Path) }))
	defer srv.Close()
	c, _ := testClient(t, srv.URL+"/base", []Rule{{Method: "GET", Path: "/base/api/*"}, {Method: "GET", Path: "/base/one"}}, nil)
	for path, ok := range map[string]bool{"/api/x/y": true, "/one": true, "/apix": false, "/api": false, "/two": false} {
		_, err := c.Do(ctx, Request{Method: "GET", Path: path})
		if ok != (err == nil) {
			t.Errorf("%s: err = %v, allowed want %v", path, err, ok)
		}
	}
	if len(got) != 2 {
		t.Errorf("server saw %v", got)
	}
	for _, p := range got {
		if !strings.HasPrefix(p, "/base/") {
			t.Errorf("request path %s lost the base path", p)
		}
	}
}

func TestDoSendsQueryHeadersBodyAndUserAgent(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		w.Header().Set("X-Echo", r.URL.Query().Get("q")+"|"+r.Header.Get("X-Key")+"|"+string(body)+"|"+r.Header.Get("User-Agent"))
		w.WriteHeader(http.StatusTeapot)
		_, _ = w.Write([]byte("short and stout"))
	}))
	defer srv.Close()
	c, _ := testClient(t, srv.URL, []Rule{{Method: "POST", Path: "/p"}}, nil)
	resp, err := c.Do(ctx, Request{Method: "POST", Path: "/p", Query: url.Values{"q": {"v"}},
		Header: http.Header{"X-Key": {"k"}}, Body: []byte("payload")})
	if err != nil {
		t.Fatal(err)
	}
	if resp.Status != http.StatusTeapot || string(resp.Body) != "short and stout" {
		t.Errorf("status %d body %q", resp.Status, resp.Body)
	}
	if got, want := resp.Header.Get("X-Echo"), "v|k|payload|stonksnitch/"+Version; got != want {
		t.Errorf("echo %q, want %q", got, want)
	}
}

func TestDoRetries429WithRetryAfter(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if calls.Add(1) == 1 {
			w.Header().Set("Retry-After", "7")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		_, _ = w.Write([]byte("ok"))
	}))
	defer srv.Close()
	c, sleeps := testClient(t, srv.URL, []Rule{{Method: "GET", Path: "/a"}}, nil)
	resp, err := c.Do(ctx, Request{Method: "GET", Path: "/a"})
	if err != nil || string(resp.Body) != "ok" {
		t.Fatalf("resp %v err %v", resp, err)
	}
	if len(*sleeps) != 1 || (*sleeps)[0] != 7*time.Second {
		t.Errorf("sleeps %v, want [7s]", *sleeps)
	}
}

func TestDo429WithoutRetryAfterWaitsAMinute(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer srv.Close()
	c, sleeps := testClient(t, srv.URL, []Rule{{Method: "GET", Path: "/a"}}, nil)
	resp, err := c.Do(ctx, Request{Method: "GET", Path: "/a"})
	if err != nil || resp.Status != http.StatusTooManyRequests {
		t.Fatalf("resp %+v err %v", resp, err)
	}
	if len(*sleeps) != 3 || (*sleeps)[0] != time.Minute {
		t.Errorf("sleeps %v, want three of 1m", *sleeps)
	}
}

func TestDoRetries5xxThenGivesUp(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()
	c, sleeps := testClient(t, srv.URL, []Rule{{Method: "GET", Path: "/a"}}, nil)
	resp, err := c.Do(ctx, Request{Method: "GET", Path: "/a"})
	if err != nil || resp.Status != http.StatusServiceUnavailable {
		t.Fatalf("resp %+v err %v", resp, err)
	}
	if calls.Load() != 4 {
		t.Errorf("%d attempts, want 4", calls.Load())
	}
	want := []time.Duration{2 * time.Second, 4 * time.Second, 8 * time.Second}
	if len(*sleeps) != 3 || (*sleeps)[0] != want[0] || (*sleeps)[1] != want[1] || (*sleeps)[2] != want[2] {
		t.Errorf("sleeps %v, want %v", *sleeps, want)
	}
}

func TestDoStopsWaitingWhenContextEnds(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()
	c, err := NewClient("testkind", srv.URL, []Rule{{Method: "GET", Path: "/a"}}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	cctx, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err = c.Do(cctx, Request{Method: "GET", Path: "/a"})
	if err == nil || time.Since(start) > time.Second {
		t.Errorf("err %v after %v", err, time.Since(start))
	}
}

func TestDoCapsBody(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		chunk := bytes.Repeat([]byte("x"), 1<<20)
		for i := 0; i < (MaxBody>>20)+1; i++ {
			if _, err := w.Write(chunk); err != nil {
				return
			}
		}
	}))
	defer srv.Close()
	c, _ := testClient(t, srv.URL, []Rule{{Method: "GET", Path: "/a"}}, nil)
	_, err := c.Do(ctx, Request{Method: "GET", Path: "/a"})
	if err == nil || !strings.Contains(err.Error(), "response larger than 64 MiB") {
		t.Fatalf("err = %v", err)
	}
	if ClassOf(err) != ClassBadResponse {
		t.Errorf("class %s", ClassOf(err))
	}
}

func closedPort(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	_ = l.Close()
	return "http://" + addr
}

func TestDoErrorsAreRedactedAndClassified(t *testing.T) {
	c, sleeps := testClient(t, closedPort(t), []Rule{{Method: "GET", Path: "/a"}}, logging.NewRedactor("supersecrettoken"))
	_, err := c.Do(ctx, Request{Method: "GET", Path: "/a", Query: url.Values{"t": {"supersecrettoken"}}})
	if err == nil {
		t.Fatal("no error")
	}
	// The message names the request and the cause, never the URL: its
	// query string holds the token.
	if strings.Contains(err.Error(), "supersecrettoken") || strings.Contains(err.Error(), "t=") || strings.Contains(err.Error(), "http://") {
		t.Errorf("error carries the URL: %v", err)
	}
	if !strings.Contains(err.Error(), "GET /a: ") || !strings.Contains(err.Error(), "connect") {
		t.Errorf("error does not say what failed: %v", err)
	}
	if ClassOf(err) != ClassUnavailable {
		t.Errorf("class %s, want unavailable", ClassOf(err))
	}
	if len(*sleeps) != 3 {
		t.Errorf("network error retried %d times, want 3", len(*sleeps))
	}
}

func TestDoLogsWithoutQueryOrHeaders(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if calls.Add(1) == 1 {
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(http.StatusTooManyRequests)
		}
	}))
	defer srv.Close()
	var buf bytes.Buffer
	lctx := logging.Into(ctx, slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	c, _ := testClient(t, srv.URL, []Rule{{Method: "GET", Path: "/a"}}, nil)
	_, err := c.Do(lctx, Request{Method: "GET", Path: "/a", Query: url.Values{"t": {"supersecrettoken"}},
		Header: http.Header{"X-Api-Key": {"anothersecret"}}, Body: nil})
	if err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	for _, secret := range []string{"supersecrettoken", "anothersecret"} {
		if strings.Contains(out, secret) {
			t.Errorf("log contains %s: %s", secret, out)
		}
	}
	if strings.Contains(out, "kind=") {
		t.Errorf("the client adds kind, which the sync's logger already carries: %s", out)
	}
	for _, want := range []string{"path=/a", "status=200", "status=429", "method=GET", "attempt=2"} {
		if !strings.Contains(out, want) {
			t.Errorf("log lacks %s: %s", want, out)
		}
	}
	if n := strings.Count(out, "level=WARN"); n != 1 {
		t.Errorf("%d WARN lines, want 1: %s", n, out)
	}

	buf.Reset()
	_, _ = c.Do(lctx, Request{Method: "DELETE", Path: "/a"})
	if !strings.Contains(buf.String(), "level=ERROR") || !strings.Contains(buf.String(), "blocked by read-only allowlist") {
		t.Errorf("refusal not logged at error: %s", buf.String())
	}
}

type fakeObserver struct {
	requests []string
	retries  []string
}

func (o *fakeObserver) BrokerRequest(kind, method string, status int, _ time.Duration) {
	o.requests = append(o.requests, kind+" "+method+" "+http.StatusText(status))
}
func (o *fakeObserver) BrokerRetry(kind, reason string) {
	o.retries = append(o.retries, kind+" "+reason)
}

func TestObserverCalled(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if calls.Add(1) == 1 {
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(http.StatusTooManyRequests)
		}
	}))
	defer srv.Close()
	obs := &fakeObserver{}
	SetObserver(obs)
	defer SetObserver(nil)
	c, _ := testClient(t, srv.URL, []Rule{{Method: "GET", Path: "/a"}}, nil)
	if _, err := c.Do(ctx, Request{Method: "GET", Path: "/a"}); err != nil {
		t.Fatal(err)
	}
	if len(obs.requests) != 2 || obs.requests[0] != "testkind GET Too Many Requests" || obs.requests[1] != "testkind GET OK" {
		t.Errorf("requests %v", obs.requests)
	}
	if len(obs.retries) != 1 || obs.retries[0] != "testkind 429" {
		t.Errorf("retries %v", obs.retries)
	}
}

// A redirect could carry the broker keys (sent as custom headers) to another
// host, so redirects are returned to the caller, not followed.
func TestDoDoesNotFollowRedirects(t *testing.T) {
	var elsewhere atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { elsewhere.Add(1) }))
	defer other.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+"/a", http.StatusFound)
	}))
	defer srv.Close()
	c, _ := testClient(t, srv.URL, []Rule{{Method: "GET", Path: "/a"}}, nil)
	resp, err := c.Do(ctx, Request{Method: "GET", Path: "/a", Header: http.Header{"X-Api-Key": {"k"}}})
	if err != nil || resp.Status != http.StatusFound {
		t.Fatalf("resp %+v err %v", resp, err)
	}
	if elsewhere.Load() != 0 {
		t.Error("redirect was followed")
	}
}

// Signatures and request ids must be fresh on every attempt.
func TestDoBuildsHeadersPerAttempt(t *testing.T) {
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.Header.Get("X-Attempt"))
		if len(seen) < 3 {
			w.WriteHeader(http.StatusServiceUnavailable)
		}
	}))
	defer srv.Close()
	c, _ := testClient(t, srv.URL, []Rule{{Method: "GET", Path: "/a"}}, nil)
	n := 0
	_, err := c.Do(ctx, Request{Method: "GET", Path: "/a", Header: http.Header{"X-Static": {"s"}},
		HeaderFunc: func() http.Header { n++; return http.Header{"X-Attempt": {strconv.Itoa(n)}} }})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(seen, ",") != "1,2,3" {
		t.Errorf("attempt headers %v, want 1,2,3", seen)
	}
}

func TestDoCapsRetryAfter(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if calls.Add(1) == 1 {
			w.Header().Set("Retry-After", "3600")
			w.WriteHeader(http.StatusTooManyRequests)
		}
	}))
	defer srv.Close()
	c, sleeps := testClient(t, srv.URL, []Rule{{Method: "GET", Path: "/a"}}, nil)
	if _, err := c.Do(ctx, Request{Method: "GET", Path: "/a"}); err != nil {
		t.Fatal(err)
	}
	if len(*sleeps) != 1 || (*sleeps)[0] != 5*time.Minute {
		t.Errorf("sleeps %v, want [5m0s]", *sleeps)
	}
}

// Keys must not travel in clear text; plain http is for tests on this machine.
func TestPlainHTTPOnlyOnLoopback(t *testing.T) {
	for base, ok := range map[string]bool{"http://127.0.0.1:1/x": true, "http://localhost:1": true, "http://[::1]:1": true,
		"https://api.example.com": true, "http://api.example.com": false, "http://192.168.1.5:8080": false} {
		_, err := NewClient("k", base, nil, nil, nil)
		if ok != (err == nil) {
			t.Errorf("%s: err = %v", base, err)
		}
	}
}
