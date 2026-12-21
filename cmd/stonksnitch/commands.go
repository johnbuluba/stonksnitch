package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os/signal"
	"syscall"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/spf13/cobra"

	"github.com/johnbuluba/stonksnitch/internal/config"
	"github.com/johnbuluba/stonksnitch/internal/engine"
	"github.com/johnbuluba/stonksnitch/internal/fx"
	"github.com/johnbuluba/stonksnitch/internal/logging"
	"github.com/johnbuluba/stonksnitch/internal/normalise"
	"github.com/johnbuluba/stonksnitch/internal/server"
	"github.com/johnbuluba/stonksnitch/internal/sink"
	_ "github.com/johnbuluba/stonksnitch/internal/sink/actual"
	_ "github.com/johnbuluba/stonksnitch/internal/sink/ghostfolio"
	_ "github.com/johnbuluba/stonksnitch/internal/sink/wealthfolio"
	"github.com/johnbuluba/stonksnitch/internal/source"
	_ "github.com/johnbuluba/stonksnitch/internal/source/etoro"
	_ "github.com/johnbuluba/stonksnitch/internal/source/freedom24"
	_ "github.com/johnbuluba/stonksnitch/internal/source/ibkr"
	_ "github.com/johnbuluba/stonksnitch/internal/source/trading212"
	"github.com/johnbuluba/stonksnitch/internal/store"
)

// addCommands registers the commands that need more than the configuration.
func addCommands(root *cobra.Command, a *app) {
	root.AddCommand(migrateCmd(a), serveCmd(a), syncCmd(a), normaliseCmd(a))
}

// derive brings the normalised data up to date: exchange rates first, then
// every stored answer not yet read. Failures are logged, not fatal: the
// raw answers are safe and the next call tries again.
func (a *app) derive(ctx context.Context, runner *normalise.Runner, rates *fx.Updater) {
	if rates != nil {
		if _, err := rates.Update(ctx); err != nil && ctx.Err() == nil {
			a.log.Warn("exchange rates not updated; euro values use the rates already stored", "err", err)
		}
	}
	if _, err := runner.Run(ctx); err != nil && ctx.Err() == nil {
		a.log.Error("normalising failed", "err", err)
	}
}

// deriving builds what derive needs.
func (a *app) deriving(st *store.Store) (*normalise.Runner, *fx.Updater) {
	kinds := make(map[string]string, len(a.cfg.Connections))
	for _, c := range a.cfg.Connections {
		kinds[c.Name] = c.Kind
	}
	rates, err := fx.New(st, fx.DefaultBase, a.log)
	if err != nil {
		a.log.Error("exchange rates disabled", "err", err)
		rates = nil
	}
	runner := normalise.New(st, kinds, a.log)
	pins := make([]normalise.Pin, len(a.cfg.Instruments))
	for i, p := range a.cfg.Instruments {
		pins[i] = normalise.Pin{Connection: p.Connection, Ticker: p.Ticker, Market: p.Market, ISIN: p.ISIN}
	}
	runner.SetPins(pins)
	return runner, rates
}

func normaliseCmd(a *app) *cobra.Command {
	var rebuild bool
	cmd := &cobra.Command{
		Use:   "normalise",
		Short: "Turn stored broker answers into positions, cash, totals and transactions",
		RunE: func(*cobra.Command, []string) error {
			ctx, cancel := a.signalContext()
			defer cancel()
			st, _, err := a.engine(ctx)
			if err != nil {
				return err
			}
			defer func() { _ = st.Close() }()
			runner, rates := a.deriving(st)
			if rebuild {
				if rates != nil {
					if _, err := rates.Update(ctx); err != nil {
						a.log.Warn("exchange rates not updated", "err", err)
					}
				}
				res, err := runner.Rebuild(ctx)
				if err != nil {
					return err
				}
				if res.Failed > 0 {
					return fmt.Errorf("%d of %d stored answers could not be read; details are in the log above", res.Failed, res.Documents)
				}
				return nil
			}
			a.derive(ctx, runner, rates)
			return nil
		},
	}
	cmd.Flags().BoolVar(&rebuild, "rebuild", false, "empty the derived data and read every stored answer again")
	return cmd
}

