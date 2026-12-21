package etoro

import (
	"strings"
	"testing"

	"github.com/johnbuluba/stonksnitch/internal/model"
	"github.com/johnbuluba/stonksnitch/internal/source"
	"github.com/johnbuluba/stonksnitch/internal/xlsx/xlsxtest"
)

// An invented statement in the real layout.
func statementBook(activity ...[]string) []byte {
	rows := [][]string{{"Date", "Type", "Details", "Amount", "Units / Contracts", "Realized Equity Change", "Realized Equity", "Balance", "Position ID", "Asset type", "NWA"}}
	return xlsxtest.Build(
		xlsxtest.Sheet{Name: "Account Summary", Rows: [][]string{{"Details"}, {"Name", "Somebody"}, {"Currency", "USD"},
			{"Start Date", "01/01/2026 00:00:00"}, {"End Date", "31/01/2026 23:59:59"}}},
		xlsxtest.Sheet{Name: "Holdings", Rows: [][]string{
			{"Snapshot Date", "Asset", "Position ID", "Direction", "Open Date", "Leverage", "Open Rate", "Units", "Current Rate", "Value in USD", "Value in EUR", "Type", "ISIN"},
			{"46022", "World ETF", "13", "Long", "07/01/2026 09:00:00", "X1", "50", "4", "52", "208", "190", "ETF", "IE0000000003"}}},
		xlsxtest.Sheet{Name: "Closed Positions", Rows: [][]string{
			{"Position ID", "Action", "Long / Short", "Amount", "Units / Contracts", "Open Date", "Close Date", "Leverage", "Spread Fees (USD)", "Market Spread (USD)",
				"Profit(USD)", "Profit(EUR)", "FX rate at open (USD)", "FX rate at close (USD)", "Open Rate", "Close Rate", "Take profit rate", "Stop loss rate",
				"Overnight Fees and Dividends", "Copied From", "Type", "ISIN", "Notes"},
			{"11", "Acme Corp (ACME)", "Long", "100", "5", "05/01/2026 10:00:00", "20/01/2026 15:30:00", "1", "0", "0", "10", "9", "-", "-", "20", "22", "0", "0", "0", "-", "Stocks", "US0000000001"},
			{"12", "Voda Group (VOD.L)", "Short", "50", "10", "06/01/2026 10:00:00", "21/01/2026 15:30:00", "2", "0", "0", "-5", "-4.5", "-", "-", "5", "5.5", "0", "0", "0", "trader", "CFD", "GB0000000002"},
			{"19", "Gold (GOLD)", "Long", "10", "1", "06/01/2026 10:00:00", "21/01/2026 15:30:00", "1", "0", "0", "1", "1", "-", "-", "10", "11", "0", "0", "0", "-", "Commodities", "-"}}},
		xlsxtest.Sheet{Name: "Account Activity", Rows: append(rows, activity...)},
		xlsxtest.Sheet{Name: "Dividends", Rows: [][]string{
			{"Date of Payment", "Instrument Name", "Net Dividend Received (USD)", "Withholding Tax Amount (USD)", "Position ID", "Type", "ISIN"},
			{"15/01/2026", "Late Payer Inc", "0.5", "0", "15", "Stocks", "US0000000005"},
			{"03/01/2026", "Acme Old Corp", "0.1", "", "16", "Stocks", "US0000000009"},
			{"22/01/2026", "Acme Corp", "0.7", "0.3", "11", "Stocks", "US0000000001"},
			{"22/01/2026", "Acme Corp", "0.7", "0.3", "11", "Stocks", "US0000000001"},
			{"23/01/2026", "Acme Corp", "0.35", "0.15", "11", "Stocks", "US0000000001"}}},
	)
}

func act(date, kind, details, amount, units, id, asset string) []string {
	return []string{date, kind, details, amount, units, "0", "0", "0", id, asset, "0"}
}

