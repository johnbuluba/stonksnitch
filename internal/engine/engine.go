// Package engine runs syncs: one connection at a time through its source,
// recording every run, on demand and on a schedule.
package engine

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/johnbuluba/stonksnitch/internal/config"
	"github.com/johnbuluba/stonksnitch/internal/logging"
	"github.com/johnbuluba/stonksnitch/internal/source"
	"github.com/johnbuluba/stonksnitch/internal/store"
)

// DB is the storage the engine needs; *store.Store implements it.
type DB interface {
	StartRun(ctx context.Context, connection, fingerprint string) (int64, error)
	FinishRun(ctx context.Context, id int64, ok bool, docsNew, docsSeen int, errClass, errText string) error
	CloseOpenRuns(ctx context.Context, errText string) (int, error)
	LastRun(ctx context.Context, connection string) (*store.Run, error)
	LastFinishedRun(ctx context.Context, connection string) (*store.Run, error)
	LastOK(ctx context.Context, connection string) (*time.Time, error)
	AddRaw(ctx context.Context, runID int64, doc store.RawDocument) (id int64, isNew bool, err error)
	HasRaw(ctx context.Context, connection, endpoint string, periodStart, periodEnd time.Time) (bool, error)
	EarliestRaw(ctx context.Context, connection, endpoint string) (*time.Time, error)
	RawCount(ctx context.Context, connection string) (int, error)
	ConsecutiveFailures(ctx context.Context, connection string) (int, error)
	// LockConnection takes the cross-process lock of a connection; ok is
	// false when another process is syncing it.
	LockConnection(ctx context.Context, connection string) (unlock func(), ok bool, err error)
}

var (
	// ErrAlreadyRunning is returned when a connection is asked to sync
	// while it is syncing.
	ErrAlreadyRunning = errors.New("a sync of this connection is already running")
	// ErrUnknownConnection is returned for a name that is not configured.
	ErrUnknownConnection = errors.New("unknown connection")
)

// Status is what is known about one connection.
type Status struct {
	Name     string
	Kind     string
	KindName string // the broker's name, "" for an unknown kind
	// Problem says why the connection cannot be used; "" when it can.
	Problem  string
	Running  bool
	LastRun  *store.Run
	LastOK   *time.Time
	NextDue  *time.Time // nil when the connection cannot be used
	RawCount int
	// ErrorClass is the class of the last run when it failed, else "".
	ErrorClass          string
	ConsecutiveFailures int
	// KeyExpiresOn is the day the key expires at the broker, when the
	// owner configured it.
	KeyExpiresOn *time.Time
	// Interval is how often the connection is synced.
	Interval time.Duration
}

// Hooks are called by the engine; the metrics use them. Any may be nil.
type Hooks struct {
	// RunFinished is called after every run. class is "" for an ok run.
	RunFinished func(conn, kind string, ok bool, class string, d time.Duration, docsNew int)
	// Tick is called on every pass of the scheduler.
	Tick func(now time.Time)
	// Imported is called, in the background, after a file was stored for
	// a connection.
	Imported func(conn string)
}

// ErrNoImport is what Import answers for a broker whose module reads no
// files.
var ErrNoImport = errors.New("this broker has no files to import")

type connection struct {
	cfg        config.Connection
	src        source.Source // nil for an unknown kind
	problem    string
	keyExpires *time.Time

	mu      sync.Mutex
	running bool
}

// Engine syncs the configured connections.
type Engine struct {
	db     DB
	conns  []*connection
	byName map[string]*connection
	redact *logging.Redactor
	log    *slog.Logger

	hooksMu sync.RWMutex
	hooks   Hooks

	// background counts the syncs started by the scheduler and through
	// the API, so that shutdown can wait for them.
	background sync.WaitGroup

	// slots limits how many syncs run at once; nil for no limit.
	slots chan struct{}

	// Replaced in tests.
	now   func() time.Time
	ticks <-chan time.Time
}

const (
	// schedulerPeriod is how often the scheduler looks for due connections.
	schedulerPeriod = 30 * time.Second
	// failureRetry is how soon a failed connection is tried again, unless
	// its interval is shorter or the failure will not go away by itself.
	failureRetry = 30 * time.Minute
	// persistentRetry is the least wait after a refused key or a wrong
	// setting, however short the interval.
	persistentRetry = 6 * time.Hour
)

