package trading212

import (
	"fmt"
	"strings"
	"time"

	"github.com/shopspring/decimal"

	"github.com/johnbuluba/stonksnitch/internal/model"
	"github.com/johnbuluba/stonksnitch/internal/source"
)

// Cash that is not free to use, beside model.BucketAvailable.
const (
	bucketPies     = "pies"     // inside pies, not yet invested
	bucketReserved = "reserved" // set aside for pending orders
)

// The published description of the API does not say what sign an amount
// carries, whether a fill's net value includes its fees, or whether
// totalValue includes cash. One live account (2026-12) showed: the net
// value is unsigned and includes the fees, a withdrawal is negative, fees
// are negative, totalValue includes cash, a cancelled order has no fill.
// One account is not a guarantee, so:
//   - what must be there is required (a renamed field stops the document
//     instead of being read as zero);
//   - the direction of money comes from the kind of row (a buy, a
//     withdrawal and a fee take money out), never from the sign sent;
//   - the account total is what was read, positions plus cash.

func typeClass(instrumentType string) string {
	switch instrumentType {
	case "STOCK":
		return model.Stock
	case "ETF":
		return model.ETF
	case "CRYPTOCURRENCY", "CRYPTO":
		return model.Crypto
	case "FOREX":
		return model.Currency
	case "FUTURES":
		return model.Future
	case "INDEX":
		return model.Index
	}
	return model.OtherAsset
}

// suffixMarket maps the lower-case letter Trading 212 puts after the
// ticker of a listing outside the US (VWRLl_EQ, SAPd_EQ) to its country.
// A letter that is not here is dropped and the market left unsaid.
var suffixMarket = map[byte]string{'l': "GB", 'd': "DE", 'p': "FR", 'a': "NL", 'm': "IT", 'e': "ES", 's': "CH"}

// plainTicker takes Trading 212's decoration off a ticker: AAPL_US_EQ is
// AAPL in the US, VWRLl_EQ is VWRL in London.
func plainTicker(ticker string) (plain, market string) {
	t := strings.TrimSuffix(ticker, "_EQ")
	switch {
	case t == ticker:
	case strings.HasSuffix(t, "_US"):
		t, market = strings.TrimSuffix(t, "_US"), "US"
	case len(t) > 1 && t[len(t)-1] >= 'a' && t[len(t)-1] <= 'z':
		t, market = t[:len(t)-1], suffixMarket[t[len(t)-1]]
	}
	return model.Ticker(strings.ReplaceAll(t, "_", " ")), market
}

// class is the asset class of a row: the instrument's kind, or OTHER when
// Trading 212 did not say.
func class(ref model.InstrumentRef) string {
	if ref.Kind == "" {
		return model.OtherAsset
	}
	return ref.Kind
}

func object(v any) map[string]any {
	m, _ := v.(map[string]any)
	return m
}

func text(obj map[string]any, name string) string { return source.Text(obj[name]) }

// need reads an amount that must be there.
func need(obj map[string]any, name, what string) (decimal.Decimal, error) {
	d, err := source.Need(text(obj, name))
	if err != nil {
		return d, fmt.Errorf("%s: %s %w", what, name, err)
	}
	return d, nil
}

// optional reads an amount that may be absent.
func optional(obj map[string]any, name, what string) (decimal.NullDecimal, error) {
	d, err := source.NullDec(text(obj, name))
	if err != nil {
		return d, fmt.Errorf("%s: %s: %w", what, name, err)
	}
	return d, nil
}

func when(obj map[string]any, name, what string) (time.Time, error) {
	t, err := parseTime(text(obj, name))
	if err != nil {
		return t, fmt.Errorf("%s: %s is not a time: %q", what, name, text(obj, name))
	}
	return t, nil
}

