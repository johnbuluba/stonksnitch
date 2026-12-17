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
	"github.com/johnbuluba/stonksnitch/internal/logging"
	"github.com/johnbuluba/stonksnitch/internal/source"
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
		Short: "Load the configuration and print it with secrets masked",
		RunE: func(*cobra.Command, []string) error {
			out, err := yaml.Marshal(printable(a.cfg.Redacted()))
			if err != nil {
				return err
			}
			fmt.Print(string(out))
			for _, line := range connectionLines(a.cfg) {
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
		},
		"api":         map[string]any{"read_token": c.API.ReadToken, "admin_token": c.API.AdminToken},
		"connections": conns,
	}
}

func connectionLines(c *config.Config) []string {
	lines := make([]string, 0, len(c.Connections))
	for _, conn := range c.Connections {
		state := "ok"
		switch src, known := source.Get(conn.Kind); {
		case conn.Problem != "":
			state = "not configured: " + conn.Problem
		case !known:
			state = "cannot be used: unknown kind " + conn.Kind
		default:
			if err := source.Validate(src, source.Connection{Name: conn.Name, Kind: conn.Kind, Settings: conn.Settings, Secrets: conn.Secrets}); err != nil {
				state = "cannot be used: " + err.Error()
			}
		}
		lines = append(lines, fmt.Sprintf("%s (%s): %s", conn.Name, conn.Kind, state))
	}
	return lines
}
