package ghostfolio

import (
	"testing"

	"github.com/johnbuluba/stonksnitch/internal/store"
)

func sp(s string) *string { return &s }

func row(ext, ts, typ, class, inst, qty, price, cur, amount string) store.SinkRow {
	r := store.SinkRow{ExternalID: ext, Time: ts, Account: "a", Type: typ, AssetClass: class, Instrument: inst, Currency: cur}
	if inst != "" {
		r.ISIN, r.Name, r.InstrumentCurrency = inst, "Name of "+inst, "USD"
	}
	if qty != "" {
		r.Quantity = sp(qty)
	}
	if price != "" {
		r.Price = sp(price)
	}
	if amount != "" {
		r.Amount = sp(amount)
	}
	return r
}

func byKey(p plan) map[string]planned {
	m := map[string]planned{}
	for _, a := range p.Activities {
		m[a.Key] = a
	}
	return m
}

func TestPlanSendsTradesAtWhatWasPaid(t *testing.T) {
	buy := row("1", "2025-01-02T10:00:00Z", "BUY", "STOCK", "US1", "4", "250", "USD", "-10.40")
	buy.Fee, buy.FeeCurrency = sp("0.40"), "USD"
	// eToro quotes the price in the listing's currency (pence here) and
	// the money in dollars: the money decides.
	sell := row("2", "2025-02-03T10:00:00Z", "SELL", "STOCK", "US1", "-4", "300", "USD", "12")
	p := planHistory(nil, []store.SinkRow{buy, sell}, false)
	got := byKey(p)
	b, s := got["a:1"], got["a:2"]
	if b.Type != "BUY" || b.Instrument != "US1" || b.Quantity.String() != "4" || b.UnitPrice.String() != "2.6" ||
		b.Fee.String() != "0.4" || b.Currency != "USD" || b.Date != "2025-01-02T10:00:00Z" {
		t.Errorf("buy %+v", b)
	}
	if s.Type != "SELL" || s.Quantity.String() != "4" || s.UnitPrice.String() != "3" {
		t.Errorf("sell %+v", s)
	}
	if len(p.Activities) != 2 || len(p.Skipped) != 0 {
		t.Errorf("%d activities", len(p.Activities))
	}
}

func TestPlanSendsCopiedTradesOneByOne(t *testing.T) {
	r1 := row("1", "2025-01-02T10:00:00Z", "BUY", "STOCK", "US1", "1", "", "USD", "-10")
	r2 := row("2", "2025-01-02T15:00:00Z", "BUY", "STOCK", "US1", "2", "", "USD", "-50")
	r3 := row("3", "2025-01-03T10:00:00Z", "BUY", "STOCK", "US1", "1", "", "USD", "-20")
	own := row("4", "2025-01-02T11:00:00Z", "BUY", "STOCK", "US1", "1", "", "USD", "-15")
	for _, r := range []*store.SinkRow{&r1, &r2, &r3} {
		r.Copied = true
	}
	p := planHistory(nil, []store.SinkRow{r1, r2, r3, own}, false)
	if len(p.Activities) != 4 {
		t.Fatalf("%+v", p.Activities)
	}
	got := byKey(p)
	if c := got["a:2"]; c.Quantity.String() != "2" || c.UnitPrice.String() != "25" || !c.Copied || c.Date != "2025-01-02T15:00:00Z" {
		t.Errorf("copied %+v", c)
	}
	if got["a:4"].Copied || got["a:4"].Quantity.String() != "1" {
		t.Errorf("own trade %+v", got["a:4"])
	}
}

func TestPlanPutsWithheldTaxOnTheDividend(t *testing.T) {
	div := row("1", "2025-03-01T09:00:00Z", "DIVIDEND", "STOCK", "US1", "", "", "USD", "10")
	tax := row("2", "2025-03-01T09:00:01Z", "WHT", "STOCK", "US1", "", "", "USD", "-1.5")
	stray := row("3", "2025-04-01T09:00:00Z", "WHT", "STOCK", "US2", "", "", "USD", "-2")
	p := planHistory(nil, []store.SinkRow{div, tax, stray}, false)
	got := byKey(p)
	d := got["a:1"]
	if d.Type != "DIVIDEND" || d.Quantity.String() != "1" || d.UnitPrice.String() != "10" || d.Fee.String() != "1.5" {
		t.Errorf("dividend %+v", d)
	}
	// Tax without its dividend is a fee of the account.
	if s := got["a:3:fees"]; s.Type != "FEE" || s.Own != ownFees || s.Fee.String() != "2" {
		t.Errorf("stray tax %+v", s)
	}
	if len(p.Activities) != 2 {
		t.Errorf("%+v", p.Activities)
	}
}

