// Package config loads stonksnitch's configuration: built-in defaults, then
// an optional YAML file, then STONKSNITCH_* environment variables.
package config

import (
	"errors"
	"fmt"
	"github.com/johnbuluba/stonksnitch/internal/model"
	"net/url"
	"os"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/go-viper/mapstructure/v2"
	"github.com/knadh/koanf/parsers/yaml"
	"github.com/knadh/koanf/providers/env/v2"
	"github.com/knadh/koanf/providers/file"
	"github.com/knadh/koanf/providers/structs"
	"github.com/knadh/koanf/v2"
)

const (
	// EnvPrefix is the prefix of every configuration environment variable.
	// A double underscore separates nesting levels:
	// STONKSNITCH_DATABASE__URL sets database.url.
	EnvPrefix = "STONKSNITCH_"
	// EnvConfigFile names the variable that points at the YAML file.
	EnvConfigFile = EnvPrefix + "CONFIG"

	// Placeholder is the value a secret has in a template that was not
	// filled in yet.
	Placeholder = "REPLACE_ME"

	defaultInterval = 6 * time.Hour
	minInterval     = 15 * time.Minute
	// A sink only reads what is stored, so it may run more often.
	defaultSinkInterval = time.Hour
	minSinkInterval     = 5 * time.Minute
	masked              = "***"
)

// Config is the whole configuration.
type Config struct {
	Listen       string         `koanf:"listen"`
	BaseCurrency string         `koanf:"base_currency"`
	Log          LogConfig      `koanf:"log"`
	Database     DatabaseConfig `koanf:"database"`
	API          APIConfig      `koanf:"api"`
	Connections  []Connection   `koanf:"connections"`
	// Instruments pins an ISIN to what a connection calls by a ticker,
	// for brokers that give none: it decides which holdings are the same.
	Instruments []InstrumentPin `koanf:"instruments"`
	// Sinks push the figures to other tools.
	Sinks []Sink `koanf:"sinks"`

	// IgnoredEnv lists the environment variables that carry the prefix but
	// name no setting. They are ignored, not an error: Kubernetes injects
	// STONKSNITCH_SERVICE_HOST, STONKSNITCH_PORT and the like into every
	// pod next to a Service called stonksnitch.
	IgnoredEnv []string `koanf:"-"`

	// Warnings are things the owner should see at start-up that do not
	// stop the service: a token left at the placeholder, a variable that
	// looks like a mistyped setting.
	Warnings []string `koanf:"-"`
}

// LogConfig selects what is logged and how.
type LogConfig struct {
	Level  string `koanf:"level"`  // debug, info, warn or error
	Format string `koanf:"format"` // json or text
}

// DatabaseConfig is the PostgreSQL connection.
type DatabaseConfig struct {
	URL             string        `koanf:"url"`
	MaxOpenConns    int           `koanf:"max_open_conns"`
	MaxIdleConns    int           `koanf:"max_idle_conns"`
	ConnMaxLifetime time.Duration `koanf:"conn_max_lifetime"`
	// ConnectWait is how long to keep retrying while the database is not up.
	ConnectWait time.Duration `koanf:"connect_wait"`
	// SlowQuery is the duration from which a statement is logged as slow.
	SlowQuery time.Duration `koanf:"slow_query"`
	// ReadRole names an existing database role that is given read access
	// to the normalised data at start, for a dashboard. Empty: none.
	ReadRole string `koanf:"read_role"`
}

// APIConfig holds the bearer tokens of the HTTP API. An empty token is not
// configured and matches nothing.
type APIConfig struct {
	ReadToken  string `koanf:"read_token"`
	AdminToken string `koanf:"admin_token"`
}

// Connection is one configured login at one broker.
type Connection struct {
	Name     string            `koanf:"name"`
	Kind     string            `koanf:"kind"`
	Interval time.Duration     `koanf:"interval"`
	Settings map[string]string `koanf:"settings"`
	// SecretEnv maps a secret's name to the name of the environment
	// variable that holds it.
	SecretEnv map[string]string `koanf:"secrets"`
	// Secrets maps a secret's name to its resolved value.
	Secrets map[string]string `koanf:"-"`
	// Problem says why the connection cannot be used yet; empty when it can.
	Problem string `koanf:"-"`
}

