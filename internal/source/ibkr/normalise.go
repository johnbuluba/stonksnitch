package ibkr

import (
	"encoding/xml"
	"fmt"
	"strings"
	"time"

	"github.com/shopspring/decimal"

	"github.com/johnbuluba/stonksnitch/internal/model"
	"github.com/johnbuluba/stonksnitch/internal/source"
)

// element is any XML element: its attributes and its children. Statements
// are read this way so that attributes IBKR adds do not matter.
type element struct {
	XMLName  xml.Name
	Attrs    []xml.Attr `xml:",any,attr"`
	Children []element  `xml:",any"`
}

func (e element) attr(name string) string {
	for _, a := range e.Attrs {
		if a.Name.Local == name {
			return a.Value
		}
	}
	return ""
}

// section returns the children of the named child element, and whether the
// statement has that section at all.
func (e element) section(name string) ([]element, bool) {
	for _, c := range e.Children {
		if c.XMLName.Local == name {
			return c.Children, true
		}
	}
	return nil, false
}

// num parses an attribute as an amount, naming the row in the error.
func num(e element, name string) (decimal.Decimal, error) {
	d, err := source.Need(e.attr(name))
	if err != nil {
		return d, fmt.Errorf("%s %s: %s=%q is not a number", e.XMLName.Local, e.attr("symbol"), name, e.attr(name))
	}
	return d, nil
}

func nullNum(e element, name string) (decimal.NullDecimal, error) {
	if e.attr(name) == "" {
		return decimal.NullDecimal{}, nil
	}
	d, err := num(e, name)
	return decimal.NewNullDecimal(d), err
}

// flexDay parses yyyymmdd.
func flexDay(text string) (time.Time, error) {
	t, err := time.Parse(flexDate, text)
	if err == nil && t.Year() < 1990 {
		return time.Time{}, fmt.Errorf("the day %q is before there were statements", text)
	}
	return t, err
}

// flexTime parses "yyyymmdd;hhmmss" or "yyyymmdd", which are New York time.
func flexTime(text string) (time.Time, error) {
	layout := flexDate
	if strings.Contains(text, ";") {
		layout = flexDate + ";150405"
	}
	t, err := time.ParseInLocation(layout, text, newYork)
	return t.UTC(), err
}

func assetClass(category, sub string) string {
	switch category {
	case "STK":
		if sub == "ETF" {
			return model.ETF
		}
		return model.Stock
	case "FUND":
		return model.ETF
	case "OPT", "FOP", "WAR", "IOPT":
		return model.Option
	case "FUT":
		return model.Future
	case "BOND", "BILL":
		return model.Bond
	case "CASH":
		return model.Currency
	case "CFD":
		return model.CFD
	case "CRYPTO":
		return model.Crypto
	case "CMDTY":
		return model.Commodity
	}
	return model.OtherAsset
}

// listingMarket maps IBKR's listing exchange to the country of the listing.
func listingMarket(exchange string) string {
	switch exchange {
	case "NASDAQ", "NYSE", "ARCA", "AMEX", "BATS", "IEX", "PINK", "CBOE":
		return "US"
	case "IBIS", "IBIS2", "FWB", "FWB2", "GETTEX", "GETTEX2", "TGATE", "SWB", "SWB2":
		return "DE"
	case "LSE", "LSEETF", "LSEIOB1":
		return "GB"
	case "SBF":
		return "FR"
	case "AEB":
		return "NL"
	case "BVME", "BVME.ETF":
		return "IT"
	case "BM":
		return "ES"
	case "EBS":
		return "CH"
	case "SEHK":
		return "HK"
	case "TSEJ":
		return "JP"
	case "TSE", "VENTURE":
		return "CA"
	case "ASX":
		return "AU"
	}
	return ""
}