// engine opens the store and builds the sync engine on it.
func (a *app) engine(ctx context.Context) (*store.Store, *engine.Engine, error) {
	st, err := a.openStore(ctx)
	if err != nil {
		return nil, nil, err
	}
	applied, err := st.MigrateUp(ctx)
	if err != nil {
		_ = st.Close()
		return nil, nil, err
	}
	if len(applied) > 0 {
		a.log.Info("migrations applied", "count", len(applied), "names", fmt.Sprint(applied))
	}
	if err := st.SetBaseCurrency(ctx, a.cfg.BaseCurrency); err != nil {
		_ = st.Close()
		return nil, nil, err
	}
	// Figures cover the connections of this configuration only: what is
	// stored for one that was removed or renamed stays, but is not counted.
	names := make([]string, 0, len(a.cfg.Connections))
	for _, c := range a.cfg.Connections {
		names = append(names, c.Name)
	}
	if err := st.SetConnections(ctx, names); err != nil {
		_ = st.Close()
		return nil, nil, err
	}
	if role := a.cfg.Database.ReadRole; role != "" {
		switch granted, err := st.GrantRead(ctx, role); {
		case err != nil:
			a.log.Warn("read access for the dashboard role not granted", "role", role, "err", err)
		case !granted:
			a.log.Warn("the dashboard role does not exist yet; read access is granted at the next start", "role", role)
		default:
			a.log.Info("read access to the normalised data granted", "role", role)
		}
	}
	source.Version = version
	redact := logging.NewRedactor(a.cfg.SecretValues()...)
	eng := engine.New(st, a.cfg.Connections, redact, a.log)
	eng.SetConcurrency(config.SyncsAtOnce(a.cfg.Database.MaxOpenConns))
	return st, eng, nil
}

// shutdownLimit is how long running requests get to finish on SIGTERM.
const shutdownLimit = 20 * time.Second

// sinkPeriod is how often the sinks are looked at; each runs on its own
// interval.
const sinkPeriod = 30 * time.Second

func serveCmd(a *app) *cobra.Command {
	return &cobra.Command{
		Use:   "serve",
		Short: "Run the service: scheduled syncs, API, status page, metrics",
		RunE: func(*cobra.Command, []string) error {
			ctx, cancel := a.signalContext()
			defer cancel()
			st, eng, err := a.engine(ctx)
			if err != nil {
				return err
			}
			defer func() { _ = st.Close() }()

			reg := prometheus.NewRegistry()
			reg.MustRegister(collectors.NewGoCollector(), collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))
			metrics := server.NewMetrics(reg, version)
			runner, rates := a.deriving(st)
			hooks := metrics.Hooks()
			count := hooks.RunFinished
			// A sync is followed by reading what it stored; this runs in
			// the sync's own goroutine, so shutdown waits for it too.
			hooks.RunFinished = func(conn, kind string, ok bool, class string, d time.Duration, docsNew int) {
				count(conn, kind, ok, class, d, docsNew)
				a.derive(ctx, runner, rates)
			}
			// So is a file the owner uploads.
			hooks.Imported = func(string) { a.derive(ctx, runner, rates) }
			eng.SetHooks(hooks)
			go func() {
				// What an earlier version stored, and a daily look for
				// new exchange rates.
				a.derive(ctx, runner, rates)
				ticker := time.NewTicker(6 * time.Hour)
				defer ticker.Stop()
				for {
					select {
					case <-ctx.Done():
						return
					case <-ticker.C:
						a.derive(ctx, runner, rates)
					}
				}
			}()
			source.SetObserver(metrics)
			// The sinks push the stored figures to other tools on their
			// own schedule; a failing sink never fails a sync.
			sinks := sink.NewRunner(a.cfg.Sinks, st, a.cfg.BaseCurrency, a.log)
			sinks.Finished = metrics.SinkFinished
			for _, s := range sinks.Statuses() {
				metrics.SinkConfigured(s.Name, s.Kind, s.Problem == "")
			}
			go sinks.Start(ctx, sinkPeriod)
			if a.cfg.API.ReadToken == "" && a.cfg.API.AdminToken == "" {
				a.log.Warn("no API token is configured: the API refuses every request until one is set",
					"set", config.EnvPrefix+"API__READ_TOKEN and "+config.EnvPrefix+"API__ADMIN_TOKEN")
			}

			srv := httpServer(a.cfg.Listen, server.New(server.Deps{
				Engine: eng, Raw: st, Data: st, Sinks: sinks, ReadToken: a.cfg.API.ReadToken, AdminToken: a.cfg.API.AdminToken,
				Version: version, Registry: reg, Metrics: metrics, Log: a.log, Background: ctx,
			}))
			errs := make(chan error, 2)
			go func() { errs <- eng.Start(ctx) }()
			go func() {
				a.log.Info("listening", "address", a.cfg.Listen)
				if err := srv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
					errs <- err
				}
			}()

			var failure error
			select {
			case <-ctx.Done():
				a.log.Info("shutting down")
			case failure = <-errs:
				if failure != nil {
					a.log.Error("stopping after a failure", "err", failure)
				}
				cancel()
			}
			shutdownCtx, stop := context.WithTimeout(context.Background(), shutdownLimit)
			defer stop()
			if err := srv.Shutdown(shutdownCtx); err != nil {
				a.log.Warn("requests still running at shutdown were cut off", "err", err)
			}
			// The syncs were told to stop with the context; give them time
			// to record how they ended before the database is closed.
			cancel()
			if !eng.Wait(shutdownLimit) {
				a.log.Warn("syncs still running at shutdown; their runs will be closed at the next start")
			}
			a.log.Info("stopped")
			return failure
		},
	}
}

