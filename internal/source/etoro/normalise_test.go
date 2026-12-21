package etoro

import (
	"strings"
	"testing"
	"time"

	"github.com/johnbuluba/stonksnitch/internal/model"
	"github.com/johnbuluba/stonksnitch/internal/source"
)

var fetched = time.Date(2026, 12, 17, 10, 5, 0, 0, time.UTC)

var known = map[string]model.Instrument{
	"1001": {ExternalID: "1001", Symbol: "ACME", Name: "Acme Corp", Type: "Stocks"},
	"2002": {ExternalID: "2002", Symbol: "WRLD", Name: "World ETF", Type: "ETF"},
	"3003": {ExternalID: "3003", Symbol: "GOLD", Name: "Gold", Type: "Commodity"},
	"4004": {ExternalID: "4004", Symbol: "PENC.L", Name: "Pence plc", Type: "Stocks"},
	"5005": {ExternalID: "5005", Symbol: "DOLL.L", Name: "Dollar Line ETF", Type: "ETF"},
	"6006": {ExternalID: "6006", Symbol: "EURO.DE", Name: "Euro AG", Type: "Stocks"},
	"7007": {ExternalID: "7007", Symbol: "0001.HK", Name: "Harbour Ltd", Type: "Stocks"},
}

func norm(t *testing.T, endpoint, body string) model.Records {
	t.Helper()
	env := source.Env{Instrument: func(id string) (model.Instrument, bool) { i, ok := known[id]; return i, ok }}
	recs, err := etoro{}.Normalise(source.Stored{Connection: "etoro", Endpoint: endpoint, Content: []byte(body), FetchedAt: fetched}, env)
	if err != nil {
		t.Fatalf("Normalise(%s): %v", endpoint, err)
	}
	return recs
}

// An invented portfolio in the real shape: one real stock, one leveraged
// long contract, one short contract, and a copy holding one position and
// some idle cash.
const portfolioBody = `{"clientPortfolio":{"credit":267.5,"bonusCredit":0,"positions":[
 {"positionID":11,"instrumentID":1001,"isBuy":true,"amount":100,"leverage":1,"units":2.5,"openRate":40,"openDateTime":"2026-11-20T15:33:15.707Z","settlementTypeID":1,"mirrorID":0,
  "unrealizedPnL":{"pnL":10.5,"exposureInAccountCurrency":110.5,"marginInAccountCurrency":100,"closeRate":44.2}},
 {"positionID":12,"instrumentID":3003,"isBuy":true,"amount":1000,"leverage":5,"units":2,"openRate":2500,"openDateTime":"2026-12-01T09:00:00Z","settlementTypeID":0,"mirrorID":0,
  "unrealizedPnL":{"pnL":120,"exposureInAccountCurrency":5600,"marginInAccountCurrency":1000,"closeRate":2800}},
 {"positionID":13,"instrumentID":1001,"isBuy":false,"amount":200,"leverage":2,"units":10,"openRate":40,"openDateTime":"2026-12-02T09:00:00Z","settlementTypeID":0,"mirrorID":0,
  "unrealizedPnL":{"pnL":-42,"exposureInAccountCurrency":442,"marginInAccountCurrency":200,"closeRate":44.2}}],
 "mirrors":[{"mirrorID":77,"parentUsername":"some_trader","availableAmount":300,"positions":[
  {"positionId":21,"instrumentId":2002,"isBuy":true,"amount":1700,"leverage":1,"units":17,"openRate":100,"openDateTime":"2026-10-01T09:00:00Z","settlementTypeID":1,"mirrorID":77,
   "unrealizedPnL":{"pnL":90,"exposureInAccountCurrency":1790,"closeRate":105.29}},
  {"positionID":22,"instrumentID":9999,"isBuy":true,"amount":10,"leverage":1,"units":1,"openRate":10,"openDateTime":"2026-10-02T09:00:00Z","settlementTypeID":1,"mirrorID":77,
   "unrealizedPnL":{"pnL":0,"closeRate":10}}]}]}}`

