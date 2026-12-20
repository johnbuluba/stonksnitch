package ghostfolio

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/johnbuluba/stonksnitch/internal/sink"
	"github.com/johnbuluba/stonksnitch/internal/store"
	"github.com/shopspring/decimal"
)

var ctx = context.Background()

// fakeGhostfolio is an in-memory Ghostfolio with the endpoints the sink uses.
type fakeGhostfolio struct {
	mu         sync.Mutex
	accounts   []account
	activities []activity
	profiles   map[string]assetProfile
	// balances are per account and day, as Ghostfolio keeps them; the
	// account shows the latest.
	balances map[string]map[string]string
	imports  int
	deletes  int
	lookups  map[string][]lookupItem
	next     int
	// failReads is how many reads of the accounts answer 500 first, as
	// Ghostfolio does when its portfolio calculation stalls.
	failReads int
	reads     int
}

func newFake() *fakeGhostfolio {
	return &fakeGhostfolio{profiles: map[string]assetProfile{}, balances: map[string]map[string]string{}, lookups: map[string][]lookupItem{}}
}

func (f *fakeGhostfolio) id() string { f.next++; return "id-" + strconv.Itoa(f.next) }

// balance is what Ghostfolio shows as an account's balance: its latest.
func (f *fakeGhostfolio) balance(id string) string {
	day := ""
	for d := range f.balances[id] {
		day = max(day, d)
	}
	return f.balances[id][day]
}

func (f *fakeGhostfolio) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	reply := func(v any) { _ = json.NewEncoder(w).Encode(v) }
	if r.URL.Path == "/api/v1/auth/anonymous" {
		var body map[string]string
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body["accessToken"] != "secret" {
			http.Error(w, `{"message":"Forbidden"}`, http.StatusForbidden)
			return
		}
		reply(map[string]string{"authToken": "jwt"})
		return
	}
	if r.Header.Get("Authorization") != "Bearer jwt" {
		http.Error(w, "unauthorised", http.StatusUnauthorized)
		return
	}
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/api/v1/accounts":
		f.reads++
		if f.failReads > 0 {
			f.failReads--
			http.Error(w, `{"statusCode":500,"message":"Internal server error"}`, http.StatusInternalServerError)
			return
		}
		reply(map[string]any{"accounts": f.accounts})
	case r.Method == http.MethodPost && r.URL.Path == "/api/v1/accounts":
		var body struct {
			account
			Balance json.Number `json:"balance"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		a := body.account
		a.ID = f.id()
		f.accounts = append(f.accounts, a)
		// Ghostfolio dates the balance an account is made with today.
		f.balances[a.ID] = map[string]string{time.Now().UTC().Format("2006-01-02"): body.Balance.String()}
		reply(a)
	case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/balances"):
		var b struct {
			Balance json.Number `json:"balance"`
			Date    string      `json:"date"`
		}
		_ = json.NewDecoder(r.Body).Decode(&b)
		id := strings.Split(r.URL.Path, "/")[4]
		if f.balances[id] == nil {
			f.balances[id] = map[string]string{}
		}
		f.balances[id][b.Date[:10]] = b.Balance.String()
		reply(map[string]any{})
	case r.Method == http.MethodGet && r.URL.Path == "/api/v1/activities":
		q := r.URL.Query()
		var of []activity
		for _, a := range f.activities {
			if a.AccountID == q.Get("accounts") {
				of = append(of, a)
			}
		}
		skip, _ := strconv.Atoi(q.Get("skip"))
		take, _ := strconv.Atoi(q.Get("take"))
		page := of[min(skip, len(of)):min(skip+take, len(of))]
		// Ghostfolio lists an activity's tags as objects, not as the ids
		// the import takes.
		listed := make([]map[string]any, 0, len(page))
		for _, a := range page {
			b, _ := json.Marshal(a)
			var m map[string]any
			_ = json.Unmarshal(b, &m)
			tags := []map[string]string{}
			for _, id := range a.Tags {
				tags = append(tags, map[string]string{"id": id, "name": "tag " + id, "userId": "u"})
			}
			m["tags"] = tags
			m["assetProfile"] = map[string]any{"dataSource": a.DataSource, "symbol": a.Symbol, "isin": nil}
			listed = append(listed, m)
		}
		reply(map[string]any{"activities": listed, "count": len(of)})
	case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/api/v1/activities/"):
		id := strings.TrimPrefix(r.URL.Path, "/api/v1/activities/")
		for i, a := range f.activities {
			if a.ID == id {
				f.activities = append(f.activities[:i], f.activities[i+1:]...)
				f.deletes++
				reply(a)
				return
			}
		}
		http.NotFound(w, r)
	case r.Method == http.MethodPost && r.URL.Path == "/api/v1/import":
		var body struct {
			Activities    []activity     `json:"activities"`
			AssetProfiles []assetProfile `json:"assetProfiles"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		for _, p := range body.AssetProfiles {
			f.profiles[p.Symbol] = p
		}
		for _, a := range body.Activities {
			if a.DataSource == "MANUAL" {
				if _, ok := f.profiles[a.Symbol]; !ok {
					http.Error(w, "unknown manual symbol "+a.Symbol, http.StatusBadRequest)
					return
				}
			}
			a.ID = f.id()
			f.activities = append(f.activities, a)
		}
		f.imports++
		w.WriteHeader(http.StatusCreated)
		reply(map[string]any{"activities": body.Activities})
	case r.Method == http.MethodGet && r.URL.Path == "/api/v1/symbol/lookup":
		reply(map[string]any{"items": f.lookups[r.URL.Query().Get("query")]})
	default:
		http.Error(w, "no route "+r.Method+" "+r.URL.Path, http.StatusNotFound)
	}
}

