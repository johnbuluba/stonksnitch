package actual

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/shopspring/decimal"

	"github.com/johnbuluba/stonksnitch/internal/sink"
)

// fakeAPI is actual-http-api with one budget held in memory.
type fakeAPI struct {
	mu       sync.Mutex
	accounts []account
	txs      map[string][]transaction // by account id
	next     int
	posts    int
	patches  int
	headers  http.Header
}

const syncID = "0000-aaaa"

func newFake() *fakeAPI {
	return &fakeAPI{
		accounts: []account{
			{ID: "acc-etoro", Name: "eToro", OffBudget: true},
			{ID: "acc-checking", Name: "Checking"},
			{ID: "acc-old", Name: "Old broker", OffBudget: true, Closed: true},
		},
		txs: map[string][]transaction{"acc-etoro": {{ID: "manual", Amount: 1_000_00, Date: "2025-01-01"}}},
	}
}

func (f *fakeAPI) balance(acct string) int64 { return f.balanceOn(acct, "9999-12-31") }

// balanceOn is the balance with the rows up to and including a day, as the
// real endpoint's cutoff_date gives it.
func (f *fakeAPI) balanceOn(acct, day string) int64 {
	var sum int64
	for _, t := range f.txs[acct] {
		if t.Date <= day {
			sum += t.Amount
		}
	}
	return sum
}

func (f *fakeAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.headers = r.Header.Clone()
	if r.Header.Get("x-api-key") != "api-key-1" {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":"unauthorized"}`))
		return
	}
	reply := func(v any) { _ = json.NewEncoder(w).Encode(map[string]any{"data": v}) }
	parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/v1/budgets/"+syncID+"/"), "/")
	switch {
	case r.Method == "GET" && len(parts) == 1 && parts[0] == "accounts":
		reply(f.accounts)
	case r.Method == "GET" && len(parts) == 3 && parts[2] == "balance":
		// Without a cutoff the real one stops at today.
		day := r.URL.Query().Get("cutoff_date")
		if day == "" {
			day = time.Now().Format(time.DateOnly)
		}
		reply(f.balanceOn(parts[1], day))
	case r.Method == "GET" && len(parts) == 3 && parts[2] == "transactions":
		day := r.URL.Query().Get("since_date")
		if day == "" || r.URL.Query().Get("until_date") != day {
			http.Error(w, `{"error":"since_date"}`, 400)
			return
		}
		out := []transaction{}
		for _, t := range f.txs[parts[1]] {
			if t.Date == day {
				out = append(out, t)
			}
		}
		reply(out)
	case r.Method == "POST" && len(parts) == 3 && parts[2] == "transactions":
		var body struct{ Transaction transaction }
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		f.next++
		f.posts++
		body.Transaction.ID = "t" + string(rune('0'+f.next))
		f.txs[parts[1]] = append(f.txs[parts[1]], body.Transaction)
		_ = json.NewEncoder(w).Encode(map[string]any{"message": "ok"})
	case r.Method == "PATCH" && len(parts) == 2 && parts[0] == "transactions":
		var body struct{ Transaction transaction }
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		f.patches++
		for acct, list := range f.txs {
			for i := range list {
				if list[i].ID == parts[1] {
					f.txs[acct][i].Amount = body.Transaction.Amount
				}
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"message": "Transaction updated"})
	default:
		http.Error(w, `{"error":"not found"}`, 404)
	}
}

func setup(t *testing.T) (*fakeAPI, sink.Config) {
	t.Helper()
	f := newFake()
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	return f, sink.Config{Name: "budget", BaseCurrency: "EUR",
		Settings: map[string]string{"url": srv.URL, "budget_sync_id": syncID},
		Secrets:  map[string]string{"api_key": "api-key-1"}}
}

func value(day, amount string) sink.Value {
	return sink.Value{Connection: "etoro", To: "eToro", Day: day, Amount: decimal.RequireFromString(amount)}
}

