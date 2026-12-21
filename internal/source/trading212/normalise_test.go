package trading212

import (
	"strings"
	"testing"
	"time"

	"github.com/shopspring/decimal"

	"github.com/johnbuluba/stonksnitch/internal/model"
	"github.com/johnbuluba/stonksnitch/internal/source"
)

var fetched = time.Date(2026, 12, 17, 10, 5, 0, 0, time.UTC)

func normErr(endpoint, body string, env source.Env) (model.Records, error) {
	return trading212{}.Normalise(source.Stored{Connection: "t212", Endpoint: endpoint, Content: []byte(body), FetchedAt: fetched}, env)
}

func norm(t *testing.T, endpoint, body string) model.Records {
	t.Helper()
	recs, err := normErr(endpoint, body, source.Env{})
	if err != nil {
		t.Fatalf("Normalise(%s): %v", endpoint, err)
	}
	return recs
}

func eq(t *testing.T, what string, got decimal.Decimal, want string) {
	t.Helper()
	if !got.Equal(decimal.RequireFromString(want)) {
		t.Errorf("%s = %s, want %s", what, got, want)
	}
}

func null(t *testing.T, what string, got decimal.NullDecimal, want string) {
	t.Helper()
	if want == "" {
		if got.Valid {
			t.Errorf("%s = %s, want none", what, got.Decimal)
		}
		return
	}
	if !got.Valid {
		t.Errorf("%s is missing, want %s", what, want)
		return
	}
	eq(t, what, got.Decimal, want)
}

const gbxPosition = `{"currentPrice":7250,"instrument":{"currency":"GBX","isin":"IE0000000001","name":"World ETF","ticker":"VWRLl_EQ"},"quantity":2,"walletImpact":{"currency":"EUR","currentValue":170,"totalCost":150,"unrealizedProfitLoss":20}}`

func snapshotDoc(summary string, positions ...string) string {
	return `{"summary":` + summary + `,"positions":[` + strings.Join(positions, ",") + `]}`
}

func TestSnapshotPositionsAndCash(t *testing.T) {
	summary := `{"cash":{"availableToTrade":100.5,"inPies":20,"reservedForOrders":5},"currency":"EUR","id":1,"totalValue":290}`
	recs := norm(t, "snapshot", snapshotDoc(summary, strings.TrimSuffix(strings.TrimPrefix(positionsOK, "["), "]"), gbxPosition))
	day := time.Date(2026, 12, 17, 0, 0, 0, 0, time.UTC)
	if len(recs.Snapshots) != 1 || recs.Snapshots[0] != (model.AccountDate{Account: "t212", Date: day}) {
		t.Fatalf("snapshots %+v", recs.Snapshots)
	}
	if len(recs.Positions) != 2 {
		t.Fatalf("%d positions", len(recs.Positions))
	}
	p := recs.Positions[0]
	// Valued in the account's currency, as Trading 212 values it.
	eq(t, "equity", p.Equity, "120")
	eq(t, "exposure", p.Exposure, "120")
	eq(t, "quantity", p.Quantity, "10")
	eq(t, "price", p.Price, "12") // 120 / 10: the price in the account's currency
	null(t, "cost", p.Cost, "110")
	null(t, "pnl", p.UnrealisedPnL, "10")
	if p.Currency != "EUR" || p.Key != "ACME_US_EQ" || p.Symbol != "ACME" || p.ISIN != "US0000000001" || p.Name != "Acme Inc" ||
		p.Side != "long" || p.Form != model.FormAsset || p.Leverage != 1 || p.AssetClass != model.OtherAsset {
		t.Errorf("position %+v", p)
	}
	want := model.InstrumentRef{Key: "ACME_US_EQ", ISIN: "US0000000001", Ticker: "ACME", Market: "US", Name: "Acme Inc", Currency: "USD"} // the kind is not said: left for another broker to say
	if p.Instrument != want {
		t.Errorf("instrument %+v", p.Instrument)
	}
	// A London listing priced in pence: the value is in the account's
	// currency, so pence never reach a total.
	g := recs.Positions[1]
	eq(t, "gbx equity", g.Equity, "170")
	eq(t, "gbx price", g.Price, "85")
	if g.Currency != "EUR" || g.Symbol != "VWRL" || g.Instrument.Market != "GB" || g.Instrument.Currency != "GBX" {
		t.Errorf("gbx position %+v", g)
	}

	buckets := map[string]string{}
	for _, c := range recs.Cash {
		if c.Account != "t212" || c.Currency != "EUR" || !c.Date.Equal(day) {
			t.Errorf("cash %+v", c)
		}
		buckets[c.Bucket] = c.Amount.String()
	}
	if len(buckets) != 3 || buckets[model.BucketAvailable] != "100.5" || buckets["pies"] != "20" || buckets["reserved"] != "5" {
		t.Errorf("cash buckets %v", buckets)
	}
	// Both totals are kept: Trading 212's own (totalValue, which a live
	// account showed to include the cash) and what was read:
	// 120+170+100.5+20+5.
	if len(recs.Totals) != 1 {
		t.Fatalf("totals %+v", recs.Totals)
	}
	tot := recs.Totals[0]
	null(t, "computed", tot.Computed, "415.5")
	null(t, "broker", tot.Broker, "290")
	if tot.Currency != "EUR" || tot.Source != model.FromSnapshot || tot.Account != "t212" {
		t.Errorf("total %+v", tot)
	}
	if len(recs.Empty) != 0 {
		t.Errorf("empty %+v", recs.Empty)
	}
}