// Sink is one place the figures are pushed to.
type Sink struct {
	Name     string            `koanf:"name"`
	Kind     string            `koanf:"kind"`
	Interval time.Duration     `koanf:"interval"`
	Settings map[string]string `koanf:"settings"`
	// SecretEnv maps a secret's name to the environment variable holding it.
	SecretEnv map[string]string `koanf:"secrets"`
	Secrets   map[string]string `koanf:"-"`
	// Accounts says where each connection's value goes.
	Accounts []SinkAccount `koanf:"accounts"`
	// Problem says why the sink cannot be used yet; empty when it can.
	Problem string `koanf:"-"`
}

// SinkAccount sends a connection's value to an account of the sink's tool.
type SinkAccount struct {
	Connection string `koanf:"connection"`
	To         string `koanf:"to"`
}

// InstrumentPin says that a connection's ticker (in a market, when given)
// is the instrument with this ISIN.
type InstrumentPin struct {
	Connection string `koanf:"connection"`
	Ticker     string `koanf:"ticker"`
	Market     string `koanf:"market"`
	ISIN       string `koanf:"isin"`
}

var isinRE = regexp.MustCompile(`^[A-Z]{2}[A-Z0-9]{9}[0-9]$`)

// Options says where Load reads from.
type Options struct {
	// File is an optional YAML file. Empty means no file.
	File string
	// Environ returns the environment as KEY=value pairs. Defaults to os.Environ.
	Environ func() []string
}

// Default returns the built-in defaults.
func Default() Config {
	return Config{
		Listen:       ":8080",
		BaseCurrency: "EUR",
		Log:          LogConfig{Level: "info", Format: "json"},
		Database: DatabaseConfig{
			// Each running sync holds one session for its lock.
			MaxOpenConns:    10,
			MaxIdleConns:    2,
			ConnMaxLifetime: 30 * time.Minute,
			ConnectWait:     time.Minute,
			SlowQuery:       500 * time.Millisecond,
		},
	}
}

// Load merges defaults, file and environment, resolves the connections'
// secrets and validates the result. A connection whose secret is missing is
// not an error: it gets a Problem, so that keys can be added one broker at
// a time.
func Load(opts Options) (*Config, error) {
	if opts.Environ == nil {
		opts.Environ = os.Environ
	}
	k := koanf.New(".")
	if err := k.Load(structs.Provider(Default(), "koanf"), nil); err != nil {
		return nil, fmt.Errorf("config: defaults: %w", err)
	}
	if opts.File != "" {
		if err := k.Load(file.Provider(opts.File), yaml.Parser()); err != nil {
			return nil, fmt.Errorf("config: file %s: %w", opts.File, err)
		}
	}
	// Every setting has a default (possibly empty), so the keys loaded so
	// far are exactly the settings the environment may override.
	known := map[string]bool{}
	for _, key := range k.Keys() {
		known[key] = true
	}
	var ignored []string
	if err := k.Load(env.Provider(".", env.Opt{
		Prefix: EnvPrefix,
		TransformFunc: func(name, value string) (string, any) {
			key, v := envKey(name, value)
			if key != "" && !known[key] {
				ignored = append(ignored, name)
				return "", nil
			}
			return key, v
		},
		EnvironFunc: opts.Environ,
	}), nil); err != nil {
		return nil, fmt.Errorf("config: environment: %w", err)
	}

	var cfg Config
	err := k.UnmarshalWithConf("", &cfg, koanf.UnmarshalConf{
		Tag: "koanf",
		DecoderConfig: &mapstructure.DecoderConfig{
			DecodeHook:       mapstructure.StringToTimeDurationHookFunc(),
			WeaklyTypedInput: true,
			ErrorUnused:      true,
			Result:           &cfg,
			TagName:          "koanf",
		},
	})
	if err != nil {
		return nil, fmt.Errorf("config: %w", err)
	}

	sort.Strings(ignored)
	cfg.IgnoredEnv = ignored
	// A token still at the template's placeholder would be a token anyone
	// can guess: it counts as not configured.
	for _, token := range []struct {
		key   string
		value *string
	}{{"api.read_token", &cfg.API.ReadToken}, {"api.admin_token", &cfg.API.AdminToken}} {
		if *token.value == Placeholder {
			*token.value = ""
			cfg.Warnings = append(cfg.Warnings, token.key+" still has the placeholder value and is treated as not configured")
		}
	}
	// Kubernetes' injected variables never contain a double underscore;
	// an ignored variable that does is most likely a mistyped setting.
	for _, name := range ignored {
		if strings.Contains(strings.TrimPrefix(name, EnvPrefix), "__") {
			cfg.Warnings = append(cfg.Warnings, "environment variable "+name+" names no setting and is ignored")
		}
	}
	cfg.resolveSecrets(environMap(opts.Environ()))
	if err := cfg.validate(); err != nil {
		return nil, err
	}
	return &cfg, nil
}

