package source

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/johnbuluba/stonksnitch/internal/logging"
)

// Version is put into the User-Agent; the command sets it at start-up.
var Version = "dev"

// ErrNotAllowed is returned, before anything is sent, for a request outside
// a client's allowlist.
var ErrNotAllowed = errors.New("request not in the read-only allowlist")

// MaxBody is the largest response a client reads.
const MaxBody = 64 << 20

const (
	maxAttempts      = 4
	firstBackoff     = 2 * time.Second
	defaultRetry429  = time.Minute
	maxRetryAfter    = 5 * time.Minute
	defaultHTTPLimit = 2 * time.Minute
)

// Rule allows one method on one path of the base URL's host. Path is the
// full path, base path included. A path ending in "/*" allows everything
// below it.
type Rule struct {
	Method string
	Path   string
}

func (r Rule) matches(method, p string) bool {
	if !strings.EqualFold(r.Method, method) {
		return false
	}
	if prefix, ok := strings.CutSuffix(r.Path, "/*"); ok {
		return strings.HasPrefix(p, prefix+"/") && len(p) > len(prefix)+1
	}
	return r.Path == p
}

// Request is one call to a broker. Path is relative to the client's base URL.
type Request struct {
	Method string
	Path   string
	Query  url.Values
	Header http.Header
	// HeaderFunc, when set, is called for every attempt and its headers
	// are added to Header: for values that must be fresh each time, such
	// as a timestamped signature or a request id.
	HeaderFunc func() http.Header
	Body       []byte
}

// Response is a broker's answer, whatever its status.
type Response struct {
	Status int
	Header http.Header
	Body   []byte
}

// Client is the only way a source talks to its broker. It refuses anything
// outside its allowlist, never follows redirects, retries what is worth
// retrying, caps the response size, and logs and counts every attempt
// without ever logging a query string, a header or a body.
type Client struct {
	kind   string
	base   *url.URL
	allow  []Rule
	redact *logging.Redactor
	hc     *http.Client
	sleep  func(context.Context, time.Duration) error
}

// NewClient returns a client for one broker. kind labels its logs and
// metrics. hc may be nil.
func NewClient(kind, baseURL string, allow []Rule, redact *logging.Redactor, hc *http.Client) (*Client, error) {
	base, err := url.Parse(baseURL)
	if err != nil || base.Scheme == "" || base.Host == "" {
		return nil, Errorf(ClassConfig, "base URL %q is not an absolute URL", redact.String(baseURL))
	}
	if base.Scheme != "https" && base.Scheme != "http" {
		return nil, Errorf(ClassConfig, "base URL scheme %q is not http or https", base.Scheme)
	}
	// Keys travel in headers and query strings: plain http is accepted for
	// this machine only (tests, a local proxy).
	if base.Scheme == "http" && !loopback(base.Hostname()) {
		return nil, Errorf(ClassConfig, "base URL %s must use https", base.Host)
	}
	if hc == nil {
		hc = &http.Client{Timeout: defaultHTTPLimit}
	} else {
		clone := *hc
		hc = &clone
	}
	hc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &Client{kind: kind, base: base, allow: allow, redact: redact, hc: hc, sleep: sleepContext}, nil
}

// SetSleep replaces how the client waits between retries; sources pass
// their own wait function so that tests do not sleep.
func (c *Client) SetSleep(fn func(context.Context, time.Duration) error) { c.sleep = fn }

// Sleep waits for d or until ctx ends.
func Sleep(ctx context.Context, d time.Duration) error { return sleepContext(ctx, d) }

