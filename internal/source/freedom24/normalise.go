package freedom24

import (
	"fmt"
	"regexp"
	"strings"
	"time"
	_ "time/tzdata" // the trading system's times are Moscow's

	"github.com/shopspring/decimal"

	"github.com/johnbuluba/stonksnitch/internal/model"
	"github.com/johnbuluba/stonksnitch/internal/source"
)

var moscow = mustZone("Europe/Moscow")

func mustZone(name string) *time.Location {
	l, err := time.LoadLocation(name)
	if err != nil {
		panic(err)
	}
	return l
}

// metaServerTime marks a trades document whose times were asked for in the
// trading system's own zone.
const metaServerTime = "server_time"

// skippedCodes are cash flows left out on purpose: the commission of a
// trade is already that trade's fee, and a hold and its release move no
// money.
var skippedCodes = map[string]bool{
	"commission_for_trades": true, "block": true, "unblock": true, "block_commission": true, "unblock_commission": true,
}

// cashType maps a cash flow's type code; ok is false when it is not known.
func cashType(code string, amount decimal.Decimal) (string, bool) {
	code = strings.TrimSuffix(code, "_reverted")
	switch code {
	case "card", "bank", "sepa", "sepa_instant", "sepa_direct_debit", "swift", "open_banking", "ideal", "blik", "sbp",
		"kassa", "digital_assets", "blockchain", "gift_certificate", "bonus", "interbank", "intercompany", "internal_holding":
		if amount.IsNegative() {
			return model.Withdrawal, true
		}
		return model.Deposit, true
	case "card_payout", "sbp_withdrawal", "crypto_withdrawal", "payments_to_customer":
		return model.Withdrawal, true
	case "dividend", "dividend_compensation", "stock_dividend", "stock_dividend_compensation", "coupon", "fund_payment":
		return model.Dividend, true
	case "tax", "tax_trade":
		return model.WHT, true
	case "percents":
		return model.Interest, true
	case "conversion", "currency_conversion", "card_conversion_settlement":
		return model.FX, true
	case "card_commission", "agent_fee_annual", "icc_commission", "refund", "commission_refund", "commission_rebates":
		return model.Fee, true
	case "merger", "split", "spin_off", "maturity", "partial_maturity", "rights_distribution", "corporate_action_compensation":
		return model.CorpAction, true
	}
	if strings.HasPrefix(code, "commission") {
		return model.Fee, true
	}
	return model.Other, false
}

// instrumentClass maps the trading system's instrument type and kind.
func instrumentClass(kind, sub string) string {
	switch kind {
	case "1":
		if sub == "7" {
			return model.ETF
		}
		return model.Stock
	case "2":
		return model.Bond
	case "3":
		return model.Future
	case "4":
		return model.Option
	case "6":
		return model.Currency
	}
	return model.OtherAsset
}

// instrumentOf reads Freedom24's "TICKER.MARKET" (ACME.US). The suffix EU
// means "a European venue" and names no country.
func instrumentOf(symbol, isin, name, class, currency string) model.InstrumentRef {
	if class != model.Stock && class != model.ETF && class != model.Bond {
		return model.InstrumentRef{} // options, currencies: not a holding to merge
	}
	ticker, market := symbol, ""
	if i := strings.LastIndex(symbol, "."); i > 0 {
		ticker, market = symbol[:i], strings.ToUpper(symbol[i+1:])
	}
	return model.InstrumentRef{Key: symbol, ISIN: isin, Ticker: model.Ticker(ticker), Market: market, Name: name, Kind: class, Currency: currency}
}

func amount(obj map[string]any, name, what string) (decimal.Decimal, error) {
	text := source.Text(obj[name])
	d, err := source.Need(text)
	if err != nil {
		return d, fmt.Errorf("%s: %s=%q is not a number", what, name, text)
	}
	return d, nil
}

func list(v any) []map[string]any {
	var out []map[string]any
	switch x := v.(type) {
	case []any:
		for _, item := range x {
			if m, ok := item.(map[string]any); ok {
				out = append(out, m)
			}
		}
	case map[string]any: // a single item arrives as an object
		out = append(out, x)
	}
	return out
}