// New builds an engine. A connection that cannot be used (not configured,
// unknown kind, invalid settings) is kept, reported, and never synced.
func New(db DB, conns []config.Connection, redact *logging.Redactor, log *slog.Logger) *Engine {
	e := &Engine{db: db, byName: map[string]*connection{}, redact: redact, log: log, now: time.Now}
	for _, cfg := range conns {
		c := &connection{cfg: cfg, problem: Problem(cfg)}
		if src, known := source.Get(cfg.Kind); known {
			c.src = src
		}
		if raw := cfg.Settings[source.SettingKeyExpiresOn]; raw != "" {
			if day, err := time.Parse(time.DateOnly, raw); err == nil {
				c.keyExpires = &day
			}
		}
		if c.problem != "" {
			log.Warn("connection cannot be used and will not be synced", "connection", cfg.Name, "kind", cfg.Kind, "problem", c.problem)
		}
		e.conns = append(e.conns, c)
		e.byName[cfg.Name] = c
	}
	return e
}

// Problem says why a connection cannot be used (not configured, unknown
// kind, invalid settings), or "" when it can. serve and config check both
// use it, so they agree.
func Problem(cfg config.Connection) string {
	if cfg.Problem != "" {
		return cfg.Problem
	}
	src, known := source.Get(cfg.Kind)
	if !known {
		return "unknown kind " + cfg.Kind
	}
	if err := source.Validate(src, sourceConnection(cfg, true)); err != nil {
		return err.Error()
	}
	if raw := cfg.Settings[source.SettingKeyExpiresOn]; raw != "" {
		if _, err := time.Parse(time.DateOnly, raw); err != nil {
			return fmt.Sprintf("setting %s %q is not a date like 2027-01-31", source.SettingKeyExpiresOn, raw)
		}
	}
	return ""
}

// sourceConnection is what a source sees of a connection. The settings the
// engine consumes itself are left out unless keepEngineSettings is set.
func sourceConnection(cfg config.Connection, keepEngineSettings bool) source.Connection {
	settings := make(map[string]string, len(cfg.Settings))
	for k, v := range cfg.Settings {
		if k == source.SettingKeyExpiresOn && !keepEngineSettings {
			continue
		}
		settings[k] = v
	}
	return source.Connection{Name: cfg.Name, Kind: cfg.Kind, Settings: settings, Secrets: cfg.Secrets}
}

// SetHooks sets the callbacks.
func (e *Engine) SetHooks(h Hooks) {
	e.hooksMu.Lock()
	defer e.hooksMu.Unlock()
	e.hooks = h
}

func (e *Engine) currentHooks() Hooks {
	e.hooksMu.RLock()
	defer e.hooksMu.RUnlock()
	return e.hooks
}

// Usable lists the connections that can be synced, in configuration order.
func (e *Engine) Usable() []string {
	var names []string
	for _, c := range e.conns {
		if c.problem == "" {
			names = append(names, c.cfg.Name)
		}
	}
	return names
}

// claim marks a connection as syncing in this process; it reports false
// when it already is.
func (c *connection) claim() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.running {
		return false
	}
	c.running = true
	return true
}

func (c *connection) release() {
	c.mu.Lock()
	c.running = false
	c.mu.Unlock()
}

// usable returns a connection that can be synced.
func (e *Engine) usable(name string) (*connection, error) {
	c, ok := e.byName[name]
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrUnknownConnection, name)
	}
	if c.problem != "" {
		return nil, source.Errorf(source.ClassConfig, "connection %s cannot be used: %s", name, c.problem)
	}
	return c, nil
}

// Sync runs one sync of one connection and returns when it is done. The
// error it returns is already recorded and redacted.
func (e *Engine) Sync(ctx context.Context, name string) error {
	c, err := e.usable(name)
	if err != nil {
		return err
	}
	if !c.claim() {
		return fmt.Errorf("%w: %s", ErrAlreadyRunning, name)
	}
	after, err := e.syncClaimed(ctx, c)
	c.release()
	after()
	return err
}

// SetConcurrency limits how many syncs run at once; the others wait their
// turn. Each running sync holds a database connection for its lock, so the
// limit must leave the pool room for the queries. Call it before Start.
func (e *Engine) SetConcurrency(n int) {
	if n > 0 {
		e.slots = make(chan struct{}, n)
	}
}

