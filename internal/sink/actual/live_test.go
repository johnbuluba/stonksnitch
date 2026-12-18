package actual

import (
	"context"
	"net/http"
	"os"
	"testing"

	"github.com/johnbuluba/stonksnitch/internal/sink"
)

// TestAgainstARealServer writes to a real actual-http-api, so it only runs
// when pointed at one with a THROWAWAY budget that has an off-budget
// account "eToro" and an on-budget account "Checking":
//
//	STONKSNITCH_ACTUAL_TEST_URL=http://127.0.0.1:5007 \
//	STONKSNITCH_ACTUAL_TEST_KEY=... STONKSNITCH_ACTUAL_TEST_BUDGET=<sync id> go test ./internal/sink/actual/
func TestAgainstARealServer(t *testing.T) {
	url := os.Getenv("STONKSNITCH_ACTUAL_TEST_URL")
	if url == "" {
		t.Skip("STONKSNITCH_ACTUAL_TEST_URL is not set")
	}
	cfg := sink.Config{Name: "trial", BaseCurrency: "EUR",
		Settings: map[string]string{"url": url, "budget_sync_id": os.Getenv("STONKSNITCH_ACTUAL_TEST_BUDGET")},
		Secrets:  map[string]string{"api_key": os.Getenv("STONKSNITCH_ACTUAL_TEST_KEY")}}
	ctx := context.Background()
	c := &client{http: http.DefaultClient, base: url, key: cfg.Secrets["api_key"], budget: cfg.Settings["budget_sync_id"]}
	var accounts []account
	if err := c.do(ctx, "GET", "/accounts", nil, &accounts); err != nil {
		t.Fatal(err)
	}
	etoro, err := target(accounts, "eToro")
	if err != nil {
		t.Fatal(err)
	}
	balance := func(day string) int64 {
		t.Helper()
		var b int64
		if err := c.do(ctx, "GET", "/accounts/"+etoro.ID+"/balance?cutoff_date="+day, nil, &b); err != nil {
			t.Fatal(err)
		}
		return b
	}
	rows := func(day string) []transaction {
		t.Helper()
		var out []transaction
		if err := c.do(ctx, "GET", "/accounts/"+etoro.ID+"/transactions?since_date="+day+"&until_date="+day, nil, &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	push := func(day, amount string) sink.Result {
		t.Helper()
		res, err := Actual{}.Push(ctx, cfg, []sink.Value{value(day, amount)})
		if err != nil {
			t.Fatal(err)
		}
		return res
	}

	day, next := "2030-01-02", "2030-01-03"
	push(day, "1234.56")
	if res := push(day, "1234.56"); res.Unchanged != 1 {
		t.Errorf("the same value again: %+v", res)
	}
	push(day, "1200.00")
	if b, r := balance(day), rows(day); b != 1200_00 || len(r) != 1 {
		t.Errorf("after a correction: balance %d, %d rows that day", b, len(r))
	}
	push(next, "1250.00")
	if b, r := balance(next), rows(next); b != 1250_00 || len(r) != 1 {
		t.Errorf("the next day: balance %d, %d rows that day", b, len(r))
	}
	if _, err := (Actual{}).Push(ctx, cfg, []sink.Value{{Connection: "x", To: "Checking", Day: day, Amount: value(day, "1").Amount}}); err == nil {
		t.Error("an on-budget account was written to")
	}
	t.Logf("rows on %s: %+v", day, rows(day))
}