func statementRecs(t *testing.T, activity ...[]string) model.Records {
	t.Helper()
	env := source.Env{InstrumentBySymbol: func(symbol string) (model.Instrument, bool) {
		if symbol == "ACME" {
			return known["1001"], true
		}
		return model.Instrument{}, false
	}}
	recs, err := etoro{}.Normalise(source.Stored{Connection: "etoro", Endpoint: "statement", Content: statementBook(activity...)}, env)
	if err != nil {
		t.Fatal(err)
	}
	return recs
}

func byID(t *testing.T, recs model.Records, id string) model.Transaction {
	t.Helper()
	for _, x := range recs.Transactions {
		if x.ExternalID == id {
			return x
		}
	}
	t.Fatalf("no transaction %s among %d", id, len(recs.Transactions))
	return model.Transaction{}
}

func TestStatementTradesAreTheTradesTheAPIReports(t *testing.T) {
	recs := statementRecs(t,
		act("05/01/2026 10:00:00", "Open Position", "ACME/USD", "100", "5", "11", "Stocks"),
		act("20/01/2026 15:30:00", "Position closed", "ACME/USD", "110", "5", "11", "Stocks"),
		act("06/01/2026 10:00:00", "Open Position", "VOD.l/GBX", "50", "10", "12", "CFD"),
		act("21/01/2026 15:30:00", "Position closed", "VOD.l/GBX", "45", "10", "12", "CFD"),
		act("07/01/2026 09:00:00", "Open Position", "WRLD.DE/EUR", "200", "4", "13", "ETF"),
		act("08/01/2026 09:00:00", "Open Position", "MYST/USD", "10", "1", "14", "Stocks"),
	)
	// Two closes, and an opening for each of the three closed positions and
	// for the one that is still open and whose direction is known.
	if len(recs.Transactions) != 6 {
		t.Fatalf("%d transactions", len(recs.Transactions))
	}
	// The same ids, signs and words as the trade history of the API.
	open, cls := byID(t, recs, "11:open"), byID(t, recs, "11:close")
	if open.Type != model.Buy || open.Amount.Decimal.String() != "-100" || open.Price.Decimal.String() != "20" || open.Quantity.Decimal.String() != "5" ||
		open.BrokerType != "open" || open.AssetClass != model.Stock || open.Time.Format("2006-01-02T15:04") != "2026-01-05T10:00" || open.Currency != "USD" || open.Copied {
		t.Errorf("open %+v", open)
	}
	if cls.Type != model.Sell || cls.Amount.Decimal.String() != "110" || cls.Price.Decimal.String() != "22" || cls.BrokerType != "close" {
		t.Errorf("close %+v", cls)
	}
	// The API knows ACME: the same alias, now with the statement's ISIN.
	if open.Instrument != (model.InstrumentRef{Key: "isin:US0000000001", ISIN: "US0000000001", Ticker: "ACME", Market: "US", Name: "Acme Corp", Kind: model.Stock}) {
		t.Errorf("ACME is described as %+v", open.Instrument)
	}
	// A short contract: sold to open, bought to close; the copied trader's.
	short, cover := byID(t, recs, "12:open"), byID(t, recs, "12:close")
	if short.Amount.Decimal.String() != "-50" || cover.Amount.Decimal.String() != "45" {
		t.Errorf("short for %s, covered for %s", short.Amount.Decimal, cover.Amount.Decimal)
	}
	if short.Type != model.Sell || cover.Type != model.Buy || short.AssetClass != model.CFD || !short.Copied || short.Symbol != "VOD.L" || short.Name != "Voda Group" {
		t.Errorf("short %+v, cover %+v", short, cover)
	}
	if short.Instrument != (model.InstrumentRef{Key: "isin:GB0000000002", ISIN: "GB0000000002", Ticker: "VOD", Market: "GB", Name: "Voda Group", Kind: model.Stock}) {
		t.Errorf("VOD is described as %+v", short.Instrument)
	}
	// Still open: its direction comes from the holdings sheet.
	if etf := byID(t, recs, "13:open"); etf.Type != model.Buy || etf.Price.Decimal.String() != "50" || etf.Instrument.ISIN != "IE0000000003" ||
		etf.Instrument.Market != "DE" || etf.Instrument.Ticker != "WRLD" || etf.AssetClass != model.ETF {
		t.Errorf("etf %+v", etf)
	}
	// Prices are in what the instrument trades in, as the activity names
	// it; amounts in the account's dollars.
	for id, want := range map[string]string{"11:open": "USD", "11:close": "USD", "12:open": "GBX", "12:close": "GBX", "13:open": "EUR"} {
		if x := byID(t, recs, id); x.PriceCurrency != want || x.Currency != "USD" {
			t.Errorf("%s: price in %q, amount in %q; want price in %q, amount in USD", id, x.PriceCurrency, x.Currency, want)
		}
	}
	// Nothing says which way position 14 went: left to the API.
	if recs.Skipped["Open Position of a position whose direction the statement does not give"] != 1 {
		t.Errorf("skipped %v", recs.Skipped)
	}
	for _, x := range recs.Transactions {
		if !x.Supplementary || x.Account != "trading" {
			t.Errorf("%s: supplementary %v, account %s", x.ExternalID, x.Supplementary, x.Account)
		}
	}
}