func TestNormalisePortfolio(t *testing.T) {
	recs := norm(t, "portfolio", portfolioBody)
	if len(recs.Snapshots) != 1 || recs.Snapshots[0].Account != "trading" || recs.Snapshots[0].Date.Format(time.DateOnly) != "2026-12-17" {
		t.Fatalf("snapshots %+v", recs.Snapshots)
	}
	if len(recs.Positions) != 5 {
		t.Fatalf("%d positions", len(recs.Positions))
	}
	stock, long, short, copied, unknown := recs.Positions[0], recs.Positions[1], recs.Positions[2], recs.Positions[3], recs.Positions[4]
	if stock.Symbol != "ACME" || stock.AssetClass != model.Stock || stock.Equity.String() != "110.5" || stock.Exposure.String() != "110.5" ||
		stock.Quantity.String() != "2.5" || stock.Price.String() != "44.2" || stock.Currency != "USD" || stock.Side != "long" || stock.CopiedFrom != "" {
		t.Errorf("stock %+v", stock)
	}
	// 5x leverage: 1000 put in and 120 up is worth 1120, however large the exposure.
	if long.AssetClass != model.CFD || long.Leverage != 5 || long.Equity.String() != "1120" || long.Exposure.String() != "5600" {
		t.Errorf("leveraged contract %+v", long)
	}
	if short.AssetClass != model.CFD || short.Side != "short" || short.Equity.String() != "158" || short.Exposure.String() != "442" {
		t.Errorf("short contract %+v", short)
	}
	if copied.CopiedFrom != "some_trader" || copied.Symbol != "WRLD" || copied.AssetClass != model.ETF || copied.Equity.String() != "1790" {
		t.Errorf("copied position (camelCase ids) %+v", copied)
	}
	if unknown.Symbol != "#9999" || unknown.AssetClass != model.OtherAsset || unknown.Exposure.String() != "10" {
		t.Errorf("position of an undescribed instrument %+v", unknown)
	}
	if len(recs.Cash) != 2 || recs.Cash[0].Bucket != "available" || recs.Cash[0].Amount.String() != "267.5" ||
		recs.Cash[1].Bucket != "copy:some_trader" || recs.Cash[1].CopiedFrom != "some_trader" || recs.Cash[1].Amount.String() != "300" {
		t.Errorf("cash %+v", recs.Cash)
	}
	// 110.5 + 1120 + 158 + 1790 + 10 + 267.5 + 300
	if len(recs.Totals) != 1 || recs.Totals[0].Computed.Decimal.String() != "3756" || recs.Totals[0].Broker.Valid || recs.Totals[0].Currency != "USD" {
		t.Errorf("total %+v", recs.Totals)
	}
	var open model.Transaction
	for _, x := range recs.Transactions {
		if x.ExternalID == "13:open" {
			open = x
		}
	}
	if len(recs.Transactions) != 5 || open.Type != model.Sell || open.Amount.Decimal.String() != "-200" || open.Price.Decimal.String() != "40" ||
		!open.Time.Equal(time.Date(2026, 12, 2, 9, 0, 0, 0, time.UTC)) {
		t.Errorf("%d open rows; short open %+v", len(recs.Transactions), open)
	}
	if !recs.Transactions[3].Copied || recs.Transactions[0].Copied {
		t.Error("copied flag wrong on the open rows")
	}
}

func TestNormaliseEmptyPortfolioIsFlagged(t *testing.T) {
	if recs := norm(t, "portfolio", `{"clientPortfolio":{"credit":0,"positions":[],"mirrors":[]}}`); len(recs.Empty) != 1 {
		t.Errorf("%+v", recs)
	}
}

func TestNormaliseBalances(t *testing.T) {
	recs := norm(t, "balances", `{"totalBalance":3790.2,"balances":[
		{"accountId":"a1","accountType":"Cash","balance":30.67,"currency":"EUR"},
		{"accountId":"a2","accountType":"Trading","balance":3757.1,"currency":"USD","equityDetails":{"available":147.5}}]}`)
	if len(recs.Totals) != 2 {
		t.Fatalf("totals %+v", recs.Totals)
	}
	cash, trading := recs.Totals[0], recs.Totals[1]
	if trading.Account != "trading" || trading.Broker.Decimal.String() != "3757.1" || trading.Computed.Valid || trading.Currency != "USD" {
		t.Errorf("trading total %+v", trading)
	}
	if cash.Account != "cash" || cash.Currency != "EUR" || cash.Broker.Decimal.String() != "30.67" || !cash.Computed.Valid {
		t.Errorf("cash account total %+v", cash)
	}
	// Only the money account is described completely by this answer.
	if len(recs.Snapshots) != 1 || recs.Snapshots[0].Account != "cash" || len(recs.Cash) != 1 || recs.Cash[0].Amount.String() != "30.67" {
		t.Errorf("snapshots %+v cash %+v", recs.Snapshots, recs.Cash)
	}
}

