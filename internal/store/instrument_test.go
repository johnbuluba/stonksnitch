package store

import (
	"fmt"
	"sort"
	"strings"
	"testing"

	"github.com/johnbuluba/stonksnitch/internal/model"
)

// described is one broker's description of something it holds.
type described struct {
	conn string
	ref  model.InstrumentRef
	form string
}

func ref(key, isin, ticker, market, kind string) model.InstrumentRef {
	return model.InstrumentRef{Key: key, ISIN: isin, Ticker: ticker, Market: market, Name: "name of " + key, Kind: kind, Currency: "USD"}
}

// hold stores one position per description, each as its own document.
func hold(t *testing.T, s *Store, list ...described) {
	t.Helper()
	day := date(2026, 12, 17)
	for _, d := range list {
		// An account each, so that no snapshot replaces another.
		p := pos("acc-"+d.ref.Key, day, d.ref.Key, "100")
		p.Currency, p.Instrument, p.Form = "EUR", d.ref, d.form
		recs := model.Records{Snapshots: []model.AccountDate{{Account: p.Account, Date: day}}, Positions: []model.Position{p}}
		if err := s.ApplyRecords(ctx, d.conn, rawDoc(t, s, d.conn, d.conn+d.ref.Key), 1, recs); err != nil {
			t.Fatal(err)
		}
	}
}

// groups says which descriptions ended up as the same instrument, in a
// form that does not depend on ids: "conn:key+conn:key | conn:key".
func groups(t *testing.T, s *Store) string {
	t.Helper()
	var rows []struct {
		ID  int64  `bun:"instrument_id"`
		Who string `bun:"who"`
	}
	if err := s.db.NewRaw(`SELECT instrument_id, string_agg(connection || ':' || broker_key, '+' ORDER BY connection, broker_key) AS who
		FROM instrument_aliases GROUP BY instrument_id`).Scan(ctx, &rows); err != nil {
		t.Fatal(err)
	}
	out := make([]string, len(rows))
	for i, r := range rows {
		out[i] = r.Who
	}
	sort.Strings(out)
	// Every position points at the instrument of its alias, and no
	// instrument is left without one.
	if n := count(t, s, "position_snapshots ps", `NOT EXISTS (SELECT 1 FROM instrument_aliases a
		WHERE a.connection = ps.connection AND a.broker_key = ps.position_key AND a.instrument_id = ps.instrument_id)`); n != 0 {
		t.Errorf("%d positions do not point at the instrument of their description", n)
	}
	if n := count(t, s, "instruments i", `NOT EXISTS (SELECT 1 FROM instrument_aliases a WHERE a.instrument_id = i.id)`); n != 0 {
		t.Errorf("%d instruments are left with no description", n)
	}
	return strings.Join(out, " | ")
}

// shown is what the instruments look like, without ids.
func shown(t *testing.T, s *Store) string {
	t.Helper()
	var rows []string
	if err := s.db.NewRaw(`SELECT isin || '/' || ticker || '/' || market || '/' || name || '/' || kind FROM instruments ORDER BY 1`).Scan(ctx, &rows); err != nil {
		t.Fatal(err)
	}
	return strings.Join(rows, " | ")
}

func permutations(list []described) [][]described {
	if len(list) <= 1 {
		return [][]described{append([]described{}, list...)}
	}
	var out [][]described
	for i := range list {
		rest := append(append([]described{}, list[:i]...), list[i+1:]...)
		for _, p := range permutations(rest) {
			out = append(out, append([]described{list[i]}, p...))
		}
	}
	return out
}

