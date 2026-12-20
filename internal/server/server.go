// Package server is stonksnitch's HTTP side: probes, metrics, the status
// page and the API.
package server

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"html/template"
	"log/slog"
	"net/http"
	"runtime/debug"
	"strings"
	"time"

	"github.com/johnbuluba/stonksnitch/api"
	"github.com/swaggest/swgui/v5emb"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	"github.com/johnbuluba/stonksnitch/internal/engine"
	"github.com/johnbuluba/stonksnitch/internal/logging"
	"github.com/johnbuluba/stonksnitch/internal/sink"
	"github.com/johnbuluba/stonksnitch/internal/store"
)

// Engine is what the server needs of the sync engine.
type Engine interface {
	// SyncInBackground starts a sync that the engine tracks and records.
	SyncInBackground(ctx context.Context, name string)
	Statuses(ctx context.Context) ([]engine.Status, error)
	// Import stores a file downloaded from the broker and has it read.
	Import(ctx context.Context, name, filename string, content []byte) (id int64, isNew bool, err error)
}

// Raw is what the server needs of the store.
type Raw interface {
	Ping(ctx context.Context) error
	ListRaw(ctx context.Context, connection, endpoint string, limit int) ([]store.RawDocument, error)
	GetRaw(ctx context.Context, id int64) (*store.RawDocument, error)
	RawBytes(ctx context.Context, connection string) (int64, error)
}

// Sinks is what the server needs of the sink runner.
type Sinks interface {
	Statuses() []sink.Status
}

// Deps is everything the server is built from.
type Deps struct {
	Engine Engine
	Raw    Raw
	// Sinks reports the sinks; nil when there are none.
	Sinks Sinks
	// Data is the normalised data; nil leaves the money endpoints out.
	Data Data
	// ReadToken and AdminToken are the API's bearer tokens. An empty token
	// matches nothing: without tokens the API is closed.
	ReadToken  string
	AdminToken string
	Version    string
	Registry   *prometheus.Registry
	Metrics    *Metrics
	Log        *slog.Logger
	// Background is the context of syncs started through the API; it must
	// outlive the request that started them.
	Background context.Context
	// Now is the clock; nil means time.Now.
	Now func() time.Time
}

const (
	// keyWarningDays is how long before a key expires it counts as a problem.
	keyWarningDays = 14
	defaultRawList = 50
	maxRawList     = 500
)

//go:embed status.html
var statusHTML string

var statusTemplate = template.Must(template.New("status").Parse(statusHTML))

type server struct {
	Deps
}

// New returns the HTTP handler.
func New(d Deps) http.Handler {
	if d.Now == nil {
		d.Now = time.Now
	}
	if d.Log == nil {
		d.Log = slog.Default()
	}
	if d.Background == nil {
		d.Background = context.Background()
	}
	s := &server{Deps: d}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok\n")) })
	mux.HandleFunc("GET /readyz", s.ready)
	mux.Handle("GET /metrics", s.metricsHandler())
	mux.HandleFunc("GET /{$}", s.statusPage)
	s.register(mux)
	// The description of the API and a page to read and try it on. Both
	// are open, like the description in the repository; a call made from
	// the page needs a token like any other.
	mux.HandleFunc("GET /api/v1/openapi.yaml", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/yaml; charset=utf-8")
		_, _ = w.Write(api.Spec)
	})
	mux.Handle("GET /api/docs/", v5emb.New("stonksnitch API", "/api/v1/openapi.yaml", "/api/docs/"))
	if d.Data != nil {
		mux.HandleFunc("POST /login", s.login)
		mux.HandleFunc("POST /logout", s.logout)
	}
	return s.observe(mux)
}

// ---- middleware

type recorder struct {
	http.ResponseWriter
	status int
	bytes  int
}

func (r *recorder) WriteHeader(status int) {
	if r.status == 0 {
		r.status = status
	}
	r.ResponseWriter.WriteHeader(status)
}

func (r *recorder) Write(p []byte) (int, error) {
	if r.status == 0 {
		r.status = http.StatusOK
	}
	n, err := r.ResponseWriter.Write(p)
	r.bytes += n
	return n, err
}

type refusedKey struct{}

