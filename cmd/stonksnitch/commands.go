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
	"github.com/johnbuluba/stonksnitch/internal/logging"
	"github.com/johnbuluba/stonksnitch/internal/server"
	"github.com/johnbuluba/stonksnitch/internal/source"
	_ "github.com/johnbuluba/stonksnitch/internal/source/etoro"
	_ "github.com/johnbuluba/stonksnitch/internal/source/freedom24"
	_ "github.com/johnbuluba/stonksnitch/internal/source/ibkr"
	"github.com/johnbuluba/stonksnitch/internal/store"
)

// addCommands registers the commands that need more than the configuration.
func addCommands(root *cobra.Command, a *app) {
	root.AddCommand(migrateCmd(a), serveCmd(a), syncCmd(a))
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
	source.Version = version
	redact := logging.NewRedactor(a.cfg.SecretValues()...)
	return st, engine.New(st, a.cfg.Connections, redact, a.log), nil
}

// shutdownLimit is how long running requests get to finish on SIGTERM.
const shutdownLimit = 20 * time.Second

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
			eng.SetHooks(metrics.Hooks())
			source.SetObserver(metrics)
			if a.cfg.API.ReadToken == "" && a.cfg.API.AdminToken == "" {
				a.log.Warn("no API token is configured: the API refuses every request until one is set",
					"set", config.EnvPrefix+"API__READ_TOKEN and "+config.EnvPrefix+"API__ADMIN_TOKEN")
			}

			srv := &http.Server{
				Addr: a.cfg.Listen,
				Handler: server.New(server.Deps{
					Engine: eng, Raw: st, ReadToken: a.cfg.API.ReadToken, AdminToken: a.cfg.API.AdminToken,
					Version: version, Registry: reg, Metrics: metrics, Log: a.log, Background: ctx,
				}),
				ReadHeaderTimeout: 10 * time.Second,
			}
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
