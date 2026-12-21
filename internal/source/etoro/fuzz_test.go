package etoro

import (
	"strings"
	"testing"

	"github.com/johnbuluba/stonksnitch/internal/model"
	"github.com/johnbuluba/stonksnitch/internal/source"
	"github.com/johnbuluba/stonksnitch/internal/source/sourcetest"
	"github.com/johnbuluba/stonksnitch/internal/xlsx/xlsxtest"
)

var fuzzEndpoints = []string{"portfolio", "balances", "trade_history", "balance_history", "instruments"}

func fuzzEnv() source.Env {
	return source.Env{
		Instrument: func(id string) (model.Instrument, bool) { i, ok := known[id]; return i, ok },
		InstrumentBySymbol: func(symbol string) (model.Instrument, bool) {
			if symbol == "ACME" {
				return known["1001"], true
			}
			return model.Instrument{}, false
		},
	}
}

func check(t *testing.T, doc source.Stored, unique bool) {
	t.Helper()
	recs, diff, err := sourcetest.Twice(etoro{}, doc, fuzzEnv())
	if diff != "" {
		t.Fatal(diff)
	}
	if err != nil {
		return
	}
	bad := sourcetest.Check(recs)
	if unique {
		// Two rows that say the same are two payments, each with its own id.
		ids := map[string]bool{}
		for _, x := range recs.Transactions {
			if ids[x.ExternalID] {
				bad = append(bad, "id "+x.ExternalID+" is used twice")
			}
			ids[x.ExternalID] = true
		}
	}
	if len(bad) > 0 {
		t.Fatalf("%d broken rules, first: %s", len(bad), bad[0])
	}
}

// FuzzNormalise feeds API answers, real-shaped and mangled, to the
// normaliser: it must never panic, must give the same records twice, and
// what it gives must keep the model's rules.
func FuzzNormalise(f *testing.F) {
	for _, s := range []struct {
		which uint8
		body  string
	}{
		{0, portfolioBody},
		{0, `{"clientPortfolio":{"credit":0,"positions":[],"mirrors":[]}}`},
		{0, `{"clientPortfolio":{"credit":0,"positions":[
		 {"positionID":41,"instrumentID":4004,"isBuy":true,"amount":12.8,"leverage":1,"units":1,"openRate":1000,"openDateTime":"2026-11-20T15:00:00Z","settlementTypeID":1,
		  "unrealizedPnL":{"pnL":0,"exposureInAccountCurrency":12.8,"closeRate":1000,"assetCurrencyId":666,"closeConversionRate":0.0128}},
		 {"positionID":43,"instrumentID":6006,"isBuy":true,"amount":107,"leverage":1,"units":1,"openRate":100,"openDateTime":"2026-11-20T15:00:00Z","settlementTypeID":1,
		  "unrealizedPnL":{"pnL":0,"exposureInAccountCurrency":107,"closeRate":100,"closeConversionRate":1.07}}]}}`},
		{1, `{"totalBalance":3790.2,"balances":[
			{"accountId":"a1","accountType":"Cash","balance":30.67,"currency":"EUR"},
			{"accountId":"a2","accountType":"Trading","balance":3757.1,"currency":"USD","equityDetails":{"available":147.5}}]}`},
		{2, `[
		 {"positionId":11,"instrumentId":1001,"isBuy":true,"leverage":1,"units":4.833252,"openRate":20.69,"openTimestamp":"2025-11-14T12:27:19.537Z","closeRate":25.83,"closeTimestamp":"2026-12-08T15:45:52.617Z","investment":100.0,"netProfit":24.84,"fees":0.5,"parentPositionId":0},
		 {"positionId":31,"instrumentId":3003,"isBuy":false,"leverage":10,"units":1,"openRate":2500,"openTimestamp":"2026-01-02T10:00:00Z","closeRate":2600,"closeTimestamp":"2026-01-03T10:00:00Z","investment":250,"netProfit":-100,"fees":0,"parentPositionId":555}]`},
		{3, `{"snapshots":[{"date":"2026-12-15","totalBalance":3700,"accountSnapshots":[{"accountId":"a2","accountType":"Trading","currency":"USD","total":3690.5}]},
			{"date":"2026-12-16","accountSnapshots":[{"accountType":"Trading","currency":"USD","total":3701.72},{"accountType":"Cash","currency":"EUR","total":30}]}]}`},
		{4, `{"results":[{"instrumentId":1001,"displayName":"Acme Corp","type":"Stocks","symbol":"ACME","exchangeId":4}],"pagination":{"hasNext":false}}`},
	} {
		f.Add(s.which, []byte(s.body))
	}
	f.Fuzz(func(t *testing.T, which uint8, content []byte) {
		check(t, source.Stored{ID: 1, Connection: "etoro", Endpoint: fuzzEndpoints[int(which)%len(fuzzEndpoints)], Content: content, FetchedAt: sourcetest.Fetched}, false)
	})
}