func TestInstrumentsAreTheSameInEveryOrderOfArrival(t *testing.T) {
	cases := []struct {
		name string
		list []described
		want string
	}{
		{"the same share at three brokers, one of them without an ISIN", []described{
			{conn: "etoro", ref: ref("1001", "", "ACME", "US", model.Stock)},
			{conn: "ibkr", ref: ref("111", "US0000000001", "ACME", "US", model.Stock)},
			{conn: "f24", ref: ref("ACME.US", "US0000000001", "ACME", "US", model.Stock)},
		}, "etoro:1001+f24:ACME.US+ibkr:111"},
		{"one fund under two tickers: the ISIN joins what the tickers alone would not", []described{
			{conn: "ibkr", ref: ref("222", "IE0000000002", "WRLA", "GB", model.ETF)},
			{conn: "f24", ref: ref("WRLD.EU", "IE0000000002", "WRLD", model.MarketEurope, model.ETF)},
			{conn: "etoro", ref: ref("2002", "", "WRLD", "DE", model.ETF)},
		}, "etoro:2002+f24:WRLD.EU+ibkr:222"},
		{"the same ticker in two countries is two instruments", []described{
			{conn: "etoro", ref: ref("3003", "", "VOD", "GB", model.Stock)},
			{conn: "ibkr", ref: ref("333", "US0000000003", "VOD", "US", model.Stock)},
			{conn: "f24", ref: ref("VOD.US", "US0000000003", "VOD", "US", model.Stock)},
		}, "etoro:3003 | f24:VOD.US+ibkr:333"},
		{"two ISINs under one ticker stay apart", []described{
			{conn: "ibkr", ref: ref("444", "US0000000004", "DUAL", "US", model.Stock)},
			{conn: "f24", ref: ref("DUAL.US", "US0000000005", "DUAL", "US", model.Stock)},
		}, "f24:DUAL.US | ibkr:444"},
		{"a European venue is not the United States, and a share is not a coin", []described{
			{conn: "f24", ref: ref("SAP.EU", "DE0000000006", "SAP", model.MarketEurope, model.Stock)},
			{conn: "etoro", ref: ref("4004", "", "SAP", "US", model.Stock)},
			{conn: "etoro", ref: ref("5005", "", "SAP", model.MarketCrypto, model.Crypto)},
		}, "etoro:4004 | etoro:5005 | f24:SAP.EU"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var look string
			for i, order := range permutations(c.list) {
				s := testStore(t)
				hold(t, s, order...)
				names := make([]string, len(order))
				for j, d := range order {
					names[j] = d.conn + ":" + d.ref.Key
				}
				if got := groups(t, s); got != c.want {
					t.Errorf("arriving as %v: %s, want %s", names, got, c.want)
				}
				if got := shown(t, s); i == 0 {
					look = got
				} else if got != look {
					t.Errorf("arriving as %v the instruments read %s, otherwise %s", names, got, look)
				}
			}
		})
	}
}

func TestInstrumentIsDescribedByItsBestAlias(t *testing.T) {
	s := testStore(t)
	hold(t, s,
		described{conn: "etoro", ref: ref("1001", "", "ACME", "US", model.Stock)},
		described{conn: "ibkr", ref: ref("111", "US0000000001", "ACME", "US", model.Stock)})
	// The description that carries the ISIN names the instrument.
	if got := shown(t, s); got != "US0000000001/ACME/US/name of 111/STOCK" {
		t.Errorf("instrument reads %s", got)
	}
	if n := count(t, s, "instrument_aliases", "connection = 'etoro' AND rule = 'new'"); n != 1 {
		t.Error("the first description is not noted as new")
	}
	if n := count(t, s, "instrument_aliases", "connection = 'ibkr' AND rule = 'ticker+market'"); n != 1 {
		t.Error("the second description is not noted as tied by ticker and market")
	}
}

func TestInstrumentMatchedOnlyByTickerIsMarkedAsAGuess(t *testing.T) {
	s := testStore(t)
	hold(t, s,
		described{conn: "f24", ref: ref("WRLD.EU", "IE0000000002", "WRLD", model.MarketEurope, model.ETF)},
		described{conn: "etoro", ref: ref("2002", "", "WRLD", "DE", model.ETF)})
	if n := count(t, s, "instrument_aliases", "connection = 'etoro' AND rule = 'ticker'"); n != 1 {
		t.Error("a match without a known country is not noted as a guess")
	}
	// Two candidates: no guess is made.
	s = testStore(t)
	hold(t, s,
		described{conn: "etoro", ref: ref("2002", "", "WRLD", "DE", model.ETF)},
		described{conn: "etoro", ref: ref("2003", "", "WRLD", "GB", model.ETF)},
		described{conn: "f24", ref: ref("WRLD.EU", "IE0000000002", "WRLD", model.MarketEurope, model.ETF)})
	if got := groups(t, s); got != "etoro:2002 | etoro:2003 | f24:WRLD.EU" {
		t.Errorf("with two candidates: %s", got)
	}
}

