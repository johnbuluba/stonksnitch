package etoro

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/shopspring/decimal"

	"github.com/johnbuluba/stonksnitch/internal/model"
	"github.com/johnbuluba/stonksnitch/internal/source"
	"github.com/johnbuluba/stonksnitch/internal/xlsx"
)

// The account statement is the workbook eToro lets the owner download
// (Portfolio, History, Account statement, XLSX). It has what the public
// API does not: deposits, withdrawals, dividends, fees, and every trade
// since the account was opened.

const (
	endpointStatement = "statement"

	sheetSummary  = "Account Summary"
	sheetActivity = "Account Activity"
	sheetClosed   = "Closed Positions"
	sheetHoldings = "Holdings"
	sheetPaid     = "Dividends"

	// statementTime is how the statement writes a moment, in UTC.
	statementTime = "02/01/2006 15:04:05"
)

// Import accepts an eToro account statement.
func (etoro) Import(filename string, content []byte) (source.RawDocument, error) {
	book, err := xlsx.Open(content)
	if err != nil {
		return source.RawDocument{}, source.Classify(source.ClassBadResponse, fmt.Errorf("not an eToro account statement: %w", err))
	}
	if !book.Has(sheetActivity) {
		return source.RawDocument{}, source.Classify(source.ClassBadResponse,
			fmt.Errorf("not an eToro account statement: the workbook has no sheet %q", sheetActivity))
	}
	// Read it as it will be read: a file that cannot be is refused now, not
	// stored and found unreadable later.
	if _, err := statement(content, source.Env{}); err != nil {
		return source.RawDocument{}, source.Classify(source.ClassBadResponse, fmt.Errorf("the account statement cannot be read: %w", err))
	}
	doc := source.RawDocument{
		Endpoint: endpointStatement, AccountID: accountTrading, Content: content,
		ContentType: "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet",
		Meta:        map[string]string{"filename": filename},
	}
	if book.Has(sheetSummary) {
		rows, err := book.Rows(sheetSummary)
		if err != nil {
			return source.RawDocument{}, source.Classify(source.ClassBadResponse, err)
		}
		for _, row := range rows {
			if len(row) < 2 {
				continue
			}
			when, err := time.Parse(statementTime, row[1])
			if err != nil {
				continue
			}
			day := model.Day(when)
			switch row[0] {
			case "Start Date":
				doc.PeriodStart = &day
			case "End Date":
				doc.PeriodEnd = &day
			}
		}
	}
	return doc, nil
}

// table is a sheet whose first row names its columns.
type table struct {
	name string
	cols map[string]int
	rows [][]string
}

// readTable reads a sheet and checks that it has the columns needed. A
// sheet that is not in the workbook is an empty table when optional.
func readTable(book *xlsx.Book, name string, optional bool, need ...string) (table, error) {
	t := table{name: name, cols: map[string]int{}}
	if !book.Has(name) {
		if optional {
			return t, nil
		}
		return t, fmt.Errorf("the statement has no sheet %q", name)
	}
	rows, err := book.Rows(name)
	if err != nil {
		return t, err
	}
	if len(rows) == 0 {
		return t, fmt.Errorf("sheet %q is empty", name)
	}
	for i, title := range rows[0] {
		t.cols[strings.TrimSpace(title)] = i
	}
	for _, col := range need {
		if _, ok := t.cols[col]; !ok {
			return t, fmt.Errorf("sheet %q has no column %q", name, col)
		}
	}
	t.rows = rows[1:]
	return t, nil
}

// get returns a cell by its column's name; "-" is how the statement
// writes "nothing".
func (t table) get(row []string, col string) string {
	i, ok := t.cols[col]
	if !ok || i >= len(row) {
		return ""
	}
	if v := strings.TrimSpace(row[i]); v != "-" {
		return v
	}
	return ""
}

// held is what the statement's other sheets say about a position.
type held struct {
	symbol, name, isin, kind string
	nameSymbol, detail       string // the symbol as the name ends with it, and as the activity says it
	currency                 string // what the instrument trades in
	short, sideKnown, copied bool
	contract                 bool // the statement calls it a CFD
	leverage                 decimal.Decimal
	openRate, closeRate      decimal.NullDecimal
	// What the sheet of closed positions says of the opening: the part of
	// a position that was closed under this id.
	closed          bool
	opened          time.Time
	invested, units decimal.Decimal
}