// Headers of the statement's sheets, as eToro writes them.
var (
	headActivity = []string{"Date", "Type", "Details", "Amount", "Units / Contracts", "Realized Equity Change", "Realized Equity", "Balance", "Position ID", "Asset type", "NWA"}
	headClosed   = []string{"Position ID", "Action", "Long / Short", "Amount", "Units / Contracts", "Open Date", "Close Date", "Leverage", "Spread Fees (USD)", "Market Spread (USD)",
		"Profit(USD)", "Profit(EUR)", "FX rate at open (USD)", "FX rate at close (USD)", "Open Rate", "Close Rate", "Take profit rate", "Stop loss rate",
		"Overnight Fees and Dividends", "Copied From", "Type", "ISIN", "Notes"}
	headHoldings = []string{"Snapshot Date", "Asset", "Position ID", "Direction", "Open Date", "Leverage", "Open Rate", "Units", "Current Rate", "Value in USD", "Value in EUR", "Type", "ISIN"}
	headPaid     = []string{"Date of Payment", "Instrument Name", "Net Dividend Received (USD)", "Withholding Tax Amount (USD)", "Position ID", "Type", "ISIN"}
)

// rowsOf turns "a|b|c\nd|e" into rows under a header.
func rowsOf(head []string, text string) [][]string {
	rows := [][]string{head}
	for _, line := range strings.Split(text, "\n") {
		if line != "" {
			rows = append(rows, strings.Split(line, "|"))
		}
	}
	return rows
}

func fuzzBook(activity, closed, holdings, paid string) []byte {
	return xlsxtest.Build(
		xlsxtest.Sheet{Name: sheetSummary, Rows: [][]string{{"Details"}, {"Start Date", "01/01/2026 00:00:00"}, {"End Date", "31/01/2026 23:59:59"}}},
		xlsxtest.Sheet{Name: sheetHoldings, Rows: rowsOf(headHoldings, holdings)},
		xlsxtest.Sheet{Name: sheetClosed, Rows: rowsOf(headClosed, closed)},
		xlsxtest.Sheet{Name: sheetActivity, Rows: rowsOf(headActivity, activity)},
		xlsxtest.Sheet{Name: sheetPaid, Rows: rowsOf(headPaid, paid)},
	)
}

