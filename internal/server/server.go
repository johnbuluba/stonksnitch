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
	"errors"
	"fmt"
	"github.com/johnbuluba/stonksnitch/internal/source"
	"html/template"
	"io"
	"log/slog"
	"net/http"
	"path"
	"runtime/debug"
	"strconv"
	"strings"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	"github.com/johnbuluba/stonksnitch/internal/engine"
	"github.com/johnbuluba/stonksnitch/internal/logging"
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

// Deps is everything the server is built from.
type Deps struct {
	Engine Engine
	Raw    Raw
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

type access int

const (
	open access = iota
	read
	admin
)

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
	mux.HandleFunc("GET /api/v1/connections", s.auth(read, s.connections))
	mux.HandleFunc("GET /api/v1/health", s.auth(read, s.health))
	mux.HandleFunc("POST /api/v1/sync", s.auth(admin, s.sync))
	mux.HandleFunc("POST /api/v1/connections/{name}/statements", s.auth(admin, s.upload))
	mux.HandleFunc("GET /api/v1/raw", s.auth(admin, s.rawList))
	mux.HandleFunc("GET /api/v1/raw/{id}", s.auth(admin, s.rawGet))
	if d.Data != nil {
		mux.HandleFunc("GET /api/v1/overview", s.auth(read, s.overview))
		mux.HandleFunc("GET /api/v1/positions", s.auth(read, s.positions))
		mux.HandleFunc("GET /api/v1/cash", s.auth(read, s.cash))
		mux.HandleFunc("GET /api/v1/value-history", s.auth(read, s.valueHistory))
		mux.HandleFunc("GET /api/v1/transactions", s.auth(read, s.transactions))
		mux.HandleFunc("GET /api/v1/holdings", s.auth(read, s.holdings))
		mux.HandleFunc("GET /api/v1/allocation", s.auth(read, s.allocation))
		mux.HandleFunc("GET /api/v1/changes", s.auth(read, s.changes))
		mux.HandleFunc("GET /api/v1/movers", s.auth(read, s.movers))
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
			// with it: keep the last state and say so in the log.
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
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; form-action 'self'")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "no-store")
	if err := statusTemplate.Execute(w, data); err != nil {
		logging.From(r.Context()).Error("status page: rendering failed", "err", err)
	}
}

// ---- API

type apiConnection struct {
	Name                string  `json:"name"`
	Kind                string  `json:"kind"`
	KindName            string  `json:"kind_name"`
	State               string  `json:"state"`
	Problem             string  `json:"problem,omitempty"`
	Running             bool    `json:"running"`
	ErrorClass          string  `json:"error_class,omitempty"`
	Error               string  `json:"error,omitempty"`
	ConsecutiveFailures int     `json:"consecutive_failures"`
	LastRun             *string `json:"last_run"`
	LastSuccess         *string `json:"last_success"`
	NextDue             *string `json:"next_due"`
	RawDocuments        int     `json:"raw_documents"`
	KeyExpiresOn        *string `json:"key_expires_on"`
}

func stamp(t *time.Time) *string {
	if t == nil {
		return nil
	}
	s := t.UTC().Format(time.RFC3339)
	return &s
}

func (s *server) connections(w http.ResponseWriter, r *http.Request) {
	statuses, err := s.Engine.Statuses(r.Context())
	if err != nil {
		s.fail(w, r, "reading the connections failed", err)
		return
	}
	out := make([]apiConnection, 0, len(statuses))
	for _, st := range statuses {
		c := apiConnection{
			Name: st.Name, Kind: st.Kind, KindName: st.KindName, State: describe(st).State, Problem: st.Problem,
			Running: st.Running, ErrorClass: st.ErrorClass, ConsecutiveFailures: st.ConsecutiveFailures,
			LastSuccess: stamp(st.LastOK), NextDue: stamp(st.NextDue), RawDocuments: st.RawCount,
		}
		if st.LastRun != nil {
			c.LastRun = stamp(&st.LastRun.StartedAt)
			if st.ErrorClass != "" {
				c.Error = describe(st).Detail
			}
		}
		if st.KeyExpiresOn != nil {
			day := st.KeyExpiresOn.Format(time.DateOnly)
			c.KeyExpiresOn = &day
		}
		out = append(out, c)
	}
	writeJSON(w, http.StatusOK, out)
}

type healthProblem struct {
	Connection string `json:"connection"`
	Class      string `json:"class"`
	Message    string `json:"message"`
}

// health says in one answer whether anything needs the owner.
func (s *server) health(w http.ResponseWriter, r *http.Request) {
	statuses, err := s.Engine.Statuses(r.Context())
	if err != nil {
		s.fail(w, r, "reading the connections failed", err)
		return
	}
	now := s.Now().UTC()
	problems := []healthProblem{}
	for _, st := range statuses {
		switch {
		case st.Problem != "":
			problems = append(problems, healthProblem{st.Name, "not_configured", st.Problem})
		case st.ErrorClass != "":
			problems = append(problems, healthProblem{st.Name, st.ErrorClass, describe(st).Detail})
		}
		if st.KeyExpiresOn != nil {
			if days := keyDays(*st.KeyExpiresOn, now); days < keyWarningDays {
				msg := fmt.Sprintf("the key expires on %s", st.KeyExpiresOn.Format(time.DateOnly))
				if days < 0 {
					msg = fmt.Sprintf("the key expired on %s", st.KeyExpiresOn.Format(time.DateOnly))
				}
				problems = append(problems, healthProblem{st.Name, "key_expiring", msg})
			}
		}
	}
	if s.Data != nil {
		if rated, err := s.Data.BaseCurrencyHasRates(r.Context()); err == nil && !rated {
			base, _ := s.Data.BaseCurrency(r.Context())
			problems = append(problems, healthProblem{"", "base_currency",
				fmt.Sprintf("the ECB publishes no rate for the base currency %s: amounts in other currencies have no value", base)})
		}
	}
	status := "ok"
	if len(problems) > 0 {
		status = "degraded"
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": status, "problems": problems})
}

// sync starts a sync of one connection, or of every usable one.
func (s *server) sync(w http.ResponseWriter, r *http.Request) {
	statuses, err := s.Engine.Statuses(r.Context())
	if err != nil {
		s.fail(w, r, "reading the connections failed", err)
		return
	}
	want := r.URL.Query().Get("connection")
	var names []string
	found := false
	for _, st := range statuses {
		if want != "" && st.Name != want {
			continue
		}
		found = true
		switch {
		case st.Problem != "":
			if want != "" {
				writeJSON(w, http.StatusConflict, map[string]string{"error": "the connection cannot be used: " + st.Problem})
				return
			}
		case st.Running:
			if want != "" {
				writeJSON(w, http.StatusConflict, map[string]string{"error": "a sync of this connection is already running"})
				return
			}
		default:
			names = append(names, st.Name)
		}
	}
	if want != "" && !found {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "unknown connection"})
		return
	}
	log := logging.From(r.Context())
	for _, name := range names {
		log.Info("sync requested through the API", "connection", name)
		s.Engine.SyncInBackground(s.Background, name)
	}
	if names == nil {
		names = []string{}
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"started": names})
}