func object(v any) map[string]any {
	m, _ := v.(map[string]any)
	return m
}

// Normalise reads one stored Freedom24 answer.
func (freedom24) Normalise(doc source.Stored, _ source.Env) (model.Records, error) {
	var body map[string]any
	if err := source.DecodeJSON(doc.Content, &body); err != nil {
		return model.Records{}, fmt.Errorf("the answer is not a JSON object: %w", err)
	}
	account := doc.Connection
	switch doc.Endpoint {
	case "positions":
		return positions(account, model.Day(doc.FetchedAt), body)
	case "trades":
		zone := time.UTC
		if doc.Meta[metaServerTime] != "" {
			zone = moscow
		}
		return trades(account, zone, body)
	case "cashflows":
		return cashFlows(account, body)
	case "broker_report":
		return report(account, body)
	}
	return model.Records{}, nil
}

func positions(account string, day time.Time, body map[string]any) (model.Records, error) {
	ps := object(object(body["result"])["ps"])
	if ps == nil {
		return model.Records{}, fmt.Errorf("the answer has no portfolio section")
	}
	recs := model.Records{Snapshots: []model.AccountDate{{Account: account, Date: day}}}
	for _, p := range list(ps["pos"]) {
		ticker := source.Text(p["i"])
		what := "position " + ticker
		if ticker == "" || source.Text(p["curr"]) == "" {
			// Left out, the day's snapshot would say it was sold.
			return recs, fmt.Errorf("a position names no instrument or currency")
		}
		quantity, err := amount(p, "q", what)
		if err != nil {
			return recs, err
		}
		price, err := amount(p, "mkt_price", what)
		if err != nil {
			return recs, err
		}
		value, err := amount(p, "market_value", what)
		if err != nil {
			return recs, err
		}
		pos := model.Position{
			Account: account, Date: day, Key: ticker, Symbol: ticker, ISIN: source.Text(p["issue_nb"]), Name: source.Text(p["name"]),
			AssetClass: instrumentClass(source.Text(p["t"]), source.Text(p["k"])), Quantity: quantity, Price: price,
			Currency: source.Text(p["curr"]), Equity: value, Exposure: value, Leverage: 1, Side: "long", Form: model.FormAsset,
		}
		pos.Instrument = instrumentOf(ticker, pos.ISIN, pos.Name, pos.AssetClass, pos.Currency)
		if quantity.IsNegative() {
			pos.Side = "short"
		}
		if text := source.Text(p["open_bal"]); text != "" {
			cost, err := amount(p, "open_bal", what)
			if err != nil {
				return recs, err
			}
			pos.Cost = decimal.NewNullDecimal(cost)
			pos.UnrealisedPnL = decimal.NewNullDecimal(value.Sub(cost))
		}
		recs.Positions = append(recs.Positions, pos)
	}
	for _, a := range list(ps["acc"]) {
		currency := source.Text(a["curr"])
		if currency == "" {
			return recs, fmt.Errorf("a balance names no currency")
		}
		cash, err := amount(a, "s", "cash "+currency)
		if err != nil {
			return recs, err
		}
		if cash.IsZero() {
			continue
		}
		recs.Cash = append(recs.Cash, model.Cash{Account: account, Date: day, Currency: currency, Bucket: model.BucketAvailable, Amount: cash})
	}
	if len(recs.Positions) == 0 && len(recs.Cash) == 0 {
		recs.Empty = append(recs.Empty, model.AccountDate{Account: account, Date: day})
	}
	return recs, nil
}