func TestStatementMoneyRows(t *testing.T) {
	recs := statementRecs(t,
		act("02/01/2026 09:00:00", "Deposit", "500.00 EUR CreditCard", "550", "-", "-", "-"),
		act("02/01/2026 09:00:00", "Deposit Conversion Fee", "-", "-2.5", "-", "-", "-"),
		act("05/01/2026 10:00:00", "Open Position", "ACME/USD", "100", "5", "11", "Stocks"),
		act("10/01/2026 01:00:00", "Dividend", "ACME/USD", "0.75", "-", "11", "Stocks"),
		act("10/01/2026 01:00:00", "Dividend", "ACME/USD", "0.75", "-", "11", "Stocks"),
		act("15/01/2026 01:00:00", "Dividend", "LATE/USD", "0.5", "-", "15", "Stocks"),
		act("11/01/2026 22:00:00", "Overnight fee", "Daily", "-0.2", "-", "12", "CFD"),
		act("12/01/2026 22:00:00", "Weekend refund", "Weekend Fee", "0.05", "-", "12", "CFD"),
		act("06/01/2026 10:00:00", "Open Position", "VOD.l/GBX", "50", "10", "12", "CFD"),
		act("06/01/2026 10:00:01", "SDRT", "VOD.l/GBX", "-0.25", "-", "12", "CFD"),
		act("13/01/2026 06:00:00", "Interest Payment", "-", "0.01", "-", "-", "-"),
		act("14/01/2026 12:00:00", "Withdraw Request", "-", "-100", "-", "-", "-"),
		act("14/01/2026 12:00:00", "Withdraw Fee", "-", "-5", "-", "-", "-"),
		act("16/01/2026 12:00:00", "Transfer: USD > EUR", "EUR", "-30", "-", "-", "-"),
		act("17/01/2026 08:00:00", "corp action: Split", "ACME/USD 2:1", "0", "-", "11", "Stocks"),
		act("18/01/2026 08:00:00", "Start Copy", "trader", "0", "-", "777", "-"),
		act("19/01/2026 08:00:00", "Something New", "-", "1.5", "-", "-", "-"),
	)
	sums, counts := map[string]string{}, map[string]int{}
	for _, x := range recs.Transactions {
		if x.BrokerType == "open" {
			continue
		}
		counts[x.Type]++
		prev, _ := source.Dec(sums[x.Type])
		sums[x.Type] = prev.Add(x.Amount.Decimal).String()
	}
	want := map[string]string{model.Deposit: "550", model.Dividend: "2", model.Fee: "-5.4", model.Interest: "0.01", model.Withdrawal: "-100",
		model.Transfer: "-30", model.CorpAction: "0", model.Other: "1.5"}
	for kind, sum := range want {
		if sums[kind] != sum {
			t.Errorf("%s adds up to %s, want %s", kind, sums[kind], sum)
		}
	}
	if len(sums) != len(want) || counts[model.Dividend] != 3 || counts[model.Fee] != 4 {
		t.Errorf("types %v, counts %v", sums, counts)
	}
	if recs.Unknown != 1 || recs.Skipped["Deposit Conversion Fee"] != 0 || recs.Skipped["Start Copy"] != 1 {
		t.Errorf("unknown %d, skipped %v", recs.Unknown, recs.Skipped)
	}
	// Two rows that say the same are two payments, each with its own id,
	// and the ids do not depend on what else is in the file.
	ids := map[string]bool{}
	for _, x := range recs.Transactions {
		if ids[x.ExternalID] {
			t.Errorf("id %s is used twice", x.ExternalID)
		}
		ids[x.ExternalID] = true
	}
	first := byID(t, recs, "stmt:dividend:11:20260110T010000:0.75")
	if !ids["stmt:dividend:11:20260110T010000:0.75:2"] || first.Type != model.Dividend || first.Instrument.ISIN != "US0000000001" || first.Symbol != "ACME" {
		t.Errorf("dividend %+v, ids %v", first, ids)
	}
	// A fee row names the position, not the instrument: the open row does.
	if fee := byID(t, recs, "stmt:overnight-fee:12:20260111T220000:-0.2"); fee.Instrument.Ticker != "VOD" || fee.AssetClass != model.CFD {
		t.Errorf("fee %+v", fee)
	}
	// A dividend on a position closed before the statement begins: the
	// dividends sheet has its ISIN.
	if late := byID(t, recs, "stmt:dividend:15:20260115T010000:0.5"); late.Instrument.ISIN != "US0000000005" || late.Instrument.Ticker != "LATE" || late.Name != "Late Payer Inc" {
		t.Errorf("late dividend %+v", late)
	}
	// Plain money names no instrument.
	if dep := byID(t, recs, "stmt:deposit::20260102T090000:550"); dep.Instrument.Known() || dep.AssetClass != "" {
		t.Errorf("deposit %+v", dep)
	}
}