type fakeData struct {
	rebuilding bool
	history    map[string]store.SinkHistory
}

func (d *fakeData) SinkHistory(_ context.Context, connection string) (store.SinkHistory, error) {
	return d.history[connection], nil
}
func (d *fakeData) Rebuilding(context.Context) (bool, error) { return d.rebuilding, nil }

func setup(t *testing.T) (*fakeGhostfolio, sink.Config) {
	t.Helper()
	lookups = newCache(lookups.ttl)
	f := newFake()
	f.lookups["US1"] = []lookupItem{{DataSource: "COINGECKO", Symbol: "x", Currency: "USD"},
		{DataSource: "YAHOO", Symbol: "ABC.SG", Currency: "EUR"}, {DataSource: "YAHOO", Symbol: "ABC", Currency: "USD"}}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	return f, sink.Config{Name: "folio", Settings: map[string]string{"url": srv.URL}, Secrets: map[string]string{"access_token": "secret"}, BaseCurrency: "EUR"}
}

func history() *fakeData {
	rows := []store.SinkRow{
		row("1", "2025-01-02T10:00:00Z", "BUY", "STOCK", "US1", "2", "", "USD", "-20"),
		row("2", "2025-02-02T10:00:00Z", "FEE", "", "", "", "", "USD", "-1"),
		row("3", "2025-03-02T10:00:00Z", "BUY", "STOCK", "XYZ:GB", "1", "", "GBP", "-5"),
	}
	rows[2].ISIN, rows[2].InstrumentCurrency = "", "GBP"
	return &fakeData{history: map[string]store.SinkHistory{"etoro": {Connection: "etoro", Rows: rows, Day: "2025-03-05", Cash: sp("12.50"),
		Prices: []store.SinkPrice{{Instrument: "XYZ:GB", Day: "2025-03-05", Price: "6", Currency: "GBP"}}}}}
}

var accounts = []sink.Account{{Connection: "etoro", To: "eToro"}}

// dayAfter is a time n days after 2020-01-01.
func dayAfter(n int) string {
	return time.Date(2020, 1, 1, 10, 0, 0, 0, time.UTC).AddDate(0, 0, n).Format("2006-01-02T15:04:05Z")
}