var symbolInName = regexp.MustCompile(`\(([^()]+)\)\s*$`)

// statementKind maps the statement's words for a kind of asset.
func statementKind(text string) string {
	switch strings.ToLower(text) {
	case "stocks":
		return "Stocks"
	case "etf":
		return "ETF"
	case "crypto", "crypto currencies":
		return "Crypto"
	case "indices":
		return "Indices"
	case "currencies":
		return "Forex"
	case "commodities":
		return "Commodity"
	}
	return "" // CFD: a contract, on something the statement does not name
}

func rate(text string) decimal.NullDecimal {
	if d, err := source.Dec(text); err == nil && text != "" && !d.IsZero() {
		return decimal.NewNullDecimal(d)
	}
	return decimal.NullDecimal{}
}

// positions gathers, by position id, what the sheets beside the activity
// say: the instrument's ISIN and name, the direction of the position and,
// of a closed one, its opening. The closed ones come back in the sheet's
// order.
func positions(book *xlsx.Book) (map[string]*held, []string, error) {
	out := map[string]*held{}
	var order []string
	at := func(id string) *held {
		h, ok := out[id]
		if !ok {
			h = &held{leverage: decimal.NewFromInt(1)}
			out[id] = h
		}
		return h
	}
	closed, err := readTable(book, sheetClosed, true, "Position ID")
	if err != nil {
		return nil, nil, err
	}
	for _, row := range closed.rows {
		id := closed.get(row, "Position ID")
		if id == "" {
			continue
		}
		h := at(id)
		h.name = closed.get(row, "Action")
		if m := symbolInName.FindStringSubmatch(h.name); m != nil {
			h.nameSymbol, h.name = m[1], strings.TrimSpace(strings.TrimSuffix(h.name, m[0]))
		}
		h.isin, h.kind = closed.get(row, "ISIN"), statementKind(closed.get(row, "Type"))
		h.contract = strings.EqualFold(closed.get(row, "Type"), "CFD")
		if side := closed.get(row, "Long / Short"); side != "" {
			h.short, h.sideKnown = strings.EqualFold(side, "short"), true
		}
		h.copied = closed.get(row, "Copied From") != ""
		if lev, err := source.Dec(closed.get(row, "Leverage")); err == nil && lev.IsPositive() {
			h.leverage = lev
		}
		h.openRate, h.closeRate = rate(closed.get(row, "Open Rate")), rate(closed.get(row, "Close Rate"))
		opened, errTime := time.Parse(statementTime, closed.get(row, "Open Date"))
		invested, errAmount := source.Need(closed.get(row, "Amount"))
		units, errUnits := source.Need(closed.get(row, "Units / Contracts"))
		if errTime == nil && errAmount == nil && errUnits == nil && h.sideKnown && !h.closed {
			h.closed, h.opened, h.invested, h.units = true, opened.UTC(), invested, units
			order = append(order, id)
		}
	}
	holdings, err := readTable(book, sheetHoldings, true, "Position ID")
	if err != nil {
		return nil, nil, err
	}
	for _, row := range holdings.rows {
		id := holdings.get(row, "Position ID")
		if id == "" {
			continue
		}
		h := at(id)
		if h.name == "" {
			h.name = holdings.get(row, "Asset")
		}
		if h.isin == "" {
			h.isin = holdings.get(row, "ISIN")
		}
		if h.kind == "" {
			h.kind = statementKind(holdings.get(row, "Type"))
		}
		if side := holdings.get(row, "Direction"); side != "" && !h.sideKnown {
			h.short, h.sideKnown = strings.EqualFold(side, "short"), true
		}
		if lev, err := source.Dec(strings.TrimPrefix(strings.ToUpper(holdings.get(row, "Leverage")), "X")); err == nil && lev.IsPositive() {
			h.leverage = lev
		}
		if !h.openRate.Valid {
			h.openRate = rate(holdings.get(row, "Open Rate"))
		}
	}
	paid, err := readTable(book, sheetPaid, true, "Position ID")
	if err != nil {
		return nil, nil, err
	}
	for _, row := range paid.rows {
		id := paid.get(row, "Position ID")
		if id == "" {
			continue
		}
		h := at(id)
		if h.name == "" {
			h.name = paid.get(row, "Instrument Name")
		}
		if h.isin == "" {
			h.isin = paid.get(row, "ISIN")
		}
		if h.kind == "" {
			h.kind = statementKind(paid.get(row, "Type"))
		}
	}
	return out, order, nil
}

