package store

import (
	"fmt"
	"strings"
	"testing"

	"github.com/johnbuluba/stonksnitch/internal/model"
)

// seedInsight stores the same share at two brokers (spelled differently), a
// contract on it, another share, and cash, all in EUR for easy sums.
func seedInsight(t *testing.T, s *Store) {
	t.Helper()
	day := date(2026, 12, 17)
	mk := func(account, key, symbol, name, class, equity, exposure, pnl string) model.Position {
		p := pos(account, day, key, equity)
		p.Symbol, p.Name, p.AssetClass, p.Currency = symbol, name, class, "EUR"
		p.Exposure, p.UnrealisedPnL = dec(exposure), ndec(pnl)
		// What the broker's module makes of it: Freedom24 gives an ISIN,
		// eToro does not; a contract is held on the share itself.
		ticker, _, _ := strings.Cut(symbol, ".")
		p.Instrument = model.InstrumentRef{Key: symbol, Ticker: ticker, Market: "US", Name: name, Kind: class}
		if account == "a" {
			p.Instrument.ISIN = "US0000000001"
		}
		if class == model.CFD {
			p.Instrument.Kind, p.Form = model.Stock, model.FormContract
		}
		return p
	}
	apply := func(conn string, recs model.Records) {
		t.Helper()
		if err := s.ApplyRecords(ctx, conn, rawDoc(t, s, conn, conn), 1, recs); err != nil {
			t.Fatal(err)
		}
	}
	apply("f24", model.Records{Snapshots: []model.AccountDate{{Account: "a", Date: day}},
		Positions: []model.Position{mk("a", "1", "ACME.US", "Acme Corp", model.Stock, "300", "300", "30")},
		Cash:      []model.Cash{{Account: "a", Date: day, Currency: "EUR", Bucket: model.BucketAvailable, Amount: dec("100")}}})
	apply("etoro", model.Records{Snapshots: []model.AccountDate{{Account: "t", Date: day}},
		Positions: []model.Position{
			mk("t", "1", "ACME", "Acme", model.Stock, "100", "100", "-10"),
			mk("t", "2", "ACME", "Acme", model.CFD, "50", "250", "5"),
			mk("t", "3", "WRLD", "World ETF", model.ETF, "450", "450", "0")}})
}

func TestHoldingsMergeTheSameShareAcrossBrokers(t *testing.T) {
	s := testStore(t)
	seedInsight(t, s)
	rows, err := s.Holdings(ctx)
	if err != nil || len(rows) != 3 {
		t.Fatalf("%d rows, %v: %+v", len(rows), err, rows)
	}
	// Largest first: WRLD 450, ACME shares 400 (two brokers), ACME contract 50.
	wrld, acme, cfd := rows[0], rows[1], rows[2]
	if wrld.Symbol != "WRLD" || str(wrld.EquityBase) != "450.00" || str(wrld.Share) != "0.5000" {
		t.Errorf("WRLD %+v (%s, %s)", wrld, str(wrld.EquityBase), str(wrld.Share))
	}
	if acme.ISIN != "US0000000001" || acme.Market != "US" || acme.Form != model.FormAsset || acme.MatchedBy != "ticker+market" || acme.Name != "Acme Corp" {
		t.Errorf("ACME is identified as %+v", acme)
	}
	if wrld.ISIN != "" || wrld.MatchedBy != "" || wrld.Form != model.FormAsset {
		t.Errorf("WRLD is identified as %+v", wrld)
	}
	if acme.Symbol != "ACME" || acme.AssetClass != model.Stock || acme.Brokers != "etoro, f24" || acme.Positions != 2 ||
		str(acme.EquityBase) != "400.00" || str(acme.PnLBase) != "20.00" || str(acme.Share) != "0.4444" {
		t.Errorf("ACME %+v (%s, pnl %s, share %s)", acme, str(acme.EquityBase), str(acme.PnLBase), str(acme.Share))
	}
	// The contract is not the share: its own row, equity counted, exposure shown.
	if cfd.Form != model.FormContract || cfd.ISIN != "US0000000001" {
		t.Errorf("the contract is not a contract on the same share: %+v", cfd)
	}
	if cfd.Symbol != "ACME" || cfd.AssetClass != model.CFD || str(cfd.EquityBase) != "50.00" || str(cfd.ExposureBase) != "250.00" {
		t.Errorf("contract %+v", cfd)
	}
}