func TestStatementConversionFeeIsTheFeeOfTheMoneyItConverted(t *testing.T) {
	// A conversion fee moves no money of the account: the deposit is what
	// arrived after it, the withdrawal and the transfer what left before
	// it. It is the fee of the row it shares its time with.
	recs := statementRecs(t,
		act("02/01/2026 09:00:00", "Deposit", "500.00 EUR CreditCard", "550", "-", "-", "-"),
		act("02/01/2026 09:00:00", "Deposit Conversion Fee", "-", "-2.5", "-", "-", "-"),
		act("03/01/2026 09:00:00", "Deposit Conversion Fee", "-", "-1.5", "-", "-", "-"),
		act("03/01/2026 09:00:00", "Transfer: EUR > USD", "USD", "110", "-", "-", "-"),
		act("14/01/2026 12:00:00", "Withdraw Request", "-", "-100", "-", "-", "-"),
		act("14/01/2026 12:00:00", "Withdrawal Conversion Fee", "-", "-1.25", "-", "-", "-"),
		act("16/01/2026 12:00:00", "Transfer: USD > EUR", "EUR", "-30", "-", "-", "-"),
		act("16/01/2026 12:00:00", "Withdrawal Conversion Fee", "-", "-0.5", "-", "-", "-"),
		// Nothing to belong to: it stays out, and says so.
		act("20/01/2026 12:00:00", "Deposit Conversion Fee", "-", "-9", "-", "-", "-"),
	)
	for id, fee := range map[string]string{
		"stmt:deposit::20260102T090000:550":           "2.5",
		"stmt:transfer::20260103T090000:110":          "1.5",
		"stmt:withdraw-request::20260114T120000:-100": "1.25",
		"stmt:transfer::20260116T120000:-30":          "0.5",
	} {
		x := byID(t, recs, id)
		if !x.Fee.Valid || x.Fee.Decimal.String() != fee || x.FeeCurrency != "USD" {
			t.Errorf("%s: fee %v %q, want %s USD", id, x.Fee, x.FeeCurrency, fee)
		}
	}
	// The amounts stay what moved in the account, and no fee is a row.
	if dep := byID(t, recs, "stmt:deposit::20260102T090000:550"); dep.Amount.Decimal.String() != "550" {
		t.Errorf("deposit amount %s", dep.Amount.Decimal)
	}
	for _, x := range recs.Transactions {
		if x.Type == model.Fee {
			t.Errorf("conversion fee became a row: %+v", x)
		}
	}
	if recs.Skipped["Deposit Conversion Fee without the money it converted"] != 1 {
		t.Errorf("skipped %v", recs.Skipped)
	}
}

