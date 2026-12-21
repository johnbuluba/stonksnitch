package sink

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/shopspring/decimal"

	"github.com/johnbuluba/stonksnitch/internal/config"
	"github.com/johnbuluba/stonksnitch/internal/store"
)

// Data is what the runner reads.
type Data interface {
	History
	ConnectionValues(ctx context.Context) ([]store.ConnectionValue, error)
}

// Status is how a sink is doing.
type Status struct {
	Name, Kind string
	// Problem says why the sink cannot be used; it never runs then.
	Problem     string
	LastRun     time.Time
	LastSuccess time.Time
	OK          bool
	// Error is why the last run failed.
	Error string
	// Note lists the connections the last run left out, and why.
	Note               string
	Written, Unchanged int
}

type configured struct {
	cfg  config.Sink
	sink Sink
	st   Status
}

// Runner calls the configured sinks, one at a time, each on its interval.
type Runner struct {
	data Data
	base string
	log  *slog.Logger

	mu    sync.Mutex
	sinks []*configured
	// Finished is called after every run; the metrics use it. May be nil.
	Finished func(name, kind string, ok bool, d time.Duration)
}

// pushTimeout bounds one run of a sink; historyTimeout one of a history
// sink, whose first run copies years of history.
const (
	pushTimeout    = 2 * time.Minute
	historyTimeout = 30 * time.Minute
)

// NewRunner prepares the sinks; one that cannot be used gets a problem and
// never runs.
func NewRunner(sinks []config.Sink, data Data, base string, log *slog.Logger) *Runner {
	r := &Runner{data: data, base: base, log: log}
	for _, cfg := range sinks {
		c := &configured{cfg: cfg, st: Status{Name: cfg.Name, Kind: cfg.Kind, Problem: Problem(cfg, base)}}
		c.sink, _ = Get(cfg.Kind)
		if c.st.Problem != "" {
			log.Warn("sink cannot be used and will not run", "sink", cfg.Name, "kind", cfg.Kind, "problem", c.st.Problem)
		}
		r.sinks = append(r.sinks, c)
	}
	return r
}

func (r *Runner) config(cfg config.Sink) Config { return sinkConfig(cfg, r.base) }

func sinkConfig(cfg config.Sink, base string) Config {
	return Config{Name: cfg.Name, Settings: cfg.Settings, Secrets: cfg.Secrets, BaseCurrency: base}
}

// Problem says why a sink cannot be used, or "" when it can. serve and
// config check both use it, so they agree.
func Problem(cfg config.Sink, base string) string {
	if cfg.Problem != "" {
		return cfg.Problem
	}
	s, ok := Get(cfg.Kind)
	if !ok {
		return fmt.Sprintf("there is no sink of kind %q (known: %s)", cfg.Kind, strings.Join(Kinds(), ", "))
	}
	if err := s.Check(sinkConfig(cfg, base)); err != nil {
		return err.Error()
	}
	return ""
}

// failureRetry is how soon a failed run is tried again, when the sink's
// interval is longer: a brief failure must not last a whole interval.
const failureRetry = 30 * time.Minute

// wait is how long after its last run a sink is due again.
func (c *configured) wait() time.Duration {
	if !c.st.OK && c.cfg.Interval > failureRetry {
		return failureRetry
	}
	return c.cfg.Interval
}

// Start runs the due sinks every period until the context ends.
func (r *Runner) Start(ctx context.Context, period time.Duration) {
	if len(r.sinks) == 0 {
		return
	}
	t := time.NewTicker(period)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-t.C:
			r.RunDue(ctx, now)
		}
	}
}