// instrumentOf describes what a row is about.
func instrumentOf(e element) model.InstrumentRef {
	if e.attr("symbol") == "" && e.attr("isin") == "" {
		return model.InstrumentRef{}
	}
	class := assetClass(e.attr("assetCategory"), e.attr("subCategory"))
	if class == model.Currency {
		return model.InstrumentRef{} // a currency pair is not an instrument held
	}
	return model.InstrumentRef{Key: e.attr("conid"), ISIN: e.attr("isin"), Ticker: model.Ticker(e.attr("symbol")), Market: listingMarket(e.attr("listingExchange")),
		Name: e.attr("description"), Kind: class, Currency: e.attr("currency")}
}

// cashType maps the type of a cash transaction; ok is false when the type
// is not known.
func cashType(kind string, amount decimal.Decimal) (string, bool) {
	switch kind {
	case "Dividends", "Payment In Lieu Of Dividends":
		return model.Dividend, true
	case "Withholding Tax":
		return model.WHT, true
	case "Broker Interest Received", "Broker Interest Paid", "Bond Interest Received", "Bond Interest Paid":
		return model.Interest, true
	case "Deposits/Withdrawals", "Deposits & Withdrawals":
		if amount.IsNegative() {
			return model.Withdrawal, true
		}
		return model.Deposit, true
	case "Other Fees", "Broker Fees", "Advisor Fees", "Commission Adjustments":
		return model.Fee, true
	}
	return model.Other, false
}

// Normalise reads one Flex statement document.
func (ibkr) Normalise(doc source.Stored, _ source.Env) (model.Records, error) {
	var root element
	if err := xml.Unmarshal(doc.Content, &root); err != nil {
		return model.Records{}, fmt.Errorf("the statement is not XML: %w", err)
	}
	var recs model.Records
	statements, _ := root.section("FlexStatements")
	for _, st := range statements {
		if st.XMLName.Local != "FlexStatement" {
			continue
		}
		if err := statement(st, &recs); err != nil {
			return model.Records{}, err
		}
	}
	return recs, nil
}

