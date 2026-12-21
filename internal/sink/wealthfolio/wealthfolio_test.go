package wealthfolio

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/johnbuluba/stonksnitch/internal/model"
	"github.com/johnbuluba/stonksnitch/internal/sink"
	"github.com/johnbuluba/stonksnitch/internal/store"
)

// stored is an activity as the fake keeps it.
type stored struct {
	importRow
	ID string
}

// fakeWealthfolio is an in-memory Wealthfolio with the endpoints the sink
// uses.
type fakeWealthfolio struct {
	mu         sync.Mutex
	accounts   []account
	activities []stored
	sessions   map[string]bool
	logins     int
	next       int
	// lookups answers the instrument look-up, by the symbol asked for;
	// assets are the listings of assets made otherwise, by asset id.
	lookups map[string]listing
	assets  map[string]listing
	quotes  int
	// overwritten counts the prices sent to replace one already there.
	overwritten int
	// expireIn ends every session after that many more requests, as an
	// hour does in the middle of a long copy.
	expireIn int
	// deletes counts the requests that removed activities; vanish is
	// removed by Wealthfolio itself right after the next search, as one side
	// of an exchange goes with the other.
	deletes int
	vanish  string
	// refuse is a symbol whose rows Wealthfolio refuses, failing the whole
	// import they are in; lookupDown fails every look-up.
	refuse     string
	lookupDown bool
}

// listing is what the fake's look-up finds for a symbol: a listing on a
// market, new or already known.
type listing struct {
	Symbol, Mic, Ccy string
	Existing         bool
}

func newFake() *fakeWealthfolio {
	return &fakeWealthfolio{sessions: map[string]bool{}, lookups: map[string]listing{}, assets: map[string]listing{}}
}

func (f *fakeWealthfolio) id() string { f.next++; return "id-" + strconv.Itoa(f.next) }

func (f *fakeWealthfolio) has(id string) bool {
	for _, a := range f.activities {
		if a.ID == id {
			return true
		}
	}
	return false
}

func (f *fakeWealthfolio) remove(id string) bool {
	for i, a := range f.activities {
		if a.ID == id {
			f.activities = append(f.activities[:i], f.activities[i+1:]...)
			return true
		}
	}
	return false
}

func (f *fakeWealthfolio) of(accountID string) []stored {
	var out []stored
	for _, a := range f.activities {
		if a.AccountID == accountID {
			out = append(out, a)
		}
	}
	return out
}