// observe gives every request an id and a logger, recovers panics, and
// logs and counts the request. It never logs a query string or a token.
func (s *server) observe(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		id := requestID()
		log := s.Log.With("request_id", id)
		refused := false
		ctx := context.WithValue(logging.Into(r.Context(), log), refusedKey{}, &refused)
		r = r.WithContext(ctx)
		rec := &recorder{ResponseWriter: w}
		rec.Header().Set("X-Request-Id", id)

		func() {
			defer func() {
				if p := recover(); p != nil {
					log.Error("panic in a request handler", "panic", fmt.Sprint(p), "stack", string(debug.Stack()))
					if rec.status == 0 {
						http.Error(rec, "internal error", http.StatusInternalServerError)
					}
				}
			}()
			next.ServeHTTP(rec, r)
		}()

		if rec.status == 0 {
			rec.status = http.StatusOK
		}
		route := r.Pattern
		if route == "" {
			route = "other"
		}
		if s.Metrics != nil {
			s.Metrics.httpRequest(route, rec.status)
		}
		attrs := []any{"method", r.Method, "path", r.URL.Path, "status", rec.status, "bytes", rec.bytes,
			"duration", time.Since(start).Round(time.Microsecond).String(), "remote", r.RemoteAddr}
		switch {
		case refused:
			log.Warn("request", append(attrs, "auth", "refused")...)
		case r.URL.Path == "/healthz" || r.URL.Path == "/readyz" || r.URL.Path == "/metrics":
			log.Debug("request", attrs...)
		default:
			log.Info("request", attrs...)
		}
	})
}

func requestID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// auth requires a bearer token of at least the given level.
func (s *server) auth(level access, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		token, isBearer := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		allowed := isBearer && (matches(token, s.AdminToken) || (level == read && matches(token, s.ReadToken)))
		if !allowed {
			if flag, ok := r.Context().Value(refusedKey{}).(*bool); ok {
				*flag = true
			}
			w.Header().Set("WWW-Authenticate", "Bearer")
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "a valid bearer token is required"})
			return
		}
		next(w, r)
	}
}

// matches compares in constant time; an unset token matches nothing.
func matches(presented, configured string) bool {
	if configured == "" || presented == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(presented), []byte(configured)) == 1
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (s *server) fail(w http.ResponseWriter, r *http.Request, what string, err error) {
	logging.From(r.Context()).Error(what, "err", err)
	writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal error"})
}

// ---- probes and metrics

func (s *server) ready(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	if err := s.Raw.Ping(ctx); err != nil {
		logging.From(r.Context()).Warn("not ready: the database does not answer", "err", err)
		http.Error(w, "database unavailable", http.StatusServiceUnavailable)
		return
	}
	_, _ = w.Write([]byte("ok\n"))
}

func (s *server) metricsHandler() http.Handler {
	if s.Registry == nil {
		return http.NotFoundHandler()
	}
	exporter := promhttp.HandlerFor(s.Registry, promhttp.HandlerOpts{})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.Metrics != nil {
			// A database that is down must not take the process metrics
			// with it: keep the last state, say so in the log, and in a
			// gauge for the alerts.
			pctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
			s.Metrics.setDatabaseUp(s.Raw.Ping(pctx) == nil)
			cancel()
			if s.Data != nil {
				s.Metrics.setData(r.Context(), s.Data)
			}
			if statuses, err := s.Engine.Statuses(r.Context()); err != nil {
				logging.From(r.Context()).Warn("metrics: connection state not refreshed", "err", err)
			} else {
				sizes := make(map[string]int64, len(statuses))
				for _, st := range statuses {
					if n, err := s.Raw.RawBytes(r.Context(), st.Name); err == nil {
						sizes[st.Name] = n
					}
				}
				s.Metrics.setState(statuses, sizes)
			}
		}
		exporter.ServeHTTP(w, r)
	})
}

// ---- how a status reads

// view is a connection's status in words, shared by the page and the API.
type view struct {
	State  string // "ok", "running", "not configured", "key problem", …
	Tone   string // ok, bad, warn or idle
	Detail string
}

func describe(st engine.Status) view {
	switch {
	case st.Problem != "":
		return view{"not configured", "idle", st.Problem}
	case st.Running:
		return view{"running", "ok", ""}
	case st.LastRun == nil:
		return view{"waiting for the first sync", "idle", ""}
	case st.ErrorClass == "":
		return view{"ok", "ok", ""}
	}
	detail := st.LastRun.Error
	if st.LastRun.OK == nil {
		detail = "the last sync did not finish: its end was never recorded"
	}
	switch st.ErrorClass {
	case "auth":
		return view{"key problem", "bad", detail}
	case "config":
		return view{"settings problem", "bad", detail}
	case "unavailable", "rate_limited":
		return view{"broker unavailable", "warn", detail}
	case "bad_response":
		return view{"unexpected answer", "bad", detail}
	}
	return view{"failed", "bad", detail}
}

// describeSink is a sink's status in words.
func describeSink(st sink.Status) view {
	switch {
	case st.Problem != "":
		return view{"not configured", "idle", st.Problem}
	case st.LastRun.IsZero():
		return view{"waiting for the first run", "idle", ""}
	case !st.OK:
		return view{"failed", "bad", st.Error}
	case st.Note != "":
		return view{"ok", "warn", st.Note}
	}
	return view{"ok", "ok", ""}
}