func TestFirstRunCopiesTheHistory(t *testing.T) {
	f, cfg := setup(t)
	res, err := Ghostfolio{}.PushHistory(ctx, cfg, history(), accounts)
	if err != nil || res.Written != 3 || res.Unchanged != 0 {
		t.Fatalf("%+v %v", res, err)
	}
	if len(f.accounts) != 1 || f.accounts[0].Name != "eToro" || f.accounts[0].Currency != "EUR" {
		t.Errorf("accounts %+v", f.accounts)
	}
	byType := map[string]activity{}
	for _, a := range f.activities {
		byType[a.Type+":"+a.Currency] = a
		if !strings.HasPrefix(a.Comment, "stonksnitch:etoro:a:") {
			t.Errorf("comment %q", a.Comment)
		}
	}
	// The listing in the instrument's own currency wins over a foreign one.
	if b := byType["BUY:USD"]; b.DataSource != "YAHOO" || b.Symbol != "ABC" || b.UnitPrice.String() != "10" {
		t.Errorf("buy %+v", b)
	}
	// Without an ISIN: the sink's own instrument, priced as the broker valued it.
	gb := byType["BUY:GBP"]
	if p := f.profiles[gb.Symbol]; gb.DataSource != "MANUAL" || p.Currency != "GBP" || len(p.MarketData) != 1 || p.MarketData[0].MarketPrice.String() != "6" {
		t.Errorf("unlisted %+v profile %+v", gb, p)
	}
	if fee := byType["FEE:USD"]; fee.DataSource != "MANUAL" || f.profiles[fee.Symbol].Name != "etoro: fees and interest" {
		t.Errorf("fee %+v", fee)
	}
	// The snapshot day is in the past, so the balance the account was made
	// with, dated today, is the one Ghostfolio shows: it must be the cash.
	if id := f.accounts[0].ID; f.balances[id]["2025-03-05"] != "12.50" || f.balance(id) != "12.50" {
		t.Errorf("balances %v", f.balances)
	}
}

func TestARunWithNothingNewWritesNothing(t *testing.T) {
	f, cfg := setup(t)
	d := history()
	if _, err := (Ghostfolio{}).PushHistory(ctx, cfg, d, accounts); err != nil {
		t.Fatal(err)
	}
	imports := f.imports
	res, err := Ghostfolio{}.PushHistory(ctx, cfg, d, accounts)
	if err != nil || res.Written != 0 || res.Unchanged != 3 || f.imports != imports || f.deletes != 0 {
		t.Fatalf("%+v %v imports %d deletes %d", res, err, f.imports-imports, f.deletes)
	}
}

func TestAReadThatFailsOnTheServerIsTriedAgain(t *testing.T) {
	f, cfg := setup(t)
	defer func(w time.Duration) { retryWait = w }(retryWait)
	retryWait = time.Millisecond
	f.failReads = 2
	res, err := Ghostfolio{}.PushHistory(ctx, cfg, history(), accounts)
	if err != nil || res.Written != 3 || f.reads != 3 {
		t.Fatalf("%+v %v after %d reads", res, err, f.reads)
	}
}

func TestAReadThatKeepsFailingGivesUp(t *testing.T) {
	f, cfg := setup(t)
	defer func(w time.Duration) { retryWait = w }(retryWait)
	retryWait = time.Millisecond
	f.failReads = 100
	_, err := Ghostfolio{}.PushHistory(ctx, cfg, history(), accounts)
	if err == nil || !strings.Contains(err.Error(), "answered 500") || f.reads != retries+1 {
		t.Fatalf("%v after %d reads", err, f.reads)
	}
}

func TestAnEmptyLookupKeepsTheListingAlreadyUsed(t *testing.T) {
	f, cfg := setup(t)
	d := history()
	if _, err := (Ghostfolio{}).PushHistory(ctx, cfg, d, accounts); err != nil {
		t.Fatal(err)
	}
	// Ghostfolio's search, which asks Yahoo, comes back empty this time.
	lookups = newCache(lookups.ttl)
	f.lookups["US1"] = nil
	res, err := Ghostfolio{}.PushHistory(ctx, cfg, d, accounts)
	if err != nil || res.Written != 0 || res.Unchanged != 3 {
		t.Fatalf("%+v %v", res, err)
	}
	for _, a := range f.activities {
		if a.Type == "BUY" && a.Currency == "USD" && (a.DataSource != "YAHOO" || a.Symbol != "ABC") {
			t.Errorf("buy moved to %s:%s", a.DataSource, a.Symbol)
		}
	}
}