func envKey(k, v string) (string, any) {
	if k == EnvConfigFile {
		return "", nil
	}
	k = strings.ToLower(strings.TrimPrefix(k, EnvPrefix))
	return strings.ReplaceAll(k, "__", "."), v
}

func environMap(environ []string) map[string]string {
	m := make(map[string]string, len(environ))
	for _, kv := range environ {
		if k, v, ok := strings.Cut(kv, "="); ok {
			m[k] = v
		}
	}
	return m
}

func (c *Config) resolveSecrets(environ map[string]string) {
	for i := range c.Connections {
		conn := &c.Connections[i]
		if conn.Interval == 0 {
			conn.Interval = defaultInterval
		}
		conn.Secrets = resolve(conn.SecretEnv, conn.Settings, environ, conn.setProblem)
	}
	for i := range c.Sinks {
		sink := &c.Sinks[i]
		if sink.Interval == 0 {
			sink.Interval = defaultSinkInterval
		}
		sink.Secrets = resolve(sink.SecretEnv, sink.Settings, environ, func(p string) {
			if sink.Problem == "" {
				sink.Problem = p
			}
		})
	}
}

// resolve reads the secrets from the environment, and reports a secret that
// is missing or a secret or setting that still has the placeholder.
func resolve(secretEnv, settings, environ map[string]string, problem func(string)) map[string]string {
	secrets := make(map[string]string, len(secretEnv))
	for _, name := range sortedKeys(secretEnv) {
		variable := secretEnv[name]
		// The key itself where the name of its variable belongs: never
		// repeat it, the problem is shown in the log and on the page.
		if !envName.MatchString(variable) {
			problem(fmt.Sprintf("secret %s: must be the name of an environment variable that holds the key, not the key itself", name))
			continue
		}
		// Pasted keys often end in a newline.
		value := strings.TrimSpace(environ[variable])
		switch {
		case value == "" && !conventionalName.MatchString(variable):
			// It may be the key itself, one that looks like a name.
			problem(fmt.Sprintf("secret %s: the environment variable it names is not set; it must name a variable that holds the key, "+
				"not be the key itself", name))
		case value == "":
			problem(fmt.Sprintf("secret %s: environment variable %s is not set", name, variable))
		case value == Placeholder:
			problem(fmt.Sprintf("secret %s: environment variable %s still has the placeholder value", name, variable))
		default:
			secrets[name] = value
		}
	}
	for _, name := range sortedKeys(settings) {
		if settings[name] == Placeholder {
			problem(fmt.Sprintf("setting %s still has the placeholder value", name))
		}
	}
	return secrets
}

// setProblem keeps the first problem found.
func (c *Connection) setProblem(p string) {
	if c.Problem == "" {
		c.Problem = p
	}
}

var nameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)

var currencyCode = regexp.MustCompile(`^[A-Z]{3}$`)

// envName is what the name of an environment variable looks like.
var envName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// conventionalName is how environment variables are named: upper case, not
// too long. A name that is not may be a key pasted in its place.
var conventionalName = regexp.MustCompile(`^[A-Z_][A-Z0-9_]{0,63}$`)

