package wealthfolio

import (
	"reflect"
	"testing"

	"github.com/johnbuluba/stonksnitch/internal/model"
	"github.com/johnbuluba/stonksnitch/internal/store"
	"github.com/shopspring/decimal"
)

func s(v string) *string { return &v }

func row(id, typ string) store.SinkRow {
	return store.SinkRow{ExternalID: id, Time: "2025-03-04T10:00:00Z", Account: "A1", Type: typ, Currency: "USD"}
}

func onACME(r store.SinkRow, class string) store.SinkRow {
	r.Instrument, r.ISIN, r.Ticker, r.Name, r.AssetClass, r.InstrumentCurrency = "US0000000001", "US0000000001", "ACME", "Acme Corp", class, "USD"
	return r
}

// got finds the activity of a key.
func got(t *testing.T, p plan, key string) planned {
	t.Helper()
	for _, a := range p.Activities {
		if a.Key == key {
			return a
		}
	}
	t.Fatalf("no activity %q in %+v", key, p.Activities)
	return planned{}
}

func eq(t *testing.T, what, got, want string) {
	t.Helper()
	if got != want {
		t.Errorf("%s = %q, want %q", what, got, want)
	}
}

func TestATradeCarriesItsFeeInItsAmount(t *testing.T) {
	b := onACME(row("b1", model.Buy), model.Stock)
	b.Quantity, b.Amount, b.Fee = s("4"), s("-100"), s("-1.5")
	sl := onACME(row("s1", model.Sell), model.Stock)
	sl.Quantity, sl.Amount, sl.Fee = s("-2"), s("60"), s("-1")
	p := planHistory([]store.SinkRow{b, sl})
	if len(p.Activities) != 2 {
		t.Fatalf("activities %+v", p.Activities)
	}
	a := got(t, p, "A1:b1")
	eq(t, "buy type", a.Type, buy)
	eq(t, "buy quantity", a.Quantity.String(), "4")
	eq(t, "buy price", a.UnitPrice.String(), "25")
	eq(t, "buy fee", a.Fee.String(), "1.5")
	eq(t, "buy amount", a.Amount.String(), "101.5") // what left the cash
	a = got(t, p, "A1:s1")
	eq(t, "sell price", a.UnitPrice.String(), "30")
	eq(t, "sell amount", a.Amount.String(), "59") // what came in
}

func TestAFeeInAnotherCurrencyIsAFeeOfItsOwn(t *testing.T) {
	b := onACME(row("b1", model.Buy), model.Stock)
	b.Quantity, b.Amount, b.Fee, b.FeeCurrency = s("1"), s("-50"), s("-2"), "EUR"
	p := planHistory([]store.SinkRow{b})
	eq(t, "trade amount", got(t, p, "A1:b1").Amount.String(), "50")
	f := got(t, p, "A1:b1:fee")
	eq(t, "fee type", f.Type, fee)
	eq(t, "fee currency", f.Currency, "EUR")
	eq(t, "fee amount", f.Amount.String(), "2")
	eq(t, "fee instrument", f.Instrument, "")
}

func TestAContractIsNotTheShares(t *testing.T) {
	b := onACME(row("c1:open", model.Buy), model.CFD)
	b.Quantity, b.Amount = s("10"), s("-200")
	p := planHistory([]store.SinkRow{b})
	if a := got(t, p, "A1:c1:open"); a.Instrument != "cfd:US0000000001" || a.Type != buy {
		t.Errorf("contract on %q as %s", a.Instrument, a.Type)
	}
}