func TestNormaliseTradeHistory(t *testing.T) {
	recs := norm(t, "trade_history", `[
	 {"positionId":11,"instrumentId":1001,"isBuy":true,"leverage":1,"units":4.833252,"openRate":20.69,"openTimestamp":"2025-11-14T12:27:19.537Z","closeRate":25.83,"closeTimestamp":"2026-12-08T15:45:52.617Z","investment":100.0,"netProfit":24.84,"fees":0.5,"parentPositionId":0},
	 {"positionId":31,"instrumentId":3003,"isBuy":false,"leverage":10,"units":1,"openRate":2500,"openTimestamp":"2026-01-02T10:00:00Z","closeRate":2600,"closeTimestamp":"2026-01-03T10:00:00Z","investment":250,"netProfit":-100,"fees":0,"parentPositionId":555}]`)
	if len(recs.Transactions) != 4 {
		t.Fatalf("%d rows", len(recs.Transactions))
	}
	open, cls, shortOpen, shortClose := recs.Transactions[0], recs.Transactions[1], recs.Transactions[2], recs.Transactions[3]
	// The open row has the same id as the one made while the position was open.
	if open.ExternalID != "11:open" || open.Type != model.Buy || open.Amount.Decimal.String() != "-100" || open.Price.Decimal.String() != "20.69" || open.AssetClass != model.Stock {
		t.Errorf("open %+v", open)
	}
	if cls.ExternalID != "11:close" || cls.Type != model.Sell || cls.Amount.Decimal.String() != "124.84" || cls.Fee.Valid ||
		!cls.Time.Equal(time.Date(2026, 12, 8, 15, 45, 52, 617000000, time.UTC)) || cls.Copied {
		t.Errorf("close %+v", cls)
	}
	if shortOpen.Type != model.Sell || shortClose.Type != model.Buy || shortOpen.AssetClass != model.CFD || shortClose.Amount.Decimal.String() != "150" || !shortOpen.Copied {
		t.Errorf("short %+v / %+v", shortOpen, shortClose)
	}
}

func TestNormaliseBalanceHistoryAndInstruments(t *testing.T) {
	recs := norm(t, "balance_history", `{"snapshots":[{"date":"2026-12-15","totalBalance":3700,"accountSnapshots":[{"accountId":"a2","accountType":"Trading","currency":"USD","total":3690.5}]},
		{"date":"2026-12-16","accountSnapshots":[{"accountType":"Trading","currency":"USD","total":3701.72},{"accountType":"Cash","currency":"EUR","total":30}]}]}`)
	if len(recs.Totals) != 3 || recs.Totals[0].Broker.Decimal.String() != "3690.5" || recs.Totals[0].Source != model.FromHistory ||
		recs.Totals[0].Date.Format(time.DateOnly) != "2026-12-15" || recs.Totals[2].Account != "cash" {
		t.Errorf("totals %+v", recs.Totals)
	}
	ins := norm(t, "instruments", `{"results":[{"instrumentId":1001,"displayName":"Acme Corp","type":"Stocks","symbol":"ACME","exchangeId":4}],"pagination":{"hasNext":false}}`)
	if len(ins.Instruments) != 1 || ins.Instruments[0] != (model.Instrument{ExternalID: "1001", Symbol: "ACME", Name: "Acme Corp", Type: "Stocks"}) {
		t.Errorf("instruments %+v", ins.Instruments)
	}
}

func TestNormaliseBadShapes(t *testing.T) {
	for endpoint, body := range map[string]string{
		"portfolio":     `{"nothing":1}`,
		"trade_history": `[{"positionId":1,"units":"lots","openRate":1,"closeRate":1,"investment":1,"netProfit":0,"fees":0,"openTimestamp":"2026-01-02T10:00:00Z","closeTimestamp":"2026-01-02T10:00:00Z"}]`,
	} {
		if _, err := (etoro{}).Normalise(source.Stored{Endpoint: endpoint, Content: []byte(body), FetchedAt: fetched}, source.Env{}); err == nil {
			t.Errorf("%s: no error for %s", endpoint, body)
		}
	}
}