func TestHoldingsWithoutAnInstrumentGoByTheirSymbol(t *testing.T) {
	s := testStore(t)
	day := date(2026, 12, 17)
	mk := func(key, symbol string) model.Position {
		p := pos("a", day, key, "10")
		p.Symbol, p.Currency = symbol, "EUR"
		return p
	}
	recs := model.Records{Snapshots: []model.AccountDate{{Account: "a", Date: day}},
		Positions: []model.Position{mk("1", "#77"), mk("2", "#77"), mk("3", "1")}}
	if err := s.ApplyRecords(ctx, "etoro", rawDoc(t, s, "etoro", "x"), 1, recs); err != nil {
		t.Fatal(err)
	}
	// An instrument whose id happens to equal a symbol is not that symbol.
	hold(t, s, described{conn: "ibkr", ref: ref("111", "US0000000001", "ACME", "US", model.Stock)})
	rows, err := s.Holdings(ctx)
	if err != nil || len(rows) != 3 {
		t.Fatalf("%d rows, %v: %+v", len(rows), err, rows)
	}
	if rows[0].Symbol != "ACME" || rows[1].Symbol != "#77" || rows[1].Positions != 2 || rows[2].Symbol != "1" {
		t.Errorf("rows %+v", rows)
	}
}

func TestAllocationIncludesCashAndAddsUp(t *testing.T) {
	s := testStore(t)
	seedInsight(t, s)
	want := map[string]map[string]string{
		"asset_class": {"ETF": "450.00", "STOCK": "400.00", "CASH": "100.00", "CFD": "50.00"},
		"broker":      {"etoro": "600.00", "f24": "400.00"},
		"currency":    {"EUR": "1000.00"},
	}
	for by, buckets := range want {
		rows, err := s.Allocation(ctx, by)
		if err != nil || len(rows) != len(buckets) {
			t.Fatalf("%s: %d rows, %v", by, len(rows), err)
		}
		for i, r := range rows {
			if buckets[r.Bucket] != str(r.ValueBase) {
				t.Errorf("%s %s = %s, want %s", by, r.Bucket, str(r.ValueBase), buckets[r.Bucket])
			}
			if i > 0 && str(rows[i-1].ValueBase) < str(r.ValueBase) && len(str(rows[i-1].ValueBase)) <= len(str(r.ValueBase)) {
				t.Errorf("%s: not largest first", by)
			}
		}
	}
	if rows, _ := s.Allocation(ctx, "asset_class"); str(rows[0].Share) != "0.4500" {
		t.Errorf("share %s", str(rows[0].Share))
	}
	if _, err := s.Allocation(ctx, "name; DROP TABLE x"); err == nil {
		t.Error("an unknown dimension was accepted")
	}
}

func TestChangesCompareWithEarlierDays(t *testing.T) {
	s := testStore(t)
	total := func(day int, value string) model.Total {
		return model.Total{Account: "a", Date: date(2026, 12, day), Currency: "EUR", Broker: ndec(value), Source: model.FromHistory}
	}
	// The 13th and 14th are a weekend without figures; nothing 30 days back.
	recs := model.Records{Totals: []model.Total{total(5, "900"), total(10, "1000"), total(12, "1080"), total(15, "1100"), total(17, "1210")}}
	if err := s.ApplyRecords(ctx, "c", rawDoc(t, s, "c", "1"), 1, recs); err != nil {
		t.Fatal(err)
	}
	rows, err := s.Changes(ctx)
	if err != nil || len(rows) != 1 {
		t.Fatalf("%d rows, %v", len(rows), err)
	}
	r := rows[0]
	// 1 day: against the 15th (latest on or before the 16th). 7 days: against the 10th. 30 days: nothing close enough.
	if r.Day != "2026-12-17" || str(r.TotalBase) != "1210.00" || str(r.Change1D) != "110.00" || str(r.Change7D) != "210.00" || r.Change30D != nil {
		t.Errorf("%+v: total %s, 1d %s, 7d %s, 30d %s", r, str(r.TotalBase), str(r.Change1D), str(r.Change7D), str(r.Change30D))
	}
	if str(r.Pct1D) != "0.1000" || str(r.Pct7D) != "0.2100" {
		t.Errorf("pct 1d %s 7d %s", str(r.Pct1D), str(r.Pct7D))
	}
}

