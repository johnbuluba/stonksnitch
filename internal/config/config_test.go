package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const dbEnv = "STONKSNITCH_DATABASE__URL=postgres://u:pw1234@h/db"

const oneConn = `
connections:
  - name: ibkr-main
    kind: ibkr
    settings: {query_id: "123456"}
    secrets: {token: IBKR_FLEX_TOKEN}
`

func load(t *testing.T, yaml string, env ...string) (*Config, error) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(yaml), 0o600); err != nil {
		t.Fatal(err)
	}
	return Load(Options{File: path, Environ: func() []string { return env }})
}

func mustLoad(t *testing.T, yaml string, env ...string) *Config {
	t.Helper()
	cfg, err := load(t, yaml, env...)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	return cfg
}

func TestLoadDefaults(t *testing.T) {
	cfg := mustLoad(t, oneConn, dbEnv, "IBKR_FLEX_TOKEN=abc")
	if cfg.Listen != ":8080" || cfg.BaseCurrency != "EUR" {
		t.Errorf("listen %q currency %q", cfg.Listen, cfg.BaseCurrency)
	}
	if cfg.Log != (LogConfig{Level: "info", Format: "json"}) {
		t.Errorf("log %+v", cfg.Log)
	}
	if got := cfg.Connections[0].Interval; got != 6*time.Hour {
		t.Errorf("interval %v", got)
	}
	if cfg.Database.ConnectWait != time.Minute {
		t.Errorf("connect wait %v", cfg.Database.ConnectWait)
	}
}

func TestEnvOverridesFile(t *testing.T) {
	cfg := mustLoad(t, "log: {level: info}\n"+oneConn, dbEnv, "STONKSNITCH_LOG__LEVEL=debug")
	if cfg.Log.Level != "debug" {
		t.Errorf("level %q", cfg.Log.Level)
	}
}

func TestLoadResolvesSecrets(t *testing.T) {
	cfg := mustLoad(t, oneConn, dbEnv, "IBKR_FLEX_TOKEN=abc")
	c := cfg.Connections[0]
	if c.Secrets["token"] != "abc" || c.Problem != "" {
		t.Errorf("secrets %v problem %q", c.Secrets, c.Problem)
	}
}

func TestUnsetSecretMarksConnection(t *testing.T) {
	two := oneConn + `
  - name: other
    kind: etoro
    secrets: {api_key: OTHER_KEY}
`
	cases := []struct {
		name, env, want string
	}{
		{"unset", "", "secret token: environment variable IBKR_FLEX_TOKEN is not set"},
		{"empty", "IBKR_FLEX_TOKEN=", "secret token: environment variable IBKR_FLEX_TOKEN is not set"},
		{"placeholder", "IBKR_FLEX_TOKEN=REPLACE_ME", "secret token: environment variable IBKR_FLEX_TOKEN still has the placeholder value"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := []string{dbEnv, "OTHER_KEY=okvalue"}
			if tc.env != "" {
				env = append(env, tc.env)
			}
			cfg := mustLoad(t, two, env...)
			if got := cfg.Connections[0].Problem; got != tc.want {
				t.Errorf("problem %q, want %q", got, tc.want)
			}
			if got := cfg.Connections[1].Problem; got != "" {
				t.Errorf("second connection problem %q", got)
			}
		})
	}
}

// A key pasted where the name of its variable belongs, that happens to
// look like a name, is not repeated in the problem: the problem is shown
// in the log and on the page.
func TestAPastedKeyIsNotRepeated(t *testing.T) {
	key := "x7Qm2LkP9vRt4WnZ8sYb3HcJ6dFg1AeU"
	conf := "connections:\n  - name: t212\n    kind: trading212\n    secrets: {api_key: " + key + "}\n"
	cfg := mustLoad(t, conf, dbEnv)
	p := cfg.Connections[0].Problem
	if p == "" || strings.Contains(p, key) {
		t.Errorf("problem %q", p)
	}
}