// sinkStatuses is every sink's status; none without a runner.
func (s *server) sinkStatuses() []sink.Status {
	if s.Sinks == nil {
		return nil
	}
	return s.Sinks.Statuses()
}

// keyDays returns how many whole days remain until the key expires.
func keyDays(expires, now time.Time) int {
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	return int(expires.Sub(today).Hours() / 24)
}

// ---- status page

type pageRow struct {
	Name, Broker, State, Tone, Detail, Since string
	LastOK, NextDue                          string
	Documents                                int
	KeyDate, KeyIn, KeyTone                  string
}

// pageSink is a sink as the status page shows it.
type pageSink struct {
	Name, Kind, State, Tone, Detail, LastSuccess string
}

const pageTime = "2006-01-02 15:04"

func (s *server) statusPage(w http.ResponseWriter, r *http.Request) {
	statuses, err := s.Engine.Statuses(r.Context())
	if err != nil {
		logging.From(r.Context()).Error("status page: reading the connections failed", "err", err)
		http.Error(w, "The status is not available right now: the database does not answer.", http.StatusInternalServerError)
		return
	}
	now := s.Now().UTC()
	data := struct {
		Rows         []pageRow
		Version, Now string
		// CanLogIn is set when there is money to show; Overview is it,
		// for a browser that logged in.
		CanLogIn, LoginFailed bool
		Overview              *pageOverview
		Sinks                 []pageSink
	}{Version: s.Version, Now: now.Format(pageTime)}
	if s.Data != nil {
		data.CanLogIn = true
		data.LoginFailed = r.URL.Query().Get("login") == "failed"
		if s.loggedIn(r) {
			overview, err := s.pageOverview(r.Context())
			if err != nil {
				logging.From(r.Context()).Error("status page: reading the overview failed", "err", err)
				overview = &pageOverview{}
			}
			data.Overview = overview
		}
	}
	for _, st := range s.sinkStatuses() {
		v := describeSink(st)
		row := pageSink{Name: st.Name, Kind: st.Kind, State: v.State, Tone: v.Tone, Detail: v.Detail, LastSuccess: "never"}
		// The tool's error may name an account: for a logged-in browser.
		if !st.OK && st.Problem == "" && data.Overview == nil && row.Detail != "" {
			row.Detail = ""
			if data.CanLogIn {
				row.Detail = "log in to see why"
			}
		}
		if !st.LastSuccess.IsZero() {
			row.LastSuccess = st.LastSuccess.UTC().Format(pageTime)
		}
		data.Sinks = append(data.Sinks, row)
	}
	for _, st := range statuses {
		v := describe(st)
		row := pageRow{Name: st.Name, Broker: st.KindName, State: v.State, Tone: v.Tone, Detail: v.Detail,
			Documents: st.RawCount, LastOK: "never", NextDue: "—"}
		// What a broker wrote in an error may name the account or its
		// owner: it is shown to a logged-in browser only. Our own texts
		// (not configured, did not finish) are shown to everyone.
		if st.Problem == "" && st.ErrorClass != "" && st.LastRun != nil && st.LastRun.OK != nil && data.Overview == nil {
			row.Detail = ""
			if data.CanLogIn {
				row.Detail = "log in to see the broker's message"
			}
		}
		if row.Broker == "" {
			row.Broker = st.Kind
		}
		if st.LastOK != nil {
			row.LastOK = st.LastOK.UTC().Format(pageTime)
		}
		switch {
		case st.Running:
			row.NextDue = "now"
		case st.NextDue != nil && !st.NextDue.After(now):
			row.NextDue = "due"
		case st.NextDue != nil:
			row.NextDue = st.NextDue.UTC().Format(pageTime)
		}
		if st.ErrorClass != "" && st.ConsecutiveFailures > 0 {
			row.Since = fmt.Sprintf("failing for %d runs", st.ConsecutiveFailures)
			if st.ConsecutiveFailures == 1 {
				row.Since = "failed on the last run"
			}
		}
		if st.KeyExpiresOn != nil {
			row.KeyDate = st.KeyExpiresOn.Format(time.DateOnly)
			switch days := keyDays(*st.KeyExpiresOn, now); {
			case days < 0:
				row.KeyIn, row.KeyTone = "expired", "bad"
			case days == 0:
				row.KeyIn, row.KeyTone = "expires today", "bad"
			case days == 1:
				row.KeyIn, row.KeyTone = "in 1 day", "warn"
			case days < keyWarningDays:
				row.KeyIn, row.KeyTone = fmt.Sprintf("in %d days", days), "warn"
			default:
				row.KeyIn = fmt.Sprintf("in %d days", days)
			}
		}
		data.Rows = append(data.Rows, row)
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; img-src data:; form-action 'self'")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "no-store")
	if err := statusTemplate.Execute(w, data); err != nil {
		logging.From(r.Context()).Error("status page: rendering failed", "err", err)
	}
}

// ---- API