// activity says what a type of row in the activity sheet is.
type activity struct {
	kind string // a model type, "open", "close", or "" for a row that moves no money
}

var activities = map[string]activity{
	"open position":          {"open"},
	"position closed":        {"close"},
	"dividend":               {model.Dividend},
	"deposit":                {model.Deposit},
	"withdraw request":       {model.Withdrawal},
	"withdraw fee":           {model.Fee},
	"interest payment":       {model.Interest},
	"overnight fee":          {model.Fee},
	"overnight refund":       {model.Fee},
	"weekend refund":         {model.Fee},
	"sdrt":                   {model.Fee},
	"index price adjustment": {model.Fee},
	"adjustment":             {model.Fee},
	"corp action: split":     {model.CorpAction},
	// What a trade costs since 2025: a row of its own beside the trade.
	"opening and closing spread": {model.Fee},

	// Told for information: the money is part of another row (the
	// deposit, the withdrawal, the trade) or none moved.
	// More money put into an open position: it is in what the sheet of
	// closed positions (and the API) gives as paid for the position.
	"edit stop loss": {""},

	"start copy":                {""},
	"stop copy":                 {""},
	"account balance to mirror": {""},
	"mirror balance to account": {""},
}

// taxQueue holds the tax the dividends sheet says was withheld, by
// position, day of payment and what arrived; rows that say the same are
// paired in order.
type taxQueue map[string][]decimal.Decimal

func taxKey(position, day string, arrived decimal.Decimal) string {
	return position + "|" + day + "|" + arrived.String()
}

// withheld reads the tax withheld on each dividend; a statement without
// that column withholds nothing.
func withheld(book *xlsx.Book) (taxQueue, error) {
	paid, err := readTable(book, sheetPaid, true, "Position ID")
	if err != nil {
		return nil, err
	}
	q := taxQueue{}
	for n, row := range paid.rows {
		text := paid.get(row, "Withholding Tax Amount (USD)")
		if text == "" {
			continue
		}
		tax, err := source.Dec(text)
		if err != nil {
			return nil, fmt.Errorf("dividends row %d: withholding tax: %w", n+2, err)
		}
		arrived, err := source.Dec(paid.get(row, "Net Dividend Received (USD)"))
		if err != nil || !tax.IsPositive() {
			continue
		}
		k := taxKey(paid.get(row, "Position ID"), paid.get(row, "Date of Payment"), arrived)
		q[k] = append(q[k], tax)
	}
	return q, nil
}

// take returns the tax withheld on the dividend the activity tells at
// that time, once.
func (q taxQueue) take(position, when string, arrived decimal.Decimal) (decimal.Decimal, bool) {
	day, _, _ := strings.Cut(when, " ")
	k := taxKey(position, day, arrived)
	if len(q[k]) == 0 {
		return decimal.Decimal{}, false
	}
	tax := q[k][0]
	q[k] = q[k][1:]
	return tax, true
}

// left returns the taxes no dividend of the activity took.
func (q taxQueue) left() []decimal.Decimal {
	var out []decimal.Decimal
	for _, taxes := range q {
		out = append(out, taxes...)
	}
	return out
}

// conversionFees are told beside the deposit, withdrawal or transfer whose
// currency was converted, at the same time, and move no money of the
// account: the deposit is what arrived after the fee, the withdrawal and
// the transfer what left before it. Each is the fee of that row.
var conversionFees = map[string]bool{"deposit conversion fee": true, "withdrawal conversion fee": true}

// conversionFee is a conversion fee waiting for the row it belongs to.
type conversionFee struct {
	label string
	fee   decimal.Decimal
}