func TestNormaliseMissingValueFailsTheDocument(t *testing.T) {
	for _, drop := range []string{`"amount":100,`, `"isBuy":true,`, `"pnL":10.5,`, `"credit":267.5,`} {
		broken := strings.Replace(portfolioBody, drop, "", 1)
		if _, err := (etoro{}).Normalise(source.Stored{Endpoint: "portfolio", FetchedAt: fetched, Content: []byte(broken)}, source.Env{}); err == nil {
			t.Errorf("no error without %s", drop)
		}
	}
}

func TestNormaliseDescribesInstruments(t *testing.T) {
	cases := map[model.Instrument]model.InstrumentRef{
		{Symbol: "ACME", Name: "Acme", Type: "Stocks"}:  {Ticker: "ACME", Market: "US", Name: "Acme", Kind: model.Stock},
		{Symbol: "VOD.L", Name: "Voda", Type: "Stocks"}: {Ticker: "VOD", Market: "GB", Name: "Voda", Kind: model.Stock},
		{Symbol: "01211.HK", Type: "Stocks"}:            {Ticker: "01211", Market: "HK", Kind: model.Stock},
		{Symbol: "BRK.B", Type: "Stocks"}:               {Ticker: "BRK.B", Market: "US", Kind: model.Stock},
		{Symbol: "IS0D.DE", Type: "ETF"}:                {Ticker: "IS0D", Market: "DE", Kind: model.ETF},
		{Symbol: "BTC", Type: "Crypto"}:                 {Ticker: "BTC", Market: "CRYPTO", Kind: model.Crypto},
		{Symbol: "#9999"}:                               {},
	}
	for in, want := range cases {
		if got := instrumentOf(in); got != want {
			t.Errorf("instrumentOf(%q) = %+v, want %+v", in.Symbol, got, want)
		}
	}
	// A contract on a share is the share, held as a contract.
	recs := norm(t, "portfolio", portfolioBody)
	cfd := recs.Positions[2]
	if cfd.Form != model.FormContract || cfd.AssetClass != model.CFD || cfd.Instrument.Kind != model.Stock || cfd.Instrument.Ticker != "ACME" {
		t.Errorf("contract %+v", cfd)
	}
	if recs.Positions[0].Form != model.FormAsset || recs.Positions[0].Instrument.Ticker != "ACME" {
		t.Errorf("share %+v", recs.Positions[0])
	}
}

// eToro values every position in dollars but quotes its price in the
// listing's currency, which it names by number (666 is pence); a position
// without the number has its currency read from its conversion rate.
func TestPricesAreInTheListingsCurrency(t *testing.T) {
	recs := norm(t, "portfolio", `{"clientPortfolio":{"credit":0,"positions":[
	 {"positionID":41,"instrumentID":4004,"isBuy":true,"amount":12.8,"leverage":1,"units":1,"openRate":1000,"openDateTime":"2026-11-20T15:00:00Z","settlementTypeID":1,
	  "unrealizedPnL":{"pnL":0,"exposureInAccountCurrency":12.8,"closeRate":1000,"assetCurrencyId":666,"closeConversionRate":0.0128}},
	 {"positionID":42,"instrumentID":5005,"isBuy":true,"amount":123,"leverage":1,"units":1,"openRate":123,"openDateTime":"2026-11-20T15:00:00Z","settlementTypeID":1,
	  "unrealizedPnL":{"pnL":0,"exposureInAccountCurrency":123,"closeRate":123,"assetCurrencyId":1,"closeConversionRate":1}},
	 {"positionID":43,"instrumentID":6006,"isBuy":true,"amount":107,"leverage":1,"units":1,"openRate":100,"openDateTime":"2026-11-20T15:00:00Z","settlementTypeID":1,
	  "unrealizedPnL":{"pnL":0,"exposureInAccountCurrency":107,"closeRate":100,"closeConversionRate":1.07}},
	 {"positionID":44,"instrumentID":7007,"isBuy":true,"amount":12.8,"leverage":1,"units":1,"openRate":100,"openDateTime":"2026-11-20T15:00:00Z","settlementTypeID":1,
	  "unrealizedPnL":{"pnL":0,"exposureInAccountCurrency":12.8,"closeRate":100,"assetCurrencyId":32,"closeConversionRate":0.128}},
	 {"positionID":45,"instrumentID":1001,"isBuy":true,"amount":40,"leverage":1,"units":1,"openRate":40,"openDateTime":"2026-11-20T15:00:00Z","settlementTypeID":1,
	  "unrealizedPnL":{"pnL":0,"exposureInAccountCurrency":40,"closeRate":40}}],"mirrors":[]}}`)
	want := map[string]string{"41": "GBX", "42": "USD", "43": "EUR", "44": "HKD", "45": "USD"}
	for _, p := range recs.Positions {
		if p.PriceCurrency != want[p.Key] || p.Currency != "USD" {
			t.Errorf("position %s (%s): price in %q, value in %q; want price in %q, value in USD", p.Key, p.Symbol, p.PriceCurrency, p.Currency, want[p.Key])
		}
	}
	for _, x := range recs.Transactions {
		if k := strings.TrimSuffix(x.ExternalID, ":open"); x.PriceCurrency != want[k] {
			t.Errorf("opening of %s: price in %q, want %q", k, x.PriceCurrency, want[k])
		}
	}
}