func TestPlanSendsFeesAndRefunds(t *testing.T) {
	fee := row("1", "2025-03-01T00:00:00Z", "FEE", "CFD", "US1", "", "", "USD", "-0.30")
	refund := row("2", "2025-03-02T00:00:00Z", "FEE", "CFD", "US1", "", "", "USD", "0.10")
	interest := row("3", "2025-03-03T00:00:00Z", "INTEREST", "", "", "", "", "USD", "1.20")
	again := row("4", "2025-03-01T12:00:00Z", "FEE", "CFD", "US1", "", "", "USD", "-0.20")
	got := byKey(planHistory(nil, []store.SinkRow{fee, refund, interest, again}, false))
	if f := got["a:1:fees"]; f.Type != "FEE" || f.Own != ownFees || f.Quantity.String() != "0" ||
		f.UnitPrice.String() != "0" || f.Fee.String() != "0.3" || f.Date != "2025-03-01T00:00:00Z" {
		t.Errorf("fee %+v", f)
	}
	// Each fee is its own activity, at its own time.
	if f := got["a:4:fees"]; f.Fee.String() != "0.2" || f.Date != "2025-03-01T12:00:00Z" {
		t.Errorf("second fee %+v", f)
	}
	// Ghostfolio refuses a negative fee: money back is income.
	if r := got["a:2:fees"]; r.Type != "INTEREST" || r.Quantity.String() != "1" || r.UnitPrice.String() != "0.1" || r.Fee.String() != "0" {
		t.Errorf("refund %+v", r)
	}
	if i := got["a:3:fees"]; i.Type != "INTEREST" || i.UnitPrice.String() != "1.2" {
		t.Errorf("interest %+v", i)
	}
	if len(got) != 4 {
		t.Errorf("%d activities", len(got))
	}
}

func TestPlanSendsAClosedCFDAsItsResult(t *testing.T) {
	// A short: 20 put up when opening, 26.5 back when closing.
	open := row("77:open", "2025-01-02T10:00:00Z", "SELL", "CFD", "US1", "10", "5", "USD", "-20")
	closing := row("77:close", "2025-01-09T10:00:00Z", "BUY", "CFD", "US1", "10", "4", "USD", "26.5")
	lostOpen := row("78:open", "2025-01-02T10:00:00Z", "BUY", "CFD", "US1", "1", "5", "USD", "-5")
	lostClose := row("78:close", "2025-01-05T10:00:00Z", "SELL", "CFD", "US1", "1", "4", "USD", "4")
	lostClose.Fee, lostClose.FeeCurrency = sp("0.25"), "USD"
	stillOpen := row("79:open", "2025-01-02T10:00:00Z", "BUY", "CFD", "US1", "1", "5", "USD", "-5")
	p := planHistory(nil, []store.SinkRow{open, closing, lostOpen, lostClose, stillOpen}, false)
	got := byKey(p)
	if w := got["a:cfd:77"]; w.Type != "INTEREST" || w.Own != ownCFD || w.UnitPrice.String() != "6.5" || w.Date != "2025-01-09T10:00:00Z" {
		t.Errorf("won %+v", w)
	}
	if l := got["a:cfd:78"]; l.Type != "FEE" || l.Own != ownCFD || l.Fee.String() != "1.25" {
		t.Errorf("lost %+v", l)
	}
	// An open CFD is in the cash balance, not an activity.
	if len(p.Activities) != 2 || p.Skipped["open CFD"] != 1 {
		t.Errorf("%+v skipped %v", p.Activities, p.Skipped)
	}
}

func TestPlanLeavesCashMovementsToTheBalance(t *testing.T) {
	rows := []store.SinkRow{
		row("1", "2025-01-02T10:00:00Z", "DEPOSIT", "", "", "", "", "USD", "100"),
		row("2", "2025-01-03T10:00:00Z", "WITHDRAWAL", "", "", "", "", "USD", "-10"),
		row("3", "2025-01-03T10:00:00Z", "FX", "", "", "", "", "USD", "-10"),
		row("4", "2025-01-03T10:00:00Z", "CORP_ACTION", "STOCK", "US1", "", "", "USD", "0"),
		row("5", "2025-01-03T10:00:00Z", "BUY", "STOCK", "", "1", "", "USD", "-3"),
	}
	p := planHistory(nil, rows, false)
	if len(p.Activities) != 0 || p.Skipped["trade without instrument"] != 1 {
		t.Errorf("%+v skipped %v", p.Activities, p.Skipped)
	}
}

