package freedom24

import (
	"strings"
	"testing"
	"time"

	"github.com/johnbuluba/stonksnitch/internal/model"
	"github.com/johnbuluba/stonksnitch/internal/source"
)

var fetched = time.Date(2026, 12, 17, 10, 5, 0, 0, time.UTC)

func norm(t *testing.T, endpoint, body string, meta map[string]string) model.Records {
	t.Helper()
	recs, err := freedom24{}.Normalise(source.Stored{Connection: "f24", Endpoint: endpoint, Content: []byte(body), Meta: meta, FetchedAt: fetched}, source.Env{})
	if err != nil {
		t.Fatalf("Normalise(%s): %v", endpoint, err)
	}
	return recs
}

func TestNormalisePositions(t *testing.T) {
	recs := norm(t, "positions", `{"result":{"ps":{"key":"u","acc":[{"curr":"EUR","s":0.78,"currval":89.8},{"curr":"USD","s":"4.81"},{"curr":"HKD","s":0}],
		"pos":[{"i":"ACME.US","t":1,"k":1,"q":8,"mkt_price":20.91,"market_value":166.4,"curr":"USD","issue_nb":"US0000000001","name":"Acme","open_bal":182.17,"currval":83.7},
		       {"i":"WRLD.EU","t":"1","k":"7","q":"8.0","mkt_price":"25.285","market_value":"192","curr":"EUR","issue_nb":"IE0000000002","name":"World"}]}}}`, nil)
	if len(recs.Snapshots) != 1 || recs.Snapshots[0].Account != "f24" || recs.Snapshots[0].Date.Format(time.DateOnly) != "2026-12-17" || len(recs.Empty) != 0 {
		t.Fatalf("snapshot %+v", recs)
	}
	p := recs.Positions[0]
	if p.Symbol != "ACME.US" || p.ISIN != "US0000000001" || p.AssetClass != model.Stock || p.Quantity.String() != "8" || p.Price.String() != "20.91" ||
		p.Equity.String() != "166.4" || p.Exposure.String() != "166.4" || p.Currency != "USD" || p.Cost.Decimal.String() != "182.17" || p.UnrealisedPnL.Decimal.String() != "-15.77" {
		t.Errorf("position %+v", p)
	}
	if e := recs.Positions[1]; e.AssetClass != model.ETF || e.Quantity.String() != "8" || e.Equity.String() != "192" || e.Cost.Valid {
		t.Errorf("numbers sent as text: %+v", e)
	}
	if len(recs.Cash) != 2 || recs.Cash[0].Amount.String() != "0.78" || recs.Cash[1].Currency != "USD" {
		t.Errorf("cash %+v", recs.Cash)
	}
	if len(recs.Totals) != 0 {
		t.Errorf("Freedom24 gives no account total with the portfolio: %+v", recs.Totals)
	}
}

func TestNormaliseEmptyPortfolioIsFlagged(t *testing.T) {
	if recs := norm(t, "positions", `{"result":{"ps":{"acc":[],"pos":[]}}}`, nil); len(recs.Empty) != 1 || len(recs.Snapshots) != 1 {
		t.Errorf("%+v", recs)
	}
	if _, err := (freedom24{}).Normalise(source.Stored{Endpoint: "positions", Content: []byte(`{"result":{}}`)}, source.Env{}); err == nil {
		t.Error("no error for a missing portfolio section")
	}
}