func TestACopiedTradeIsUnchangedOnTheNextRun(t *testing.T) {
	f, cfg := setup(t)
	d := history()
	h := d.history["etoro"]
	h.Rows[0].Copied = true
	d.history["etoro"] = h
	if _, err := (Ghostfolio{}).PushHistory(ctx, cfg, d, accounts); err != nil {
		t.Fatal(err)
	}
	tagged := 0
	for _, a := range f.activities {
		if len(a.Tags) == 1 && a.Tags[0] == copyTag.ID {
			tagged++
		}
	}
	if tagged != 1 {
		t.Fatalf("tagged %d of %+v", tagged, f.activities)
	}
	res, err := Ghostfolio{}.PushHistory(ctx, cfg, d, accounts)
	if err != nil || res.Written != 0 || res.Unchanged != 3 {
		t.Fatalf("%+v %v", res, err)
	}
}

func TestAChangedRowIsReplacedAndHandEnteredActivitiesStay(t *testing.T) {
	f, cfg := setup(t)
	d := history()
	if _, err := (Ghostfolio{}).PushHistory(ctx, cfg, d, accounts); err != nil {
		t.Fatal(err)
	}
	f.activities = append(f.activities, activity{ID: "mine", AccountID: f.accounts[0].ID, Comment: "bought at the bank", Type: "BUY"})
	h := d.history["etoro"]
	h.Rows[0].Amount = sp("-22")
	d.history["etoro"] = h
	res, err := Ghostfolio{}.PushHistory(ctx, cfg, d, accounts)
	if err != nil || res.Written != 2 || res.Unchanged != 2 {
		t.Fatalf("%+v %v", res, err)
	}
	found := map[string]bool{}
	for _, a := range f.activities {
		found[a.ID] = true
		if a.Type == "BUY" && a.Currency == "USD" && a.UnitPrice.String() != "11" {
			t.Errorf("buy %+v", a)
		}
	}
	if !found["mine"] || len(f.activities) != 4 {
		t.Errorf("activities %+v", f.activities)
	}
}

func TestRefusesToRemoveMostOfTheHistory(t *testing.T) {
	f, cfg := setup(t)
	// Many fee rows make the volume: each one an activity.
	cfg.Settings["combine"] = "false"
	var rows []store.SinkRow
	for i := range 300 {
		rows = append(rows, row(strconv.Itoa(i), dayAfter(i), "FEE", "", "", "", "", "USD", "-"+strconv.Itoa(i+1)))
	}
	d := &fakeData{history: map[string]store.SinkHistory{"etoro": {Connection: "etoro", Rows: rows}}}
	if _, err := (Ghostfolio{}).PushHistory(ctx, cfg, d, accounts); err != nil {
		t.Fatal(err)
	}
	d.history["etoro"] = store.SinkHistory{Connection: "etoro", Rows: rows[:10]}
	_, err := Ghostfolio{}.PushHistory(ctx, cfg, d, accounts)
	if err == nil || !strings.Contains(err.Error(), "refusing to remove 290 of the 300") || f.deletes != 0 {
		t.Fatalf("err %v deletes %d", err, f.deletes)
	}
}

func TestRemovesNothingWhileTheFiguresAreRebuilt(t *testing.T) {
	f, cfg := setup(t)
	d := history()
	if _, err := (Ghostfolio{}).PushHistory(ctx, cfg, d, accounts); err != nil {
		t.Fatal(err)
	}
	h := d.history["etoro"]
	h.Rows = h.Rows[:2]
	d.history["etoro"], d.rebuilding = h, true
	_, err := Ghostfolio{}.PushHistory(ctx, cfg, d, accounts)
	if !errors.Is(err, store.ErrRebuilding) || f.deletes != 0 {
		t.Fatalf("err %v deletes %d", err, f.deletes)
	}
}