func TestAGuessDoesNotBridgeTwoCountries(t *testing.T) {
	s := testStore(t)
	hold(t, s,
		described{conn: "etoro", ref: ref("2002", "", "WRLD", "DE", model.ETF)},
		described{conn: "f24", ref: ref("WRLD.EU", "IE0000000002", "WRLD", model.MarketEurope, model.ETF)},
		described{conn: "etoro", ref: ref("2003", "", "WRLD", "GB", model.ETF)})
	// The European venue was taken for the German listing; that does not
	// make the London one the same.
	if got := groups(t, s); got != "etoro:2002+f24:WRLD.EU | etoro:2003" {
		t.Errorf("groups %s", got)
	}
}

func TestDescriptionThatGainsAnISINKeepsItsInstrument(t *testing.T) {
	s := testStore(t)
	day := date(2026, 12, 16)
	// First a trade names the symbol, without an ISIN; then a position does, with one.
	trade := model.Transaction{Account: "a", ExternalID: "t1", Time: day, Type: model.Buy, Symbol: "ACME.US", Currency: "USD",
		Instrument: model.InstrumentRef{Key: "ACME.US", Ticker: "ACME", Market: "US", Kind: model.Stock}}
	if err := s.ApplyRecords(ctx, "f24", rawDoc(t, s, "f24", "trades"), 1, model.Records{Transactions: []model.Transaction{trade}}); err != nil {
		t.Fatal(err)
	}
	hold(t, s, described{conn: "f24", ref: ref("ACME.US", "US0000000001", "ACME", "US", model.Stock)})
	if got := groups(t, s); got != "f24:ACME.US" {
		t.Errorf("groups %s", got)
	}
	if n := count(t, s, "transactions x JOIN instruments i ON i.id = x.instrument_id", "i.isin = 'US0000000001'"); n != 1 {
		t.Error("the earlier trade was left on an instrument of its own")
	}
	if n := count(t, s, "instrument_aliases", "rule = 'new' AND isin = 'US0000000001'"); n != 1 {
		t.Error("the description did not keep its rule or take the ISIN")
	}
}

func TestTransactionOfUnknownKindTakesItsInstrumentsKind(t *testing.T) {
	// A trade read before anything said what its instrument is (Trading
	// 212 only describes what is held) is shown with the kind learned
	// later; a class the broker gave stays as it was.
	s := testStore(t)
	day := date(2026, 12, 16)
	unknown := model.Transaction{Account: "a", ExternalID: "t1", Time: day, Type: model.Sell, AssetClass: model.OtherAsset, Symbol: "ACME", Currency: "USD",
		Instrument: model.InstrumentRef{Key: "ACME_US_EQ", Ticker: "ACME", Market: "US"}}
	contract := unknown
	contract.ExternalID, contract.AssetClass = "t2", model.CFD
	nothing := model.Transaction{Account: "a", ExternalID: "t3", Time: day, Type: model.Sell, AssetClass: model.OtherAsset, Symbol: "ZZZ", Currency: "USD",
		Instrument: model.InstrumentRef{Key: "ZZZ_US_EQ", Ticker: "ZZZ", Market: "US"}}
	recs := model.Records{Transactions: []model.Transaction{unknown, contract, nothing}}
	if err := s.ApplyRecords(ctx, "t212", rawDoc(t, s, "t212", "orders"), 1, recs); err != nil {
		t.Fatal(err)
	}
	hold(t, s, described{conn: "t212", ref: ref("ACME_US_EQ", "US0000000001", "ACME", "US", model.Stock)})
	if err := s.SetConnections(ctx, []string{"t212"}); err != nil {
		t.Fatal(err)
	}
	rows, _, err := s.Transactions(ctx, TransactionFilter{Connection: "t212"})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, r := range rows {
		got[r.ExternalID] = r.AssetClass
	}
	if got["t1"] != model.Stock || got["t2"] != model.CFD || got["t3"] != model.OtherAsset {
		t.Errorf("asset classes %v, want t1 STOCK, t2 CFD, t3 OTHER", got)
	}
}