// instrumentOf describes an instrument from the object Trading 212 puts
// beside a position, an order or a dividend, and from its instrument list
// when that was read. Without the list the kind is left unsaid, so that
// another broker holding the same instrument can say it.
func instrumentOf(ins map[string]any, ticker string, env source.Env) model.InstrumentRef {
	if t := text(ins, "ticker"); t != "" {
		ticker = t
	}
	if ticker == "" {
		return model.InstrumentRef{}
	}
	plain, market := plainTicker(ticker)
	ref := model.InstrumentRef{
		Key: ticker, ISIN: text(ins, "isin"), Ticker: plain, Market: market, Name: text(ins, "name"), Currency: text(ins, "currency"),
	}
	if env.Instrument != nil {
		if known, ok := env.Instrument(ticker); ok {
			ref.Kind = typeClass(known.Type)
			if known.Symbol != "" {
				ref.Ticker = model.Ticker(known.Symbol)
			}
			if ref.Name == "" {
				ref.Name = known.Name
			}
		}
	}
	return ref
}

// Normalise reads one stored Trading 212 document.
func (trading212) Normalise(doc source.Stored, env source.Env) (model.Records, error) {
	var body any
	if err := source.DecodeJSON(doc.Content, &body); err != nil {
		return model.Records{}, fmt.Errorf("the answer is not JSON: %w", err)
	}
	account := doc.Connection
	switch doc.Endpoint {
	case "snapshot":
		return snapshot(account, model.Day(doc.FetchedAt), object(body), env)
	case "instruments":
		return instruments(body)
	case "orders", "dividends", "transactions":
		items, ok := object(body)["items"].([]any)
		if !ok {
			return model.Records{}, fmt.Errorf("the answer has no list of items")
		}
		var recs model.Records
		for _, raw := range items {
			item := object(raw)
			var err error
			switch doc.Endpoint {
			case "orders":
				err = order(account, item, env, &recs)
			case "dividends":
				err = dividend(account, item, env, &recs)
			default:
				err = transaction(account, item, &recs)
			}
			if err != nil {
				return recs, err
			}
		}
		return recs, nil
	}
	return model.Records{}, nil
}

func snapshot(account string, day time.Time, body map[string]any, env source.Env) (model.Records, error) {
	summary := object(body["summary"])
	positions, ok := body["positions"].([]any)
	if summary == nil || !ok {
		return model.Records{}, fmt.Errorf("the snapshot lacks the account summary or the positions")
	}
	currency := text(summary, "currency")
	cash := object(summary["cash"])
	if currency == "" || cash == nil {
		return model.Records{}, fmt.Errorf("the account summary has no currency or no cash")
	}
	recs := model.Records{Snapshots: []model.AccountDate{{Account: account, Date: day}}}
	total := decimal.Zero
	for _, raw := range positions {
		p := object(raw)
		ref := instrumentOf(object(p["instrument"]), "", env)
		if ref.Key == "" {
			return recs, fmt.Errorf("a position has no ticker")
		}
		what := "position " + ref.Key
		impact := object(p["walletImpact"])
		quantity, err := need(p, "quantity", what)
		if err != nil {
			return recs, err
		}
		// What the position is worth in the account's currency, as
		// Trading 212 converts it: a London listing quoted in pence
		// never has to be converted here.
		value, err := need(impact, "currentValue", what)
		if err != nil {
			return recs, err
		}
		valueCurrency := text(impact, "currency")
		if valueCurrency == "" {
			return recs, fmt.Errorf("%s: the value has no currency", what)
		}
		// The price goes with the value's currency. Trading 212 quotes
		// it in the instrument's.
		var price decimal.Decimal
		switch {
		case valueCurrency == ref.Currency && text(p, "currentPrice") != "":
			if price, err = need(p, "currentPrice", what); err != nil {
				return recs, err
			}
		case !quantity.IsZero():
			price = value.Div(quantity).Round(8)
		}
		pos := model.Position{
			Account: account, Date: day, Key: ref.Key, Symbol: ref.Ticker, ISIN: ref.ISIN, Name: ref.Name, AssetClass: class(ref),
			Quantity: quantity, Price: price, Currency: valueCurrency, Equity: value, Exposure: value,
			Leverage: 1, Side: "long", Form: model.FormAsset, Instrument: ref,
		}
		if pos.Cost, err = optional(impact, "totalCost", what); err != nil {
			return recs, err
		}
		if pos.UnrealisedPnL, err = optional(impact, "unrealizedProfitLoss", what); err != nil {
			return recs, err
		}
		recs.Positions = append(recs.Positions, pos)
		// A position valued in another currency than the account's cannot
		// be added to its total; the total is then left out below.
		if valueCurrency != currency {
			currency = ""
		}
		total = total.Add(value)
	}
	cashCurrency := text(summary, "currency")
	for _, b := range []struct{ field, bucket string }{
		{"availableToTrade", model.BucketAvailable}, {"inPies", bucketPies}, {"reservedForOrders", bucketReserved},
	} {
		amount, err := need(cash, b.field, "cash")
		if err != nil {
			return recs, err
		}
		total = total.Add(amount)
		if !amount.IsZero() {
			recs.Cash = append(recs.Cash, model.Cash{Account: account, Date: day, Currency: cashCurrency, Bucket: b.bucket, Amount: amount})
		}
	}
	if len(recs.Positions) == 0 && len(recs.Cash) == 0 {
		recs.Empty = append(recs.Empty, model.AccountDate{Account: account, Date: day})
	}
	if currency != "" {
		// totalValue is the whole account, cash included: a live account
		// showed it to be the investments' value plus the cash.
		broker, err := optional(summary, "totalValue", "account summary")
		if err != nil {
			return recs, err
		}
		recs.Totals = []model.Total{{
			Account: account, Date: day, Currency: currency, Broker: broker, Computed: decimal.NewNullDecimal(total), Source: model.FromSnapshot,
		}}
	}
	return recs, nil
}

