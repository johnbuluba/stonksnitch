// Package engine runs syncs: one connection at a time through its source,
// recording every run, on demand and on a schedule.
package engine

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
	"sync"
	"time"

	"github.com/johnbuluba/stonksnitch/internal/config"
	"github.com/johnbuluba/stonksnitch/internal/logging"
	"github.com/johnbuluba/stonksnitch/internal/source"
	"github.com/johnbuluba/stonksnitch/internal/store"
)

// DB is the storage the engine needs; *store.Store implements it.
type DB interface {
	StartRun(ctx context.Context, connection string) (int64, error)
	FinishRun(ctx context.Context, id int64, ok bool, docsNew, docsSeen int, errClass, errText string) error
	CloseOpenRuns(ctx context.Context, errText string) (int, error)
	LastRun(ctx context.Context, connection string) (*store.Run, error)
	LastOK(ctx context.Context, connection string) (*time.Time, error)
	AddRaw(ctx context.Context, runID int64, doc store.RawDocument) (id int64, isNew bool, err error)
	HasRaw(ctx context.Context, connection, endpoint string, periodStart, periodEnd time.Time) (bool, error)
	RawCount(ctx context.Context, connection string) (int, error)
	ConsecutiveFailures(ctx context.Context, connection string) (int, error)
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
}

// Hooks are called by the engine; the metrics use them. Any may be nil.
type Hooks struct {
	// RunFinished is called after every run. class is "" for an ok run.
	RunFinished func(conn, kind string, ok bool, class string, d time.Duration, docsNew int)
	// Tick is called on every pass of the scheduler.
	Tick func(now time.Time)
}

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
)

// New builds an engine. A connection that cannot be used (not configured,
// unknown kind, invalid settings) is kept, reported, and never synced.
func New(db DB, conns []config.Connection, redact *logging.Redactor, log *slog.Logger) *Engine {
	e := &Engine{db: db, byName: map[string]*connection{}, redact: redact, log: log, now: time.Now}
	for _, cfg := range conns {
		c := &connection{cfg: cfg, problem: cfg.Problem}
		src, known := source.Get(cfg.Kind)
		if known {
			c.src = src
		}
		if c.problem == "" {
			switch {
			case !known:
				c.problem = "unknown kind " + cfg.Kind
			default:
				if err := source.Validate(src, sourceConnection(cfg, true)); err != nil {
					c.problem = err.Error()
				}
			}
		}
		if raw := cfg.Settings[source.SettingKeyExpiresOn]; raw != "" {
			day, err := time.Parse(time.DateOnly, raw)
			if err != nil {
				if c.problem == "" {
					c.problem = fmt.Sprintf("setting %s %q is not a date like 2027-01-31", source.SettingKeyExpiresOn, raw)
				}
			} else {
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

// Sync runs one sync of one connection and returns when it is done. The
// error it returns is already recorded and redacted.
func (e *Engine) Sync(ctx context.Context, name string) error {
	c, ok := e.byName[name]
	if !ok {
		return fmt.Errorf("%w: %s", ErrUnknownConnection, name)
	}
	if c.problem != "" {
		return source.Errorf(source.ClassConfig, "connection %s cannot be used: %s", name, c.problem)
	}
	c.mu.Lock()
	if c.running {
		c.mu.Unlock()
		return fmt.Errorf("%w: %s", ErrAlreadyRunning, name)
	}
	c.running = true
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		c.running = false
		c.mu.Unlock()
	}()
	return e.run(ctx, c)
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

func (e *Engine) run(ctx context.Context, c *connection) error {
	name, kind := c.cfg.Name, c.cfg.Kind
	ctx = logging.Into(ctx, e.log.With("connection", name, "kind", kind))
	// What is recorded about a run must be recorded even when the run
	// ended because the context did.
	record := context.WithoutCancel(ctx)

	lastOK, err := e.db.LastOK(ctx, name)
	if err != nil {
		logging.From(ctx).Error("sync could not start", "err", e.redact.Error(err))
		return e.redact.Error(err)
	}
	var since time.Time
	if lastOK != nil {
		since = *lastOK
	}
	runID, err := e.db.StartRun(ctx, name)
	if err != nil {
		logging.From(ctx).Error("sync could not start", "err", e.redact.Error(err))
		return e.redact.Error(err)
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
		class, errText = string(source.ClassOf(err)), err.Error()
	}
	if ferr := e.db.FinishRun(record, runID, err == nil, st.added, st.seen, class, errText); ferr != nil {
		log.Error("could not record the end of the sync", "err", e.redact.Error(ferr))
	}
	if err != nil {
		log.Error("sync failed", "class", class, "documents_new", st.added, "documents_seen", st.seen,
			"duration", d.Round(time.Millisecond).String(), "err", err)
	} else {
		log.Info("sync finished", "ok", true, "documents_new", st.added, "documents_seen", st.seen,
			"duration", d.Round(time.Millisecond).String())
	}
	if hook := e.currentHooks().RunFinished; hook != nil {
		hook(name, kind, err == nil, class, d, st.added)
	}
	return err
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
		if st.LastRun != nil && st.LastRun.OK != nil && !*st.LastRun.OK {
			st.ErrorClass = st.LastRun.ErrorClass
		}
		if c.problem == "" {
			due := nextDue(st.LastRun, c.cfg.Interval, e.now())
			st.NextDue = &due
		}
		out = append(out, st)
	}
	return out, nil
}

// nextDue says when a connection should sync next.
func nextDue(last *store.Run, interval time.Duration, now time.Time) time.Time {
	if last == nil {
		return now
	}
	wait := interval
	failed := last.OK != nil && !*last.OK
	// A refused key or a wrong setting does not fix itself, and IBKR blocks
	// a token after repeated failures: those wait a whole interval.
	persistent := last.ErrorClass == string(source.ClassAuth) || last.ErrorClass == string(source.ClassConfig)
	if failed && !persistent && failureRetry < wait {
		wait = failureRetry
	}
	return last.StartedAt.Add(wait)
}