func (f *fakeWealthfolio) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	reply := func(v any) { _ = json.NewEncoder(w).Encode(v) }
	if r.URL.Path == "/api/v1/auth/login" {
		var body map[string]string
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body["password"] != "secret" {
			http.Error(w, `{"code":"INVALID_CREDENTIALS"}`, http.StatusUnauthorized)
			return
		}
		f.logins++
		token := "jwt-" + strconv.Itoa(f.logins)
		f.sessions[token] = true
		http.SetCookie(w, &http.Cookie{Name: "wf_session", Value: token, Path: "/api", HttpOnly: true})
		reply(map[string]any{"authenticated": true, "expiresIn": 3600})
		return
	}
	if f.expireIn > 0 {
		if f.expireIn--; f.expireIn == 0 {
			f.sessions = map[string]bool{}
		}
	}
	if !f.sessions[strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")] {
		http.Error(w, `{"code":"UNAUTHORIZED"}`, http.StatusUnauthorized)
		return
	}
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/api/v1/accounts":
		reply(f.accounts)
	case r.Method == http.MethodPost && r.URL.Path == "/api/v1/accounts":
		var a account
		_ = json.NewDecoder(r.Body).Decode(&a)
		a.ID = f.id()
		f.accounts = append(f.accounts, a)
		reply(a)
	case r.Method == http.MethodPost && r.URL.Path == "/api/v1/activities/search":
		var body struct {
			Page     int    `json:"page"`
			PageSize int    `json:"pageSize"`
			Account  string `json:"accountIdFilter"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		of := f.of(body.Account)
		page := of[min(body.Page*body.PageSize, len(of)):min((body.Page+1)*body.PageSize, len(of))]
		data := make([]listed, 0, len(page))
		for _, a := range page {
			mode := ""
			if a.AssetID != "" {
				mode = "MARKET"
				if strings.HasPrefix(a.AssetID, "manual:") {
					mode = "MANUAL"
				}
			}
			mic, ccy := a.ExchangeMic, a.QuoteCcy
			if l, ok := f.assets[a.AssetID]; ok {
				mic, ccy = l.Mic, l.Ccy
			}
			data = append(data, listed{ID: a.ID, Comment: a.Comment, AssetID: a.AssetID, AssetPricingMode: mode, SourceRecordID: a.SourceRecordID,
				ExchangeMic: mic, AssetQuoteCcy: ccy})
		}
		reply(map[string]any{"data": data, "meta": map[string]int{"totalRowCount": len(of)}})
		if f.vanish != "" {
			f.remove(f.vanish)
			f.vanish = ""
		}
	case r.Method == http.MethodPost && r.URL.Path == "/api/v1/activities/import/assets/preview" && f.lookupDown:
		http.Error(w, `{"code":"INTERNAL"}`, http.StatusInternalServerError)
	case r.Method == http.MethodPost && r.URL.Path == "/api/v1/activities/import/assets/preview":
		var body struct {
			Candidates []struct {
				Key    string `json:"key"`
				Symbol string `json:"symbol"`
			} `json:"candidates"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		var out []map[string]any
		for _, c := range body.Candidates {
			if l, ok := f.lookups[c.Symbol]; ok {
				draft := map[string]string{"instrumentSymbol": l.Symbol, "instrumentExchangeMic": l.Mic, "quoteCcy": l.Ccy, "instrumentType": "EQUITY"}
				if l.Existing {
					out = append(out, map[string]any{"key": c.Key, "status": "EXISTING_ASSET", "assetId": "asset:" + l.Symbol, "draft": draft})
				} else {
					out = append(out, map[string]any{"key": c.Key, "status": "AUTO_RESOLVED_NEW_ASSET", "draft": draft})
				}
			} else {
				out = append(out, map[string]any{"key": c.Key, "status": "NEEDS_FIXING"})
			}
		}
		reply(out)
	case r.Method == http.MethodPost && r.URL.Path == "/api/v1/activities/import":
		var body struct {
			Activities []importRow `json:"activities"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		for i, a := range body.Activities {
			if f.refuse != "" && a.Symbol == f.refuse {
				rows := make([]map[string]any, len(body.Activities))
				rows[i] = map[string]any{"errors": map[string][]string{"symbol": {"not known"}}}
				reply(map[string]any{"activities": rows, "summary": map[string]any{"total": len(body.Activities), "imported": 0,
					"skipped": len(body.Activities), "success": false}})
				return
			}
		}
		seen := map[string]bool{}
		for _, a := range f.activities {
			seen[a.AccountID+"|"+a.SourceRecordID] = true
		}
		imported, dup := 0, 0
		for _, a := range body.Activities {
			if a.SourceRecordID != "" && seen[a.AccountID+"|"+a.SourceRecordID] {
				dup++
				continue
			}
			s := stored{importRow: a, ID: f.id()}
			if a.AssetID == "" && a.Symbol != "" {
				// The import makes the asset: by hand or from the market.
				s.AssetID = "asset:" + a.Symbol
				if a.QuoteMode == "MANUAL" {
					s.AssetID = "manual:" + a.Symbol
				}
			}
			f.activities = append(f.activities, s)
			imported++
		}
		reply(map[string]any{"summary": map[string]any{"total": len(body.Activities), "imported": imported,
			"skipped": dup, "duplicates": dup, "success": true}})
	case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/api/v1/activities/"):
		f.deletes++
		if !f.remove(strings.TrimPrefix(r.URL.Path, "/api/v1/activities/")) {
			http.Error(w, `{"code":"NOT_FOUND"}`, http.StatusNotFound)
			return
		}
		reply(map[string]any{})
	case r.Method == http.MethodPost && r.URL.Path == "/api/v1/activities/bulk":
		var body struct {
			DeleteIDs []string `json:"deleteIds"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.deletes++
		// All or nothing, as Wealthfolio's bulk change is.
		for _, id := range body.DeleteIDs {
			if !f.has(id) {
				reply(map[string]any{"errors": []map[string]string{{"id": id, "action": "delete", "message": "Activity not found"}}})
				return
			}
		}
		for _, id := range body.DeleteIDs {
			f.remove(id)
		}
		reply(map[string]any{"deleted": body.DeleteIDs, "errors": []any{}})
	case r.Method == http.MethodPost && r.URL.Path == "/api/v1/market-data/quotes/import":
		var body struct {
			Quotes    []map[string]string `json:"quotes"`
			Overwrite bool                `json:"overwriteExisting"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.quotes += len(body.Quotes)
		if body.Overwrite {
			f.overwritten += len(body.Quotes)
		}
		reply(body.Quotes)
	default:
		http.Error(w, "no route "+r.Method+" "+r.URL.Path, http.StatusNotFound)
	}
}

// history is a fake sink.History.
type history struct {
	h          map[string]store.SinkHistory
	rebuilding bool
}

func (h *history) SinkHistory(_ context.Context, connection string) (store.SinkHistory, error) {
	return h.h[connection], nil
}
func (h *history) Rebuilding(context.Context) (bool, error) { return h.rebuilding, nil }

func cfgFor(url string) sink.Config {
	return sink.Config{Name: "wf", BaseCurrency: "EUR", Settings: map[string]string{"url": url}, Secrets: map[string]string{"password": "secret"}}
}

func sample() store.SinkHistory {
	dep := row("p1", model.Deposit)
	dep.Amount = s("1000")
	b := onACME(row("b1", model.Buy), model.Stock)
	b.Quantity, b.Amount = s("4"), s("-100")
	o := onACME(row("b2", model.Buy), model.Stock)
	o.Instrument, o.ISIN, o.Ticker = "XX0000000002", "XX0000000002", "OBSC"
	o.Quantity, o.Amount = s("1"), s("-10")
	return store.SinkHistory{Rows: []store.SinkRow{dep, b, o}, Prices: []store.SinkPrice{
		{Instrument: "XX0000000002", Day: "2025-03-05", Price: "11", Currency: "USD"},
		{Instrument: "US0000000001", Day: "2025-03-05", Price: "26", Currency: "USD"}}}
}

func TestACopyWritesOnlyWhatChanged(t *testing.T) {
	f := newFake()
	// With an ISIN, the look-up asks for the ISIN.
	f.lookups["US0000000001"] = listing{Symbol: "ACME", Mic: "XNYS", Ccy: "USD"}
	srv := httptest.NewServer(f)
	defer srv.Close()
	h := &history{h: map[string]store.SinkHistory{"broker": sample()}}
	accounts := []sink.Account{{Connection: "broker", To: "Broker"}}

	res, err := Wealthfolio{}.PushHistory(ctx, cfgFor(srv.URL), h, accounts)
	if err != nil || res.Written != 3 {
		t.Fatalf("first run: %+v, %v", res, err)
	}
	acct := f.accounts[0].ID
	rows := f.of(acct)
	bySource := map[string]stored{}
	for _, r := range rows {
		bySource[r.SourceRecordID] = r
	}
	if a := bySource["broker:A1:b1"]; a.Symbol != "ACME" || a.ExchangeMic != "XNYS" || a.QuoteMode != "MARKET" {
		t.Errorf("a listed share: %+v", a)
	}
	if a := bySource["broker:A1:b2"]; a.QuoteMode != "MANUAL" || a.Symbol != "OBSC:MANUAL" {
		t.Errorf("a share the look-up does not find is priced by hand: %+v", a)
	}
	if a := bySource["broker:A1:p1"]; a.ActivityType != deposit || a.Amount != "1000" || a.Symbol != "" {
		t.Errorf("a deposit: %+v", a)
	}
	// Only the hand-priced share gets the broker's prices: the snapshot's,
	// and its trade's on the day it was bought.
	if f.quotes != 2 {
		t.Errorf("%d prices written, want 2", f.quotes)
	}

	// Someone enters an activity by hand; stonksnitch's figures change.
	f.activities = append(f.activities, stored{ID: "mine", importRow: importRow{AccountID: acct, ActivityType: fee, Comment: "by hand"}})
	changed := sample()
	changed.Rows[1].Amount = s("-104")
	h.h["broker"] = changed
	f.expireIn = 3 // and the session runs out part way
	res, err = Wealthfolio{}.PushHistory(ctx, cfgFor(srv.URL), h, accounts)
	if err != nil || res.Written != 2 || res.Unchanged != 2 {
		t.Fatalf("second run: %+v, %v (want the changed buy removed and written again)", res, err)
	}
	rows = f.of(acct)
	if len(rows) != 4 {
		t.Fatalf("%d activities, want 4: %+v", len(rows), rows)
	}
	for _, r := range rows {
		if r.SourceRecordID == "broker:A1:b1" && (r.Amount != "104" || r.AssetID != "asset:ACME") {
			t.Errorf("the changed buy: %+v (it keeps the asset it was on)", r)
		}
	}
	if res, err := (Wealthfolio{}).PushHistory(ctx, cfgFor(srv.URL), h, accounts); err != nil || res.Written != 0 {
		t.Errorf("third run wrote %d: %v", res.Written, err)
	}
}

func TestACopyRefusesToRemoveMostOfTheHistory(t *testing.T) {
	f := newFake()
	srv := httptest.NewServer(f)
	defer srv.Close()
	var rows []store.SinkRow
	for i := range 300 {
		d := row("p"+strconv.Itoa(i), model.Deposit)
		d.Amount = s("1")
		rows = append(rows, d)
	}
	h := &history{h: map[string]store.SinkHistory{"broker": {Rows: rows}}}
	accounts := []sink.Account{{Connection: "broker", To: "Broker"}}
	if _, err := (Wealthfolio{}).PushHistory(ctx, cfgFor(srv.URL), h, accounts); err != nil {
		t.Fatal(err)
	}
	h.h["broker"] = store.SinkHistory{Rows: rows[:50]}
	_, err := Wealthfolio{}.PushHistory(ctx, cfgFor(srv.URL), h, accounts)
	if err == nil || !strings.Contains(err.Error(), "refusing to remove 250 of the 300") {
		t.Errorf("err %v", err)
	}
	if n := len(f.of(f.accounts[0].ID)); n != 300 {
		t.Errorf("%d activities left, want all 300", n)
	}
	// Nor anything while the figures are being rebuilt.
	h.h["broker"], h.rebuilding = store.SinkHistory{Rows: rows[1:]}, true
	if _, err := (Wealthfolio{}).PushHistory(ctx, cfgFor(srv.URL), h, accounts); err == nil {
		t.Error("removed activities during a rebuild")
	}
}

// Changed history is not lost history: when nearly every activity is
// written again (a corrected mapping), the guard lets it through.
func TestRewritingMostOfTheHistoryIsNotRefused(t *testing.T) {
	f := newFake()
	srv := httptest.NewServer(f)
	defer srv.Close()
	var rows []store.SinkRow
	for i := range 300 {
		d := row("p"+strconv.Itoa(i), model.Deposit)
		d.Amount = s("1")
		rows = append(rows, d)
	}
	h := &history{h: map[string]store.SinkHistory{"broker": {Rows: rows}}}
	accounts := []sink.Account{{Connection: "broker", To: "Broker"}}
	if _, err := (Wealthfolio{}).PushHistory(ctx, cfgFor(srv.URL), h, accounts); err != nil {
		t.Fatal(err)
	}
	changed := make([]store.SinkRow, len(rows))
	copy(changed, rows)
	for i := range changed {
		changed[i].Amount = s("2")
	}
	h.h["broker"] = store.SinkHistory{Rows: changed}
	res, err := Wealthfolio{}.PushHistory(ctx, cfgFor(srv.URL), h, accounts)
	// Each is removed and written again.
	if err != nil || res.Written != 600 {
		t.Fatalf("%+v, %v", res, err)
	}
	twos := 0
	for _, x := range f.of(f.accounts[0].ID) {
		if x.Amount == "2" {
			twos++
		}
	}
	if twos != 300 {
		t.Errorf("%d of the activities have the new amount, want 300", twos)
	}
}

func TestCheckNeedsTheURLAndThePassword(t *testing.T) {
	if err := (Wealthfolio{}).Check(sink.Config{Settings: map[string]string{"url": "http://wf:8088"}}); err == nil ||
		!strings.Contains(err.Error(), "secret password") {
		t.Errorf("no password: %v", err)
	}
	if err := (Wealthfolio{}).Check(cfgFor("wealthfolio")); err == nil || !strings.Contains(err.Error(), "is not a URL") {
		t.Errorf("not a URL: %v", err)
	}
	if err := (Wealthfolio{}).Check(cfgFor("http://wf:8088")); err != nil {
		t.Errorf("good config: %v", err)
	}
}

// Many changed activities go in a few requests; when Wealthfolio has
// already removed one of them, the others are still removed.
func TestChangedActivitiesAreRemovedInBulk(t *testing.T) {
	f := newFake()
	srv := httptest.NewServer(f)
	defer srv.Close()
	var rows []store.SinkRow
	for i := range 120 {
		d := row("p"+strconv.Itoa(i), model.Deposit)
		d.Amount = s("1")
		rows = append(rows, d)
	}
	h := &history{h: map[string]store.SinkHistory{"broker": {Rows: rows}}}
	accounts := []sink.Account{{Connection: "broker", To: "Broker"}}
	if _, err := (Wealthfolio{}).PushHistory(ctx, cfgFor(srv.URL), h, accounts); err != nil {
		t.Fatal(err)
	}
	changed := make([]store.SinkRow, len(rows))
	copy(changed, rows)
	for i := range 60 {
		changed[i].Amount = s("2")
	}
	h.h["broker"] = store.SinkHistory{Rows: changed}
	f.deletes, f.vanish = 0, f.of(f.accounts[0].ID)[0].ID
	res, err := Wealthfolio{}.PushHistory(ctx, cfgFor(srv.URL), h, accounts)
	if err != nil || res.Unchanged != 60 {
		t.Fatalf("%+v, %v", res, err)
	}
	if n := len(f.of(f.accounts[0].ID)); n != 120 {
		t.Errorf("%d activities, want 120", n)
	}
	twos := 0
	for _, a := range f.of(f.accounts[0].ID) {
		if a.Amount == "2" {
			twos++
		}
	}
	if twos != 60 {
		t.Errorf("%d changed activities written, want 60", twos)
	}
	// One failed bulk request, then one at a time: 1 + 59, not 60 from the start.
	if f.deletes > 61 || f.deletes < 2 {
		t.Errorf("%d delete requests", f.deletes)
	}
	f.deletes = 0
	for i := range 60 {
		changed[i].Amount = s("3")
	}
	if _, err := (Wealthfolio{}).PushHistory(ctx, cfgFor(srv.URL), h, accounts); err != nil {
		t.Fatal(err)
	}
	if f.deletes != 1 {
		t.Errorf("%d delete requests for 60 changed activities, want 1", f.deletes)
	}
}

// shares returns a connection holding one share of each instrument given.
func shares(rows ...store.SinkRow) store.SinkHistory {
	var out []store.SinkRow
	for i, r := range rows {
		r.ExternalID, r.Account, r.Time, r.Type = "b"+strconv.Itoa(i), "A1", "2025-03-04T10:00:00Z", model.Buy
		r.AssetClass, r.Currency, r.Quantity, r.Amount = model.Stock, "USD", s("1"), s("-10")
		out = append(out, r)
	}
	return store.SinkHistory{Rows: out}
}

// importedAs copies the history and returns each instrument's activity by
// its broker symbol.
func importedAs(t *testing.T, f *fakeWealthfolio, h store.SinkHistory) map[string]stored {
	t.Helper()
	srv := httptest.NewServer(f)
	defer srv.Close()
	if _, err := (Wealthfolio{}).PushHistory(ctx, cfgFor(srv.URL), &history{h: map[string]store.SinkHistory{"broker": h}},
		[]sink.Account{{Connection: "broker", To: "Broker"}}); err != nil {
		t.Fatal(err)
	}
	out := map[string]stored{}
	for _, a := range f.activities {
		for _, r := range h.Rows {
			if a.SourceRecordID == "broker:A1:"+r.ExternalID {
				out[r.BrokerSymbol] = a
			}
		}
	}
	return out
}

// Wealthfolio's look-up goes by symbol: a European share that shares its
// ticker with an American one comes back as the American one.
func TestAListingInTheWrongCurrencyOrCountryIsNotTaken(t *testing.T) {
	f := newFake()
	robo := store.SinkRow{Instrument: "IE0000000009", ISIN: "IE0000000009", Ticker: "ROBO", BrokerSymbol: "ROBO", InstrumentCurrency: "EUR"}
	rr := store.SinkRow{Instrument: "RR:GB", Ticker: "RR", Market: "GB", BrokerSymbol: "RR.L"}
	ok := store.SinkRow{Instrument: "VOD:GB", Ticker: "VOD", Market: "GB", BrokerSymbol: "VOD.L"}
	us := store.SinkRow{Instrument: "NVDA:US", Ticker: "NVDA", Market: "US", BrokerSymbol: "NVDA"}
	f.lookups["IE0000000009"] = listing{Symbol: "ROBO", Mic: "ARCX", Ccy: "USD", Existing: true}
	f.lookups["RR.L"] = listing{Symbol: "RR", Mic: "XNAS", Ccy: "USD"}
	f.lookups["VOD.L"] = listing{Symbol: "VOD", Mic: "XLON", Ccy: "GBp"}
	f.lookups["NVDA"] = listing{Symbol: "NVDA", Mic: "XNAS", Ccy: "USD", Existing: true}

	got := importedAs(t, f, shares(robo, rr, ok, us))
	if a := got["ROBO"]; a.AssetID == "asset:ROBO" || a.QuoteMode != "MANUAL" || a.Symbol != "ROBO:MANUAL" {
		t.Errorf("a EUR fund found as a USD one is priced by hand: %+v", a)
	}
	if a := got["RR.L"]; a.QuoteMode != "MANUAL" || a.Symbol != "RR:GB" {
		t.Errorf("a London share found in New York is priced by hand: %+v", a)
	}
	// Without an ISIN, the broker's own symbol finds the listing.
	if a := got["VOD.L"]; a.QuoteMode != "MARKET" || a.Symbol != "VOD" || a.ExchangeMic != "XLON" || a.QuoteCcy != "GBp" {
		t.Errorf("a London share found in London: %+v", a)
	}
	if a := got["NVDA"]; a.AssetID != "asset:NVDA" {
		t.Errorf("an American share Wealthfolio already knows: %+v", a)
	}
}

// An instrument put on the wrong listing before the sink checked listings
// is moved: its activities are written again, priced by hand.
func TestAnInstrumentOnTheWrongListingIsMoved(t *testing.T) {
	f := newFake()
	robo := store.SinkRow{Instrument: "IE0000000009", ISIN: "IE0000000009", Ticker: "ROBO", BrokerSymbol: "ROBO", InstrumentCurrency: "EUR"}
	vod := store.SinkRow{Instrument: "VOD:GB", Ticker: "VOD", Market: "GB", BrokerSymbol: "VOD.L"}
	h := shares(robo, vod)
	p := planHistory(h.Rows)
	f.accounts = append(f.accounts, account{ID: "acct", Name: "Broker", Currency: "EUR"})
	f.assets["asset:ROBO"] = listing{Mic: "ARCX", Ccy: "USD"}
	f.assets["asset:VOD"] = listing{Mic: "XLON", Ccy: "GBp"}
	for i, x := range p.Activities {
		asset := map[int]string{0: "asset:ROBO", 1: "asset:VOD"}[i]
		f.activities = append(f.activities, stored{ID: "old" + strconv.Itoa(i), importRow: importRow{AccountID: "acct",
			Comment: comment("broker", x), SourceRecordID: "broker:" + x.Key, AssetID: asset}})
	}

	got := importedAs(t, f, h)
	if a := got["ROBO"]; a.ID == "old0" || a.QuoteMode != "MANUAL" {
		t.Errorf("the fund on an American listing: %+v", a)
	}
	if a := got["VOD.L"]; a.ID != "old1" {
		t.Errorf("the share on the right listing is left alone: %+v", a)
	}
	srv := httptest.NewServer(f)
	defer srv.Close()
	res, err := Wealthfolio{}.PushHistory(ctx, cfgFor(srv.URL), &history{h: map[string]store.SinkHistory{"broker": h}},
		[]sink.Account{{Connection: "broker", To: "Broker"}})
	if err != nil || res.Written != 0 {
		t.Errorf("a second run: %+v, %v (want nothing to write)", res, err)
	}
}

// The look-up by ISIN finds a German listing in euros for an American
// share; the ticker finds the American one. The first listing that fits
// wins.
func TestTheTickerIsTriedWhenTheISINFindsTheWrongListing(t *testing.T) {
	f := newFake()
	crwd := store.SinkRow{Instrument: "US22788C1053", ISIN: "US22788C1053", Ticker: "CRWD", BrokerSymbol: "CRWD", Market: "US", InstrumentCurrency: "USD"}
	f.lookups["US22788C1053"] = listing{Symbol: "CRWD", Mic: "XSTU", Ccy: "EUR"}
	f.lookups["CRWD"] = listing{Symbol: "CRWD", Mic: "XNAS", Ccy: "USD", Existing: true}
	f.accounts = append(f.accounts, account{ID: "acct", Name: "Broker", Currency: "EUR"})
	got := importedAs(t, f, shares(crwd))
	if a := got["CRWD"]; a.AssetID != "asset:CRWD" {
		t.Errorf("the share: %+v (want the American listing)", a)
	}
}

// A share priced by hand because no listing fitted is moved to its market
// listing once the look-up finds one, and stays there.
func TestAHandPricedShareMovesToItsMarketListing(t *testing.T) {
	f := newFake()
	crwd := store.SinkRow{Instrument: "US22788C1053", ISIN: "US22788C1053", Ticker: "CRWD", BrokerSymbol: "CRWD", Market: "US", InstrumentCurrency: "USD"}
	h := shares(crwd)
	f.accounts = append(f.accounts, account{ID: "acct", Name: "Broker", Currency: "EUR"})
	for i, x := range planHistory(h.Rows).Activities {
		f.activities = append(f.activities, stored{ID: "old" + strconv.Itoa(i), importRow: importRow{AccountID: "acct",
			Comment: comment("broker", x), SourceRecordID: "broker:" + x.Key, AssetID: "manual:CRWD:US"}})
	}
	f.lookups["CRWD"] = listing{Symbol: "CRWD", Mic: "XNAS", Ccy: "USD"}
	got := importedAs(t, f, h)
	if a := got["CRWD"]; a.AssetID != "asset:CRWD" || a.QuoteMode != "MARKET" {
		t.Errorf("the share: %+v (want it on the market listing)", a)
	}
	srv := httptest.NewServer(f)
	defer srv.Close()
	res, err := Wealthfolio{}.PushHistory(ctx, cfgFor(srv.URL), &history{h: map[string]store.SinkHistory{"broker": h}},
		[]sink.Account{{Connection: "broker", To: "Broker"}})
	if err != nil || res.Written != 0 {
		t.Errorf("a second run: %+v, %v (want nothing to write)", res, err)
	}
}

// A hand-priced share the look-up still cannot place is left alone.
func TestAHandPricedShareWithNoListingStays(t *testing.T) {
	f := newFake()
	rak := store.SinkRow{Instrument: "JP3967200001", ISIN: "JP3967200001", Ticker: "RAK", BrokerSymbol: "RAK", Market: "DE", InstrumentCurrency: "EUR"}
	h := shares(rak)
	f.accounts = append(f.accounts, account{ID: "acct", Name: "Broker", Currency: "EUR"})
	for i, x := range planHistory(h.Rows).Activities {
		f.activities = append(f.activities, stored{ID: "old" + strconv.Itoa(i), importRow: importRow{AccountID: "acct",
			Comment: comment("broker", x), SourceRecordID: "broker:" + x.Key, AssetID: "manual:RAK:DE"}})
	}
	f.lookups["RAK"] = listing{Symbol: "RAK", Mic: "XNYS", Ccy: "USD"}
	got := importedAs(t, f, h)
	if a := got["RAK"]; a.ID != "old0" {
		t.Errorf("the share: %+v (want it left alone)", a)
	}
}

// Moving every activity of an instrument is not lost history: the guard
// against removing most of the history lets it through.
func TestMovingAnInstrumentIsNotRefused(t *testing.T) {
	f := newFake()
	robo := store.SinkRow{Instrument: "IE0000000009", ISIN: "IE0000000009", Ticker: "ROBO", BrokerSymbol: "ROBO", InstrumentCurrency: "EUR"}
	rows := make([]store.SinkRow, 150)
	for i := range rows {
		rows[i] = robo
	}
	h := shares(rows...)
	f.accounts = append(f.accounts, account{ID: "acct", Name: "Broker", Currency: "EUR"})
	f.assets["asset:ROBO"] = listing{Mic: "ARCX", Ccy: "USD"}
	for i, x := range planHistory(h.Rows).Activities {
		f.activities = append(f.activities, stored{ID: "old" + strconv.Itoa(i), importRow: importRow{AccountID: "acct",
			Comment: comment("broker", x), SourceRecordID: "broker:" + x.Key, AssetID: "asset:ROBO"}})
	}
	srv := httptest.NewServer(f)
	defer srv.Close()
	res, err := Wealthfolio{}.PushHistory(ctx, cfgFor(srv.URL), &history{h: map[string]store.SinkHistory{"broker": h}},
		[]sink.Account{{Connection: "broker", To: "Broker"}})
	if err != nil || res.Written != 300 {
		t.Errorf("moving 150 activities: %+v, %v (want 150 removed and 150 written)", res, err)
	}
}

// A contract is priced by hand like a share Wealthfolio does not know: by
// the broker's value of one unit of it, day by day.
func TestAContractGetsTheBrokersValueOfAUnit(t *testing.T) {
	f := newFake()
	cfd := store.SinkRow{Instrument: "US0000000001", ISIN: "US0000000001", Ticker: "ACME", BrokerSymbol: "ACME", InstrumentCurrency: "USD"}
	h := shares(cfd)
	h.Rows[0].AssetClass, h.Rows[0].ExternalID = model.CFD, "c1:open"
	h.ContractPrices = []store.SinkPrice{{Instrument: "US0000000001", Day: "2025-03-05", Price: "12.5", Currency: "USD"}}
	got := importedAs(t, f, h)
	if a := got["ACME"]; a.QuoteMode != "MANUAL" || a.Symbol != "ACME.CFD" {
		t.Fatalf("the contract: %+v", a)
	}
	// The day's value, and the margin per unit on the day it was opened.
	if f.quotes != 2 {
		t.Errorf("%d prices written for the contract, want 2", f.quotes)
	}
	// The broker's value replaces what is there: an older value in other
	// units, or Wealthfolio's own price from the day's trade.
	if f.overwritten != 2 {
		t.Errorf("%d prices sent to replace what is there, want 2", f.overwritten)
	}
}

// A hand-priced share that no snapshot ever saw is priced from its trades,
// so Wealthfolio does not leave its days out of the total.
func TestAShareNoSnapshotSawIsPricedFromItsTrades(t *testing.T) {
	f := newFake()
	h := shares(store.SinkRow{Instrument: "XYZ:GB", Ticker: "XYZ", Market: "GB", BrokerSymbol: "XYZ.L"})
	got := importedAs(t, f, h)
	if a := got["XYZ.L"]; a.QuoteMode != "MANUAL" {
		t.Fatalf("the share: %+v", a)
	}
	if f.quotes != 1 {
		t.Errorf("%d prices written, want 1 from the trade", f.quotes)
	}
	// Wealthfolio prices a hand-priced asset from its activities itself; a
	// share handed out for nothing gets 0 there, which counts as no price,
	// so the trade's price replaces it.
	if f.overwritten != 1 {
		t.Errorf("%d prices sent to replace Wealthfolio's own, want 1", f.overwritten)
	}
}

// A batch Wealthfolio refuses does not stop the others, nor the prices;
// the run still fails, naming it.
func TestARefusedBatchDoesNotStopTheRest(t *testing.T) {
	f := newFake()
	rows := make([]store.SinkRow, batchSize+1)
	for i := range rows {
		rows[i] = store.SinkRow{Instrument: "XYZ:GB", Ticker: "XYZ", Market: "GB", BrokerSymbol: "XYZ.L"}
	}
	rows[batchSize] = store.SinkRow{Instrument: "ABC:GB", Ticker: "ABC", Market: "GB", BrokerSymbol: "ABC.L"}
	h := shares(rows...)
	f.refuse = "XYZ:GB"
	f.accounts = append(f.accounts, account{ID: "acct", Name: "Broker", Currency: "EUR"})
	srv := httptest.NewServer(f)
	defer srv.Close()
	res, err := Wealthfolio{}.PushHistory(ctx, cfgFor(srv.URL), &history{h: map[string]store.SinkHistory{"broker": h}},
		[]sink.Account{{Connection: "broker", To: "Broker"}})
	if err == nil {
		t.Error("want the refused batch reported")
	}
	if len(f.activities) != 1 || res.Written != 1 {
		t.Errorf("%d activities in Wealthfolio, %d written; want the last batch's 1", len(f.activities), res.Written)
	}
	if f.quotes == 0 {
		t.Error("no prices written")
	}
}

// When the look-up fails, nothing is removed: what would replace it could
// not be written.
func TestAFailedLookUpRemovesNothing(t *testing.T) {
	f := newFake()
	h := shares(store.SinkRow{Instrument: "US0000000001", ISIN: "US0000000001", Ticker: "ACME", BrokerSymbol: "ACME", Market: "US"})
	f.accounts = append(f.accounts, account{ID: "acct", Name: "Broker", Currency: "EUR"})
	// What is there is an activity stonksnitch no longer has: it would be
	// removed, and the new one written on a listing still to look up.
	f.activities = append(f.activities, stored{ID: "old0", importRow: importRow{AccountID: "acct",
		Comment: "stonksnitch:broker:A1:gone#000000000000", SourceRecordID: "broker:A1:gone"}})
	f.lookupDown = true
	srv := httptest.NewServer(f)
	defer srv.Close()
	_, err := Wealthfolio{}.PushHistory(ctx, cfgFor(srv.URL), &history{h: map[string]store.SinkHistory{"broker": h}},
		[]sink.Account{{Connection: "broker", To: "Broker"}})
	if err == nil {
		t.Error("want the look-up's failure")
	}
	if len(f.activities) != 1 || f.activities[0].ID != "old0" {
		t.Errorf("activities %+v; want the old one left", f.activities)
	}
}
