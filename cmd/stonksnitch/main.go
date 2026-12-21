// Command stonksnitch is a read-only gateway that collects positions, cash
// and transactions from brokers.
package main

import (
	"fmt"
	"log/slog"
	"os"

	"github.com/spf13/cobra"
	"gopkg.in/yaml.v3"

	"github.com/johnbuluba/stonksnitch/internal/config"
	"github.com/johnbuluba/stonksnitch/internal/engine"
	"github.com/johnbuluba/stonksnitch/internal/logging"
	"github.com/johnbuluba/stonksnitch/internal/sink"
)

// version is set at build time with -ldflags "-X main.version=…".
var version = "dev"

type app struct {
	configFile string
	cfg        *config.Config
	log        *slog.Logger
}

func main() {
	if err := rootCmd(&app{}).Execute(); err != nil {
		fmt.Fprintln(os.Stderr, "stonksnitch:", err)
		os.Exit(1)
	}
}

// noConfig marks commands that run without loading the configuration.
const noConfig = "no-config"

func rootCmd(a *app) *cobra.Command {
	root := &cobra.Command{
		Use:           "stonksnitch",
		Short:         "Read-only gateway to your brokers",
		SilenceUsage:  true,
		SilenceErrors: true,
		PersistentPreRunE: func(cmd *cobra.Command, _ []string) error {
			if cmd.Annotations[noConfig] != "" {
				return nil
			}
			return a.load()
		},
	}
	root.PersistentFlags().StringVar(&a.configFile, "config", "", "YAML config file (default $"+config.EnvConfigFile+")")
	root.AddCommand(versionCmd(), configCmd(a))
	addCommands(root, a)
	return root
}

func (a *app) load() error {
	file := a.configFile
	if file == "" {
		file = os.Getenv(config.EnvConfigFile)
	}
	cfg, err := config.Load(config.Options{File: file})
	if err != nil {
		return err
	}
	a.cfg = cfg
	a.log = logging.New(cfg.Log, os.Stderr, cfg.SecretValues())
	slog.SetDefault(a.log)
	a.log.Info("starting", "version", version, "config_file", file, "connections", len(cfg.Connections))
	for _, w := range cfg.Warnings {
		a.log.Warn(w)
	}
	if len(cfg.IgnoredEnv) > 0 {
		a.log.Debug("ignoring environment variables that name no setting", "variables", fmt.Sprint(cfg.IgnoredEnv))
	}
	return nil
}

func versionCmd() *cobra.Command {
	return &cobra.Command{
		Use:         "version",
		Short:       "Print the version",
		Annotations: map[string]string{noConfig: "true"},
		Run:         func(*cobra.Command, []string) { fmt.Println(version) },
	}
}

func configCmd(a *app) *cobra.Command {
	cmd := &cobra.Command{Use: "config", Short: "Inspect the configuration"}
	cmd.AddCommand(&cobra.Command{
		Use:   "check",
		Short: "Load the configuration, print it with secrets masked, and say which connections and sinks can be used",
		RunE: func(*cobra.Command, []string) error {
			out, err := yaml.Marshal(printable(a.cfg.Redacted()))
			if err != nil {
				return err
			}
			fmt.Print(string(out))
			for _, line := range checkLines(a.cfg) {
				fmt.Println(line)
			}
			return nil
		},
	})
	return cmd
}

// printable turns the configuration into plain maps with the file's keys.
func printable(c config.Config) map[string]any {
	conns := make([]map[string]any, 0, len(c.Connections))
	for _, conn := range c.Connections {
		conns = append(conns, map[string]any{
			"name": conn.Name, "kind": conn.Kind, "interval": conn.Interval.String(),
			"settings": conn.Settings, "secrets": conn.SecretEnv,
		})
	}
	sinks := make([]map[string]any, 0, len(c.Sinks))
	for _, s := range c.Sinks {
		accounts := make([]map[string]any, 0, len(s.Accounts))
		for _, a := range s.Accounts {
			accounts = append(accounts, map[string]any{"connection": a.Connection, "to": a.To})
		}
		sinks = append(sinks, map[string]any{
			"name": s.Name, "kind": s.Kind, "interval": s.Interval.String(),
			"settings": s.Settings, "secrets": s.SecretEnv, "accounts": accounts,
		})
	}
	pins := make([]map[string]any, 0, len(c.Instruments))
	for _, p := range c.Instruments {
		pins = append(pins, map[string]any{"connection": p.Connection, "ticker": p.Ticker, "market": p.Market, "isin": p.ISIN})
	}
	return map[string]any{
		"listen":        c.Listen,
		"base_currency": c.BaseCurrency,
		"log":           map[string]any{"level": c.Log.Level, "format": c.Log.Format},
		"database": map[string]any{
			"url":               c.Database.URL,
			"max_open_conns":    c.Database.MaxOpenConns,
			"max_idle_conns":    c.Database.MaxIdleConns,
			"conn_max_lifetime": c.Database.ConnMaxLifetime.String(),
			"connect_wait":      c.Database.ConnectWait.String(),
			"slow_query":        c.Database.SlowQuery.String(),
			"read_role":         c.Database.ReadRole,
		},
		"api":         map[string]any{"read_token": c.API.ReadToken, "admin_token": c.API.AdminToken},
		"connections": conns,
		"instruments": pins,
		"sinks":       sinks,
	}
}

// checkLines says, for every connection and sink, what serve would say
// about it: the same checks, from the same code.
func checkLines(c *config.Config) []string {
	lines := make([]string, 0, len(c.Connections)+len(c.Sinks))
	for _, conn := range c.Connections {
		lines = append(lines, fmt.Sprintf("connection %s (%s): %s", conn.Name, conn.Kind, state(engine.Problem(conn))))
	}
	for _, s := range c.Sinks {
		lines = append(lines, fmt.Sprintf("sink %s (%s): %s", s.Name, s.Kind, state(sink.Problem(s, c.BaseCurrency))))
	}
	return lines
}

func state(problem string) string {
	if problem == "" {
		return "ok"
	}
	return "cannot be used: " + problem
}