func syncCmd(a *app) *cobra.Command {
	var only string
	cmd := &cobra.Command{
		Use:   "sync",
		Short: "Sync once and exit: every usable connection, or one",
		RunE: func(*cobra.Command, []string) error {
			ctx, cancel := a.signalContext()
			defer cancel()
			st, eng, err := a.engine(ctx)
			if err != nil {
				return err
			}
			defer func() { _ = st.Close() }()
			names := eng.Usable()
			if only != "" {
				names = []string{only}
			}
			if len(names) == 0 {
				return errors.New("no connection is configured; see `stonksnitch config check`")
			}
			failed := 0
			for _, name := range names {
				if err := eng.Sync(ctx, name); err != nil {
					failed++
					if errors.Is(err, engine.ErrUnknownConnection) {
						return err
					}
				}
			}
			runner, rates := a.deriving(st)
			a.derive(ctx, runner, rates)
			if failed > 0 {
				return fmt.Errorf("%d of %d connections failed; details are in the log above", failed, len(names))
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&only, "connection", "", "sync only this connection")
	return cmd
}

// signalContext is cancelled by SIGINT and SIGTERM and carries the logger.
func (a *app) signalContext() (context.Context, context.CancelFunc) {
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	return logging.Into(ctx, a.log), cancel
}

func (a *app) openStore(ctx context.Context) (*store.Store, error) {
	return store.Open(ctx, a.cfg.Database)
}

func migrateCmd(a *app) *cobra.Command {
	cmd := &cobra.Command{Use: "migrate", Short: "Apply or inspect database migrations"}
	run := func(what string, fn func(context.Context, *store.Store) ([]string, error)) func(*cobra.Command, []string) error {
		return func(*cobra.Command, []string) error {
			ctx, cancel := a.signalContext()
			defer cancel()
			st, err := a.openStore(ctx)
			if err != nil {
				return err
			}
			defer func() { _ = st.Close() }()
			names, err := fn(ctx, st)
			if err != nil {
				return err
			}
			a.log.Info("migrations "+what, "count", len(names), "names", fmt.Sprint(names))
			return nil
		}
	}
	cmd.AddCommand(
		&cobra.Command{Use: "up", Short: "Apply pending migrations",
			RunE: run("applied", func(ctx context.Context, s *store.Store) ([]string, error) { return s.MigrateUp(ctx) })},
		&cobra.Command{Use: "down", Short: "Roll back the last applied group",
			RunE: run("rolled back", func(ctx context.Context, s *store.Store) ([]string, error) { return s.MigrateDown(ctx) })},
		&cobra.Command{Use: "status", Short: "List applied and pending migrations",
			RunE: func(*cobra.Command, []string) error {
				ctx, cancel := a.signalContext()
				defer cancel()
				st, err := a.openStore(ctx)
				if err != nil {
					return err
				}
				defer func() { _ = st.Close() }()
				applied, pending, err := st.MigrationStatus(ctx)
				if err != nil {
					return err
				}
				a.log.Info("migration status", "applied", fmt.Sprint(applied), "pending", fmt.Sprint(pending))
				return nil
			}},
	)
	return cmd
}

// httpServer is the API's server. A client that never finishes its request
// or leaves its connection idle is dropped; an answer is not cut off, as
// an export or a raw document can take long to send.
func httpServer(addr string, h http.Handler) *http.Server {
	return &http.Server{Addr: addr, Handler: h, ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout: 2 * time.Minute, IdleTimeout: 2 * time.Minute}
}