func TestMoversCompareEachPositionWithItselfEarlier(t *testing.T) {
	s := testStore(t)
	mk := func(account string, day int, key, symbol, qty, price, equity, side string) model.Position {
		p := pos(account, date(2026, 12, day), key, equity)
		p.Symbol, p.Currency, p.Quantity, p.Price, p.Side = symbol, "EUR", dec(qty), dec(price), side
		ticker, _, _ := strings.Cut(symbol, ".")
		p.Instrument = model.InstrumentRef{Key: symbol, Ticker: ticker, Market: "US", Kind: model.Stock}
		return p
	}
	apply := func(conn, account string, day int, positions ...model.Position) {
		t.Helper()
		recs := model.Records{Snapshots: []model.AccountDate{{Account: account, Date: date(2026, 12, day)}}, Positions: positions}
		if err := s.ApplyRecords(ctx, conn, rawDoc(t, s, conn, fmt.Sprint(conn, day)), 1, recs); err != nil {
			t.Fatal(err)
		}
	}
	apply("f24", "a", 10, mk("a", 10, "1", "ACME.US", "10", "88", "880", "long"))
	apply("f24", "a", 16, mk("a", 16, "1", "ACME.US", "10", "100", "1000", "long"))
	apply("f24", "a", 17, mk("a", 17, "1", "ACME.US", "10", "110", "1100", "long"))
	apply("etoro", "t", 16,
		mk("t", 16, "1", "ACME", "5", "100", "500", "long"),
		mk("t", 16, "3", "WRLD", "2", "50", "100", "long"),
		mk("t", 16, "5", "DROP", "1", "100", "100", "short"))
	apply("etoro", "t", 17,
		mk("t", 17, "1", "ACME", "5", "110", "550", "long"),
		mk("t", 17, "3", "WRLD", "3", "60", "180", "long"), // more was bought: not a move
		mk("t", 17, "4", "FRSH", "1", "10", "10", "long"),  // new: nothing to compare with
		mk("t", 17, "5", "DROP", "1", "90", "110", "short"))

	rows, err := s.Movers(ctx, 1)
	if err != nil || len(rows) != 2 {
		t.Fatalf("%d rows, %v: %+v", len(rows), err, rows)
	}
	acme, drop := rows[0], rows[1]
	// The same share at two brokers moves as one holding.
	if acme.Symbol != "ACME" || acme.Brokers != "etoro, f24" || acme.Compared != 2 || str(acme.PriceChange) != "0.1000" ||
		str(acme.ValueChangeBase) != "150.00" || str(acme.EquityBase) != "1650.00" {
		t.Errorf("ACME %+v: price %s, value %s, equity %s", acme, str(acme.PriceChange), str(acme.ValueChangeBase), str(acme.EquityBase))
	}
	// A short position gains when the price falls.
	if drop.Symbol != "DROP" || str(drop.PriceChange) != "0.1000" || str(drop.ValueChangeBase) != "10.00" {
		t.Errorf("DROP %+v: price %s, value %s", drop, str(drop.PriceChange), str(drop.ValueChangeBase))
	}

	// Seven days back only one of the brokers has a snapshot.
	rows, err = s.Movers(ctx, 7)
	if err != nil || len(rows) != 1 {
		t.Fatalf("7 days: %d rows, %v: %+v", len(rows), err, rows)
	}
	if r := rows[0]; r.Symbol != "ACME" || r.Compared != 1 || r.Positions != 2 || str(r.PriceChange) != "0.2500" || str(r.ValueChangeBase) != "220.00" {
		t.Errorf("7 days %+v: price %s, value %s", r, str(r.PriceChange), str(r.ValueChangeBase))
	}
	if rows, err = s.Movers(ctx, 30); err != nil || len(rows) != 0 {
		t.Errorf("30 days: %d rows, %v", len(rows), err)
	}
	if _, err := s.Movers(ctx, 2); err == nil {
		t.Error("an unsupported period was accepted")
	}
}