// RunDue runs every usable sink whose interval has passed since its last
// run, or half an hour after a failed one. Nothing runs while the figures are being rebuilt: they are
// incomplete then, and a sink would write a value that is too low.
func (r *Runner) RunDue(ctx context.Context, now time.Time) {
	var due []*configured
	r.mu.Lock()
	for _, c := range r.sinks {
		if c.st.Problem == "" && (c.st.LastRun.IsZero() || !now.Before(c.st.LastRun.Add(c.wait()))) {
			due = append(due, c)
		}
	}
	r.mu.Unlock()
	if len(due) == 0 {
		return
	}
	if rebuilding, err := r.data.Rebuilding(ctx); err != nil || rebuilding {
		if err != nil {
			r.log.Error("sinks: reading whether the figures are being rebuilt failed", "err", err)
		}
		return
	}
	values, err := r.data.ConnectionValues(ctx)
	if err != nil {
		r.log.Error("sinks: reading the values failed", "err", err)
		return
	}
	for _, c := range due {
		r.run(ctx, c, values, now)
	}
}

func (r *Runner) run(ctx context.Context, c *configured, all []store.ConnectionValue, now time.Time) {
	if hs, ok := c.sink.(HistorySink); ok {
		accounts := make([]Account, len(c.cfg.Accounts))
		for i, a := range c.cfg.Accounts {
			accounts[i] = Account{Connection: a.Connection, To: a.To}
		}
		start := time.Now()
		pctx, cancel := context.WithTimeout(ctx, historyTimeout)
		res, err := hs.PushHistory(pctx, r.config(c.cfg), r.data, accounts)
		cancel()
		r.finish(c, now, res, err, nil, time.Since(start))
		return
	}
	byConn := make(map[string]store.ConnectionValue, len(all))
	for _, v := range all {
		byConn[v.Connection] = v
	}
	var values []Value
	var left []string
	for _, a := range c.cfg.Accounts {
		v, ok := byConn[a.Connection]
		switch {
		case !ok:
			left = append(left, a.Connection+" has no value yet")
		case v.ValueBase == nil:
			left = append(left, a.Connection+" has no priced value on "+v.Day)
		default:
			amount, err := decimal.NewFromString(*v.ValueBase)
			if err != nil {
				left = append(left, a.Connection+" has an unreadable value")
				continue
			}
			values = append(values, Value{Connection: a.Connection, To: a.To, Day: v.Day, Amount: amount})
		}
	}

	start := time.Now()
	var res Result
	var err error
	if len(values) > 0 {
		pctx, cancel := context.WithTimeout(ctx, pushTimeout)
		res, err = c.sink.Push(pctx, r.config(c.cfg), values)
		cancel()
	} else {
		// Counted as a failure, so that the alert fires while the tool
		// goes stale.
		err = fmt.Errorf("nothing to send: %s", strings.Join(left, "; "))
	}
	took := time.Since(start)
	if len(left) > 0 && len(values) > 0 {
		r.log.Warn("sink left connections out", "sink", c.cfg.Name, "why", strings.Join(left, "; "))
	}
	r.finish(c, now, res, err, left, took)
}

// finish records a run's outcome, logs it and reports it to the metrics.
func (r *Runner) finish(c *configured, now time.Time, res Result, err error, left []string, took time.Duration) {
	r.mu.Lock()
	c.st.LastRun, c.st.Written, c.st.Unchanged = now, res.Written, res.Unchanged
	c.st.Note = ""
	if len(left) > 0 {
		c.st.Note = "Left out: " + strings.Join(left, "; ") + "."
	}
	if err != nil {
		c.st.OK, c.st.Error = false, err.Error()
	} else {
		c.st.OK, c.st.Error, c.st.LastSuccess = true, "", now
	}
	r.mu.Unlock()

	if err != nil {
		r.log.Error("sink failed", "sink", c.cfg.Name, "kind", c.cfg.Kind, "err", err, "written", res.Written)
	} else {
		r.log.Info("sink pushed", "sink", c.cfg.Name, "kind", c.cfg.Kind, "written", res.Written,
			"unchanged", res.Unchanged, "left_out", len(left), "duration", took.Round(time.Millisecond).String())
	}
	if r.Finished != nil {
		r.Finished(c.cfg.Name, c.cfg.Kind, err == nil, took)
	}
}

// Statuses reports every configured sink, in configuration order.
func (r *Runner) Statuses() []Status {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]Status, len(r.sinks))
	for i, c := range r.sinks {
		out[i] = c.st
	}
	return out
}