func instruments(body any) (model.Records, error) {
	list, ok := body.([]any)
	if !ok {
		return model.Records{}, fmt.Errorf("the instrument list is not a list")
	}
	var recs model.Records
	for _, raw := range list {
		ins := object(raw)
		if ticker := text(ins, "ticker"); ticker != "" {
			recs.Instruments = append(recs.Instruments, model.Instrument{
				ExternalID: ticker, Symbol: text(ins, "shortName"), Name: text(ins, "name"), Type: text(ins, "type"),
			})
		}
	}
	return recs, nil
}

// order reads one item of the order history: an order and, when it was
// carried out, its fill.
func order(account string, item map[string]any, env source.Env, recs *model.Records) error {
	o, fill := object(item["order"]), object(item["fill"])
	if o == nil {
		return fmt.Errorf("an order history item has no order")
	}
	if fill == nil {
		recs.Skip("order without a fill")
		return nil
	}
	orderID, fillID := text(o, "id"), text(fill, "id")
	what := "order " + orderID
	if orderID == "" || fillID == "" {
		return fmt.Errorf("%s: the order or its fill has no id", what)
	}
	at, err := when(fill, "filledAt", what)
	if err != nil {
		return err
	}
	ref := instrumentOf(object(o["instrument"]), text(o, "ticker"), env)
	impact := object(fill["walletImpact"])
	x := model.Transaction{
		Account: account, ExternalID: "order:" + orderID + ":fill:" + fillID, Time: at, BrokerType: text(fill, "type"),
		AssetClass: class(ref), Symbol: ref.Ticker, ISIN: ref.ISIN, Name: ref.Name, Instrument: ref,
		Currency: text(impact, "currency"),
	}
	if x.Currency == "" {
		x.Currency = ref.Currency
	}
	if x.BrokerType != "TRADE" {
		// A split, a spin-off, a share dividend…: the quantity is kept as
		// sent. Its net value is not: a split arrives as a sale of the old
		// shares and a purchase of the new ones, each with a value, while
		// no money moves. The price is kept, as it carries the cost of the
		// shares from the old to the new.
		x.Type = model.CorpAction
		if x.Quantity, err = optional(fill, "quantity", what); err != nil {
			return err
		}
		if x.Price, err = optional(fill, "price", what); err != nil {
			return err
		}
		// The price is in the instrument's currency, as on every fill; no
		// money moves in the account's.
		if ref.Currency != "" {
			x.Currency = ref.Currency
		}
		recs.Transactions = append(recs.Transactions, x)
		return nil
	}
	quantity, err := need(fill, "quantity", what)
	if err != nil {
		return err
	}
	x.Quantity = decimal.NewNullDecimal(quantity.Abs())
	// The net value is what the trade moved in the account, sent without
	// a sign. It includes the fees, which are kept apart: the amount is the
	// trade's own value, as with the other brokers.
	net, err := need(impact, "netValue", what)
	if err != nil {
		return err
	}
	if x.Currency == "" {
		// Its amount means nothing without one.
		recs.Skip("trade without its currency")
		return nil
	}
	// The price is in the instrument's currency: it is kept only when
	// that is also the amount's.
	if x.Currency == ref.Currency {
		if x.Price, err = optional(fill, "price", what); err != nil {
			return err
		}
	}
	taxes, _ := impact["taxes"].([]any)
	fee := decimal.Zero
	for _, raw := range taxes {
		tax := object(raw)
		if text(tax, "currency") != x.Currency {
			recs.Skip("fee in another currency")
			continue
		}
		amount, err := need(tax, "quantity", what+" "+text(tax, "name"))
		if err != nil {
			return err
		}
		fee = fee.Add(amount.Abs())
		x.Fee, x.FeeCurrency = decimal.NewNullDecimal(fee), x.Currency
	}
	switch text(o, "side") {
	case "BUY":
		// Paid: the shares and, on top, the fees.
		x.Type, x.Amount = model.Buy, decimal.NewNullDecimal(net.Abs().Sub(fee).Neg())
	case "SELL":
		// Received: the shares less the fees.
		x.Type, x.Amount = model.Sell, decimal.NewNullDecimal(net.Abs().Add(fee))
	default:
		return fmt.Errorf("%s: neither a buy nor a sell: %q", what, text(o, "side"))
	}
	recs.Transactions = append(recs.Transactions, x)
	return nil
}

