package engine

import (
	"context"
	"time"
)

// Start closes the runs a previous process left open, then syncs every
// usable connection whenever it is due, until ctx ends. It returns after
// the syncs it started have returned.
func (e *Engine) Start(ctx context.Context) error {
	closed, err := e.db.CloseOpenRuns(ctx, "interrupted by a restart")
	if err != nil {
		return err
	}
	if closed > 0 {
		e.log.Warn("closed runs left open by a previous process", "runs", closed)
	}
	ticks := e.ticks
	if ticks == nil {
		ticker := time.NewTicker(schedulerPeriod)
		defer ticker.Stop()
		ticks = ticker.C
	}
	e.log.Info("scheduler started", "usable_connections", len(e.Usable()), "connections", len(e.conns))

	defer e.background.Wait()
	for {
		e.pass(ctx)
		select {
		case <-ctx.Done():
			e.log.Info("scheduler stopping, waiting for running syncs")
			return nil
		case <-ticks:
		}
	}
}

// pass starts a sync of every connection that is due and not running.
func (e *Engine) pass(ctx context.Context) {
	now := e.now()
	if hook := e.currentHooks().Tick; hook != nil {
		hook(now)
	}
	for _, c := range e.conns {
		if c.problem != "" {
			continue
		}
		c.mu.Lock()
		running := c.running
		c.mu.Unlock()
		if running {
			continue
		}
		name := c.cfg.Name
		last, err := e.db.LastRun(ctx, name)
		if err != nil {
			if ctx.Err() == nil {
				e.log.Error("scheduler could not read the last run", "connection", name, "err", e.redact.Error(err))
			}
			continue
		}
		due := nextDue(last, c.cfg.Interval, now, fingerprint(c.cfg))
		if due.After(now) {
			e.log.Debug("not due", "connection", name, "next_due", due.Format(time.RFC3339))
			continue
		}
		e.log.Debug("due", "connection", name)
		e.SyncInBackground(ctx, name)
	}
}