// eToro books a contract's direction as its type: a short opens as a sale,
// yet the margin leaves the cash all the same. The cash follows the side.
func TestAContractMovesTheCashByItsSide(t *testing.T) {
	open := onACME(row("c2:open", model.Sell), model.CFD)
	open.Quantity, open.Amount = s("-5"), s("-100")
	shut := onACME(row("c2:close", model.Buy), model.CFD)
	shut.Quantity, shut.Amount = s("5"), s("130")
	lost := onACME(row("c3:close", model.Sell), model.CFD)
	lost.Quantity, lost.Amount = s("2"), s("-7")
	p := planHistory([]store.SinkRow{open, shut, lost})
	a := got(t, p, "A1:c2:open")
	eq(t, "short opening", a.Type, buy)
	eq(t, "short opening amount", a.Amount.String(), "100")
	a = got(t, p, "A1:c2:close")
	eq(t, "short closing", a.Type, sell)
	eq(t, "short closing amount", a.Amount.String(), "130")
	eq(t, "short closing quantity", a.Quantity.String(), "100") // the units of margin it opened with
	eq(t, "short closing price", a.UnitPrice.String(), "1.3")
	// Closed with less than nothing: the shares go for nothing and the
	// rest is a fee.
	a = got(t, p, "A1:c3:close")
	eq(t, "lost closing", a.Type, sell)
	eq(t, "lost closing amount", a.Amount.String(), "0")
	f := got(t, p, "A1:c3:close:loss")
	eq(t, "loss type", f.Type, fee)
	eq(t, "loss amount", f.Amount.String(), "7")
}

// A contract's units are its margin, one per unit of money, whatever its
// leverage: contracts on one instrument with different leverage share one
// holding, and a unit must be worth the same in all of them.
func TestAContractIsCountedInUnitsOfMargin(t *testing.T) {
	low := onACME(row("c4:open", model.Buy), model.CFD)
	low.Quantity, low.Amount = s("2"), s("-200") // no leverage: 2 units at 100
	high := onACME(row("c5:open", model.Buy), model.CFD)
	high.Quantity, high.Amount = s("20"), s("-200") // ten times: 20 units on the same margin
	shut := onACME(row("c5:close", model.Sell), model.CFD)
	shut.Quantity, shut.Amount = s("-20"), s("300")
	p := planHistory([]store.SinkRow{low, high, shut})
	for _, k := range []string{"A1:c4:open", "A1:c5:open"} {
		a := got(t, p, k)
		eq(t, k+" quantity", a.Quantity.String(), "200")
		eq(t, k+" price", a.UnitPrice.String(), "1")
	}
	a := got(t, p, "A1:c5:close")
	eq(t, "closing quantity", a.Quantity.String(), "200")
	eq(t, "closing price", a.UnitPrice.String(), "1.5")
	eq(t, "closing amount", a.Amount.String(), "300")
}

func TestMoneyRowsKeepTheirDirection(t *testing.T) {
	div := onACME(row("d1", model.Dividend), model.Stock)
	div.Amount = s("10")
	shortDiv := onACME(row("d2", model.Dividend), model.CFD)
	shortDiv.Amount = s("-3")
	wht := onACME(row("w1", model.WHT), model.Stock)
	wht.Amount = s("-1.5")
	whtBack := onACME(row("w2", model.WHT), model.Stock)
	whtBack.Amount = s("1.5")
	overnight := onACME(row("f1", model.Fee), model.CFD)
	overnight.Amount = s("-0.2")
	refund := onACME(row("f2", model.Fee), model.CFD)
	refund.Amount = s("0.1")
	in := row("i1", model.Interest)
	in.Amount = s("4")
	dep := row("p1", model.Deposit)
	dep.Amount, dep.Fee = s("1000"), s("-5")
	wd := row("p2", model.Withdrawal)
	wd.Amount = s("-300")

	p := planHistory([]store.SinkRow{div, shortDiv, wht, whtBack, overnight, refund, in, dep, wd})
	for _, c := range []struct{ key, typ, sub, amount, instrument string }{
		{"A1:d1", dividend, "", "10", "US0000000001"},
		{"A1:d2", fee, "", "3", ""},
		{"A1:w1", tax, "", "1.5", ""},
		{"A1:w2", credit, "REFUND", "1.5", ""},
		{"A1:f1", fee, "", "0.2", ""},
		{"A1:f2", credit, "REFUND", "0.1", ""},
		{"A1:i1", interest, "", "4", ""},
		{"A1:p1", deposit, "", "1000", ""},
		{"A1:p2", withdrawal, "", "300", ""},
	} {
		a := got(t, p, c.key)
		eq(t, c.key+" type", a.Type, c.typ)
		eq(t, c.key+" subtype", a.Subtype, c.sub)
		eq(t, c.key+" amount", a.Amount.String(), c.amount)
		eq(t, c.key+" instrument", a.Instrument, c.instrument)
	}
	// The deposit's conversion fee is noted, not a second activity: the
	// amount is what reached the cash.
	eq(t, "deposit fee", got(t, p, "A1:p1").Fee.String(), "5")
	if len(p.Activities) != 9 {
		t.Errorf("%d activities, want 9", len(p.Activities))
	}
}