// The history names no currency: a trade's own amounts give its rate at
// opening, which is exactly 1 for a dollar line and otherwise the
// listing's currency, pence or pounds by size.
func TestTradeHistoryPricesAreInTheListingsCurrency(t *testing.T) {
	recs := norm(t, "trade_history", `[
	 {"positionId":51,"instrumentId":4004,"isBuy":true,"leverage":1,"units":10,"openRate":1000,"openTimestamp":"2025-11-14T12:00:00Z","closeRate":1100,"closeTimestamp":"2026-12-08T15:00:00Z","investment":128,"netProfit":12.8,"fees":0,"parentPositionId":0},
	 {"positionId":52,"instrumentId":5005,"isBuy":true,"leverage":1,"units":2,"openRate":100,"openTimestamp":"2025-11-14T12:00:00Z","closeRate":110,"closeTimestamp":"2026-12-08T15:00:00Z","investment":200,"netProfit":20,"fees":0,"parentPositionId":0},
	 {"positionId":53,"instrumentId":6006,"isBuy":true,"leverage":2,"units":2,"openRate":100,"openTimestamp":"2025-11-14T12:00:00Z","closeRate":110,"closeTimestamp":"2026-12-08T15:00:00Z","investment":107,"netProfit":20,"fees":0,"parentPositionId":0},
	 {"positionId":54,"instrumentId":1001,"isBuy":true,"leverage":1,"units":1,"openRate":40,"openTimestamp":"2025-11-14T12:00:00Z","closeRate":44,"closeTimestamp":"2026-12-08T15:00:00Z","investment":40,"netProfit":4,"fees":0,"parentPositionId":0}]`)
	want := map[string]string{"51": "GBX", "52": "USD", "53": "EUR", "54": "USD"}
	for _, x := range recs.Transactions {
		k := strings.Split(x.ExternalID, ":")[0]
		if x.PriceCurrency != want[k] || x.Currency != "USD" {
			t.Errorf("%s: price in %q, amount in %q; want price in %q, amount in USD", x.ExternalID, x.PriceCurrency, x.Currency, want[k])
		}
	}
}

// A balance that names no account or currency is left out, and counted:
// it would be cash of no account.
func TestABalanceWithoutItsAccountIsLeftOut(t *testing.T) {
	recs := norm(t, "balances", `{"balances":[{"balance":5,"currency":"EUR"},{"accountType":"Cash","balance":3},
		{"accountType":"Cash","balance":2,"currency":"EUR"}]}`)
	if len(recs.Totals) != 1 || recs.Totals[0].Account != "cash" || recs.Skipped["balance without its account or currency"] != 2 {
		t.Errorf("totals %+v, skipped %v", recs.Totals, recs.Skipped)
	}
	hist := norm(t, "balance_history", `{"snapshots":[{"date":"2026-12-15","accountSnapshots":[{"currency":"USD","total":1},{"accountType":"Trading","currency":"USD","total":2}]}]}`)
	if len(hist.Totals) != 1 || hist.Skipped["balance without its account or currency"] != 1 {
		t.Errorf("history totals %+v, skipped %v", hist.Totals, hist.Skipped)
	}
}

// eToro's leverage is a whole number; anything less than 1 is none.
func TestALeverageBelowOneIsNone(t *testing.T) {
	recs := norm(t, "portfolio", `{"clientPortfolio":{"credit":0,"positions":[{"positionID":1,"instrumentID":1001,"isBuy":true,"amount":1,"leverage":0.5,"units":1,"openRate":1,"unrealizedPnL":{"pnL":0,"closeRate":1}}]}}`)
	if len(recs.Positions) != 1 || recs.Positions[0].Leverage != 1 {
		t.Errorf("positions %+v", recs.Positions)
	}
}