func TestPlanKeysAreStable(t *testing.T) {
	rows := []store.SinkRow{
		row("2", "2025-02-03T10:00:00Z", "SELL", "STOCK", "US1", "-4", "", "USD", "12"),
		row("1", "2025-01-02T10:00:00Z", "BUY", "STOCK", "US1", "4", "", "USD", "-10"),
	}
	a, b := planHistory(nil, rows, false), planHistory(nil, []store.SinkRow{rows[1], rows[0]}, false)
	if len(a.Activities) != 2 || a.Activities[0].Key != b.Activities[0].Key || a.Activities[0].Key != "a:1" {
		t.Errorf("%+v vs %+v", a.Activities, b.Activities)
	}
}

func TestPlanSendsEachCopiedCFDAsItsOwnResult(t *testing.T) {
	var rows []store.SinkRow
	add := func(id, closeAt, amountIn, amountOut string) {
		o := row(id+":open", "2025-01-02T10:00:00Z", "BUY", "CFD", "US1", "1", "", "USD", amountIn)
		c := row(id+":close", closeAt, "SELL", "CFD", "US1", "1", "", "USD", amountOut)
		o.Copied, c.Copied = true, true
		rows = append(rows, o, c)
	}
	add("1", "2025-01-09T10:00:00Z", "-10", "13") // +3
	add("2", "2025-01-09T16:00:00Z", "-10", "9")  // -1
	add("3", "2025-01-10T10:00:00Z", "-10", "8")  // -2
	p := planHistory(nil, rows, false)
	got := byKey(p)
	if len(p.Activities) != 3 {
		t.Fatalf("%+v", p.Activities)
	}
	if d := got["a:cfd:1"]; d.Type != "INTEREST" || d.UnitPrice.String() != "3" || !d.Copied || d.Date != "2025-01-09T10:00:00Z" {
		t.Errorf("1 %+v", d)
	}
	if d := got["a:cfd:2"]; d.Type != "FEE" || d.Fee.String() != "1" || d.Date != "2025-01-09T16:00:00Z" {
		t.Errorf("2 %+v", d)
	}
	if d := got["a:cfd:3"]; d.Type != "FEE" || d.Fee.String() != "2" {
		t.Errorf("3 %+v", d)
	}
}

func TestPlanSendsAFeeInAnotherCurrencyOnItsOwn(t *testing.T) {
	buy := row("1", "2025-01-02T10:00:00Z", "BUY", "STOCK", "US1", "4", "", "USD", "-10")
	buy.Fee, buy.FeeCurrency = sp("1.20"), "EUR"
	got := byKey(planHistory(nil, []store.SinkRow{buy}, false))
	if b := got["a:1"]; b.Type != "BUY" || !b.Fee.IsZero() || b.UnitPrice.String() != "2.5" {
		t.Errorf("buy %+v", b)
	}
	if f := got["a:1:fees"]; f.Type != "FEE" || f.Own != ownFees || f.Currency != "EUR" || f.Fee.String() != "1.2" {
		t.Errorf("fee %+v", f)
	}
}

func TestPlanSendsAnOptionNoLongerHeldAsItsResult(t *testing.T) {
	opt := func(ext, ts, typ, qty, amount, sym string) store.SinkRow {
		r := row(ext, ts, typ, "OPTION", "", qty, "", "USD", amount)
		r.Ticker = sym
		return r
	}
	rows := []store.SinkRow{
		// Bought and sold: a loss of 2.
		opt("1", "2025-01-02T10:00:00Z", "BUY", "2", "-5", "+ABC.C10"),
		opt("2", "2025-02-02T10:00:00Z", "SELL", "-2", "3", "+ABC.C10"),
		// Bought, then expired: no sell, and no longer held.
		opt("3", "2025-03-02T10:00:00Z", "BUY", "1", "-4", "+ABC.C12"),
		// Still held.
		opt("4", "2025-04-02T10:00:00Z", "BUY", "1", "-6", "+ABC.C15"),
	}
	p := planHistory(map[string]bool{"+ABC.C15": true}, rows, false)
	got := byKey(p)
	if a := got["a:option:+ABC.C10"]; a.Type != "FEE" || a.Own != ownCFD || a.Fee.String() != "2" || a.Date != "2025-02-02T10:00:00Z" {
		t.Errorf("sold %+v", a)
	}
	if a := got["a:option:+ABC.C12"]; a.Type != "FEE" || a.Fee.String() != "4" || a.Date != "2025-03-02T10:00:00Z" {
		t.Errorf("expired %+v", a)
	}
	if len(p.Activities) != 2 || p.Skipped["open option"] != 1 {
		t.Errorf("%+v skipped %v", p.Activities, p.Skipped)
	}
}