// syncClaimed syncs a connection this process has claimed. The claim covers
// this process; the database lock covers another one, such as
// `stonksnitch sync` run by hand beside the service. It returns what is to
// run once the caller has released the claim: telling the hooks, which go
// on to read what the sync stored and must not hold the lock meanwhile.
func (e *Engine) syncClaimed(ctx context.Context, c *connection) (after func(), err error) {
	name := c.cfg.Name
	nothing := func() {}
	if e.slots != nil {
		select {
		case e.slots <- struct{}{}:
			defer func() { <-e.slots }()
		case <-ctx.Done():
			return nothing, ctx.Err()
		}
	}
	unlock, ok, err := e.db.LockConnection(ctx, name)
	if err != nil {
		e.log.Error("sync could not start", "connection", name, "err", e.redact.Error(err))
		return nothing, e.redact.Error(err)
	}
	if !ok {
		return nothing, fmt.Errorf("%w (in another process): %s", ErrAlreadyRunning, name)
	}
	defer unlock()
	return e.run(ctx, c)
}

// SyncInBackground starts a sync and returns at once. The connection is
// claimed before it returns, so asking twice in a row starts one sync. The
// sync logs and records its own outcome; Wait waits for it.
func (e *Engine) SyncInBackground(ctx context.Context, name string) {
	c, err := e.usable(name)
	if err != nil {
		e.log.Warn("sync not started", "connection", name, "err", err)
		return
	}
	if !c.claim() {
		e.log.Info("sync skipped: one is already running", "connection", name)
		return
	}
	e.background.Add(1)
	go func() {
		defer e.background.Done()
		after, err := e.syncClaimed(ctx, c)
		c.release()
		after()
		if errors.Is(err, ErrAlreadyRunning) {
			e.log.Info("sync skipped: one is already running in another process", "connection", name)
		}
	}()
}

// Wait waits for the background syncs to end, for at most the given time,
// and reports whether they did.
func (e *Engine) Wait(limit time.Duration) bool {
	done := make(chan struct{})
	go func() {
		e.background.Wait()
		close(done)
	}()
	select {
	case <-done:
		return true
	case <-time.After(limit):
		return false
	}
}

// maxErrorText is how much of an error is kept with a run.
const maxErrorText = 2000

// storable turns an error message, which may hold raw broker bytes, into
// text the database accepts and a page can show: valid UTF-8, no control
// characters, of bounded length.
func storable(text string) string {
	text = strings.ToValidUTF8(text, "?")
	text = strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' {
			return ' '
		}
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, text)
	if runes := []rune(text); len(runes) > maxErrorText {
		text = string(runes[:maxErrorText]) + "…"
	}
	return text
}

// rawStore is the source's view of the store for one run.
type rawStore struct {
	db         DB
	connection string
	runID      int64
	mu         sync.Mutex
	added      int
	seen       int
}

func (r *rawStore) Add(ctx context.Context, doc source.RawDocument) (bool, error) {
	_, isNew, err := r.db.AddRaw(ctx, r.runID, store.RawDocument{
		Connection: r.connection, Endpoint: doc.Endpoint, AccountID: doc.AccountID, ContentType: doc.ContentType,
		PeriodStart: doc.PeriodStart, PeriodEnd: doc.PeriodEnd, Content: doc.Content, Meta: doc.Meta,
	})
	if err != nil {
		return false, source.Classify(source.ClassInternal, err)
	}
	r.mu.Lock()
	r.seen++
	if isNew {
		r.added++
	}
	r.mu.Unlock()
	return isNew, nil
}

func (r *rawStore) Has(ctx context.Context, endpoint string, periodStart, periodEnd time.Time) (bool, error) {
	found, err := r.db.HasRaw(ctx, r.connection, endpoint, periodStart, periodEnd)
	if err != nil {
		return false, source.Classify(source.ClassInternal, err)
	}
	return found, nil
}

func (r *rawStore) EarliestStart(ctx context.Context, endpoint string) (time.Time, bool, error) {
	day, err := r.db.EarliestRaw(ctx, r.connection, endpoint)
	if err != nil {
		return time.Time{}, false, source.Classify(source.ClassInternal, err)
	}
	if day == nil {
		return time.Time{}, false, nil
	}
	return *day, true, nil
}