func TestInstrumentKnownByItsBrokerKeyKeepsItsISIN(t *testing.T) {
	s := testStore(t)
	hold(t, s, described{conn: "f24", ref: ref("ACME.US", "US0000000001", "ACME", "US", model.Stock)})
	// A trade names the same symbol without an ISIN and with a guessed kind.
	day := date(2026, 12, 16)
	trade := model.Transaction{Account: "a", ExternalID: "t1", Time: day, Type: model.Buy, Symbol: "ACME.US", Currency: "USD",
		Instrument: model.InstrumentRef{Key: "ACME.US", Ticker: "ACME", Market: "US", Kind: model.Bond}}
	plain := model.Transaction{Account: "a", ExternalID: "t2", Time: day, Type: model.Deposit, Currency: "USD"}
	for i := 0; i < 2; i++ { // twice: a replay changes nothing
		if err := s.ApplyRecords(ctx, "f24", rawDoc(t, s, "f24", fmt.Sprint("trades", i)), 1, model.Records{Transactions: []model.Transaction{trade, plain}}); err != nil {
			t.Fatal(err)
		}
	}
	if got := shown(t, s); got != "US0000000001/ACME/US/name of ACME.US/STOCK" {
		t.Errorf("instrument reads %s", got)
	}
	if n := count(t, s, "transactions x JOIN instruments i ON i.id = x.instrument_id", "x.external_id = 't1' AND i.isin = 'US0000000001'"); n != 1 {
		t.Error("the trade does not point at the instrument of its symbol")
	}
	if n := count(t, s, "transactions", "external_id = 't2' AND instrument_id IS NULL"); n != 1 {
		t.Error("a deposit points at an instrument")
	}
	if n := count(t, s, "instrument_aliases", "isin = 'US0000000001' AND rule = 'new'"); n != 1 {
		t.Error("the description lost its ISIN or its rule")
	}
}

func TestPinnedISINIsNotedAsAnOverride(t *testing.T) {
	s := testStore(t)
	pinned := ref("2002", "IE0000000002", "WRLD", "DE", model.ETF)
	pinned.Pinned = true
	hold(t, s,
		described{conn: "ibkr", ref: ref("222", "IE0000000002", "WRLA", "GB", model.ETF)},
		described{conn: "etoro", ref: pinned})
	if got := groups(t, s); got != "etoro:2002+ibkr:222" {
		t.Errorf("groups %s", got)
	}
	if n := count(t, s, "instrument_aliases", "connection = 'etoro' AND rule = 'override'"); n != 1 {
		t.Error("the pinned description is not noted as an override")
	}
}

func TestResetDerivedEmptiesInstruments(t *testing.T) {
	s := testStore(t)
	hold(t, s, described{conn: "ibkr", ref: ref("111", "US0000000001", "ACME", "US", model.Stock)})
	if err := s.ResetDerived(ctx); err != nil {
		t.Fatal(err)
	}
	if n := count(t, s, "instruments", "true") + count(t, s, "instrument_aliases", "true"); n != 0 {
		t.Errorf("%d rows left", n)
	}
}

func TestInstrumentTakesEachDetailFromTheBestAliasThatHasIt(t *testing.T) {
	s := testStore(t)
	bare := model.InstrumentRef{Key: "sym:ACME", ISIN: "US0000000001", Ticker: "ACME", Market: "US"} // a statement: ISIN, nothing else
	hold(t, s,
		described{conn: "etoro", ref: ref("1001", "", "ACME", "US", model.Stock)},
		described{conn: "etoro", ref: bare})
	if got := shown(t, s); got != "US0000000001/ACME/US/name of 1001/STOCK" {
		t.Errorf("instrument reads %s", got)
	}
}
