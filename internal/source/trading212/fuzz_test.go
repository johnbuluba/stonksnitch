package trading212

import (
	"testing"

	"github.com/johnbuluba/stonksnitch/internal/model"
	"github.com/johnbuluba/stonksnitch/internal/source"
	"github.com/johnbuluba/stonksnitch/internal/source/sourcetest"
)

var fuzzEndpoints = []string{"snapshot", "instruments", "orders", "dividends", "transactions"}

// FuzzNormalise feeds documents, real-shaped and mangled, to the
// normaliser: it must never panic, must give the same records twice, and
// what it gives must keep the model's rules. which picks the endpoint, and
// whether the instrument list is known.
func FuzzNormalise(f *testing.F) {
	buy := `{"order":{"id":7,"side":"BUY","ticker":"ACME_US_EQ","createdAt":"2026-12-01T09:59:00Z","instrument":{"currency":"USD","isin":"US0000000001","name":"Acme Inc","ticker":"ACME_US_EQ"}},
		"fill":{"id":70,"filledAt":"2026-12-01T10:00:00.123Z","type":"TRADE","quantity":2,"price":13,
		"walletImpact":{"currency":"EUR","fxRate":1.08,"netValue":24.3,"taxes":[{"name":"CURRENCY_CONVERSION_FEE","quantity":-0.04,"currency":"EUR"},{"name":"FINRA_FEE","quantity":0.01,"currency":"USD"}]}}}`
	sell := `{"order":{"id":8,"side":"SELL","ticker":"SAPd_EQ","instrument":{"currency":"EUR","isin":"DE0000000001","name":"Sap","ticker":"SAPd_EQ"}},
		"fill":{"id":80,"filledAt":"2026-12-02T10:00:00Z","type":"TRADE","quantity":-3,"price":100,"walletImpact":{"currency":"EUR","netValue":-299.5,"taxes":[{"name":"STAMP_DUTY","quantity":-0.5,"currency":"EUR"}]}}}`
	split := `{"order":{"id":9,"side":"SELL","ticker":"ACME_US_EQ","instrument":{"currency":"USD","isin":"US0000000001","name":"Acme Inc","ticker":"ACME_US_EQ"}},"fill":{"id":90,"filledAt":"2026-12-03T10:00:00Z","type":"STOCK_SPLIT","quantity":-10,"price":2,"walletImpact":{"currency":"EUR","netValue":250.5,"taxes":[]}}}`
	cancelled := `{"order":{"id":10,"side":"BUY","status":"CANCELLED","ticker":"ACME_US_EQ","createdAt":"2026-12-04T10:00:00Z"}}`
	for _, s := range []struct {
		which uint8
		body  string
	}{
		{0, snapshotDoc(`{"cash":{"availableToTrade":100.5,"inPies":20,"reservedForOrders":5},"currency":"EUR","id":1,"totalValue":290}`, positionsOK[1:len(positionsOK)-1], gbxPosition)},
		{5, `{"summary":` + summaryOK + `,"positions":` + positionsOK + `}`},
		{0, snapshotDoc(`{"cash":{"availableToTrade":0,"inPies":0,"reservedForOrders":0},"currency":"EUR"}`)},
		{1, instrumentsOK},
		{2, page("", buy, sell, split, cancelled, `{"order":{"id":11,"side":"BUY","status":"REJECTED","ticker":"ACME_US_EQ"},"fill":null}`)},
		{3, page("", `{"amount":1.25,"amountInEuro":1.25,"currency":"EUR","grossAmountPerShare":0.5,"instrument":{"currency":"USD","isin":"US0000000001","name":"Acme Inc","ticker":"ACME_US_EQ"},"paidOn":"2026-12-05T08:00:00Z","quantity":3,"reference":"ref-1","ticker":"ACME_US_EQ","tickerCurrency":"USD","type":"ORDINARY"}`,
			`{"amount":2,"currency":"EUR","paidOn":"2026-12-06T08:00:00Z","reference":"","ticker":"ACME_US_EQ","type":"ORDINARY"}`)},
		{4, page("", `{"amount":500,"currency":"EUR","dateTime":"2026-12-07T08:00:00Z","reference":"a","type":"DEPOSIT"}`,
			`{"amount":-50,"currency":"EUR","dateTime":"2026-12-07T08:00:00Z","reference":"c","type":"WITHDRAW"}`,
			`{"amount":3,"currency":"EUR","dateTime":"2026-12-07T08:00:00Z","reference":"h","type":"CASHBACK"}`)},
	} {
		f.Add(s.which, []byte(s.body))
	}
	list := source.Env{Instrument: func(id string) (model.Instrument, bool) {
		if id == "ACME_US_EQ" {
			return model.Instrument{ExternalID: id, Symbol: "ACM", Type: "ETF"}, true
		}
		return model.Instrument{}, false
	}}
	f.Fuzz(func(t *testing.T, which uint8, content []byte) {
		doc := source.Stored{ID: 1, Connection: "t212", Endpoint: fuzzEndpoints[int(which)%len(fuzzEndpoints)], Content: content, FetchedAt: sourcetest.Fetched}
		env := source.Env{}
		if which/5%2 == 1 {
			env = list
		}
		recs, diff, err := sourcetest.Twice(trading212{}, doc, env)
		if diff != "" {
			t.Fatal(diff)
		}
		if err != nil {
			return
		}
		if bad := sourcetest.Check(recs); len(bad) > 0 {
			t.Fatalf("%d broken rules, first: %s", len(bad), bad[0])
		}
	})
}