func statement(st element, recs *model.Records) error {
	account := st.attr("accountId")
	if account == "" {
		// Its rows would belong to no account.
		return fmt.Errorf("the statement names no account")
	}
	positions, hasPositions := st.section("OpenPositions")
	cashRows, hasCash := st.section("CashReport")

	// The positions carry the day they are valued on; a statement without
	// positions is as of its last day.
	day, err := flexDay(st.attr("toDate"))
	if len(positions) > 0 && positions[0].attr("reportDate") != "" {
		day, err = flexDay(positions[0].attr("reportDate"))
	}
	if err != nil && (hasPositions || hasCash) {
		return fmt.Errorf("the statement has no usable date")
	}

	computed, haveBase := decimal.Zero, false
	holdings := 0
	for _, p := range positions {
		if lod := p.attr("levelOfDetail"); lod != "" && lod != "SUMMARY" {
			continue // lots repeat what the summary row says
		}
		value, err := num(p, "positionValue")
		if err != nil {
			return err
		}
		quantity, err := num(p, "position")
		if err != nil {
			return err
		}
		price, err := num(p, "markPrice")
		if err != nil {
			return err
		}
		rate, err := num(p, "fxRateToBase")
		if err != nil {
			return err
		}
		cost, err := nullNum(p, "costBasisMoney")
		if err != nil {
			return err
		}
		pnl, err := nullNum(p, "fifoPnlUnrealized")
		if err != nil {
			return err
		}
		key := p.attr("conid")
		if key == "" {
			key = p.attr("symbol")
		}
		form := model.FormAsset
		if assetClass(p.attr("assetCategory"), p.attr("subCategory")) == model.CFD {
			form = model.FormContract
		}
		recs.Positions = append(recs.Positions, model.Position{
			Account: account, Date: day, Key: key, Symbol: p.attr("symbol"), ISIN: p.attr("isin"), Name: p.attr("description"),
			AssetClass: assetClass(p.attr("assetCategory"), p.attr("subCategory")), Quantity: quantity, Price: price,
			Currency: p.attr("currency"), Equity: value, Exposure: value, Cost: cost, UnrealisedPnL: pnl,
			Leverage: 1, Side: strings.ToLower(p.attr("side")), Instrument: instrumentOf(p), Form: form,
		})
		computed = computed.Add(value.Mul(rate))
		holdings++
	}
	for _, c := range cashRows {
		amount, err := num(c, "endingCash")
		if err != nil {
			return err
		}
		if c.attr("currency") == "BASE_SUMMARY" {
			computed, haveBase = computed.Add(amount), true
			continue
		}
		if amount.IsZero() {
			continue
		}
		recs.Cash = append(recs.Cash, model.Cash{Account: account, Date: day, Currency: c.attr("currency"), Bucket: model.BucketAvailable, Amount: amount})
		holdings++
	}
	if hasPositions || hasCash {
		recs.Snapshots = append(recs.Snapshots, model.AccountDate{Account: account, Date: day})
		if holdings == 0 {
			recs.Empty = append(recs.Empty, model.AccountDate{Account: account, Date: day})
		}
	}

	// IBKR's own value of the account, per day, in its base currency.
	equity, _ := st.section("EquitySummaryInBase")
	for _, e := range equity {
		when, err := flexDay(e.attr("reportDate"))
		if err != nil {
			return fmt.Errorf("equity summary has a bad reportDate %q", e.attr("reportDate"))
		}
		total, err := num(e, "total")
		if err != nil {
			return err
		}
		t := model.Total{Account: account, Date: when, Currency: e.attr("currency"), Broker: decimal.NewNullDecimal(total), Source: model.FromHistory}
		if (hasPositions || hasCash) && when.Equal(day) {
			t.Source = model.FromSnapshot
			if haveBase {
				t.Computed = decimal.NewNullDecimal(computed)
			}
		}
		recs.Totals = append(recs.Totals, t)
	}

	trades, _ := st.section("Trades")
	for _, tr := range trades {
		if tr.XMLName.Local != "Trade" || (tr.attr("levelOfDetail") != "" && tr.attr("levelOfDetail") != "EXECUTION") {
			continue
		}
		if err := trade(account, tr, recs); err != nil {
			return err
		}
	}
	// A row that cannot be dated is kept on the statement's last day as
	// OTHER: one odd row must not cost the day's positions and totals.
	fallback, _ := flexDay(st.attr("toDate"))
	cash, _ := st.section("CashTransactions")
	for _, c := range cash {
		if lod := c.attr("levelOfDetail"); lod != "" && lod != "DETAIL" {
			continue // summary rows repeat the detail rows
		}
		if err := cashTransaction(account, c, fallback, recs); err != nil {
			return err
		}
	}
	// In a fixed order: the same statement gives the same rows.
	for _, s := range []struct{ name, kind string }{{"CorporateActions", model.CorpAction}, {"Transfers", model.Transfer}} {
		rows, _ := st.section(s.name)
		for _, r := range rows {
			if err := otherMovement(account, s.kind, r, fallback, recs); err != nil {
				return err
			}
		}
	}
	return nil
}

func trade(account string, tr element, recs *model.Records) error {
	when, err := flexTime(tr.attr("dateTime"))
	if err != nil {
		return fmt.Errorf("trade %s has a bad dateTime %q", tr.attr("tradeID"), tr.attr("dateTime"))
	}
	quantity, err := nullNum(tr, "quantity")
	if err != nil {
		return err
	}
	price, err := nullNum(tr, "tradePrice")
	if err != nil {
		return err
	}
	proceeds, err := nullNum(tr, "proceeds")
	if err != nil {
		return err
	}
	commission, err := nullNum(tr, "ibCommission")
	if err != nil {
		return err
	}
	if commission.Valid {
		commission.Decimal = commission.Decimal.Neg() // IBKR writes a cost as a negative number
	}
	class := assetClass(tr.attr("assetCategory"), tr.attr("subCategory"))
	kind := model.Sell
	if strings.HasPrefix(tr.attr("buySell"), "BUY") {
		kind = model.Buy
	}
	if class == model.Currency {
		kind = model.FX
	}
	id := tr.attr("transactionID")
	if id == "" {
		id = "trade:" + tr.attr("tradeID")
	}
	recs.Transactions = append(recs.Transactions, model.Transaction{
		Account: account, ExternalID: id, Time: when, Type: kind, BrokerType: tr.attr("buySell"), AssetClass: class,
		Symbol: tr.attr("symbol"), ISIN: tr.attr("isin"), Name: tr.attr("description"), Quantity: quantity, Price: price,
		Currency: tr.attr("currency"), Amount: proceeds, Fee: commission, FeeCurrency: tr.attr("ibCommissionCurrency"),
		Instrument: instrumentOf(tr),
	})
	return nil
}

