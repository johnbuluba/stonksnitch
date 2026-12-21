package etoro

import (
	"fmt"
	"strings"
	"time"

	"github.com/shopspring/decimal"

	"github.com/johnbuluba/stonksnitch/internal/model"
	"github.com/johnbuluba/stonksnitch/internal/source"
)

const (
	// accountTrading is the investment account; accountCash is the
	// separate eToro Money balance.
	accountTrading = "trading"
	accountCash    = "cash"
	// accountCurrency is what eToro values the trading account in.
	accountCurrency = "USD"
	// settlementCFD marks a position that is a contract, not the asset.
	settlementCFD = "0"
)

func typeClass(instrumentType string) string {
	switch instrumentType {
	case "Stocks":
		return model.Stock
	case "ETF":
		return model.ETF
	case "Crypto":
		return model.Crypto
	case "Forex":
		return model.Currency
	case "Commodity":
		return model.Commodity
	case "Indices":
		return model.Index
	case "Bonds":
		return model.Bond
	case "Options":
		return model.Option
	}
	return model.OtherAsset
}

// suffixMarket maps the exchange suffix of an eToro symbol (VOD.L, BMW.DE)
// to the country of the listing. A suffix that is not here is part of the
// ticker (BRK.B).
var suffixMarket = map[string]string{
	"L": "GB", "DE": "DE", "PA": "FR", "MI": "IT", "MC": "ES", "AS": "NL", "BR": "BE", "LS": "PT", "HE": "FI", "ST": "SE",
	"CO": "DK", "OL": "NO", "ZU": "CH", "SW": "CH", "HK": "HK", "AE": "AE", "DH": "AE", "AX": "AU", "ASX": "AU", "T": "JP",
	"TO": "CA", "IR": "IE", "VI": "AT", "SR": "SA", "EXT": "US", "RTH": "US", "US": "US", "NV": "NL",
}

// assetCurrency names the currencies eToro gives by number in its answers.
var assetCurrency = map[string]string{"1": "USD", "2": "EUR", "32": "HKD", "545": "AED", "666": "GBX"}

// homeCurrency is the currency listings of a market are quoted in.
var homeCurrency = map[string]string{
	"GB": "GBP", "DE": "EUR", "FR": "EUR", "IT": "EUR", "ES": "EUR", "NL": "EUR", "BE": "EUR", "PT": "EUR", "FI": "EUR",
	"IE": "EUR", "AT": "EUR", "SE": "SEK", "DK": "DKK", "NO": "NOK", "CH": "CHF", "HK": "HKD", "AE": "AED", "AU": "AUD",
	"JP": "JPY", "CA": "CAD", "SA": "SAR",
}

// priceCurrency is what eToro quotes a price in: the currency it names, or
// else the one the price's rate to dollars fits. A rate of 1 is a dollar
// line, as London has for some funds; London prices under a tenth of a
// dollar a unit are pence. Empty when neither says.
func priceCurrency(id string, rate decimal.Decimal, market string) string {
	if c, ok := assetCurrency[id]; ok {
		return c
	}
	if market == "US" || market == model.MarketCrypto {
		return accountCurrency
	}
	if !rate.IsPositive() {
		return ""
	}
	if rate.Sub(decimal.NewFromInt(1)).Abs().LessThan(decimal.RequireFromString("0.003")) {
		return accountCurrency
	}
	switch home, ok := homeCurrency[market]; {
	case market == "GB" && rate.LessThan(decimal.RequireFromString("0.1")):
		return "GBX"
	case ok:
		return home
	}
	return ""
}

// instrumentOf describes an eToro instrument. eToro gives no ISIN; a symbol
// without an exchange suffix is a US listing.
func instrumentOf(ins model.Instrument) model.InstrumentRef {
	class := typeClass(ins.Type)
	if strings.HasPrefix(ins.Symbol, "#") {
		return model.InstrumentRef{} // not described yet
	}
	ticker, market := ins.Symbol, ""
	switch class {
	case model.Stock, model.ETF:
		market = "US"
		if i := strings.LastIndex(ins.Symbol, "."); i > 0 {
			if m, ok := suffixMarket[strings.ToUpper(ins.Symbol[i+1:])]; ok {
				ticker, market = ins.Symbol[:i], m
			}
		}
	case model.Crypto:
		market = model.MarketCrypto
	}
	return model.InstrumentRef{Key: ins.ExternalID, Ticker: model.Ticker(ticker), Market: market, Name: ins.Name, Kind: class}
}

func get(obj map[string]any, name string) string { return source.Text(source.Lookup(obj, name)) }