func trades(account string, zone *time.Location, body map[string]any) (model.Records, error) {
	var recs model.Records
	for _, t := range list(object(body["trades"])["trade"]) {
		id := source.Text(t["id"])
		what := "trade " + id
		// "2024-07-15T13:36:57.513", or with a space when the times are
		// asked for in the trading system's zone.
		text := strings.Replace(strings.SplitN(source.Text(t["date"]), ".", 2)[0], " ", "T", 1)
		when, err := time.ParseInLocation("2006-01-02T15:04:05", text, zone)
		if err != nil {
			return recs, fmt.Errorf("%s: date %q is not a time", what, source.Text(t["date"]))
		}
		quantity, err := amount(t, "q", what)
		if err != nil {
			return recs, err
		}
		price, err := amount(t, "p", what)
		if err != nil {
			return recs, err
		}
		sum, err := amount(t, "summ", what)
		if err != nil {
			return recs, err
		}
		class := instrumentClass(source.Text(t["instr_type_c"]), "")
		kind := model.Sell
		if source.Text(t["type"]) == "1" {
			kind, sum = model.Buy, sum.Neg() // buying spends the money
		}
		if class == model.Currency {
			kind = model.FX
		}
		x := model.Transaction{
			Account: account, ExternalID: "trade:" + id, Time: when.UTC(), Type: kind, BrokerType: source.Text(t["type"]),
			AssetClass: class, Symbol: source.Text(t["instr_nm"]), Quantity: decimal.NewNullDecimal(quantity),
			Price: decimal.NewNullDecimal(price), Currency: source.Text(t["curr_c"]), Amount: decimal.NewNullDecimal(sum),
		}
		x.Instrument = instrumentOf(x.Symbol, "", "", class, x.Currency)
		// The commission is text such as "not ready yet" until it is known.
		if fee, err := source.Dec(source.Text(t["commission"])); err == nil && source.Text(t["commission"]) != "" {
			x.Fee, x.FeeCurrency = decimal.NewNullDecimal(fee), source.Text(t["commission_currency"])
		}
		recs.Transactions = append(recs.Transactions, x)
	}
	return recs, nil
}

// tickerInComment finds "( ACME.US )" in a cash flow's comment.
var tickerInComment = regexp.MustCompile(`\(\s*([A-Z0-9+]+\.[A-Z]{2,4})\s*\)`)

func cashFlows(account string, body map[string]any) (model.Records, error) {
	var recs model.Records
	for _, c := range list(body["cashflow"]) {
		id, code := source.Text(c["id"]), source.Text(c["type_code"])
		if skippedCodes[strings.TrimSuffix(code, "_reverted")] {
			recs.Skip(code)
			continue
		}
		what := "cash flow " + id
		when, err := time.ParseInLocation("2006-01-02 15:04:05", source.Text(c["datetime"]), moscow)
		if err != nil {
			return recs, fmt.Errorf("%s: datetime %q is not a time", what, source.Text(c["datetime"]))
		}
		sum, err := amount(c, "sum", what)
		if err != nil {
			return recs, err
		}
		kind, known := cashType(code, sum)
		if !known {
			recs.Unknown++
		}
		comment := strings.Join(strings.Fields(source.Text(c["comment"])), " ")
		x := model.Transaction{
			Account: account, ExternalID: "cash:" + id, Time: when.UTC(), Type: kind, BrokerType: code, Name: comment,
			Currency: source.Text(c["currency"]), Amount: decimal.NewNullDecimal(sum),
		}
		if m := tickerInComment.FindStringSubmatch(comment); m != nil {
			x.Symbol = m[1]
			x.Instrument = instrumentOf(m[1], "", "", model.Stock, "")
		}
		recs.Transactions = append(recs.Transactions, x)
	}
	return recs, nil
}

// report takes the account's net assets at the end of the report's period.
func report(account string, body map[string]any) (model.Records, error) {
	r := object(body["report"])
	end := object(r["account_at_end"])
	text := source.Text(object(end["account"])["net_assets"])
	currency := source.Text(object(r["plainAccountInfoData"])["base_currency"])
	if text == "" || currency == "" {
		return model.Records{}, nil
	}
	total, err := source.Dec(text)
	if err != nil {
		return model.Records{}, fmt.Errorf("report: net_assets=%q is not a number", text)
	}
	when, err := time.Parse("2006-01-02 15:04:05", source.Text(end["date"]))
	if err != nil {
		return model.Records{}, fmt.Errorf("report: date %q is not a time", source.Text(end["date"]))
	}
	return model.Records{Totals: []model.Total{{
		Account: account, Date: model.Day(when), Currency: currency, Broker: decimal.NewNullDecimal(total), Source: model.FromReport,
	}}}, nil
}
