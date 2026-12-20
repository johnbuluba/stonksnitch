package ghostfolio

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/johnbuluba/stonksnitch/internal/config"
	"github.com/johnbuluba/stonksnitch/internal/sink"
	"github.com/johnbuluba/stonksnitch/internal/store"
)

// TestAgainstARealServer copies real history into a real Ghostfolio, so it
// only runs when pointed at a THROWAWAY Ghostfolio user and a database
// holding stonksnitch's figures (a copy, never the live one):
//
//	STONKSNITCH_GHOSTFOLIO_TEST_URL=http://127.0.0.1:3333 \
//	STONKSNITCH_GHOSTFOLIO_TEST_TOKEN=... \
//	STONKSNITCH_GHOSTFOLIO_TEST_DATABASE=postgres://... \
//	STONKSNITCH_GHOSTFOLIO_TEST_ACCOUNTS='etoro=eToro (trial),ibkr=IBKR (trial)' \
//	go test -run AgainstARealServer -v -timeout 2h ./internal/sink/ghostfolio/
//
// It runs the sink twice: the second run must find nothing to write.
func TestAgainstARealServer(t *testing.T) {
	u := os.Getenv("STONKSNITCH_GHOSTFOLIO_TEST_URL")
	if u == "" {
		t.Skip("STONKSNITCH_GHOSTFOLIO_TEST_URL is not set")
	}
	dbc := config.Default().Database
	dbc.URL = os.Getenv("STONKSNITCH_GHOSTFOLIO_TEST_DATABASE")
	s, err := store.Open(ctx, dbc)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	base, err := s.BaseCurrency(ctx)
	if err != nil || base == "" {
		t.Fatalf("base currency %q: %v", base, err)
	}
	cfg := sink.Config{Name: "trial", BaseCurrency: base, Settings: map[string]string{"url": u},
		Secrets: map[string]string{"access_token": os.Getenv("STONKSNITCH_GHOSTFOLIO_TEST_TOKEN")}}
	if c := os.Getenv("STONKSNITCH_GHOSTFOLIO_TEST_COMBINE"); c != "" {
		cfg.Settings["combine"] = c
	}
	var accounts []sink.Account
	for _, pair := range strings.Split(os.Getenv("STONKSNITCH_GHOSTFOLIO_TEST_ACCOUNTS"), ",") {
		conn, to, ok := strings.Cut(strings.TrimSpace(pair), "=")
		if !ok {
			t.Fatalf("account %q: want connection=Ghostfolio account", pair)
		}
		accounts = append(accounts, sink.Account{Connection: conn, To: to})
		h, err := s.SinkHistory(ctx, conn)
		if err != nil {
			t.Fatal(err)
		}
		p := planHistory(heldOf(h), h.Rows, combines(cfg))
		t.Logf("%s: %d rows become %d activities; left out %v; cash %v on %s", conn, len(h.Rows), len(p.Activities), p.Skipped, str(h.Cash), h.Day)
	}

	start := time.Now()
	res, err := Ghostfolio{}.PushHistory(ctx, cfg, s, accounts)
	t.Logf("first run: %+v in %s", res, time.Since(start).Round(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	start = time.Now()
	res, err = Ghostfolio{}.PushHistory(ctx, cfg, s, accounts)
	t.Logf("second run: %+v in %s", res, time.Since(start).Round(time.Second))
	if err != nil || res.Written != 0 {
		t.Fatalf("the second run wrote %d: %v", res.Written, err)
	}
}

func str(p *string) string {
	if p == nil {
		return "<nil>"
	}
	return *p
}