func loopback(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func sleepContext(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// resolve returns the final URL of a request, or ErrNotAllowed.
func (c *Client) resolve(r Request) (*url.URL, error) {
	ref, err := url.Parse(r.Path)
	if err != nil || ref.Scheme != "" || ref.Host != "" || ref.RawQuery != "" || ref.Fragment != "" {
		return nil, ErrNotAllowed
	}
	u := *c.base
	u.Path = path.Clean("/" + strings.TrimSuffix(c.base.Path, "/") + "/" + ref.Path)
	u.RawPath = ""
	u.RawQuery = r.Query.Encode()
	for _, rule := range c.allow {
		if rule.matches(r.Method, u.Path) {
			return &u, nil
		}
	}
	return nil, ErrNotAllowed
}

// Do sends a request and returns the answer whatever its status; the source
// decides what a status means. It returns an error only when the request
// was refused, no answer arrived after the retries, or the answer was too
// large.
func (c *Client) Do(ctx context.Context, r Request) (*Response, error) {
	log := logging.From(ctx).With("method", r.Method, "host", c.base.Host)
	u, err := c.resolve(r)
	if err != nil {
		log.Error("blocked by read-only allowlist", "path", c.redact.String(r.Path))
		return nil, Classify(ClassInternal, fmt.Errorf("%s %s: %w", r.Method, c.redact.String(r.Path), err))
	}
	log = log.With("path", u.Path)

	backoff := firstBackoff
	for attempt := 1; ; attempt++ {
		start := time.Now()
		resp, err := c.once(ctx, r, u)
		d := time.Since(start)
		status := 0
		if resp != nil {
			status = resp.Status
		}
		if obs := currentObserver(); obs != nil {
			obs.BrokerRequest(c.kind, r.Method, status, d)
		}

		var reason string
		var wait time.Duration
		switch {
		case err != nil && ClassOf(err) == ClassBadResponse:
			log.Error("broker request failed", "attempt", attempt, "duration", d.String(), "err", err)
			return nil, err
		case err != nil:
			log.Debug("broker request", "attempt", attempt, "duration", d.String(), "err", c.redact.Error(err))
			reason, wait = "network", backoff
		default:
			log.Debug("broker request", "status", status, "bytes", len(resp.Body), "duration", d.String(), "attempt", attempt)
			switch status {
			case http.StatusTooManyRequests:
				reason, wait = "429", retryAfter(resp.Header)
			case http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
				reason, wait = "5xx", backoff
			default:
				return resp, nil
			}
		}

		if attempt == maxAttempts || ctx.Err() != nil {
			if err != nil {
				return nil, Classify(ClassUnavailable, fmt.Errorf("%s %s: %w", r.Method, u.Path, c.redact.Error(err)))
			}
			return resp, nil
		}
		log.Warn("retrying broker request", "reason", reason, "wait", wait.String(), "attempt", attempt)
		if obs := currentObserver(); obs != nil {
			obs.BrokerRetry(c.kind, reason)
		}
		if serr := c.sleep(ctx, wait); serr != nil {
			return nil, Classify(ClassUnavailable, fmt.Errorf("%s %s: %w", r.Method, u.Path, serr))
		}
		if reason != "429" {
			backoff *= 2
		}
	}
}

// retryAfter reads a Retry-After header given in seconds.
func retryAfter(h http.Header) time.Duration {
	if n, err := strconv.Atoi(strings.TrimSpace(h.Get("Retry-After"))); err == nil && n > 0 {
		// A broker asking for an hour would park the sync as "running"
		// for hours; give up sooner and let the next sync try again.
		return min(time.Duration(n)*time.Second, maxRetryAfter)
	}
	return defaultRetry429
}

func (c *Client) once(ctx context.Context, r Request, u *url.URL) (*Response, error) {
	var body io.Reader
	if r.Body != nil {
		body = bytes.NewReader(r.Body)
	}
	req, err := http.NewRequestWithContext(ctx, strings.ToUpper(r.Method), u.String(), body)
	if err != nil {
		return nil, err
	}
	for name, values := range r.Header {
		req.Header[http.CanonicalHeaderKey(name)] = values
	}
	if r.HeaderFunc != nil {
		for name, values := range r.HeaderFunc() {
			req.Header[http.CanonicalHeaderKey(name)] = values
		}
	}
	if req.Header.Get("User-Agent") == "" {
		req.Header.Set("User-Agent", "stonksnitch/"+Version)
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		// net/http wraps the cause with the whole URL; the query string
		// may hold a key, and the caller already names the request.
		var urlErr *url.Error
		if errors.As(err, &urlErr) {
			return nil, urlErr.Err
		}
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(resp.Body, MaxBody+1))
	if err != nil {
		return nil, err
	}
	if len(data) > MaxBody {
		return nil, Errorf(ClassBadResponse, "%s %s: response larger than 64 MiB", r.Method, u.Path)
	}
	return &Response{Status: resp.StatusCode, Header: resp.Header, Body: data}, nil
}