type apiRaw struct {
	ID          int64             `json:"id"`
	Connection  string            `json:"connection"`
	Endpoint    string            `json:"endpoint"`
	AccountID   string            `json:"account_id,omitempty"`
	ContentType string            `json:"content_type"`
	PeriodStart *string           `json:"period_start,omitempty"`
	PeriodEnd   *string           `json:"period_end,omitempty"`
	SHA256      string            `json:"sha256"`
	Meta        map[string]string `json:"meta,omitempty"`
	FetchedAt   string            `json:"fetched_at"`
}

func day(t *time.Time) *string {
	if t == nil {
		return nil
	}
	s := t.Format(time.DateOnly)
	return &s
}

func (s *server) rawList(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit := defaultRawList
	if raw := q.Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "limit must be a positive number"})
			return
		}
		limit = min(n, maxRawList)
	}
	docs, err := s.Raw.ListRaw(r.Context(), q.Get("connection"), q.Get("endpoint"), limit)
	if err != nil {
		s.fail(w, r, "listing raw documents failed", err)
		return
	}
	out := make([]apiRaw, 0, len(docs))
	for _, d := range docs {
		out = append(out, apiRaw{
			ID: d.ID, Connection: d.Connection, Endpoint: d.Endpoint, AccountID: d.AccountID, ContentType: d.ContentType,
			PeriodStart: day(d.PeriodStart), PeriodEnd: day(d.PeriodEnd), SHA256: hex.EncodeToString(d.SHA256),
			Meta: d.Meta, FetchedAt: d.FetchedAt.UTC().Format(time.RFC3339),
		})
	}
	writeJSON(w, http.StatusOK, out)
}

// maxUpload is the largest file an upload may be.
const maxUpload = 32 << 20

// upload takes a file downloaded from a broker (an account statement) as
// the body of the request and stores it for the connection.
func (s *server) upload(w http.ResponseWriter, r *http.Request) {
	content, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxUpload))
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeJSON(w, http.StatusRequestEntityTooLarge, map[string]string{"error": fmt.Sprintf("the file is larger than %d MiB", maxUpload>>20)})
			return
		}
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "the upload could not be read"})
		return
	}
	if len(content) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "send the file as the body of the request"})
		return
	}
	// The name is kept for the owner's own reference only.
	filename := path.Base(strings.ReplaceAll(r.URL.Query().Get("filename"), "\\", "/"))
	if filename == "." || filename == "/" {
		filename = ""
	}
	if len(filename) > 200 {
		filename = filename[:200]
	}
	name := r.PathValue("name")
	id, isNew, err := s.Engine.Import(r.Context(), name, filename, content)
	switch {
	case errors.Is(err, engine.ErrUnknownConnection):
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "unknown connection"})
	case errors.Is(err, engine.ErrNoImport):
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
	case err != nil && source.ClassOf(err) == source.ClassBadResponse:
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
	case err != nil:
		s.fail(w, r, "storing the file failed", err)
	default:
		status := http.StatusOK
		if isNew {
			status = http.StatusCreated
		}
		// It is read in the background; the page and /api/v1/status
		// say when a document could not be read.
		writeJSON(w, status, map[string]any{"id": id, "new": isNew, "connection": name})
	}
}

func (s *server) rawGet(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "the id must be a number"})
		return
	}
	doc, err := s.Raw.GetRaw(r.Context(), id)
	if err != nil {
		s.fail(w, r, "reading a raw document failed", err)
		return
	}
	if doc == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "no such document"})
		return
	}
	// Stored bytes come from outside: a browser must not interpret them.
	w.Header().Set("Content-Type", doc.ContentType)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; sandbox")
	w.Header().Set("Content-Disposition", "attachment")
	_, _ = w.Write(doc.Content)
}