// The days are in the future: without the cutoff the balance would leave
// the sink's own rows out and it would keep adding to them.
func TestPushKeepsOneRowADayAndCorrectsIt(t *testing.T) {
	f, cfg := setup(t)
	a := Actual{}
	ctx := context.Background()

	// 1000.00 is there; the value is 1234.56: one row of 234.56.
	if res, err := a.Push(ctx, cfg, []sink.Value{value("2030-01-02", "1234.56")}); err != nil || res.Written != 1 {
		t.Fatalf("%+v, %v", res, err)
	}
	// The same again writes nothing.
	if res, err := a.Push(ctx, cfg, []sink.Value{value("2030-01-02", "1234.56")}); err != nil || res.Unchanged != 1 || res.Written != 0 {
		t.Fatalf("%+v, %v", res, err)
	}
	// A new value the same day corrects that row.
	if _, err := a.Push(ctx, cfg, []sink.Value{value("2030-01-02", "1200.00")}); err != nil {
		t.Fatal(err)
	}
	if f.posts != 1 || f.patches != 1 || f.balance("acc-etoro") != 1200_00 {
		t.Fatalf("posts %d patches %d balance %d", f.posts, f.patches, f.balance("acc-etoro"))
	}
	row := f.txs["acc-etoro"][1]
	if row.Amount != 200_00 || row.ImportedID != "stonksnitch:budget:etoro:2030-01-02" || row.Date != "2030-01-02" ||
		!row.Cleared || row.PayeeName != "stonksnitch" || !strings.Contains(row.Notes, "etoro") {
		t.Errorf("row %+v", row)
	}
	// The next day is a row of its own.
	if _, err := a.Push(ctx, cfg, []sink.Value{value("2030-01-03", "1250.00")}); err != nil {
		t.Fatal(err)
	}
	if f.posts != 2 || len(f.txs["acc-etoro"]) != 3 || f.balance("acc-etoro") != 1250_00 {
		t.Errorf("posts %d rows %d balance %d", f.posts, len(f.txs["acc-etoro"]), f.balance("acc-etoro"))
	}
}

func TestPushRefusesAccountsItMustNotTouch(t *testing.T) {
	f, cfg := setup(t)
	values := []sink.Value{
		{Connection: "ibkr", To: "Checking", Day: "2026-01-02", Amount: decimal.RequireFromString("5")},
		{Connection: "f24", To: "Old broker", Day: "2026-01-02", Amount: decimal.RequireFromString("5")},
		{Connection: "t212", To: "Nowhere", Day: "2026-01-02", Amount: decimal.RequireFromString("5")},
		value("2026-01-02", "1100"),
	}
	res, err := Actual{}.Push(context.Background(), cfg, values)
	if err == nil {
		t.Fatal("no error")
	}
	for _, want := range []string{`"Checking" is on budget`, `"Old broker" is closed`, `no account "Nowhere"`} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q lacks %q", err, want)
		}
	}
	// The good one is still written.
	if res.Written != 1 || f.balance("acc-etoro") != 1100_00 || len(f.txs["acc-checking"]) != 0 {
		t.Errorf("%+v, eToro %d, checking rows %d", res, f.balance("acc-etoro"), len(f.txs["acc-checking"]))
	}
}

func TestPushFindsAnAccountByID(t *testing.T) {
	f, cfg := setup(t)
	v := value("2026-01-02", "1000.01")
	v.To = "acc-etoro"
	if _, err := (Actual{}).Push(context.Background(), cfg, []sink.Value{v}); err != nil || f.balance("acc-etoro") != 1000_01 {
		t.Errorf("%v, balance %d", err, f.balance("acc-etoro"))
	}
}

func TestPushSendsTheEncryptionPassword(t *testing.T) {
	f, cfg := setup(t)
	cfg.Secrets["encryption_password"] = "e2e-pass"
	if _, err := (Actual{}).Push(context.Background(), cfg, []sink.Value{value("2026-01-02", "1000")}); err != nil {
		t.Fatal(err)
	}
	if got := f.headers.Get("budget-encryption-password"); got != "e2e-pass" {
		t.Errorf("header %q", got)
	}
}

func TestPushReportsAWrongKey(t *testing.T) {
	_, cfg := setup(t)
	cfg.Secrets["api_key"] = "wrong"
	_, err := Actual{}.Push(context.Background(), cfg, []sink.Value{value("2026-01-02", "1")})
	if err == nil || !strings.Contains(err.Error(), "401") {
		t.Errorf("error %v", err)
	}
}

func TestCheck(t *testing.T) {
	_, cfg := setup(t)
	if err := (Actual{}).Check(cfg); err != nil {
		t.Errorf("good config: %v", err)
	}
	for _, missing := range []string{"url", "budget_sync_id"} {
		c := cfg
		c.Settings = map[string]string{"url": "http://x", "budget_sync_id": "y"}
		delete(c.Settings, missing)
		if err := (Actual{}).Check(c); err == nil || !strings.Contains(err.Error(), missing) {
			t.Errorf("without %s: %v", missing, err)
		}
	}
	c := cfg
	c.Secrets = map[string]string{}
	if err := (Actual{}).Check(c); err == nil || !strings.Contains(err.Error(), "api_key") {
		t.Errorf("without a key: %v", err)
	}
}