// run syncs a connection; after tells the hooks how it went.
func (e *Engine) run(ctx context.Context, c *connection) (after func(), err error) {
	after = func() {}
	name, kind := c.cfg.Name, c.cfg.Kind
	ctx = logging.Into(ctx, e.log.With("connection", name, "kind", kind))
	// What is recorded about a run must be recorded even when the run
	// ended because the context did.
	record := context.WithoutCancel(ctx)

	lastOK, err := e.db.LastOK(ctx, name)
	if err != nil {
		logging.From(ctx).Error("sync could not start", "err", e.redact.Error(err))
		return after, e.redact.Error(err)
	}
	var since time.Time
	if lastOK != nil {
		since = *lastOK
	}
	runID, err := e.db.StartRun(ctx, name, fingerprint(c.cfg))
	if err != nil {
		logging.From(ctx).Error("sync could not start", "err", e.redact.Error(err))
		return after, e.redact.Error(err)
	}
	ctx = logging.With(ctx, "run_id", runID)
	log := logging.From(ctx)
	sinceText := "the beginning"
	if !since.IsZero() {
		sinceText = since.Format(time.RFC3339)
	}
	log.Info("sync started", "since", sinceText)

	st := &rawStore{db: e.db, connection: name, runID: runID}
	start := time.Now()
	err = collect(ctx, c.src, sourceConnection(c.cfg, false), since, st)
	err = e.redact.Error(err)
	d := time.Since(start)

	class, errText := "", ""
	if err != nil {
		class, errText = string(source.ClassOf(err)), storable(err.Error())
	}
	if ferr := e.db.FinishRun(record, runID, err == nil, st.added, st.seen, class, errText); ferr != nil {
		// Once more, without the text: an open run would otherwise be
		// all that is left of this sync.
		log.Warn("recording the end of the sync failed, trying again", "err", e.redact.Error(ferr))
		fallback := ""
		if err != nil {
			fallback = "the error text could not be stored; see the log of run " + strconv.FormatInt(runID, 10)
		}
		if ferr := e.db.FinishRun(record, runID, err == nil, st.added, st.seen, class, fallback); ferr != nil {
			log.Error("could not record the end of the sync", "err", e.redact.Error(ferr))
		}
	}
	if err != nil {
		log.Error("sync failed", "class", class, "documents_new", st.added, "documents_seen", st.seen,
			"duration", d.Round(time.Millisecond).String(), "err", err)
	} else {
		log.Info("sync finished", "ok", true, "documents_new", st.added, "documents_seen", st.seen,
			"duration", d.Round(time.Millisecond).String())
	}
	if hook := e.currentHooks().RunFinished; hook != nil {
		ok, added := err == nil, st.added
		after = func() { hook(name, kind, ok, class, d, added) }
	}
	return after, err
}

// collect calls the source and turns a panic into an error.
func collect(ctx context.Context, src source.Source, conn source.Connection, since time.Time, st source.RawStore) (err error) {
	defer func() {
		if r := recover(); r != nil {
			logging.From(ctx).Error("panic in a source", "panic", fmt.Sprint(r), "stack", string(debug.Stack()))
			err = source.Errorf(source.ClassInternal, "panic in the %s source: %v", src.Kind(), r)
		}
	}()
	return src.Collect(ctx, conn, since, st)
}

// Import stores a file the owner downloaded from the broker (an account
// statement) as a raw document of the connection, like an answer a sync
// fetched, and has it read. It needs no key: a connection that cannot sync
// can still be given a file. It returns the document's id and whether the
// file was not stored before.
func (e *Engine) Import(ctx context.Context, name, filename string, content []byte) (int64, bool, error) {
	c, ok := e.byName[name]
	if !ok {
		return 0, false, ErrUnknownConnection
	}
	importer, ok := c.src.(source.Importer)
	if !ok {
		return 0, false, ErrNoImport
	}
	log := e.log.With("connection", name, "kind", c.cfg.Kind)
	doc, err := importer.Import(filename, content)
	if err != nil {
		return 0, false, e.redact.Error(err)
	}
	id, isNew, err := e.db.AddRaw(ctx, 0, store.RawDocument{
		Connection: name, Endpoint: doc.Endpoint, AccountID: doc.AccountID, ContentType: doc.ContentType,
		PeriodStart: doc.PeriodStart, PeriodEnd: doc.PeriodEnd, Content: doc.Content, Meta: doc.Meta,
	})
	if err != nil {
		return 0, false, source.Classify(source.ClassInternal, e.redact.Error(err))
	}
	log.Info("file imported", "raw_id", id, "endpoint", doc.Endpoint, "bytes", len(content), "new", isNew)
	if imported := e.currentHooks().Imported; imported != nil {
		e.background.Add(1)
		go func() {
			defer e.background.Done()
			imported(name)
		}()
	}
	return id, isNew, nil
}

