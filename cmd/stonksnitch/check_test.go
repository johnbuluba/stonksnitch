package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/johnbuluba/stonksnitch/internal/config"
)

const checkConfig = `
database:
  url: postgres://u:p@h/db
  read_role: grafana
connections:
  - name: ibkr
    kind: ibkr
    settings: {query_id: "1", key_expires_on: "next year"}
    secrets: {token: CHECK_IBKR_TOKEN}
instruments:
  - {connection: ibkr, ticker: VWCE, isin: IE00BK5BQT80}
sinks:
  - name: folio
    kind: ghostfolio
    settings: {url: "not a url"}
    secrets: {access_token: CHECK_GF_TOKEN}
    accounts: [{connection: ibkr, to: Broker}]
  - name: other
    kind: nosuchsink
    accounts: [{connection: ibkr, to: Broker}]
`

// config check must say what serve would say about every connection and sink.
func TestConfigCheckAgreesWithServe(t *testing.T) {
	file := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(file, []byte(checkConfig), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CHECK_IBKR_TOKEN", "tok")
	t.Setenv("CHECK_GF_TOKEN", "gftok")
	cfg, err := config.Load(config.Options{File: file})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	lines := strings.Join(checkLines(cfg), "\n")
	for _, want := range []string{
		`connection ibkr (ibkr): cannot be used: setting key_expires_on "next year" is not a date`,
		`sink folio (ghostfolio): cannot be used: setting url: "not a url" is not a URL`,
		`sink other (nosuchsink): cannot be used: there is no sink of kind "nosuchsink"`,
	} {
		if !strings.Contains(lines, want) {
			t.Errorf("missing %q in:\n%s", want, lines)
		}
	}

	out, err := yaml.Marshal(printable(cfg.Redacted()))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"read_role: grafana", "isin: IE00BK5BQT80", "name: folio", "access_token: CHECK_GF_TOKEN"} {
		if !strings.Contains(string(out), want) {
			t.Errorf("printed config lacks %q:\n%s", want, out)
		}
	}
	for _, secret := range []string{"tok\n", "gftok", ":p@"} {
		if strings.Contains(string(out), secret) {
			t.Errorf("printed config shows a secret %q", secret)
		}
	}
}