func TestPlanCombinesDividendsPerInstrumentAndPayDate(t *testing.T) {
	a := row("1", "2025-03-01T10:00:00Z", "DIVIDEND", "STOCK", "US1", "", "", "USD", "3")
	b := row("2", "2025-03-01T10:00:05Z", "DIVIDEND", "STOCK", "US1", "", "", "USD", "2")
	ta := row("3", "2025-03-01T10:00:00Z", "WHT", "STOCK", "US1", "", "", "USD", "-0.45")
	tb := row("4", "2025-03-01T10:00:05Z", "WHT", "STOCK", "US1", "", "", "USD", "-0.30")
	next := row("5", "2025-03-02T10:00:00Z", "DIVIDEND", "STOCK", "US1", "", "", "USD", "1")
	copied := row("6", "2025-03-01T10:00:00Z", "DIVIDEND", "STOCK", "US1", "", "", "USD", "0.5")
	copied.Copied = true
	p := planHistory(nil, []store.SinkRow{a, b, ta, tb, next, copied}, true)
	if len(p.Activities) != 3 {
		t.Fatalf("%+v", p.Activities)
	}
	got := byKey(p)
	if d := got["a:dividend:US1:USD:2025-03-01:own"]; d.Type != "DIVIDEND" || d.Quantity.String() != "1" || d.UnitPrice.String() != "5" || d.Fee.String() != "0.75" {
		t.Errorf("combined %+v", d)
	}
	if d := got["a:dividend:US1:USD:2025-03-02:own"]; d.UnitPrice.String() != "1" {
		t.Errorf("next day %+v", d)
	}
	// Copied positions keep their own activity, tagged as copy trading.
	if d := got["a:dividend:US1:USD:2025-03-01:copy"]; !d.Copied || d.UnitPrice.String() != "0.5" {
		t.Errorf("copied %+v", d)
	}
}

func TestPlanCombinesFeesAndInterestPerMonth(t *testing.T) {
	rows := []store.SinkRow{
		row("1", "2025-03-01T00:00:00Z", "FEE", "CFD", "US1", "", "", "USD", "-0.30"),
		row("2", "2025-03-15T00:00:00Z", "FEE", "CFD", "US2", "", "", "USD", "-0.20"),
		row("3", "2025-04-01T00:00:00Z", "FEE", "CFD", "US1", "", "", "USD", "-0.10"),
		row("4", "2025-03-02T00:00:00Z", "INTEREST", "", "", "", "", "USD", "0.10"),
		row("5", "2025-03-20T00:00:00Z", "FEE", "CFD", "US1", "", "", "USD", "0.20"),
	}
	p := planHistory(nil, rows, true)
	if len(p.Activities) != 3 {
		t.Fatalf("%+v", p.Activities)
	}
	got := byKey(p)
	// Dated at the month's last row, so never in the future.
	if f := got["a:month:fees:FEE:USD:2025-03:own"]; f.Type != "FEE" || f.Own != ownFees || f.Fee.String() != "0.5" || f.Date != "2025-03-15T00:00:00Z" {
		t.Errorf("March fees %+v", f)
	}
	if f := got["a:month:fees:FEE:USD:2025-04:own"]; f.Fee.String() != "0.1" {
		t.Errorf("April fees %+v", f)
	}
	// Money back is income, added up with the interest.
	if i := got["a:month:fees:INTEREST:USD:2025-03:own"]; i.Type != "INTEREST" || i.UnitPrice.String() != "0.3" || i.Date != "2025-03-20T00:00:00Z" {
		t.Errorf("March income %+v", i)
	}
}

func TestPlanKeepsTradesOneByOneWhenCombining(t *testing.T) {
	r1 := row("1", "2025-01-02T10:00:00Z", "BUY", "STOCK", "US1", "1", "", "USD", "-10")
	r2 := row("2", "2025-01-02T10:00:01Z", "BUY", "STOCK", "US1", "1", "", "USD", "-11")
	r1.Copied, r2.Copied = true, true
	if p := planHistory(nil, []store.SinkRow{r1, r2}, true); len(p.Activities) != 2 {
		t.Errorf("%+v", p.Activities)
	}
}