func TestStructuralErrorsAreFatal(t *testing.T) {
	conn := func(name, extra string) string {
		return "connections:\n  - name: " + name + "\n    kind: ibkr\n" + extra
	}
	cases := []struct {
		name, yaml string
		env        []string
		want       string
	}{
		{"duplicate name", conn("a", "") + "  - name: a\n    kind: etoro\n", []string{dbEnv}, "a"},
		{"bad name", conn("Bad_Name", ""), []string{dbEnv}, "Bad_Name"},
		{"short interval", conn("a", "    interval: 5m\n"), []string{dbEnv}, "interval"},
		{"no database url", conn("a", ""), nil, "database.url"},
		{"bad level", "log: {level: loud}\n" + conn("a", ""), []string{dbEnv}, "log.level"},
		{"bad format", "log: {format: xml}\n" + conn("a", ""), []string{dbEnv}, "log.format"},
		{"unknown key", "listn: \":1\"\n" + conn("a", ""), []string{dbEnv}, "listn"},
		{"pin for no connection", conn("a", "") + "instruments:\n  - {connection: b, ticker: ACME, isin: US0378331005}\n", []string{dbEnv}, "connection b"},
		{"pin without ticker", conn("a", "") + "instruments:\n  - {connection: a, isin: US0378331005}\n", []string{dbEnv}, "ticker"},
		{"pin with a bad ISIN", conn("a", "") + "instruments:\n  - {connection: a, ticker: ACME, isin: ACME}\n", []string{dbEnv}, "ISIN"},
		{"pin twice", conn("a", "") + "instruments:\n  - {connection: a, ticker: ACME, isin: US0378331005}\n  - {connection: a, ticker: acme, isin: US5949181045}\n", []string{dbEnv}, "twice"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := load(t, tc.yaml, tc.env...)
			if err == nil {
				t.Fatal("no error")
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error %q does not name %q", err, tc.want)
			}
		})
	}
}

func TestSecretValues(t *testing.T) {
	cfg := mustLoad(t, oneConn, dbEnv, "IBKR_FLEX_TOKEN=abcdef",
		"STONKSNITCH_API__READ_TOKEN=readtok", "STONKSNITCH_API__ADMIN_TOKEN=admintok")
	got := map[string]bool{}
	for _, v := range cfg.SecretValues() {
		if v == "" {
			t.Error("empty secret value")
		}
		got[v] = true
	}
	for _, want := range []string{"abcdef", "readtok", "admintok", "pw1234"} {
		if !got[want] {
			t.Errorf("missing %q in %v", want, got)
		}
	}
}

func TestRedacted(t *testing.T) {
	cfg := mustLoad(t, oneConn, dbEnv, "IBKR_FLEX_TOKEN=abcdef",
		"STONKSNITCH_API__READ_TOKEN=readtok", "STONKSNITCH_API__ADMIN_TOKEN=admintok")
	out := fmt.Sprintf("%+v", cfg.Redacted())
	for _, v := range cfg.SecretValues() {
		if strings.Contains(out, v) {
			t.Errorf("redacted config contains %q: %s", v, out)
		}
	}
}

// Kubernetes injects <SERVICE>_SERVICE_HOST, <SERVICE>_PORT, … into every pod
// of the namespace; with a Service named stonksnitch they carry our prefix.
func TestUnknownEnvIsIgnored(t *testing.T) {
	cfg, err := load(t, oneConn, dbEnv,
		"STONKSNITCH_SERVICE_HOST=10.0.0.1",
		"STONKSNITCH_PORT=tcp://10.0.0.1:8080",
		"STONKSNITCH_PORT_8080_TCP_ADDR=10.0.0.1",
		"STONKSNITCH_TEST_DATABASE_URL=postgres://x",
		"STONKSNITCH_LOG__LEVEL=warn")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Log.Level != "warn" {
		t.Errorf("known variable not applied: level %q", cfg.Log.Level)
	}
	want := []string{"STONKSNITCH_PORT", "STONKSNITCH_PORT_8080_TCP_ADDR", "STONKSNITCH_SERVICE_HOST", "STONKSNITCH_TEST_DATABASE_URL"}
	if fmt.Sprint(cfg.IgnoredEnv) != fmt.Sprint(want) {
		t.Errorf("IgnoredEnv = %v, want %v", cfg.IgnoredEnv, want)
	}
}

// A token left at the template's placeholder must not be a working token.
func TestPlaceholderAPITokensAreNotConfigured(t *testing.T) {
	cfg := mustLoad(t, oneConn, dbEnv,
		"STONKSNITCH_API__READ_TOKEN=REPLACE_ME", "STONKSNITCH_API__ADMIN_TOKEN=REPLACE_ME")
	if cfg.API.ReadToken != "" || cfg.API.AdminToken != "" {
		t.Errorf("placeholder tokens kept: %+v", cfg.API)
	}
	if len(cfg.Warnings) != 2 || !strings.Contains(cfg.Warnings[0], "api.read_token") {
		t.Errorf("warnings %v", cfg.Warnings)
	}
}