func TestStatementDividendWithholdingTax(t *testing.T) {
	// The activity tells a dividend as it arrived, after tax; the
	// dividends sheet tells the tax. The dividend is shown as paid before
	// tax, with the tax as a row of its own, so the two add up to what
	// arrived. Rows are paired by position, day and what arrived.
	recs := statementRecs(t,
		act("22/01/2026 01:00:00", "Dividend", "ACME/USD", "0.7", "-", "11", "Stocks"),
		act("22/01/2026 01:00:00", "Dividend", "ACME/USD", "0.7", "-", "11", "Stocks"),
		// Paid on a position held short: nothing was withheld.
		act("22/01/2026 01:00:00", "Dividend", "VOD.l/GBX", "-0.4", "-", "12", "CFD"),
		act("15/01/2026 01:00:00", "Dividend", "LATE/USD", "0.5", "-", "15", "Stocks"),
		// The 23 January payment of the sheet has no activity row.
	)
	for _, id := range []string{"stmt:dividend:11:20260122T010000:0.7", "stmt:dividend:11:20260122T010000:0.7:2"} {
		div := byID(t, recs, id)
		if div.Amount.Decimal.String() != "1" {
			t.Errorf("%s: amount %s, want 1 (0.7 arrived, 0.3 withheld)", id, div.Amount.Decimal)
		}
		tax := byID(t, recs, id+":wht")
		if tax.Type != model.WHT || tax.Amount.Decimal.String() != "-0.3" || !tax.Time.Equal(div.Time) ||
			tax.Instrument.ISIN != "US0000000001" || tax.BrokerType != "Withholding Tax" || !tax.Supplementary {
			t.Errorf("%s tax: %+v", id, tax)
		}
	}
	if div := byID(t, recs, "stmt:dividend:15:20260115T010000:0.5"); div.Amount.Decimal.String() != "0.5" {
		t.Errorf("a dividend without tax: %s", div.Amount.Decimal)
	}
	if short := byID(t, recs, "stmt:dividend:12:20260122T010000:-0.4"); short.Amount.Decimal.String() != "-0.4" {
		t.Errorf("short dividend: %s", short.Amount.Decimal)
	}
	taxes := 0
	for _, x := range recs.Transactions {
		if x.Type == model.WHT {
			taxes++
		}
	}
	if taxes != 2 || recs.Skipped["Withholding Tax of a dividend that is not in the activity"] != 1 {
		t.Errorf("%d tax rows, skipped %v", taxes, recs.Skipped)
	}
}