func TestAnExchangeIsMoneyOutOfOneCurrencyAndIntoTheOther(t *testing.T) {
	// IBKR: bought 100 EUR for 108 USD, commission 2 EUR.
	x := row("x1", model.FX)
	x.Ticker, x.Currency, x.Quantity, x.Amount, x.Fee, x.FeeCurrency = "EUR.USD", "USD", s("100"), s("-108"), s("-2"), "EUR"
	// Freedom24: sold 50 USD for 46 EUR.
	y := row("x2", model.FX)
	y.Ticker, y.Currency, y.Quantity, y.Amount = "USD/EUR", "EUR", s("50"), s("46")
	p := planHistory([]store.SinkRow{x, y})
	for _, c := range []struct{ key, typ, currency, amount string }{
		{"A1:x1:out", transferOut, "USD", "108"},
		{"A1:x1:in", transferIn, "EUR", "100"},
		{"A1:x1:fee", fee, "EUR", "2"},
		{"A1:x2:out", transferOut, "USD", "50"},
		{"A1:x2:in", transferIn, "EUR", "46"},
	} {
		a := got(t, p, c.key)
		eq(t, c.key+" type", a.Type, c.typ)
		eq(t, c.key+" currency", a.Currency, c.currency)
		eq(t, c.key+" amount", a.Amount.String(), c.amount)
		if a.External {
			t.Errorf("%s: an exchange stays in the account", c.key)
		}
	}
	bad := row("x3", model.FX)
	bad.Ticker, bad.Quantity, bad.Amount = "ACME", s("1"), s("-1")
	if p := planHistory([]store.SinkRow{bad}); len(p.Activities) != 0 || p.Skipped["exchange without both currencies"] != 1 {
		t.Errorf("an exchange without its pair: %+v", p)
	}
}

func TestSharesMovedInOrOutAreTransfers(t *testing.T) {
	split := onACME(row("ca1", model.CorpAction), model.Stock)
	split.Quantity, split.Price = s("-5"), s("40")
	in := onACME(row("ca2", model.CorpAction), model.Stock)
	in.Quantity, in.Price = s("10"), s("20")
	cash := onACME(row("ca3", model.CorpAction), model.Stock)
	cash.Amount = s("12")
	moved := row("t1", model.Transfer)
	moved.Amount, moved.Fee, moved.FeeCurrency = s("-80"), s("-1"), "USD"
	nothing := onACME(row("ca4", model.CorpAction), model.Stock)

	p := planHistory([]store.SinkRow{split, in, cash, moved, nothing})
	a := got(t, p, "A1:ca1")
	eq(t, "split out", a.Type, transferOut)
	eq(t, "split out price", a.UnitPrice.String(), "40")
	a = got(t, p, "A1:ca2")
	eq(t, "split in", a.Type, transferIn)
	eq(t, "split in quantity", a.Quantity.String(), "10")
	if !a.External {
		t.Error("shares from outside the account are external")
	}
	a = got(t, p, "A1:ca3")
	eq(t, "cash from a corporate action", a.Type, credit)
	a = got(t, p, "A1:t1")
	eq(t, "money moved out", a.Type, transferOut)
	eq(t, "money moved out amount", a.Amount.String(), "80")
	eq(t, "money moved out fee", a.Fee.String(), "1")
	if len(p.Activities) != 4 {
		t.Errorf("%d activities, want 4 (the action that moved nothing is not one)", len(p.Activities))
	}
}