// A mistyped setting must be visible: Kubernetes' own variables never have
// a double underscore, ours always do below the top level.
func TestIgnoredEnvWithNestingIsWarned(t *testing.T) {
	cfg := mustLoad(t, oneConn, dbEnv, "STONKSNITCH_SERVICE_HOST=10.0.0.1", "STONKSNITCH_API__ADMIN_TOKN=x")
	if len(cfg.Warnings) != 1 || !strings.Contains(cfg.Warnings[0], "STONKSNITCH_API__ADMIN_TOKN") {
		t.Errorf("warnings %v", cfg.Warnings)
	}
}

func TestSecretsAreTrimmedAndURLPasswordsMasked(t *testing.T) {
	cfg := mustLoad(t, oneConn, "STONKSNITCH_DATABASE__URL=postgres://u@h/db?password=querypw99&sslmode=disable", "IBKR_FLEX_TOKEN= abc123\n")
	if got := cfg.Connections[0].Secrets["token"]; got != "abc123" {
		t.Errorf("token %q: a pasted newline must not become part of the key", got)
	}
	found := false
	for _, v := range cfg.SecretValues() {
		found = found || v == "querypw99"
	}
	if !found {
		t.Error("a password in the URL's query is not treated as a secret")
	}
	if out := fmt.Sprintf("%+v", cfg.Redacted()); strings.Contains(out, "querypw99") {
		t.Errorf("redacted config shows the password: %s", out)
	}
}

func TestInstrumentPinsAreLoaded(t *testing.T) {
	cfg, err := load(t, "connections:\n  - name: a\n    kind: ibkr\ninstruments:\n  - {connection: a, ticker: wrld, market: de, isin: ie00b4l5y983}\n", dbEnv)
	if err != nil {
		t.Fatal(err)
	}
	want := InstrumentPin{Connection: "a", Ticker: "WRLD", Market: "DE", ISIN: "IE00B4L5Y983"}
	if len(cfg.Instruments) != 1 || cfg.Instruments[0] != want {
		t.Errorf("pins %+v", cfg.Instruments)
	}
}

func TestBaseCurrencyMustBeACode(t *testing.T) {
	if cfg := mustLoad(t, "base_currency: USD\n", "STONKSNITCH_DATABASE__URL=postgres://u:p@h/d"); cfg.BaseCurrency != "USD" {
		t.Errorf("base currency %q", cfg.BaseCurrency)
	}
	for _, bad := range []string{"usd", "EURO", `""`, "E1R"} {
		if _, err := load(t, "base_currency: "+bad+"\n", "STONKSNITCH_DATABASE__URL=postgres://u:p@h/d"); err == nil || !strings.Contains(err.Error(), "base_currency") {
			t.Errorf("%s: %v", bad, err)
		}
	}
}

const oneSink = oneConn + `
sinks:
  - name: budget
    kind: actual
    settings: {url: "http://actual-http-api:5007", budget_sync_id: "0000-1111"}
    secrets: {api_key: ACTUAL_HTTP_API_KEY}
    accounts:
      - {connection: ibkr-main, to: "Interactive Brokers"}
`

func TestSinksAreLoaded(t *testing.T) {
	cfg := mustLoad(t, oneSink, dbEnv, "IBKR_FLEX_TOKEN=abc", "ACTUAL_HTTP_API_KEY=sink-key-123")
	if len(cfg.Sinks) != 1 {
		t.Fatalf("sinks %+v", cfg.Sinks)
	}
	s := cfg.Sinks[0]
	if s.Name != "budget" || s.Kind != "actual" || s.Interval != time.Hour || s.Problem != "" ||
		s.Secrets["api_key"] != "sink-key-123" || s.Settings["budget_sync_id"] != "0000-1111" ||
		len(s.Accounts) != 1 || s.Accounts[0] != (SinkAccount{Connection: "ibkr-main", To: "Interactive Brokers"}) {
		t.Errorf("sink %+v", s)
	}
	if got := strings.Join(cfg.SecretValues(), ","); !strings.Contains(got, "sink-key-123") {
		t.Errorf("the sink's key is not redacted: %s", got)
	}
	if r := cfg.Redacted(); r.Sinks[0].Secrets["api_key"] == "sink-key-123" || cfg.Sinks[0].Secrets["api_key"] != "sink-key-123" {
		t.Errorf("redacted copy %+v, original %+v", r.Sinks[0].Secrets, cfg.Sinks[0].Secrets)
	}
}