func TestStatementInstrumentWithoutAnISIN(t *testing.T) {
	env := source.Env{InstrumentBySymbol: func(symbol string) (model.Instrument, bool) {
		if symbol == "ACME" {
			return known["1001"], true
		}
		return model.Instrument{}, false
	}}
	cases := []struct {
		symbol, class string
		h             held
		want          model.InstrumentRef
	}{
		// Known to the API: its alias. Not known: one by the symbol.
		{"ACME", "Stocks", held{}, model.InstrumentRef{Key: "1001", Ticker: "ACME", Market: "US", Name: "Acme Corp", Kind: model.Stock}},
		{"GONE", "Stocks", held{name: "Gone Inc"}, model.InstrumentRef{Key: "sym:GONE", Ticker: "GONE", Market: "US", Name: "Gone Inc", Kind: model.Stock}},
		// Without a suffix the currency it trades in says where.
		{"GRG", "Stocks", held{currency: "GBX"}, model.InstrumentRef{Key: "sym:GRG", Ticker: "GRG", Market: "GB", Kind: model.Stock}},
		{"TTE", "Stocks", held{currency: "EUR", isin: "FR0000000007"}, model.InstrumentRef{Key: "isin:FR0000000007", ISIN: "FR0000000007", Ticker: "TTE", Market: model.MarketEurope, Kind: model.Stock}},
		{"HEIA.NV", "Stocks", held{currency: "EUR"}, model.InstrumentRef{Key: "sym:HEIA.NV", Ticker: "HEIA", Market: "NL", Kind: model.Stock}},
		// A currency that says nothing about where: no country, not the US.
		{"XYZ", "Stocks", held{currency: "PLN"}, model.InstrumentRef{Key: "sym:XYZ", Ticker: "XYZ", Kind: model.Stock}},
		// A contract on something the statement does not name.
		{"NSDQ100", "", held{currency: "USD"}, model.InstrumentRef{Key: "sym:NSDQ100", Ticker: "NSDQ100"}},
	}
	for _, c := range cases {
		if got := statementInstrument(c.symbol, c.class, &c.h, env); got != c.want {
			t.Errorf("%s: %+v, want %+v", c.symbol, got, c.want)
		}
	}
}

func TestStatementNewestRowsComeFirst(t *testing.T) {
	// One symbol, two ISINs over time: the instrument the API holds today
	// takes the ISIN that is read first, so the newest must be.
	recs := statementRecs(t,
		act("03/01/2026 01:00:00", "Dividend", "ACME/USD", "0.1", "-", "16", "Stocks"),
		act("10/01/2026 01:00:00", "Dividend", "ACME/USD", "0.75", "-", "11", "Stocks"),
	)
	var paid []model.Transaction
	for _, x := range recs.Transactions {
		if x.Type == model.Dividend {
			paid = append(paid, x)
		}
	}
	if len(paid) != 2 {
		t.Fatalf("%d dividends", len(paid))
	}
	for i := 1; i < len(recs.Transactions); i++ {
		if recs.Transactions[i].Time.After(recs.Transactions[i-1].Time) {
			t.Fatalf("transaction %d is newer than the one before it", i)
		}
	}
	first, second := paid[0].Instrument, paid[1].Instrument
	if first.ISIN != "US0000000001" || second.ISIN != "US0000000009" || first.Key == second.Key || first.Ticker != "ACME" || second.Ticker != "ACME" {
		t.Errorf("order: %+v then %+v", first, second)
	}
}

// charged marks a row as one that changed the account's realised equity.
func charged(row []string, by string) []string {
	row[5] = by
	return row
}

func TestStatementCommissionIsAFeeWhereItWasCharged(t *testing.T) {
	// The dollar a trade costs is a row of its own, and money of its own
	// where the statement says the account's equity changed by it.
	recs := statementRecs(t,
		charged(act("05/01/2026 10:00:00", "Opening and Closing Spread", "ACME/USD", "-1", "-", "11", "Stocks"), "-1"),
		act("20/01/2026 15:30:00", "Opening and Closing Spread", "ACME/USD", "-1", "-", "11", "Stocks"),
	)
	fee := byID(t, recs, "stmt:opening-and-closing-spread:11:20260105T100000:-1")
	if fee.Type != model.Fee || fee.Amount.Decimal.String() != "-1" || fee.Symbol != "ACME" || fee.BrokerType != "Opening and Closing Spread" {
		t.Errorf("commission %+v", fee)
	}
	fees := 0
	for _, x := range recs.Transactions {
		if x.Type == model.Fee {
			fees++
		}
	}
	if fees != 1 || recs.Skipped["Opening and Closing Spread that was not charged"] != 1 {
		t.Errorf("%d fees, skipped %v", fees, recs.Skipped)
	}
}