func TestOptionsWithoutAnInstrumentAreTheirTicker(t *testing.T) {
	o := row("o1", model.Buy)
	o.AssetClass, o.Ticker, o.Quantity, o.Amount = model.Option, "ACME 250321C00100000", s("1"), s("-150")
	unknown := row("u1", model.Buy)
	unknown.Quantity, unknown.Amount = s("1"), s("-1")
	other := row("z1", model.Other)
	// Its expiry, as Freedom24 books it: a sale at nothing, of class other.
	expiry := row("o2", model.Sell)
	expiry.AssetClass, expiry.Ticker, expiry.Quantity, expiry.Amount = model.OtherAsset, "ACME 250321C00100000", s("1"), s("0")
	p := planHistory([]store.SinkRow{o, expiry, unknown, other})
	eq(t, "option instrument", got(t, p, "A1:o1").Instrument, "ticker:ACME 250321C00100000")
	eq(t, "expiry instrument", got(t, p, "A1:o2").Instrument, "ticker:ACME 250321C00100000")
	eq(t, "expiry amount", got(t, p, "A1:o2").Amount.String(), "0")
	if p.Skipped["trade without instrument"] != 1 || p.Skipped["not understood (other)"] != 1 {
		t.Errorf("skipped %v", p.Skipped)
	}
}

func trade(key, typ, in, day, qty, unit string) planned {
	return planned{Key: key, Type: typ, Instrument: in, Date: day + "T12:00:00Z", Currency: "USD",
		Quantity: decimal.RequireFromString(qty), UnitPrice: decimal.RequireFromString(unit)}
}

// Shares handed out for nothing and sold before any snapshot saw them have
// no daily price; the broker's own trade prices stand in, and the first one
// reaches back to the day they arrived.
func TestPricesFromTradesFillWhatTheSnapshotsMiss(t *testing.T) {
	acts := []planned{
		trade("a", buy, "XYZ:GB", "2025-12-09", "0.02", "0"),
		trade("b", sell, "XYZ:GB", "2026-03-19", "0.02", "15.36"),
	}
	got := fillPrices(acts, nil)
	want := []store.SinkPrice{
		{Instrument: "XYZ:GB", Day: "2025-12-09", Price: "15.36", Currency: "USD"},
		{Instrument: "XYZ:GB", Day: "2026-03-19", Price: "15.36", Currency: "USD"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v\nwant %+v", got, want)
	}
}

// A snapshot's price wins on its day: only the days it leaves are added.
func TestPricesFromSnapshotsWinOnTheirDay(t *testing.T) {
	acts := []planned{
		trade("a", buy, "ACME", "2026-01-05", "1", "10"),
		trade("b", buy, "ACME", "2026-02-01", "1", "11"),
		{Key: "d", Type: dividend, Instrument: "ACME", Date: "2025-12-31T00:00:00Z", Currency: "USD"},
	}
	snap := []store.SinkPrice{{Instrument: "ACME", Day: "2026-02-01", Price: "12", Currency: "USD"}}
	got := fillPrices(acts, snap)
	want := []store.SinkPrice{
		{Instrument: "ACME", Day: "2026-01-05", Price: "10", Currency: "USD"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v\nwant %+v", got, want)
	}
}

// A merger paid partly in cash: the old shares go out, and the cash is
// money the account receives, not the shares' cost.
func TestACorporateActionKeepsItsCash(t *testing.T) {
	out := onACME(row("m1", model.CorpAction), model.Stock)
	out.Quantity, out.Price, out.Amount = s("-10"), s("4"), s("25")
	p := planHistory([]store.SinkRow{out})
	a := got(t, p, "A1:m1")
	eq(t, "shares type", a.Type, transferOut)
	eq(t, "shares quantity", a.Quantity.String(), "10")
	eq(t, "shares price", a.UnitPrice.String(), "4")
	c := got(t, p, "A1:m1:cash")
	eq(t, "cash type", c.Type, credit)
	eq(t, "cash amount", c.Amount.String(), "25")
	eq(t, "cash instrument", c.Instrument, "")
}

// A short opens as the broker's sale, yet the margin and its fee both
// leave the cash.
func TestAShortContractsFeeIsPaidOnOpening(t *testing.T) {
	open := onACME(row("c6:open", model.Sell), model.CFD)
	open.Quantity, open.Amount, open.Fee = s("-5"), s("-100"), s("-2")
	a := got(t, planHistory([]store.SinkRow{open}), "A1:c6:open")
	eq(t, "type", a.Type, buy)
	eq(t, "amount", a.Amount.String(), "102")
}