func TestNormaliseTrades(t *testing.T) {
	body := `{"trades":{"trade":[
		{"id":"1","date":"2026-12-10T12:00:00.000","type":"1","instr_nm":"ACME.US","instr_type_c":"1","p":"10.50000000","q":"4.00000000","summ":42,"curr_c":"USD","commission":"1.2","commission_currency":"EUR"},
		{"id":2,"date":"2026-12-11T09:30:00","type":"2","instr_nm":"+ACME.19JUL2027.C28","instr_type_c":"4","p":"1.93","q":"1","summ":193,"curr_c":"USD","commission":"not ready yet"},
		{"id":"3","date":"2026-12-12T08:00:00.000","type":"1","instr_nm":"USD/EUR","instr_type_c":"6","p":".91722000","q":"100","summ":91.72,"curr_c":"EUR","commission":"0","commission_currency":"EUR"}]},"max_trade_id":{"@text":"3"}}`
	recs := norm(t, "trades", body, map[string]string{"server_time": "1"})
	if len(recs.Transactions) != 3 {
		t.Fatalf("%d transactions", len(recs.Transactions))
	}
	buy, sell, fx := recs.Transactions[0], recs.Transactions[1], recs.Transactions[2]
	// 12:00 in Moscow is 09:00 UTC.
	if buy.ExternalID != "trade:1" || buy.Type != model.Buy || !buy.Time.Equal(time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)) ||
		buy.Quantity.Decimal.String() != "4" || buy.Price.Decimal.String() != "10.5" || buy.Amount.Decimal.String() != "-42" ||
		buy.Fee.Decimal.String() != "1.2" || buy.FeeCurrency != "EUR" || buy.AssetClass != model.Stock {
		t.Errorf("buy %+v", buy)
	}
	if sell.Type != model.Sell || sell.AssetClass != model.Option || sell.Amount.Decimal.String() != "193" || sell.Fee.Valid {
		t.Errorf("option sale %+v", sell)
	}
	if fx.Type != model.FX || fx.AssetClass != model.Currency {
		t.Errorf("currency trade %+v", fx)
	}
	// With the server-time flag the broker writes the date with a space.
	spaced := norm(t, "trades", strings.ReplaceAll(body, "2026-12-10T12:00:00.000", "2026-12-10 12:00:00.000"), map[string]string{"server_time": "1"})
	if !spaced.Transactions[0].Time.Equal(time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)) {
		t.Errorf("date written with a space: %v", spaced.Transactions[0].Time)
	}
	// Documents fetched before the server-time flag carry no zone: read as UTC.
	old := norm(t, "trades", body, nil)
	if !old.Transactions[0].Time.Equal(time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)) {
		t.Errorf("time without the flag: %v", old.Transactions[0].Time)
	}
	// A single trade arrives as an object.
	if one := norm(t, "trades", `{"trades":{"trade":{"id":"9","date":"2026-12-10T12:00:00","type":"2","instr_nm":"A.US","instr_type_c":"1","p":"1","q":"1","summ":1,"curr_c":"USD"}}}`, nil); len(one.Transactions) != 1 {
		t.Errorf("single trade: %d", len(one.Transactions))
	}
}

func TestNormaliseCashFlows(t *testing.T) {
	flow := func(id, code, sum string) string {
		return `{"id":` + id + `,"type_code":"` + code + `","datetime":"2026-12-10 12:00:00","currency":"USD","sum":"` + sum + `","comment":"Dividends on paper ( Acme (ACME.US) ), cut date"}`
	}
	codes := []string{"card", "card_payout", "dividend", "tax", "commission_for_other", "percents", "dividend_reverted", "brand_new_code",
		"commission_for_trades", "block", "unblock", "block_commission", "unblock_commission"}
	parts := make([]string, len(codes))
	for i, c := range codes {
		sum := "5.10"
		if c == "card_payout" || c == "tax" {
			sum = "-5.10"
		}
		parts[i] = flow(string(rune('1'+i%9))+"0"+string(rune('0'+i/9)), c, sum)
	}
	recs := norm(t, "cashflows", `{"total":13,"cashflow":[`+strings.Join(parts, ",")+`]}`, nil)
	var types []string
	for _, x := range recs.Transactions {
		types = append(types, x.Type)
	}
	want := []string{model.Deposit, model.Withdrawal, model.Dividend, model.WHT, model.Fee, model.Interest, model.Dividend, model.Other}
	if strings.Join(types, ",") != strings.Join(want, ",") {
		t.Errorf("types %v, want %v", types, want)
	}
	if recs.Unknown != 1 || recs.Transactions[7].BrokerType != "brand_new_code" {
		t.Errorf("unknown %d, %+v", recs.Unknown, recs.Transactions[7])
	}
	if len(recs.Skipped) != 5 || recs.Skipped["block"] != 1 || recs.Skipped["commission_for_trades"] != 1 {
		t.Errorf("skipped %v", recs.Skipped)
	}
	d := recs.Transactions[2]
	if d.Symbol != "ACME.US" || d.Amount.Decimal.String() != "5.1" || !d.Time.Equal(time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)) || !strings.HasPrefix(d.ExternalID, "cash:") {
		t.Errorf("dividend %+v", d)
	}
}