func dividend(account string, item map[string]any, env source.Env, recs *model.Records) error {
	reference := text(item, "reference")
	if reference == "" {
		// Nothing else tells two payments apart.
		recs.Skip("dividend without a reference")
		return nil
	}
	what := "dividend " + reference
	at, err := when(item, "paidOn", what)
	if err != nil {
		return err
	}
	amount, err := need(item, "amount", what)
	if err != nil {
		return err
	}
	currency := text(item, "currency")
	if currency == "" {
		return fmt.Errorf("%s: the amount has no currency", what)
	}
	ref := instrumentOf(object(item["instrument"]), text(item, "ticker"), env)
	x := model.Transaction{
		Account: account, ExternalID: "dividend:" + reference, Time: at, Type: model.Dividend, BrokerType: text(item, "type"),
		AssetClass: class(ref), Symbol: ref.Ticker, ISIN: ref.ISIN, Name: ref.Name, Instrument: ref,
		Currency: currency, Amount: decimal.NewNullDecimal(amount),
	}
	if x.Quantity, err = optional(item, "quantity", what); err != nil {
		return err
	}
	recs.Transactions = append(recs.Transactions, x)
	return nil
}

// transaction reads one movement of money into, out of or within the
// account.
func transaction(account string, item map[string]any, recs *model.Records) error {
	reference := text(item, "reference")
	if reference == "" {
		recs.Skip("transaction without a reference")
		return nil
	}
	what := "transaction " + reference
	at, err := when(item, "dateTime", what)
	if err != nil {
		return err
	}
	amount, err := need(item, "amount", what)
	if err != nil {
		return err
	}
	currency := text(item, "currency")
	if currency == "" {
		return fmt.Errorf("%s: the amount has no currency", what)
	}
	x := model.Transaction{Account: account, ExternalID: "transaction:" + reference, Time: at, BrokerType: text(item, "type"), Currency: currency}
	switch x.BrokerType {
	case "DEPOSIT":
		x.Type, amount = model.Deposit, amount.Abs()
	case "WITHDRAW":
		x.Type, amount = model.Withdrawal, amount.Abs().Neg()
	case "FEE":
		x.Type, amount = model.Fee, amount.Abs().Neg()
	case "TRANSFER":
		x.Type = model.Transfer
	case "INTEREST_ON_FREE_CASH", "LENDING_INTEREST":
		x.Type = model.Interest
	default:
		x.Type = model.Other
		recs.Unknown++
	}
	x.Amount = decimal.NewNullDecimal(amount)
	recs.Transactions = append(recs.Transactions, x)
	return nil
}