// Statuses reports on every connection, in configuration order.
func (e *Engine) Statuses(ctx context.Context) ([]Status, error) {
	out := make([]Status, 0, len(e.conns))
	for _, c := range e.conns {
		name := c.cfg.Name
		st := Status{Name: name, Kind: c.cfg.Kind, Problem: c.problem, KeyExpiresOn: c.keyExpires}
		if c.src != nil {
			st.KindName = c.src.Name()
		}
		c.mu.Lock()
		st.Running = c.running
		c.mu.Unlock()

		var err error
		if st.LastRun, err = e.db.LastRun(ctx, name); err != nil {
			return nil, err
		}
		if st.LastOK, err = e.db.LastOK(ctx, name); err != nil {
			return nil, err
		}
		if st.RawCount, err = e.db.RawCount(ctx, name); err != nil {
			return nil, err
		}
		if st.ConsecutiveFailures, err = e.db.ConsecutiveFailures(ctx, name); err != nil {
			return nil, err
		}
		switch {
		case st.LastRun == nil:
		case st.LastRun.OK != nil && !*st.LastRun.OK:
			st.ErrorClass = st.LastRun.ErrorClass
			if st.ErrorClass == "" {
				st.ErrorClass = string(source.ClassInternal)
			}
		case st.LastRun.OK == nil && !st.Running:
			// A run that is neither finished nor running here never had
			// its end recorded: that is a failure, not a success.
			st.ErrorClass = string(source.ClassInternal)
		case st.LastRun.OK == nil:
			// A retry is running: until it ends, the connection is in
			// the state its last finished run left it in. Otherwise a
			// failing connection would look healthy during every retry.
			prev, err := e.db.LastFinishedRun(ctx, name)
			if err != nil {
				return nil, err
			}
			if prev != nil && prev.OK != nil && !*prev.OK {
				st.ErrorClass = prev.ErrorClass
				if st.ErrorClass == "" {
					st.ErrorClass = string(source.ClassInternal)
				}
			}
		}
		if c.problem == "" {
			due := nextDue(st.LastRun, c.cfg.Interval, e.now(), fingerprint(c.cfg))
			st.NextDue, st.Interval = &due, c.cfg.Interval
		}
		out = append(out, st)
	}
	return out, nil
}

// fingerprint is a short digest of what a sync of the connection runs with:
// its kind, its settings and its keys. It only serves to notice that
// something changed since a failed run. The note of when a key expires is
// not part of it, because no sync depends on it. Sixteen hex digits of a
// SHA-256 say nothing usable about a key.
func fingerprint(cfg config.Connection) string {
	h := sha256.New()
	part := func(s string) {
		// Lengths keep names and values from running into each other.
		_, _ = fmt.Fprintf(h, "%d:%s,", len(s), s)
	}
	part(cfg.Kind)
	for _, m := range []map[string]string{cfg.Settings, cfg.Secrets} {
		names := make([]string, 0, len(m))
		for name := range m {
			if name != source.SettingKeyExpiresOn {
				names = append(names, name)
			}
		}
		sort.Strings(names)
		part(strconv.Itoa(len(names)))
		for _, name := range names {
			part(name)
			part(m[name])
		}
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}

// nextDue says when a connection should sync next.
func nextDue(last *store.Run, interval time.Duration, now time.Time, current string) time.Time {
	if last == nil {
		return now
	}
	wait := interval
	// A run without a recorded end counts as failed: whoever asks is not
	// running it.
	failed := last.OK == nil || !*last.OK
	// The key or a setting is no longer what the failed run had: that is
	// what fixing it looks like, so it is tried at once.
	if failed && last.Fingerprint != "" && last.Fingerprint != current {
		return now
	}
	// A refused key or a wrong setting does not fix itself, and IBKR blocks
	// a token after repeated failures: those wait a whole interval.
	persistent := last.ErrorClass == string(source.ClassAuth) || last.ErrorClass == string(source.ClassConfig)
	if failed && !persistent && failureRetry < wait {
		wait = failureRetry
	}
	if failed && persistent && wait < persistentRetry {
		wait = persistentRetry
	}
	return last.StartedAt.Add(wait)
}