func TestStatementOpeningTradesComeFromTheClosedPositions(t *testing.T) {
	// The activity has the opening of the whole position; what the API
	// reports, and what a close answers, is the part that was closed under
	// this id. A part has no opening row at all.
	recs := statementRecs(t,
		act("05/01/2026 10:00:00", "Open Position", "ACME/USD", "250", "12.5", "11", "Stocks"),
		act("20/01/2026 15:30:00", "Position closed", "ACME/USD", "110", "5", "11", "Stocks"),
	)
	open := byID(t, recs, "11:open")
	if open.Amount.Decimal.String() != "-100" || open.Quantity.Decimal.String() != "5" || open.Price.Decimal.String() != "20" ||
		open.Type != model.Buy || open.Time.Format("2006-01-02T15:04:05") != "2026-01-05T10:00:00" || open.Symbol != "ACME" || !open.Supplementary {
		t.Errorf("open %+v", open)
	}
	// Position 12 is in the activity with no row at all: sold short for 50.
	short := byID(t, recs, "12:open")
	if short.Type != model.Sell || short.Amount.Decimal.String() != "-50" || short.Quantity.Decimal.String() != "10" || short.AssetClass != model.CFD ||
		short.Time.Format("2006-01-02T15:04") != "2026-01-06T10:00" || short.Symbol != "VOD.L" || !short.Copied || short.Instrument.ISIN != "GB0000000002" {
		t.Errorf("short %+v", short)
	}
	opens := 0
	for _, x := range recs.Transactions {
		if x.BrokerType == "open" {
			opens++
		}
	}
	if opens != 3 {
		t.Errorf("%d opening trades for three closed positions", opens)
	}
}

func TestStatementMoneyAddedToAPositionIsInItsOpening(t *testing.T) {
	// Moving a stop loss puts more money into the position. The sheet of
	// closed positions counts it in what was paid: no row of its own.
	recs := statementRecs(t, act("05/01/2026 11:00:00", "Edit Stop Loss", "ACME/USD", "-2.5", "-", "11", "Stocks"))
	if len(recs.Transactions) != 3 || recs.Skipped["Edit Stop Loss"] != 1 || recs.Unknown != 0 {
		t.Fatalf("%d transactions, %d unknown, skipped %v", len(recs.Transactions), recs.Unknown, recs.Skipped)
	}
}

func TestStatementPositionClosedInTwoRows(t *testing.T) {
	recs := statementRecs(t,
		act("20/01/2026 15:30:00", "Position closed", "ACME/USD", "60", "3", "11", "Stocks"),
		act("20/01/2026 15:31:00", "Position closed", "ACME/USD", "50", "2", "11", "Stocks"),
	)
	if len(recs.Transactions) != 2+3 {
		t.Fatalf("%d transactions", len(recs.Transactions))
	}
	if a, b := byID(t, recs, "11:close"), byID(t, recs, "11:close:2"); a.Amount.Decimal.String() != "60" || b.Amount.Decimal.String() != "50" {
		t.Errorf("closes %+v and %+v", a, b)
	}

}

func TestStatementRowWithoutAnAmount(t *testing.T) {
	// A row that is not understood, or a split, may say no amount.
	recs := statementRecs(t,
		act("05/01/2026 10:00:00", "Something new", "-", "-", "-", "-", "-"),
		act("06/01/2026 10:00:00", "corp action: Split", "ACME/USD", "-", "-", "11", "Stocks"),
	)
	if len(recs.Transactions) != 2+3 || recs.Unknown != 1 {
		t.Fatalf("%d transactions, %d unknown", len(recs.Transactions), recs.Unknown)
	}
	for _, x := range recs.Transactions {
		if x.BrokerType != "open" && x.Amount.Valid {
			t.Errorf("%s has amount %s", x.ExternalID, x.Amount.Decimal)
		}
	}
}