// statement turns the activity sheet into transactions. Every one is
// supplementary: where the API reports the same trade, the API's row stays.
func statement(content []byte, env source.Env) (model.Records, error) {
	var recs model.Records
	book, err := xlsx.Open(content)
	if err != nil {
		return recs, err
	}
	rows, err := readTable(book, sheetActivity, false, "Date", "Type", "Details", "Amount", "Position ID")
	if err != nil {
		return recs, err
	}
	info, closed, err := positions(book)
	if err != nil {
		return recs, err
	}
	// The symbol of a position is on the rows that open, close or pay it.
	for _, row := range rows.rows {
		details, id := rows.get(row, "Details"), rows.get(row, "Position ID")
		cut := strings.LastIndex(details, "/")
		if cut < 0 || id == "" {
			continue
		}
		h := info[id]
		if h == nil {
			h = &held{leverage: decimal.NewFromInt(1)}
			info[id] = h
		}
		if h.detail != "" {
			continue
		}
		h.detail = strings.TrimSpace(details[:cut])
		if quote, _, _ := strings.Cut(strings.TrimSpace(details[cut+1:]), " "); len(quote) == 3 {
			h.currency = strings.ToUpper(quote)
		}
		if h.kind == "" {
			h.kind = statementKind(rows.get(row, "Asset type"))
		}
	}
	// Where the activity has eToro's inner name for something (XAU for
	// GOLD), a position that is named in another sheet says what it is
	// traded as; one that is in no other sheet is the same thing.
	traded := map[string]string{}
	for _, h := range info {
		h.symbol = statementSymbol(h.detail, h.currency, h.nameSymbol, h.kind)
		if h.nameSymbol != "" && h.symbol == strings.ToUpper(strings.TrimSpace(h.nameSymbol)) {
			// Of two answers always the same one.
			if key := strings.ToUpper(h.detail) + "/" + h.currency; traded[key] == "" || h.symbol < traded[key] {
				traded[key] = h.symbol
			}
		}
	}
	for _, h := range info {
		if as, ok := traded[strings.ToUpper(h.detail)+"/"+h.currency]; ok && h.nameSymbol == "" {
			h.symbol = as
		}
	}
	seen := map[string]int{}
	described := map[string]model.InstrumentRef{} // by symbol and kind: asking about a symbol is not free
	// about says what a transaction of a position is about.
	about := func(x *model.Transaction, h *held, class string, contract bool) {
		if h.symbol == "" {
			return
		}
		x.Symbol, x.Name, x.ISIN = h.symbol, h.name, h.isin
		memo := x.Symbol + "|" + class + "|" + h.isin + "|" + h.currency
		ref, ok := described[memo]
		if !ok {
			ref = statementInstrument(x.Symbol, class, h, env)
			described[memo] = ref
		}
		x.Instrument = ref
		x.AssetClass = typeClass(class)
		if contract || h.contract || h.short || h.leverage.GreaterThan(decimal.NewFromInt(1)) {
			x.AssetClass = model.CFD
		}
	}
	// The opening of every closed position, as the API tells it: under the
	// position's id, for the part that was closed under it. The activity's
	// own row has the whole position as it was first opened, and no row for
	// a part that was closed apart or for what was opened before the
	// statement begins.
	for _, id := range closed {
		h := info[id]
		x := model.Transaction{
			Account: accountTrading, ExternalID: id + ":open", Time: h.opened, Type: model.Buy, BrokerType: "open", Currency: accountCurrency,
			Quantity: decimal.NewNullDecimal(h.units), Price: h.openRate, PriceCurrency: h.currency, Amount: decimal.NewNullDecimal(h.invested.Neg()),
			Copied: h.copied, Supplementary: true,
		}
		if h.short {
			x.Type = model.Sell
		}
		about(&x, h, h.kind, false)
		recs.Transactions = append(recs.Transactions, x)
	}
	taxes, err := withheld(book)
	if err != nil {
		return recs, err
	}
	fees := map[string]*conversionFee{} // by the time they were told at
	for n, row := range rows.rows {
		label := rows.get(row, "Type")
		if !conversionFees[strings.ToLower(label)] {
			continue
		}
		d, err := source.Need(rows.get(row, "Amount"))
		if err != nil {
			return recs, fmt.Errorf("activity row %d (%s): amount: %w", n+2, label, err)
		}
		when := rows.get(row, "Date")
		if f := fees[when]; f != nil {
			f.fee = f.fee.Add(d.Abs())
		} else {
			fees[when] = &conversionFee{label: label, fee: d.Abs()}
		}
	}
	for n, row := range rows.rows {
		label := rows.get(row, "Type")
		if label == "" && rows.get(row, "Date") == "" {
			continue // an empty line
		}
		if conversionFees[strings.ToLower(label)] {
			continue // the fee of the row beside it
		}
		what := fmt.Sprintf("activity row %d (%s)", n+2, label)
		kind := strings.ToLower(label)
		if strings.HasPrefix(kind, "transfer:") {
			kind = "transfer"
		}
		act, known := activities[kind]
		if kind == "transfer" {
			act, known = activity{model.Transfer}, true
		}
		if known && act.kind == "" {
			recs.Skip(label)
			continue
		}
		// The commission of a trade is told with every trade, and is money
		// only where the account's realised equity changed by it.
		if _, has := rows.cols["Realized Equity Change"]; has && kind == "opening and closing spread" {
			if d, err := source.Dec(rows.get(row, "Realized Equity Change")); err == nil && d.IsZero() {
				recs.Skip(label + " that was not charged")
				continue
			}
		}
		when, err := time.Parse(statementTime, rows.get(row, "Date"))
		if err != nil {
			return recs, fmt.Errorf("%s: date %q is not a time", what, rows.get(row, "Date"))
		}
		// Only a row that is not understood, or one that moves no money,
		// may say no amount.
		var paid decimal.NullDecimal
		if text := rows.get(row, "Amount"); text != "" || (known && act.kind != model.CorpAction) {
			d, err := source.Need(text)
			if err != nil {
				return recs, fmt.Errorf("%s: amount: %w", what, err)
			}
			paid = decimal.NewNullDecimal(d)
		}
		amount := paid.Decimal
		id := rows.get(row, "Position ID")
		h := info[id]
		if h == nil {
			h = &held{leverage: decimal.NewFromInt(1)}
		}
		class := statementKind(rows.get(row, "Asset type"))
		if class == "" {
			class = h.kind
		}
		x := model.Transaction{
			Account: accountTrading, Time: when.UTC(), BrokerType: label, Currency: accountCurrency,
			Amount: paid, Copied: h.copied, Supplementary: true,
		}
		if id != "" {
			about(&x, h, class, strings.EqualFold(rows.get(row, "Asset type"), "CFD"))
		}
		switch act.kind {
		case "open", "close":
			if id == "" {
				return recs, fmt.Errorf("%s: no position id", what)
			}
			if act.kind == "open" && h.closed {
				continue // told above, from the sheet of closed positions
			}
			if !h.sideKnown {
				// Still open and in no snapshot of the statement: the
				// API reports it with the open positions.
				recs.Skip(label + " of a position whose direction the statement does not give")
				continue
			}
			units, err := source.Need(rows.get(row, "Units / Contracts"))
			if err != nil {
				return recs, fmt.Errorf("%s: units: %w", what, err)
			}
			x.Quantity = decimal.NewNullDecimal(units)
			buys := (act.kind == "open") != h.short
			x.Type = model.Sell
			if buys {
				x.Type = model.Buy
			}
			if act.kind == "open" {
				x.ExternalID, x.BrokerType, x.Price, x.PriceCurrency = id+":open", "open", h.openRate, h.currency
				x.Amount = decimal.NewNullDecimal(amount.Neg())
			} else {
				x.ExternalID, x.BrokerType, x.Price, x.PriceCurrency = id+":close", "close", h.closeRate, h.currency
			}
			// The API's ids. A position the statement opens or closes in
			// more than one row keeps every row.
			seen[x.ExternalID]++
			if n := seen[x.ExternalID]; n > 1 {
				x.ExternalID += fmt.Sprintf(":%d", n)
			}
		default:
			x.Type = act.kind
			if !known {
				x.Type = model.Other
				recs.Unknown++
			}
			// The statement numbers nothing: a row is known by what it
			// says, and by its place among rows that say the same.
			text := ""
			if paid.Valid {
				text = amount.String()
			}
			key := fmt.Sprintf("stmt:%s:%s:%s:%s", strings.ReplaceAll(kind, " ", "-"), id, when.UTC().Format("20060102T150405"), text)
			seen[key]++
			if seen[key] > 1 {
				key += fmt.Sprintf(":%d", seen[key])
			}
			x.ExternalID = key
			if x.Type == model.Deposit || x.Type == model.Withdrawal || x.Type == model.Transfer || x.Type == model.Interest {
				x.Instrument, x.Symbol, x.Name, x.ISIN, x.AssetClass, x.Copied = model.InstrumentRef{}, "", "", "", "", false
			}
			if f := fees[rows.get(row, "Date")]; f != nil && (x.Type == model.Deposit || x.Type == model.Withdrawal || x.Type == model.Transfer) {
				x.Fee, x.FeeCurrency = decimal.NewNullDecimal(f.fee), accountCurrency
				delete(fees, rows.get(row, "Date"))
			}
			if x.Type == model.Dividend && paid.Valid {
				if tax, ok := taxes.take(id, rows.get(row, "Date"), amount); ok {
					x.Amount = decimal.NewNullDecimal(amount.Add(tax))
					w := x
					w.ExternalID, w.Type, w.BrokerType = key+":wht", model.WHT, "Withholding Tax"
					w.Amount = decimal.NewNullDecimal(tax.Neg())
					recs.Transactions = append(recs.Transactions, x, w)
					continue
				}
			}
		}
		recs.Transactions = append(recs.Transactions, x)
	}
	for _, f := range fees {
		recs.Skip(f.label + " without the money it converted")
	}
	for range taxes.left() {
		recs.Skip("Withholding Tax of a dividend that is not in the activity")
	}
	// Newest first. A symbol can stand for one ISIN in 2022 and another
	// today; the instrument the API holds under that symbol takes the ISIN
	// it meets first, which must be today's.
	sort.SliceStable(recs.Transactions, func(i, j int) bool { return recs.Transactions[i].Time.After(recs.Transactions[j].Time) })
	return recs, nil
}