func TestNormaliseReportTotal(t *testing.T) {
	recs := norm(t, "broker_report", `{"report":{"plainAccountInfoData":{"base_currency":"EUR"},"account_at_end":{"date":"2026-11-30 23:59:59","account":{"net_assets":1462.066577216}}}}`, nil)
	if len(recs.Totals) != 1 || recs.Totals[0].Broker.Decimal.String() != "1462.066577216" || recs.Totals[0].Currency != "EUR" ||
		recs.Totals[0].Source != model.FromReport || recs.Totals[0].Date.Format(time.DateOnly) != "2026-11-30" || len(recs.Snapshots) != 0 {
		t.Errorf("%+v", recs)
	}
}

func TestNormaliseBadNumberNamesTheRow(t *testing.T) {
	_, err := (freedom24{}).Normalise(source.Stored{Endpoint: "positions", FetchedAt: fetched,
		Content: []byte(`{"result":{"ps":{"acc":[],"pos":[{"i":"ACME.US","q":"many","mkt_price":1,"market_value":1,"curr":"USD"}]}}}`)}, source.Env{})
	if err == nil || !strings.Contains(err.Error(), "ACME.US") || !strings.Contains(err.Error(), "q=") {
		t.Errorf("err = %v", err)
	}
}

func TestNormaliseMissingValueFailsTheDocument(t *testing.T) {
	for _, body := range []string{
		`{"result":{"ps":{"acc":[],"pos":[{"i":"ACME.US","q":8,"mkt_price":20.91,"market_value":null,"curr":"USD"}]}}}`,
		`{"result":{"ps":{"acc":[],"pos":[{"i":"ACME.US","q":8,"mkt_price":20.91,"curr":"USD"}]}}}`,
		`{"result":{"ps":{"acc":[{"curr":"EUR"}],"pos":[]}}}`,
	} {
		if _, err := (freedom24{}).Normalise(source.Stored{Endpoint: "positions", FetchedAt: fetched, Content: []byte(body)}, source.Env{}); err == nil {
			t.Errorf("no error for %s", body)
		}
	}
}

func TestRevertedHoldsAreSkippedToo(t *testing.T) {
	recs := norm(t, "cashflows", `{"cashflow":[{"id":1,"type_code":"block_reverted","datetime":"2026-12-10 12:00:00","currency":"USD","sum":"5"}]}`, nil)
	if len(recs.Transactions) != 0 || recs.Skipped["block_reverted"] != 1 {
		t.Errorf("%+v", recs)
	}
}

func TestNormaliseDescribesInstruments(t *testing.T) {
	recs := norm(t, "positions", `{"result":{"ps":{"acc":[],"pos":[
		{"i":"ACME.US","t":1,"k":1,"q":8,"mkt_price":1,"market_value":8,"curr":"USD","issue_nb":"US0000000001","name":"Acme"},
		{"i":"WRLD.EU","t":1,"k":7,"q":8,"mkt_price":1,"market_value":8,"curr":"EUR","issue_nb":"IE0000000002","name":"World"}]}}}`, nil)
	us, eu := recs.Positions[0].Instrument, recs.Positions[1].Instrument
	if us != (model.InstrumentRef{Key: "ACME.US", ISIN: "US0000000001", Ticker: "ACME", Market: "US", Name: "Acme", Kind: model.Stock, Currency: "USD"}) {
		t.Errorf("US share %+v", us)
	}
	// ".EU" names no country: the ISIN identifies it.
	if eu.Ticker != "WRLD" || eu.Market != model.MarketEurope || eu.Key != "WRLD.EU" || eu.ISIN != "IE0000000002" || eu.Kind != model.ETF {
		t.Errorf("European ETF %+v", eu)
	}
}

// A portfolio with a position or a balance that names no instrument or
// currency is not read: leaving the row out would make the day's snapshot
// say it was sold.
func TestAPortfolioWithAnUnnamedRowIsRefused(t *testing.T) {
	for name, body := range map[string]string{
		"no currency": `{"result":{"ps":{"acc":[],"pos":[{"i":"ACME.US","q":"1","mkt_price":"1","market_value":"1"}]}}}`,
		"no ticker":   `{"result":{"ps":{"acc":[],"pos":[{"q":"1","mkt_price":"1","market_value":"1","curr":"USD"}]}}}`,
		"cash":        `{"result":{"ps":{"acc":[{"s":5}],"pos":[]}}}`,
	} {
		if _, err := (freedom24{}).Normalise(source.Stored{Endpoint: "positions", FetchedAt: fetched, Content: []byte(body)}, source.Env{}); err == nil {
			t.Errorf("%s: read", name)
		}
	}
}