func amount(obj map[string]any, name, what string) (decimal.Decimal, error) {
	text := get(obj, name)
	d, err := source.Need(text)
	if err != nil {
		return d, fmt.Errorf("%s: %s=%q is not a number", what, name, text)
	}
	return d, nil
}

func objects(v any) []map[string]any {
	items, _ := v.([]any)
	out := make([]map[string]any, 0, len(items))
	for _, item := range items {
		if m, ok := item.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}

// flag reads a boolean that must be there: a missing isBuy read as false
// would turn a long position into a short one.
func flag(obj map[string]any, name, what string) (bool, error) {
	b, ok := source.Lookup(obj, name).(bool)
	if !ok {
		return false, fmt.Errorf("%s: %s is missing", what, name)
	}
	return b, nil
}

// instrument describes an instrument id; an id the broker has not
// described yet shows as "#<id>" until it has.
func instrument(env source.Env, id string) model.Instrument {
	if env.Instrument != nil {
		if ins, ok := env.Instrument(id); ok {
			return ins
		}
	}
	return model.Instrument{ExternalID: id, Symbol: "#" + id}
}

func stamp(text string) (time.Time, error) {
	t, err := time.Parse(time.RFC3339Nano, text)
	return t.UTC(), err
}

// Normalise reads one stored eToro answer.
func (etoro) Normalise(doc source.Stored, env source.Env) (model.Records, error) {
	if doc.Endpoint == endpointStatement {
		return statement(doc.Content, env) // a workbook, not JSON
	}
	var body any
	if err := source.DecodeJSON(doc.Content, &body); err != nil {
		return model.Records{}, fmt.Errorf("the answer is not JSON: %w", err)
	}
	obj, _ := body.(map[string]any)
	day := model.Day(doc.FetchedAt)
	switch doc.Endpoint {
	case "portfolio":
		return portfolio(day, obj, env)
	case "balances":
		return balances(day, obj)
	case "trade_history":
		return tradeHistory(body, env)
	case "balance_history":
		return balanceHistory(obj)
	case "instruments":
		var recs model.Records
		for _, i := range objects(obj["results"]) {
			recs.Instruments = append(recs.Instruments, model.Instrument{
				ExternalID: get(i, "instrumentId"), Symbol: get(i, "symbol"), Name: get(i, "displayName"), Type: get(i, "type"),
			})
		}
		return recs, nil
	}
	return model.Records{}, nil
}

// position reads one open position and the purchase that opened it.
func position(day time.Time, p map[string]any, copiedFrom string, env source.Env, recs *model.Records) (decimal.Decimal, error) {
	id := get(p, "positionID")
	what := "position " + id
	invested, err := amount(p, "amount", what)
	if err != nil {
		return decimal.Zero, err
	}
	units, err := amount(p, "units", what)
	if err != nil {
		return decimal.Zero, err
	}
	openRate, err := amount(p, "openRate", what)
	if err != nil {
		return decimal.Zero, err
	}
	pnlObj, _ := source.Lookup(p, "unrealizedPnL").(map[string]any)
	pnl, err := amount(pnlObj, "pnL", what)
	if err != nil {
		return decimal.Zero, err
	}
	price, err := amount(pnlObj, "closeRate", what)
	if err != nil {
		return decimal.Zero, err
	}
	// What the position adds to the account is the money put in plus the
	// result so far; its size in the market is the exposure, which is
	// larger with leverage.
	equity := invested.Add(pnl)
	exposure := equity
	if get(pnlObj, "exposureInAccountCurrency") != "" {
		if exposure, err = amount(pnlObj, "exposureInAccountCurrency", what); err != nil {
			return decimal.Zero, err
		}
	}
	ins := instrument(env, get(p, "instrumentID"))
	class, form := typeClass(ins.Type), model.FormAsset
	if get(p, "settlementTypeID") == settlementCFD {
		class, form = model.CFD, model.FormContract
	}
	ref := instrumentOf(ins)
	rate, _ := source.Dec(get(pnlObj, "closeConversionRate"))
	quoted := priceCurrency(get(pnlObj, "assetCurrencyId"), rate, ref.Market)
	leverage := 1
	// A whole number; anything less than 1 is no leverage.
	if l, err := source.Dec(get(p, "leverage")); err == nil && l.GreaterThan(decimal.NewFromInt(1)) {
		leverage = int(l.IntPart())
	}
	long, err := flag(p, "isBuy", what)
	if err != nil {
		return decimal.Zero, err
	}
	side, opened := "long", model.Buy
	if !long {
		side, opened = "short", model.Sell
	}
	recs.Positions = append(recs.Positions, model.Position{
		Account: accountTrading, Date: day, Key: id, Symbol: ins.Symbol, Name: ins.Name, AssetClass: class,
		Quantity: units, Price: price, Currency: accountCurrency, PriceCurrency: quoted, Equity: equity, Exposure: exposure,
		Cost: decimal.NewNullDecimal(invested), UnrealisedPnL: decimal.NewNullDecimal(pnl),
		Leverage: leverage, Side: side, CopiedFrom: copiedFrom, Instrument: ref, Form: form,
	})
	if when, err := stamp(get(p, "openDateTime")); err == nil {
		recs.Transactions = append(recs.Transactions, model.Transaction{
			Account: accountTrading, ExternalID: id + ":open", Time: when, Type: opened, BrokerType: "open", AssetClass: class,
			Symbol: ins.Symbol, Name: ins.Name, Quantity: decimal.NewNullDecimal(units), Price: decimal.NewNullDecimal(openRate),
			Currency: accountCurrency, PriceCurrency: quoted, Amount: decimal.NewNullDecimal(invested.Neg()), Copied: copiedFrom != "", Instrument: ref,
		})
	}
	return equity, nil
}

func portfolio(day time.Time, body map[string]any, env source.Env) (model.Records, error) {
	cp, _ := body["clientPortfolio"].(map[string]any)
	if cp == nil {
		return model.Records{}, fmt.Errorf("the answer has no clientPortfolio")
	}
	recs := model.Records{Snapshots: []model.AccountDate{{Account: accountTrading, Date: day}}}
	total := decimal.Zero
	for _, p := range objects(cp["positions"]) {
		equity, err := position(day, p, "", env, &recs)
		if err != nil {
			return recs, err
		}
		total = total.Add(equity)
	}
	credit, err := amount(cp, "credit", "portfolio")
	if err != nil {
		return recs, err
	}
	if !credit.IsZero() {
		recs.Cash = append(recs.Cash, model.Cash{Account: accountTrading, Date: day, Currency: accountCurrency, Bucket: model.BucketAvailable, Amount: credit})
	}
	total = total.Add(credit)
	for _, m := range objects(cp["mirrors"]) {
		trader := get(m, "parentUsername")
		if trader == "" {
			trader = "copy " + get(m, "mirrorID")
		}
		for _, p := range objects(m["positions"]) {
			equity, err := position(day, p, trader, env, &recs)
			if err != nil {
				return recs, err
			}
			total = total.Add(equity)
		}
		// Money given to the copy that it has not invested.
		idle, err := amount(m, "availableAmount", "copy of "+trader)
		if err != nil {
			return recs, err
		}
		if !idle.IsZero() {
			recs.Cash = append(recs.Cash, model.Cash{Account: accountTrading, Date: day, Currency: accountCurrency, Bucket: "copy:" + trader, CopiedFrom: trader, Amount: idle})
		}
		total = total.Add(idle)
	}
	if len(recs.Positions) == 0 && len(recs.Cash) == 0 {
		recs.Empty = append(recs.Empty, model.AccountDate{Account: accountTrading, Date: day})
	}
	recs.Totals = []model.Total{{Account: accountTrading, Date: day, Currency: accountCurrency, Computed: decimal.NewNullDecimal(total), Source: model.FromSnapshot}}
	return recs, nil
}

func accountName(accountType string) string {
	if strings.EqualFold(accountType, "Trading") {
		return accountTrading
	}
	return strings.ToLower(accountType)
}

// skipNoAccount counts the balances that name no account or currency:
// they would be money of no account.
const skipNoAccount = "balance without its account or currency"

// balances gives eToro's own figure for each account.
func balances(day time.Time, body map[string]any) (model.Records, error) {
	var recs model.Records
	for _, b := range objects(body["balances"]) {
		account, currency := accountName(get(b, "accountType")), get(b, "currency")
		if account == "" || currency == "" {
			recs.Skip(skipNoAccount)
			continue
		}
		balance, err := amount(b, "balance", "balance of "+account)
		if err != nil {
			return recs, err
		}
		total := model.Total{Account: account, Date: day, Currency: currency, Broker: decimal.NewNullDecimal(balance), Source: model.FromSnapshot}
		if account != accountTrading {
			// A plain money account: the balance is all there is to it.
			recs.Snapshots = append(recs.Snapshots, model.AccountDate{Account: account, Date: day})
			if !balance.IsZero() {
				recs.Cash = append(recs.Cash, model.Cash{Account: account, Date: day, Currency: currency, Bucket: model.BucketAvailable, Amount: balance})
			}
			total.Computed = decimal.NewNullDecimal(balance)
		}
		recs.Totals = append(recs.Totals, total)
	}
	return recs, nil
}

// tradeHistory turns each closed position into the trade that opened it
// and the trade that closed it.
func tradeHistory(body any, env source.Env) (model.Records, error) {
	var recs model.Records
	for _, t := range objects(body) {
		id := get(t, "positionId")
		what := "closed position " + id
		units, err := amount(t, "units", what)
		if err != nil {
			return recs, err
		}
		openRate, err := amount(t, "openRate", what)
		if err != nil {
			return recs, err
		}
		closeRate, err := amount(t, "closeRate", what)
		if err != nil {
			return recs, err
		}
		invested, err := amount(t, "investment", what)
		if err != nil {
			return recs, err
		}
		profit, err := amount(t, "netProfit", what)
		if err != nil {
			return recs, err
		}

		opened, err := stamp(get(t, "openTimestamp"))
		if err != nil {
			return recs, fmt.Errorf("%s: openTimestamp %q is not a time", what, get(t, "openTimestamp"))
		}
		closed, err := stamp(get(t, "closeTimestamp"))
		if err != nil {
			return recs, fmt.Errorf("%s: closeTimestamp %q is not a time", what, get(t, "closeTimestamp"))
		}
		ins := instrument(env, get(t, "instrumentId"))
		class := typeClass(ins.Type)
		long, err := flag(t, "isBuy", what)
		if err != nil {
			return recs, err
		}
		// The history does not say whether a position was a contract;
		// leverage or a short can only have been one.
		if lev, _ := source.Dec(get(t, "leverage")); lev.GreaterThan(decimal.NewFromInt(1)) || !long {
			class = model.CFD
		}
		openType, closeType := model.Buy, model.Sell
		if !long {
			openType, closeType = model.Sell, model.Buy
		}
		copied := get(t, "parentPositionId") != "" && get(t, "parentPositionId") != "0"
		ref := instrumentOf(ins)
		// The history names no currency: what was put in, times the
		// leverage, is the opening size in dollars, which gives the rate.
		var rate decimal.Decimal
		if size := units.Mul(openRate); !size.IsZero() {
			lev, _ := source.Dec(get(t, "leverage"))
			if !lev.IsPositive() {
				lev = decimal.NewFromInt(1)
			}
			rate = invested.Mul(lev).Div(size).Abs()
		}
		base := model.Transaction{Account: accountTrading, AssetClass: class, Symbol: ins.Symbol, Name: ins.Name,
			Quantity: decimal.NewNullDecimal(units), Currency: accountCurrency, PriceCurrency: priceCurrency("", rate, ref.Market),
			Copied: copied, Instrument: ref}
		open, cls := base, base
		open.ExternalID, open.Time, open.Type, open.BrokerType = id+":open", opened, openType, "open"
		open.Price, open.Amount = decimal.NewNullDecimal(openRate), decimal.NewNullDecimal(invested.Neg())
		cls.ExternalID, cls.Time, cls.Type, cls.BrokerType = id+":close", closed, closeType, "close"
		cls.Price, cls.Amount = decimal.NewNullDecimal(closeRate), decimal.NewNullDecimal(invested.Add(profit))
		// "fees" is not a cost of this trade: it is what the position was
		// paid and charged overnight and in dividends while it was open,
		// money that moved on other days. The account statement has each.
		recs.Transactions = append(recs.Transactions, open, cls)
	}
	return recs, nil
}

// balanceHistory gives eToro's end-of-day value of each account.
func balanceHistory(body map[string]any) (model.Records, error) {
	var recs model.Records
	for _, s := range objects(body["snapshots"]) {
		when, err := time.Parse(time.DateOnly, get(s, "date"))
		if err != nil {
			return recs, fmt.Errorf("balance history: date %q is not a date", get(s, "date"))
		}
		for _, a := range objects(s["accountSnapshots"]) {
			if accountName(get(a, "accountType")) == "" || get(a, "currency") == "" {
				recs.Skip(skipNoAccount)
				continue
			}
			total, err := amount(a, "total", "balance history "+get(s, "date"))
			if err != nil {
				return recs, err
			}
			recs.Totals = append(recs.Totals, model.Total{
				Account: accountName(get(a, "accountType")), Date: when, Currency: get(a, "currency"),
				Broker: decimal.NewNullDecimal(total), Source: model.FromHistory,
			})
		}
	}
	return recs, nil
}
