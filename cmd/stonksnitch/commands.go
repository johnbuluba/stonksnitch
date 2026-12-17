package main

import (
	"context"
	"fmt"
	"os/signal"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/buluba89/stonksnitch/internal/logging"
	"github.com/buluba89/stonksnitch/internal/store"
)

// addCommands registers the commands that need more than the configuration.
func addCommands(root *cobra.Command, a *app) {
	root.AddCommand(migrateCmd(a))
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