// pastedKeys are the values under secrets: that are not names of
// variables, likely keys pasted there by mistake.
func pastedKeys(secretEnv map[string]string) []string {
	var out []string
	for _, name := range sortedKeys(secretEnv) {
		if v := secretEnv[name]; v != "" && !envName.MatchString(v) {
			out = append(out, v)
		}
	}
	return out
}

// MinOpenConns is the smallest database pool that holds one sync's lock,
// the reading after it and a query besides.
const MinOpenConns = 4

// SyncsAtOnce is how many syncs may run at once with a pool of n
// connections: each holds one for its lock, and the rest must leave room
// for the queries, the reading after a sync and the API.
func SyncsAtOnce(n int) int { return max(1, (n-2)/2) }

func (c *Config) validate() error {
	var errs []error
	add := func(format string, args ...any) { errs = append(errs, fmt.Errorf(format, args...)) }

	if c.Listen == "" {
		add("listen: must not be empty")
	}
	if !currencyCode.MatchString(c.BaseCurrency) {
		add("base_currency: %q is not a three-letter currency code such as EUR", c.BaseCurrency)
	}
	if c.Database.MaxOpenConns < MinOpenConns {
		add("database.max_open_conns: %d is too few; at least %d (a running sync holds one for its lock)", c.Database.MaxOpenConns, MinOpenConns)
	}
	if c.Database.URL == "" {
		add("database.url: required (set %sDATABASE__URL)", EnvPrefix)
	} else if u, err := url.Parse(c.Database.URL); err != nil || u.Scheme == "" {
		add("database.url: not a valid URL")
	}
	switch c.Log.Level {
	case "debug", "info", "warn", "error":
	default:
		add("log.level: %q is not one of debug, info, warn, error", c.Log.Level)
	}
	switch c.Log.Format {
	case "json", "text":
	default:
		add("log.format: %q is not one of json, text", c.Log.Format)
	}
	seen := map[string]bool{}
	for i, conn := range c.Connections {
		where := fmt.Sprintf("connections[%d]", i)
		switch {
		case !nameRE.MatchString(conn.Name):
			add("%s.name: %q must be lower-case letters, digits and dashes, at most 63 characters", where, conn.Name)
		case seen[conn.Name]:
			add("%s.name: %q is used twice", where, conn.Name)
		}
		seen[conn.Name] = true
		if conn.Kind == "" {
			add("%s.kind: required", where)
		}
		if conn.Interval < minInterval {
			add("%s.interval: %s is below the minimum of %s", where, conn.Interval, minInterval)
		}
		for name, variable := range conn.SecretEnv {
			if variable == "" {
				add("%s.secrets.%s: must name an environment variable", where, name)
			}
		}
	}
	sinks := map[string]bool{}
	for i, sink := range c.Sinks {
		where := fmt.Sprintf("sinks[%d]", i)
		switch {
		case !nameRE.MatchString(sink.Name):
			add("%s.name: %q must be lower-case letters, digits and dashes, at most 63 characters", where, sink.Name)
		case sinks[sink.Name]:
			add("%s.name: %q is used twice", where, sink.Name)
		}
		sinks[sink.Name] = true
		if sink.Kind == "" {
			add("%s.kind: required", where)
		}
		if sink.Interval < minSinkInterval {
			add("%s.interval: %s is below the minimum of %s", where, sink.Interval, minSinkInterval)
		}
		for name, variable := range sink.SecretEnv {
			if variable == "" {
				add("%s.secrets.%s: must name an environment variable", where, name)
			}
		}
		if len(sink.Accounts) == 0 {
			add("%s.accounts: name at least one connection and where its value goes", where)
		}
		from, to := map[string]bool{}, map[string]bool{}
		for j, a := range sink.Accounts {
			at := fmt.Sprintf("%s.accounts[%d]", where, j)
			if !seen[a.Connection] {
				add("%s.connection: there is no connection %q", at, a.Connection)
			} else if from[a.Connection] {
				add("%s.connection: %s is sent twice", at, a.Connection)
			}
			from[a.Connection] = true
			switch {
			case strings.TrimSpace(a.To) == "":
				add("%s.to: required", at)
			case to[a.To]:
				add("%s.to: %q receives two connections", at, a.To)
			}
			to[a.To] = true
		}
	}
	pinned := map[string]bool{}
	for i := range c.Instruments {
		pin := &c.Instruments[i]
		where := fmt.Sprintf("instruments[%d]", i)
		pin.Ticker, pin.Market = model.Ticker(pin.Ticker), strings.ToUpper(strings.TrimSpace(pin.Market))
		pin.ISIN = strings.ToUpper(strings.TrimSpace(pin.ISIN))
		if !seen[pin.Connection] {
			add("%s.connection: there is no connection %s", where, pin.Connection)
		}
		if pin.Ticker == "" {
			add("%s.ticker: required", where)
		}
		if !isinRE.MatchString(pin.ISIN) {
			add("%s.isin: %q is not an ISIN", where, pin.ISIN)
		}
		key := pin.Connection + "|" + pin.Ticker + "|" + pin.Market
		if pinned[key] {
			add("%s: %s %s is pinned twice", where, pin.Connection, pin.Ticker)
		}
		pinned[key] = true
	}
	if len(errs) > 0 {
		return fmt.Errorf("config: %w", errors.Join(errs...))
	}
	return nil
}