func TestUnsetSinkSecretMarksTheSink(t *testing.T) {
	cfg := mustLoad(t, oneSink, dbEnv, "IBKR_FLEX_TOKEN=abc")
	if p := cfg.Sinks[0].Problem; !strings.Contains(p, "ACTUAL_HTTP_API_KEY is not set") {
		t.Errorf("problem %q", p)
	}
}

func TestSinkErrorsAreFatal(t *testing.T) {
	cases := map[string]string{
		"no such connection": `
sinks:
  - {name: budget, kind: actual, accounts: [{connection: nope, to: X}]}`,
		"no accounts": `
sinks:
  - {name: budget, kind: actual}`,
		"no target": `
sinks:
  - {name: budget, kind: actual, accounts: [{connection: ibkr-main}]}`,
		"target twice": `
sinks:
  - {name: budget, kind: actual, accounts: [{connection: ibkr-main, to: X}, {connection: ibkr-main, to: X}]}`,
		"bad name": `
sinks:
  - {name: Budget, kind: actual, accounts: [{connection: ibkr-main, to: X}]}`,
		"no kind": `
sinks:
  - {name: budget, accounts: [{connection: ibkr-main, to: X}]}`,
		"too often": `
sinks:
  - {name: budget, kind: actual, interval: 1m, accounts: [{connection: ibkr-main, to: X}]}`,
	}
	for name, yaml := range cases {
		if _, err := load(t, oneConn+yaml, dbEnv, "IBKR_FLEX_TOKEN=abc"); err == nil {
			t.Errorf("%s: loaded", name)
		}
	}
}

// Each running sync holds a database connection for its lock; a pool too
// small for a sync, the reading after it and a query would stall.
func TestThePoolMustHoldASyncAndItsQueries(t *testing.T) {
	if _, err := load(t, "database: {max_open_conns: 3}\n", "STONKSNITCH_DATABASE__URL=postgres://u:p@h/d"); err == nil ||
		!strings.Contains(err.Error(), "database.max_open_conns") {
		t.Errorf("3 connections: %v", err)
	}
	if _, err := load(t, "database: {max_open_conns: 4}\n", "STONKSNITCH_DATABASE__URL=postgres://u:p@h/d"); err != nil {
		t.Errorf("4 connections: %v", err)
	}
}

// The most likely mistake with secrets: the key itself pasted where the
// name of its environment variable belongs. It must never be printed (the
// problem text reaches the log, `config check` and the open status page),
// and it is redacted wherever else it would appear.
func TestAKeyPastedUnderSecretsIsNotEchoed(t *testing.T) {
	pasted := strings.Replace(oneConn, "{token: IBKR_FLEX_TOKEN}", "{token: 'abc123-real/key+pasted='}", 1)
	cfg := mustLoad(t, pasted, dbEnv)
	got := cfg.Connections[0].Problem
	if strings.Contains(got, "abc123") || !strings.Contains(got, "secret token") || !strings.Contains(got, "name of an environment variable") {
		t.Errorf("problem %q", got)
	}
	redacted := false
	for _, v := range cfg.SecretValues() {
		if v == "abc123-real/key+pasted=" {
			redacted = true
		}
	}
	if !redacted {
		t.Error("the pasted key is not among the values the log redacts")
	}
	// config check prints Redacted(), secrets names included.
	if out := fmt.Sprintf("%+v", cfg.Redacted()); strings.Contains(out, "abc123") {
		t.Errorf("Redacted() still shows the pasted key: %s", out)
	}
	// A plain name of a variable is still a name, even in lower case.
	named := strings.Replace(oneConn, "{token: IBKR_FLEX_TOKEN}", "{token: ibkr_token}", 1)
	if got := mustLoad(t, named, dbEnv, "ibkr_token=x").Connections[0].Problem; got != "" {
		t.Errorf("a lower-case variable name: %q", got)
	}
}