func TestStatementSymbol(t *testing.T) {
	for _, c := range []struct{ details, quote, name, class, want string }{
		{"ACME", "USD", "ACME", "Stocks", "ACME"},
		{"BP.l", "GBX", "BP", "Stocks", "BP.L"},    // the row has the exchange
		{"CCC", "GBX", "CCC.L", "Stocks", "CCC.L"}, // the name has it
		{"EUR", "USD", "EURUSD", "Forex", "EURUSD"},
		{"XAU", "USD", "GOLD", "Commodity", "GOLD"},
		{"BTN", "USD", "VIX.MAR25", "", "VIX.MAR25"},
		{"WRLD.DE", "EUR", "Acc", "ETF", "WRLD.DE"}, // not a symbol: a word in brackets ending the name
		{"AUD", "NZD", "", "Forex", "AUDNZD"},
		{"MYST", "USD", "", "Stocks", "MYST"},
		{"", "", "ACME", "Stocks", "ACME"},
	} {
		if got := statementSymbol(c.details, c.quote, c.name, c.class); got != c.want {
			t.Errorf("%s/%s (%s) %s: %q, want %q", c.details, c.quote, c.name, c.class, got, c.want)
		}
	}
}

func TestStatementDetailsWithTwoSlashes(t *testing.T) {
	recs := statementRecs(t, act("10/01/2026 01:00:00", "Dividend", "BRK/B/USD", "1", "-", "17", "Stocks"))
	if x := recs.Transactions[0]; x.Symbol != "BRK/B" || x.Instrument.Market != "US" {
		t.Errorf("%+v", x)
	}
}

func TestStatementThatCannotBeReadSaysWhere(t *testing.T) {
	for name, tc := range map[string]struct {
		row  []string
		want string
	}{
		"date":   {act("2026-01-05", "Deposit", "-", "5", "-", "-", "-"), "activity row 2 (Deposit): date"},
		"amount": {act("05/01/2026 10:00:00", "Deposit", "-", "lots", "-", "-", "-"), "amount"},
		"units":  {act("07/01/2026 09:00:00", "Open Position", "WRLD.DE/EUR", "200", "-", "13", "ETF"), "units"},
	} {
		_, err := etoro{}.Normalise(source.Stored{Endpoint: "statement", Content: statementBook(tc.row)}, source.Env{})
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestImportAcceptsOnlyAStatement(t *testing.T) {
	doc, err := etoro{}.Import("statement.xlsx", statementBook())
	if err != nil {
		t.Fatal(err)
	}
	if doc.Endpoint != "statement" || doc.AccountID != "trading" || doc.Meta["filename"] != "statement.xlsx" ||
		doc.PeriodStart == nil || doc.PeriodStart.Format("2006-01-02") != "2026-01-01" || doc.PeriodEnd.Format("2006-01-02") != "2026-01-31" {
		t.Errorf("document %+v", doc)
	}
	for name, content := range map[string][]byte{
		"a statement that cannot be read": statementBook(act("2026-01-05", "Deposit", "-", "5", "-", "-", "-")),
		"text":                            []byte("Date,Type\n"),
		"another workbook":                xlsxtest.Build(xlsxtest.Sheet{Name: "Sheet1", Rows: [][]string{{"a"}}}),
	} {
		if _, err := (etoro{}).Import("x.xlsx", content); err == nil || source.ClassOf(err) != source.ClassBadResponse {
			t.Errorf("%s was accepted: %v", name, err)
		}
	}
}

func TestStatementLearnsEtorosInnerNames(t *testing.T) {
	// The activity calls gold XAU; the sheet of closed positions says it is
	// traded as GOLD. A position that is in no other sheet is the same gold.
	recs := statementRecs(t,
		act("07/01/2026 22:00:00", "Overnight fee", "XAU/USD", "-0.1", "-", "19", "Commodities"),
		act("08/01/2026 22:00:00", "Overnight fee", "XAU/USD", "-0.2", "-", "18", "Commodities"),
		act("08/01/2026 22:00:00", "Overnight fee", "XAU/EUR", "-0.3", "-", "20", "Commodities"),
	)
	got := map[string]string{}
	for _, x := range recs.Transactions {
		got[x.Amount.Decimal.String()] = x.Symbol
	}
	if got["-0.1"] != "GOLD" || got["-0.2"] != "GOLD" || got["-0.3"] != "XAU" {
		t.Errorf("symbols %v", got)
	}
}