func TestImportsInBatches(t *testing.T) {
	f, cfg := setup(t)
	// Many fee rows make the volume: each one an activity.
	cfg.Settings["combine"] = "false"
	var rows []store.SinkRow
	for i := range 1200 {
		rows = append(rows, row(strconv.Itoa(i), dayAfter(i), "INTEREST", "", "", "", "", "USD", strconv.Itoa(i+1)))
	}
	d := &fakeData{history: map[string]store.SinkHistory{"etoro": {Connection: "etoro", Rows: rows}}}
	res, err := Ghostfolio{}.PushHistory(ctx, cfg, d, accounts)
	if err != nil || res.Written != 1200 || f.imports != 3 {
		t.Fatalf("%+v %v imports %d", res, err, f.imports)
	}
}

func TestAWrongAccessTokenSaysSo(t *testing.T) {
	_, cfg := setup(t)
	cfg.Secrets["access_token"] = "wrong"
	_, err := Ghostfolio{}.PushHistory(ctx, cfg, history(), accounts)
	if err == nil || !strings.Contains(err.Error(), "logging in with the access token") {
		t.Fatalf("err %v", err)
	}
}

func TestChoosePrefersTheInstrumentsCurrencyThenTheHomeListing(t *testing.T) {
	items := []lookupItem{{DataSource: "YAHOO", Symbol: "BARC.L", Currency: "GBp"}, {DataSource: "YAHOO", Symbol: "BCY", Currency: "USD"}}
	if s, _ := choose(items, "GBP"); s.Symbol != "BARC.L" {
		t.Errorf("pence listing for a pound instrument: %+v", s)
	}
	if s, _ := choose(items, ""); s.Symbol != "BCY" {
		t.Errorf("without a currency: %+v", s)
	}
	if _, ok := choose([]lookupItem{{DataSource: "COINGECKO", Symbol: "x"}}, ""); ok {
		t.Error("chose a non-Yahoo listing")
	}
}

func TestCheck(t *testing.T) {
	if err := (Ghostfolio{}).Check(sink.Config{Settings: map[string]string{}}); err == nil ||
		!strings.Contains(err.Error(), "setting url, secret access_token: required") {
		t.Errorf("err %v", err)
	}
	if err := (Ghostfolio{}).Check(sink.Config{Settings: map[string]string{"url": "ghostfolio"}, Secrets: map[string]string{"access_token": "x"}}); err == nil {
		t.Error("accepted a url without a scheme")
	}
	cfg := sink.Config{Settings: map[string]string{"url": "http://ghostfolio:3333", "combine": "yes"}, Secrets: map[string]string{"access_token": "x"}}
	if err := (Ghostfolio{}).Check(cfg); err == nil || !strings.Contains(err.Error(), "setting combine") {
		t.Errorf("combine yes: %v", err)
	}
}

func TestTheSinkCombinesUnlessToldNot(t *testing.T) {
	if !combines(sink.Config{Settings: map[string]string{}}) || !combines(sink.Config{Settings: map[string]string{"combine": "true"}}) {
		t.Error("does not combine by default")
	}
	if combines(sink.Config{Settings: map[string]string{"combine": "false"}}) {
		t.Error("combines when told not to")
	}
}

func TestAManualInstrumentIsNamedAfterItsTradesNotItsDividends(t *testing.T) {
	day := func(d string) string { return d + "T10:00:00Z" }
	sell := planned{Key: "a:1", Type: "SELL", Instrument: "BLK:US", Ticker: "BLK.US", Currency: "USD", Date: day("2025-06-12"),
		Quantity: decimal.NewFromInt(1), UnitPrice: decimal.NewFromInt(984)}
	div := planned{Key: "a:2", Type: "DIVIDEND", Instrument: "BLK:US", Ticker: "BLK.US", Name: "Dividends on security (Blackrock (BLK.US))",
		Currency: "USD", Date: day("2025-06-24"), Quantity: decimal.NewFromInt(1), UnitPrice: decimal.NewFromInt(5)}
	_, profiles := build("f24", "acct", "EUR", []planned{sell, div}, nil, nil)
	for _, p := range profiles {
		if p.Name != "BLK.US" {
			t.Errorf("without a trade's name: %q", p.Name)
		}
	}
	sell.Name = "BlackRock Inc"
	_, profiles = build("f24", "acct", "EUR", []planned{div, sell, div}, nil, nil)
	for _, p := range profiles {
		if p.Name != "BlackRock Inc" {
			t.Errorf("with a trade's name: %q", p.Name)
		}
	}
}