const (
	seedClosed = "11|Acme Corp (ACME)|Long|100|5|05/01/2026 10:00:00|20/01/2026 15:30:00|1|0|0|10|9|-|-|20|22|0|0|0|-|Stocks|US0000000001\n" +
		"12|Voda Group (VOD.L)|Short|50|10|06/01/2026 10:00:00|21/01/2026 15:30:00|2|0|0|-5|-4.5|-|-|5|5.5|0|0|0|trader|CFD|GB0000000002\n" +
		"19|Gold (GOLD)|Long|10|1|06/01/2026 10:00:00|21/01/2026 15:30:00|1|0|0|1|1|-|-|10|11|0|0|0|-|Commodities|-"
	seedHoldings = "46022|World ETF|13|Long|07/01/2026 09:00:00|X1|50|4|52|208|190|ETF|IE0000000003"
	seedPaid     = "15/01/2026|Late Payer Inc|0.5|0|15|Stocks|US0000000005\n03/01/2026|Acme Old Corp|0.1||16|Stocks|US0000000009\n" +
		"22/01/2026|Acme Corp|0.7|0.3|11|Stocks|US0000000001\n22/01/2026|Acme Corp|0.7|0.3|11|Stocks|US0000000001\n23/01/2026|Acme Corp|0.35|0.15|11|Stocks|US0000000001"
	seedTrades = "05/01/2026 10:00:00|Open Position|ACME/USD|100|5|0|0|0|11|Stocks|0\n" +
		"20/01/2026 15:30:00|Position closed|ACME/USD|110|5|0|0|0|11|Stocks|0\n" +
		"06/01/2026 10:00:00|Open Position|VOD.l/GBX|50|10|0|0|0|12|CFD|0\n" +
		"21/01/2026 15:30:00|Position closed|VOD.l/GBX|45|10|0|0|0|12|CFD|0\n" +
		"07/01/2026 09:00:00|Open Position|WRLD.DE/EUR|200|4|0|0|0|13|ETF|0\n" +
		"08/01/2026 09:00:00|Open Position|MYST/USD|10|1|0|0|0|14|Stocks|0\n" +
		"21/01/2026 15:30:00|Position closed|XAU/USD|11|1|0|0|0|19|Commodities|0"
	seedMoney = "02/01/2026 09:00:00|Deposit|500.00 EUR CreditCard|550|-|0|0|0|-|-|0\n" +
		"02/01/2026 09:00:00|Deposit Conversion Fee|-|-2.5|-|0|0|0|-|-|0\n" +
		"10/01/2026 01:00:00|Dividend|ACME/USD|0.75|-|0|0|0|11|Stocks|0\n" +
		"10/01/2026 01:00:00|Dividend|ACME/USD|0.75|-|0|0|0|11|Stocks|0\n" +
		"22/01/2026 01:00:00|Dividend|ACME/USD|0.7|-|0|0|0|11|Stocks|0\n" +
		"11/01/2026 22:00:00|Overnight fee|Daily|-0.2|-|0|0|0|12|CFD|0\n" +
		"06/01/2026 10:00:01|SDRT|VOD.l/GBX|-0.25|-|0|0|0|12|CFD|0\n" +
		"05/01/2026 10:00:00|Opening and Closing Spread|ACME/USD|-1|-|-1|0|0|11|Stocks|0\n" +
		"05/01/2026 10:00:00|Opening and Closing Spread|ACME/USD|-1|-|0|0|0|11|Stocks|0\n" +
		"14/01/2026 12:00:00|Withdraw Request|-|-100|-|0|0|0|-|-|0\n" +
		"14/01/2026 12:00:00|Withdrawal Conversion Fee|-|-1|-|0|0|0|-|-|0\n" +
		"16/01/2026 12:00:00|Transfer: USD > EUR|EUR|-30|-|0|0|0|-|-|0\n" +
		"17/01/2026 08:00:00|corp action: Split|ACME/USD 2:1||-|0|0|0|11|Stocks|0\n" +
		"18/01/2026 08:00:00|Start Copy|trader|0|-|0|0|0|777|-|0\n" +
		"19/01/2026 08:00:00|Something New|-|1.5|-|0|0|0|-|-|0"
)

// FuzzStatement feeds account statements whose cells are made up to the
// statement reader: the sheets are a workbook as eToro writes one, each row
// a line of cells separated by "|".
func FuzzStatement(f *testing.F) {
	f.Add(seedTrades, seedClosed, seedHoldings, seedPaid)
	f.Add(seedMoney, seedClosed, seedHoldings, seedPaid)
	f.Add(seedTrades+"\n"+seedMoney, "", "", "")
	f.Add("", "", "", "")
	f.Fuzz(func(t *testing.T, activity, closed, holdings, paid string) {
		check(t, source.Stored{ID: 1, Connection: "etoro", Endpoint: endpointStatement, Content: fuzzBook(activity, closed, holdings, paid)}, true)
	})
}

// FuzzStatementFile feeds the bytes of a workbook, mangled, to the
// statement reader and to Import.
func FuzzStatementFile(f *testing.F) {
	f.Add(fuzzBook(seedTrades, seedClosed, seedHoldings, seedPaid))
	f.Add(fuzzBook(seedMoney, "", "", ""))
	f.Fuzz(func(t *testing.T, content []byte) {
		check(t, source.Stored{ID: 1, Connection: "etoro", Endpoint: endpointStatement, Content: content}, true)
		_, _ = etoro{}.Import("statement.xlsx", content)
	})
}