func cashTransaction(account string, c element, fallback time.Time, recs *model.Records) error {
	amount, err := num(c, "amount")
	if err != nil {
		return err
	}
	kind, known := cashType(c.attr("type"), amount)
	when, err := flexTime(c.attr("dateTime"))
	if err != nil {
		when, kind, known = fallback, model.Other, false
	}
	if !known {
		recs.Unknown++
	}
	id := c.attr("transactionID")
	if id == "" {
		id = "cash:" + c.attr("dateTime") + ":" + c.attr("type") + ":" + c.attr("symbol") + ":" + c.attr("amount")
	}
	recs.Transactions = append(recs.Transactions, model.Transaction{
		Account: account, ExternalID: id, Time: when, Type: kind, BrokerType: c.attr("type"), AssetClass: assetClass(c.attr("assetCategory"), c.attr("subCategory")),
		Symbol: c.attr("symbol"), ISIN: c.attr("isin"), Name: c.attr("description"), Currency: c.attr("currency"),
		Amount: decimal.NewNullDecimal(amount), Instrument: instrumentOf(c),
	})
	return nil
}

// otherMovement records a corporate action or a transfer.
func otherMovement(account, kind string, r element, fallback time.Time, recs *model.Records) error {
	stamp := r.attr("dateTime")
	if stamp == "" {
		stamp = r.attr("date")
	}
	if stamp == "" {
		stamp = r.attr("reportDate")
	}
	when, err := flexTime(stamp)
	if err != nil {
		when, kind = fallback, model.Other
		recs.Unknown++
	}
	quantity, err := nullNum(r, "quantity")
	if err != nil {
		return err
	}
	amount, err := nullNum(r, "proceeds")
	if err != nil {
		return err
	}
	if !amount.Valid {
		if amount, err = nullNum(r, "cashTransfer"); err != nil {
			return err
		}
	}
	// Shares moved in or out are worth what they were moved at: money
	// brought into the account or taken out of it, like a deposit.
	if kind == model.Transfer && (!amount.Valid || amount.Decimal.IsZero()) {
		worth, err := nullNum(r, "positionAmount")
		if err != nil {
			return err
		}
		if worth.Valid && !worth.Decimal.IsZero() {
			worth.Decimal = worth.Decimal.Abs()
			if strings.EqualFold(r.attr("direction"), "OUT") {
				worth.Decimal = worth.Decimal.Neg()
			}
			amount = worth
		}
	}
	id := r.attr("transactionID")
	if id == "" {
		id = strings.ToLower(r.XMLName.Local) + ":" + stamp + ":" + r.attr("symbol") + ":" + r.attr("quantity")
	}
	recs.Transactions = append(recs.Transactions, model.Transaction{
		Account: account, ExternalID: id, Time: when, Type: kind, BrokerType: r.attr("type"),
		AssetClass: assetClass(r.attr("assetCategory"), r.attr("subCategory")), Symbol: r.attr("symbol"), ISIN: r.attr("isin"),
		Name: r.attr("description"), Quantity: quantity, Currency: r.attr("currency"), Amount: amount,
		Instrument: instrumentOf(r),
	})
	return nil
}