// SecretValues returns every secret the configuration holds, for redaction:
// the connections' secrets, the API tokens and the database password.
func (c *Config) SecretValues() []string {
	var out []string
	add := func(v string) {
		if v != "" {
			out = append(out, v)
		}
	}
	for _, conn := range c.Connections {
		for _, name := range sortedKeys(conn.Secrets) {
			add(conn.Secrets[name])
		}
		for _, v := range pastedKeys(conn.SecretEnv) {
			add(v)
		}
	}
	for _, sink := range c.Sinks {
		for _, name := range sortedKeys(sink.Secrets) {
			add(sink.Secrets[name])
		}
		for _, v := range pastedKeys(sink.SecretEnv) {
			add(v)
		}
	}
	add(c.API.ReadToken)
	add(c.API.AdminToken)
	if u, err := url.Parse(c.Database.URL); err == nil {
		if u.User != nil {
			if pw, ok := u.User.Password(); ok {
				add(pw)
			}
		}
		add(u.Query().Get("password"))
	}
	return out
}

// Redacted returns a copy that is safe to print.
func (c *Config) Redacted() Config {
	out := *c
	if out.API.ReadToken != "" {
		out.API.ReadToken = masked
	}
	if out.API.AdminToken != "" {
		out.API.AdminToken = masked
	}
	if u, err := url.Parse(out.Database.URL); err == nil {
		if u.User != nil {
			u.User = url.User(u.User.Username())
		}
		if q := u.Query(); q.Has("password") {
			q.Del("password")
			u.RawQuery = q.Encode()
		}
		out.Database.URL = u.String()
	} else {
		out.Database.URL = masked
	}
	out.Connections = make([]Connection, len(c.Connections))
	for i, conn := range c.Connections {
		conn.Secrets = make(map[string]string, len(c.Connections[i].Secrets))
		for name := range c.Connections[i].Secrets {
			conn.Secrets[name] = masked
		}
		conn.SecretEnv = maskPasted(conn.SecretEnv)
		out.Connections[i] = conn
	}
	out.Sinks = make([]Sink, len(c.Sinks))
	for i, sink := range c.Sinks {
		sink.Secrets = make(map[string]string, len(c.Sinks[i].Secrets))
		for name := range c.Sinks[i].Secrets {
			sink.Secrets[name] = masked
		}
		sink.SecretEnv = maskPasted(sink.SecretEnv)
		out.Sinks[i] = sink
	}
	return out
}

// maskPasted copies secretEnv and masks every value that is not a variable
// name: a key pasted there by mistake.
func maskPasted(secretEnv map[string]string) map[string]string {
	if secretEnv == nil {
		return nil
	}
	out := make(map[string]string, len(secretEnv))
	for name, v := range secretEnv {
		if v != "" && !envName.MatchString(v) {
			v = masked
		}
		out[name] = v
	}
	return out
}

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