func TestSnapshotUsesTheInstrumentList(t *testing.T) {
	env := source.Env{Instrument: func(id string) (model.Instrument, bool) {
		if id == "ACME_US_EQ" {
			return model.Instrument{ExternalID: id, Symbol: "ACM", Type: "ETF"}, true
		}
		return model.Instrument{}, false
	}}
	recs, err := normErr("snapshot", `{"summary":`+summaryOK+`,"positions":`+positionsOK+`}`, env)
	if err != nil {
		t.Fatal(err)
	}
	p := recs.Positions[0]
	if p.AssetClass != model.ETF || p.Instrument.Kind != model.ETF || p.Symbol != "ACM" || p.Instrument.Ticker != "ACM" {
		t.Errorf("position %+v", p)
	}
}

func TestSnapshotWithNothingIsEmpty(t *testing.T) {
	recs := norm(t, "snapshot", snapshotDoc(`{"cash":{"availableToTrade":0,"inPies":0,"reservedForOrders":0},"currency":"EUR"}`))
	if len(recs.Snapshots) != 1 || len(recs.Empty) != 1 || len(recs.Cash) != 0 {
		t.Errorf("%+v", recs)
	}
}

// A field that is not where the published description puts it must stop
// the document, not be read as zero.
func TestSnapshotFailsOnMissingFields(t *testing.T) {
	for name, body := range map[string]string{
		"no value":     snapshotDoc(summaryOK, `{"instrument":{"ticker":"A_US_EQ"},"quantity":1,"walletImpact":{"currency":"EUR"}}`),
		"no quantity":  snapshotDoc(summaryOK, `{"instrument":{"ticker":"A_US_EQ"},"walletImpact":{"currency":"EUR","currentValue":5}}`),
		"no ticker":    snapshotDoc(summaryOK, `{"quantity":1,"walletImpact":{"currency":"EUR","currentValue":5}}`),
		"no cash":      snapshotDoc(`{"currency":"EUR"}`),
		"no currency":  snapshotDoc(`{"cash":{"availableToTrade":1,"inPies":0,"reservedForOrders":0}}`),
		"no positions": `{"summary":` + summaryOK + `}`,
		"no summary":   `{"positions":[]}`,
	} {
		if _, err := normErr("snapshot", body, source.Env{}); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestInstruments(t *testing.T) {
	recs := norm(t, "instruments", instrumentsOK)
	if len(recs.Instruments) != 2 || recs.Instruments[0] != (model.Instrument{ExternalID: "ACME_US_EQ", Symbol: "ACME", Name: "Acme Inc", Type: "STOCK"}) {
		t.Errorf("%+v", recs.Instruments)
	}
}

func TestTickers(t *testing.T) {
	for in, want := range map[string][2]string{
		"AAPL_US_EQ": {"AAPL", "US"}, "VWRLl_EQ": {"VWRL", "GB"}, "SAPd_EQ": {"SAP", "DE"}, "MCp_EQ": {"MC", "FR"},
		"ASMLa_EQ": {"ASML", "NL"}, "ABCx_EQ": {"ABC", ""}, "BRK_B_US_EQ": {"BRK.B", "US"}, "PLAIN": {"PLAIN", ""},
	} {
		ticker, market := plainTicker(in)
		if ticker != want[0] || market != want[1] {
			t.Errorf("%s = %s %s, want %v", in, ticker, market, want)
		}
	}
}

func TestOrders(t *testing.T) {
	buy := `{"order":{"id":7,"side":"BUY","ticker":"ACME_US_EQ","createdAt":"2026-12-01T09:59:00Z","instrument":{"currency":"USD","isin":"US0000000001","name":"Acme Inc","ticker":"ACME_US_EQ"}},
		"fill":{"id":70,"filledAt":"2026-12-01T10:00:00.123Z","type":"TRADE","quantity":2,"price":13,
		"walletImpact":{"currency":"EUR","fxRate":1.08,"netValue":24.3,"taxes":[{"name":"CURRENCY_CONVERSION_FEE","quantity":-0.04,"currency":"EUR"},{"name":"FINRA_FEE","quantity":0.01,"currency":"USD"}]}}}`
	sell := `{"order":{"id":8,"side":"SELL","ticker":"SAPd_EQ","instrument":{"currency":"EUR","isin":"DE0000000001","name":"Sap","ticker":"SAPd_EQ"}},
		"fill":{"id":80,"filledAt":"2026-12-02T10:00:00Z","type":"TRADE","quantity":-3,"price":100,"walletImpact":{"currency":"EUR","netValue":-299.5,"taxes":[{"name":"STAMP_DUTY","quantity":-0.5,"currency":"EUR"}]}}}`
	// Trading 212 sends a split as a sell of the old shares and a buy of the
	// new ones, each with a net value although no money moves.
	split := `{"order":{"id":9,"side":"SELL","ticker":"ACME_US_EQ","instrument":{"currency":"USD","isin":"US0000000001","name":"Acme Inc","ticker":"ACME_US_EQ"}},"fill":{"id":90,"filledAt":"2026-12-03T10:00:00Z","type":"STOCK_SPLIT","quantity":-10,"price":2,"walletImpact":{"currency":"EUR","netValue":250.5,"taxes":[]}}}`
	cancelled := `{"order":{"id":10,"side":"BUY","status":"CANCELLED","ticker":"ACME_US_EQ","createdAt":"2026-12-04T10:00:00Z"}}`
	nullFill := `{"order":{"id":11,"side":"BUY","status":"REJECTED","ticker":"ACME_US_EQ"},"fill":null}`
	recs := norm(t, "orders", page("", buy, sell, split, cancelled, nullFill))
	if len(recs.Transactions) != 3 {
		t.Fatalf("%d transactions", len(recs.Transactions))
	}
	b := recs.Transactions[0]
	if b.ExternalID != "order:7:fill:70" || b.Type != model.Buy || b.BrokerType != "TRADE" || b.Account != "t212" || b.Currency != "EUR" ||
		b.Symbol != "ACME" || b.ISIN != "US0000000001" || b.Name != "Acme Inc" || b.FeeCurrency != "EUR" ||
		!b.Time.Equal(time.Date(2026, 12, 1, 10, 0, 0, 123000000, time.UTC)) {
		t.Errorf("buy %+v", b)
	}
	null(t, "buy quantity", b.Quantity, "2")
	// The trade's own value: the broker's net value includes the fee,
	// which is kept apart. Money leaves on a buy, whatever sign is used.
	null(t, "buy amount", b.Amount, "-24.26")
	null(t, "buy fee", b.Fee, "0.04") // only what is in the amount's currency
	null(t, "buy price", b.Price, "") // quoted in USD: not a price in EUR
	if b.Instrument.Key != "ACME_US_EQ" || b.Instrument.Market != "US" || b.Instrument.Currency != "USD" {
		t.Errorf("buy instrument %+v", b.Instrument)
	}
	if recs.Skipped["fee in another currency"] != 1 {
		t.Errorf("skipped %v", recs.Skipped)
	}
	s := recs.Transactions[1]
	if s.ExternalID != "order:8:fill:80" || s.Type != model.Sell {
		t.Errorf("sell %+v", s)
	}
	null(t, "sell quantity", s.Quantity, "3")
	null(t, "sell amount", s.Amount, "300") // 3 × 100: the fee came off the net value
	null(t, "sell price", s.Price, "100")
	null(t, "sell fee", s.Fee, "0.5")
	c := recs.Transactions[2]
	if c.Type != model.CorpAction || c.BrokerType != "STOCK_SPLIT" || c.ExternalID != "order:9:fill:90" {
		t.Errorf("split %+v", c)
	}
	null(t, "split quantity", c.Quantity, "-10")
	null(t, "split amount", c.Amount, "")
	// The fill's price stays: a split carries the cost of the shares from
	// the old to the new, which a portfolio tracker needs.
	null(t, "split price", c.Price, "2")
	// The price is the instrument's, not the account's: no money moves.
	if c.Currency != "USD" {
		t.Errorf("split currency %q, want the instrument's USD", c.Currency)
	}
	if recs.Skipped["order without a fill"] != 2 {
		t.Errorf("skipped %v", recs.Skipped)
	}
}

func TestOrdersFailOnWhatCannotBeRead(t *testing.T) {
	for name, item := range map[string]string{
		"no fill id":   `{"order":{"id":7,"side":"BUY","ticker":"A_US_EQ"},"fill":{"filledAt":"2026-12-01T10:00:00Z","type":"TRADE","walletImpact":{"currency":"EUR","netValue":5},"quantity":2}}`,
		"no time":      `{"order":{"id":7,"side":"BUY","ticker":"A_US_EQ"},"fill":{"id":1,"type":"TRADE","walletImpact":{"currency":"EUR","netValue":5},"quantity":2}}`,
		"unknown side": `{"order":{"id":7,"side":"SHORT","ticker":"A_US_EQ"},"fill":{"id":1,"filledAt":"2026-12-01T10:00:00Z","type":"TRADE","walletImpact":{"currency":"EUR","netValue":5},"quantity":2}}`,
		"no quantity":  `{"order":{"id":7,"side":"BUY","ticker":"A_US_EQ"},"fill":{"id":1,"filledAt":"2026-12-01T10:00:00Z","type":"TRADE","walletImpact":{"currency":"EUR","netValue":5}}}`,
		"no amount":    `{"order":{"id":7,"side":"BUY","ticker":"A_US_EQ"},"fill":{"id":1,"filledAt":"2026-12-01T10:00:00Z","type":"TRADE","quantity":2}}`,
	} {
		if _, err := normErr("orders", page("", item), source.Env{}); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if _, err := normErr("orders", `{"data":[]}`, source.Env{}); err == nil {
		t.Error("an answer without items was accepted")
	}
}

func TestDividends(t *testing.T) {
	recs := norm(t, "dividends", page("",
		`{"amount":1.25,"amountInEuro":1.25,"currency":"EUR","grossAmountPerShare":0.5,"instrument":{"currency":"USD","isin":"US0000000001","name":"Acme Inc","ticker":"ACME_US_EQ"},"paidOn":"2026-12-05T08:00:00Z","quantity":3,"reference":"ref-1","ticker":"ACME_US_EQ","tickerCurrency":"USD","type":"ORDINARY"}`,
		`{"amount":2,"currency":"EUR","paidOn":"2026-12-06T08:00:00Z","reference":"","ticker":"ACME_US_EQ","type":"ORDINARY"}`))
	if len(recs.Transactions) != 1 {
		t.Fatalf("%d transactions", len(recs.Transactions))
	}
	d := recs.Transactions[0]
	if d.ExternalID != "dividend:ref-1" || d.Type != model.Dividend || d.BrokerType != "ORDINARY" || d.Currency != "EUR" || d.Symbol != "ACME" ||
		d.ISIN != "US0000000001" || !d.Time.Equal(time.Date(2026, 12, 5, 8, 0, 0, 0, time.UTC)) {
		t.Errorf("dividend %+v", d)
	}
	null(t, "amount", d.Amount, "1.25")
	null(t, "quantity", d.Quantity, "3")
	if recs.Skipped["dividend without a reference"] != 1 {
		t.Errorf("skipped %v", recs.Skipped)
	}
}

func TestTransactions(t *testing.T) {
	item := func(ref, kind, amount string) string {
		return `{"amount":` + amount + `,"currency":"EUR","dateTime":"2026-12-07T08:00:00Z","reference":"` + ref + `","type":"` + kind + `"}`
	}
	recs := norm(t, "transactions", page("", item("a", "DEPOSIT", "500"), item("b", "WITHDRAW", "200"), item("c", "WITHDRAW", "-50"),
		item("d", "FEE", "1.5"), item("e", "INTEREST_ON_FREE_CASH", "0.2"), item("f", "LENDING_INTEREST", "0.1"),
		item("g", "TRANSFER", "-30"), item("h", "CASHBACK", "3"), item("", "DEPOSIT", "1")))
	want := []struct{ id, kind, amount string }{
		{"transaction:a", model.Deposit, "500"}, {"transaction:b", model.Withdrawal, "-200"}, {"transaction:c", model.Withdrawal, "-50"},
		{"transaction:d", model.Fee, "-1.5"}, {"transaction:e", model.Interest, "0.2"}, {"transaction:f", model.Interest, "0.1"},
		{"transaction:g", model.Transfer, "-30"}, {"transaction:h", model.Other, "3"},
	}
	if len(recs.Transactions) != len(want) {
		t.Fatalf("%d transactions", len(recs.Transactions))
	}
	for i, w := range want {
		x := recs.Transactions[i]
		if x.ExternalID != w.id || x.Type != w.kind || x.Currency != "EUR" || x.Account != "t212" {
			t.Errorf("%d: %+v", i, x)
		}
		null(t, w.id, x.Amount, w.amount)
	}
	if recs.Transactions[7].BrokerType != "CASHBACK" || recs.Unknown != 1 {
		t.Errorf("unknown %d, %+v", recs.Unknown, recs.Transactions[7])
	}
	if recs.Skipped["transaction without a reference"] != 1 {
		t.Errorf("skipped %v", recs.Skipped)
	}
}

// A document of a kind this version does not know is left alone.
func TestUnknownEndpointIsIgnored(t *testing.T) {
	recs := norm(t, "mystery", `{}`)
	if len(recs.Snapshots)+len(recs.Transactions) != 0 {
		t.Errorf("%+v", recs)
	}
}

// A trade whose money names no currency, neither its own nor its
// instrument's, is left out and counted: its amount means nothing.
func TestATradeWithoutACurrencyIsLeftOut(t *testing.T) {
	body := page("", `{"order":{"id":7,"side":"BUY","ticker":"A_US_EQ"},"fill":{"id":1,"filledAt":"2026-12-01T10:00:00Z","type":"TRADE","quantity":2,"walletImpact":{"netValue":5}}}`)
	recs, err := trading212{}.Normalise(source.Stored{Connection: "t212", Endpoint: "orders", Content: []byte(body), FetchedAt: fetched}, source.Env{})
	if err != nil || len(recs.Transactions) != 0 || recs.Skipped["trade without its currency"] != 1 {
		t.Errorf("transactions %+v, skipped %v, %v", recs.Transactions, recs.Skipped, err)
	}
}