// quoteMarket is where a symbol without an exchange suffix is listed, by
// the currency it trades in.
var quoteMarket = map[string]string{
	"GBX": "GB", "GBP": "GB", "EUR": model.MarketEurope, "NOK": "NO", "SEK": "SE", "DKK": "DK", "CHF": "CH",
	"HKD": "HK", "AUD": "AU", "JPY": "JP", "AED": "AE", "CAD": "CA",
}

// statementInstrument describes what a statement row is about: as the API
// describes the symbol when it knows it, from the symbol itself otherwise.
// With an ISIN the description is known by it, so that a symbol that meant
// two things over the years is two descriptions.
func statementInstrument(symbol, class string, h *held, env source.Env) model.InstrumentRef {
	var ref model.InstrumentRef
	if env.InstrumentBySymbol != nil {
		if ins, ok := env.InstrumentBySymbol(symbol); ok {
			ref = instrumentOf(ins)
		}
	}
	if !ref.Known() {
		if class == "" && h.isin != "" {
			class = "Stocks" // a contract on something that has an ISIN
		}
		ref = instrumentOf(model.Instrument{Symbol: symbol, Type: class})
		if !ref.Known() {
			return ref
		}
		ref.Key = "sym:" + symbol
		if class == "" {
			ref.Kind = ""
		}
		if ref.Ticker == model.Ticker(symbol) && (ref.Kind == model.Stock || ref.Kind == model.ETF) {
			// No suffix was understood: the currency says where, and one
			// that says nothing leaves the country open, not the US.
			if market, ok := quoteMarket[h.currency]; ok {
				ref.Market = market
			} else if h.currency != "" && h.currency != "USD" {
				ref.Market = ""
			}
		}
	}
	if ref.Name == "" {
		ref.Name = h.name
	}
	if h.isin != "" {
		ref.Key, ref.ISIN = "isin:"+h.isin, h.isin
	}
	return ref
}

// statementSymbol picks a position's symbol from what the activity row
// says (details, with the currency it is quoted in) and the symbol that
// ends the position's name in the other sheets. For a share the row is
// right and may lack only the exchange; for a currency pair or a commodity
// the row has eToro's inner name and the name's symbol is the one traded.
func statementSymbol(details, quote, name, class string) string {
	d, n := strings.ToUpper(strings.TrimSpace(details)), strings.ToUpper(strings.TrimSpace(name))
	switch {
	case d == "":
		return n
	case n == "" || n == d:
		if class == "Forex" && len(d) == 3 && len(quote) == 3 {
			return d + strings.ToUpper(quote)
		}
		return d
	case strings.HasPrefix(d, n+"."):
		return d
	case strings.HasPrefix(n, d+"."):
		return n
	}
	switch class {
	case "Stocks", "ETF", "Crypto":
		return d
	}
	return n
}