func TestPlanSendsSharesACorporateActionMovesAsTrades(t *testing.T) {
	// A 1-for-20 reverse split as Trading 212 sends it: the old shares out
	// and the new ones in, each at the price that carries the cost across.
	out := row("1", "2024-05-06T08:00:00Z", "CORP_ACTION", "STOCK", "NL1", "-200", "0.5", "USD", "")
	in := row("2", "2024-05-06T08:00:00Z", "CORP_ACTION", "STOCK", "NL1", "10", "10", "USD", "")
	// Shares handed out without a price arrive at no cost.
	gift := row("3", "2025-02-03T09:00:00Z", "CORP_ACTION", "STOCK", "US1", "0.5", "", "USD", "")
	// eToro's splits carry no quantity: the trades already add up.
	bare := row("4", "2025-01-02T00:00:00Z", "CORP_ACTION", "STOCK", "US2", "", "", "USD", "1")
	for _, combine := range []bool{false, true} {
		p := planHistory(nil, []store.SinkRow{out, in, gift, bare}, combine)
		got := byKey(p)
		if len(p.Activities) != 3 {
			t.Fatalf("combine %v: %+v", combine, p.Activities)
		}
		if s := got["a:1"]; s.Type != "SELL" || s.Quantity.String() != "200" || s.UnitPrice.String() != "0.5" || !s.Fee.IsZero() {
			t.Errorf("old shares %+v", s)
		}
		if b := got["a:2"]; b.Type != "BUY" || b.Quantity.String() != "10" || b.UnitPrice.String() != "10" {
			t.Errorf("new shares %+v", b)
		}
		if g := got["a:3"]; g.Type != "BUY" || g.Quantity.String() != "0.5" || !g.UnitPrice.IsZero() {
			t.Errorf("handed out %+v", g)
		}
	}
}

// Shares moved into or out of the account are trades at what they were
// moved at, or Ghostfolio would hold what the history never bought.
func TestPlanSendsSharesATransferMovesAsTrades(t *testing.T) {
	in := row("1", "2025-03-03T10:00:00Z", "TRANSFER", "STOCK", "US1", "5", "", "USD", "500")
	out := row("2", "2025-04-03T10:00:00Z", "TRANSFER", "STOCK", "US1", "-2", "", "USD", "-210")
	cash := row("3", "2025-05-03T10:00:00Z", "TRANSFER", "CASH", "", "", "", "USD", "100")
	p := planHistory(nil, []store.SinkRow{in, out, cash}, false)
	got := byKey(p)
	if b := got["a:1"]; b.Type != "BUY" || b.Quantity.String() != "5" || b.UnitPrice.String() != "100" {
		t.Errorf("shares in %+v", b)
	}
	if s := got["a:2"]; s.Type != "SELL" || s.Quantity.String() != "2" || s.UnitPrice.String() != "105" {
		t.Errorf("shares out %+v", s)
	}
	if len(p.Activities) != 2 {
		t.Errorf("%d activities: money moved is in the cash balance, not an activity", len(p.Activities))
	}
}

// A corporate action that moves shares of an unknown instrument cannot be
// followed: it is counted as left out, not dropped unseen.
func TestPlanCountsACorporateActionWithoutInstrument(t *testing.T) {
	bare := row("1", "2025-01-02T00:00:00Z", "CORP_ACTION", "STOCK", "", "30", "", "USD", "")
	p := planHistory(nil, []store.SinkRow{bare}, false)
	if len(p.Activities) != 0 || p.Skipped["corporate action without instrument"] != 1 {
		t.Errorf("activities %d, skipped %v", len(p.Activities), p.Skipped)
	}
}

// A broker that gives withheld tax back books it as positive tax: it is
// money back, never more tax on the dividend.
func TestPlanDoesNotAddTaxGivenBack(t *testing.T) {
	div := row("1", "2025-03-01T09:00:00Z", "DIVIDEND", "STOCK", "US1", "", "", "USD", "10")
	tax := row("2", "2025-03-01T09:00:01Z", "WHT", "STOCK", "US1", "", "", "USD", "-1.5")
	back := row("3", "2025-03-01T09:00:02Z", "WHT", "STOCK", "US1", "", "", "USD", "1.5")
	got := byKey(planHistory(nil, []store.SinkRow{div, tax, back}, false))
	if d := got["a:1"]; d.Fee.String() != "1.5" {
		t.Errorf("dividend %+v: the tax given back must not add to its fee", d)
	}
	if r := got["a:3:fees"]; r.Own != ownFees || r.Type != "INTEREST" || r.UnitPrice.String() != "1.5" {
		t.Errorf("tax given back %+v: want it booked as money back, like a refunded fee", r)
	}
}
