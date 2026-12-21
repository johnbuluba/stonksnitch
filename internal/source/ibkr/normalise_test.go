package ibkr

import (
	"github.com/shopspring/decimal"
	"strings"
	"testing"
	"time"

	"github.com/johnbuluba/stonksnitch/internal/model"
	"github.com/johnbuluba/stonksnitch/internal/source"
)

// An invented statement in the shape IBKR really sends.
const fullStatement = `<FlexQueryResponse queryName="q" type="AF"><FlexStatements count="1">
<FlexStatement accountId="U0000000" fromDate="20261201" toDate="20261216" whenGenerated="20261217;055911">
<EquitySummaryInBase>
<EquitySummaryByReportDateInBase accountId="U0000000" currency="EUR" reportDate="20261215" cash="20" stock="1000" total="1020"/>
<EquitySummaryByReportDateInBase accountId="U0000000" currency="EUR" reportDate="20261216" cash="30" stock="1110" total="1140"/>
</EquitySummaryInBase>
<CashReport>
<CashReportCurrency accountId="U0000000" currency="BASE_SUMMARY" endingCash="30"/>
<CashReportCurrency accountId="U0000000" currency="EUR" endingCash="12"/>
<CashReportCurrency accountId="U0000000" currency="USD" endingCash="20"/>
<CashReportCurrency accountId="U0000000" currency="CHF" endingCash="0"/>
</CashReport>
<OpenPositions>
<OpenPosition accountId="U0000000" currency="USD" fxRateToBase="0.9" assetCategory="STK" subCategory="COMMON" symbol="ACME" description="ACME CORP" conid="111" isin="US0000000001" reportDate="20261216" position="10" markPrice="100" positionValue="1000" costBasisMoney="800" fifoPnlUnrealized="200" side="Long" levelOfDetail="SUMMARY"/>
<OpenPosition accountId="U0000000" currency="EUR" fxRateToBase="1" assetCategory="STK" subCategory="ETF" symbol="WRLD" description="WORLD ETF" conid="222" isin="IE0000000002" reportDate="20261216" position="3" markPrice="70" positionValue="210" costBasisMoney="200" fifoPnlUnrealized="10" side="Long" levelOfDetail="SUMMARY"/>
</OpenPositions>
<Trades>
<Trade accountId="U0000000" currency="USD" assetCategory="STK" symbol="ACME" description="ACME CORP" isin="US0000000001" tradeID="9001" transactionID="5001" dateTime="20261210;093000" quantity="10" tradePrice="80" proceeds="-800" ibCommission="-1.5" ibCommissionCurrency="USD" netCash="-801.5" buySell="BUY" levelOfDetail="EXECUTION"/>
<Trade accountId="U0000000" currency="USD" assetCategory="CASH" symbol="EUR.USD" description="EUR.USD" isin="" tradeID="9002" transactionID="5002" dateTime="20261209;170000" quantity="500" tradePrice="1.1" proceeds="-550" ibCommission="-2" ibCommissionCurrency="EUR" netCash="0" buySell="BUY" levelOfDetail="EXECUTION"/>
<Trade accountId="U0000000" currency="USD" assetCategory="STK" symbol="ACME" tradeID="9001" transactionID="" dateTime="20261210;093000" quantity="10" buySell="BUY" levelOfDetail="ORDER"/>
</Trades>
<CashTransactions>
<CashTransaction accountId="U0000000" currency="USD" symbol="ACME" isin="US0000000001" description="ACME CASH DIVIDEND" dateTime="20261211;202000" amount="5" type="Dividends" transactionID="6001"/>
<CashTransaction accountId="U0000000" currency="USD" symbol="ACME" isin="US0000000001" description="ACME TAX" dateTime="20261211;202000" amount="-0.75" type="Withholding Tax" transactionID="6002"/>
<CashTransaction accountId="U0000000" currency="EUR" description="DEPOSIT" dateTime="20261201" amount="1000" type="Deposits/Withdrawals" transactionID="6003"/>
<CashTransaction accountId="U0000000" currency="EUR" description="OUT" dateTime="20261202" amount="-100" type="Deposits/Withdrawals" transactionID="6004"/>
<CashTransaction accountId="U0000000" currency="EUR" description="NEW THING" dateTime="20261203" amount="-1" type="Something New" transactionID="6005"/>
</CashTransactions>
<CorporateActions/><Transfers/>
</FlexStatement></FlexStatements></FlexQueryResponse>`

func normaliseText(t *testing.T, xml string) model.Records {
	t.Helper()
	recs, err := ibkr{}.Normalise(source.Stored{ID: 1, Connection: "ibkr", Endpoint: "flex", Content: []byte(xml)}, source.Env{})
	if err != nil {
		t.Fatalf("Normalise: %v", err)
	}
	return recs
}

func TestNormalisePositionsCashAndTotals(t *testing.T) {
	recs := normaliseText(t, fullStatement)
	day := time.Date(2026, 12, 16, 0, 0, 0, 0, time.UTC)
	if len(recs.Snapshots) != 1 || recs.Snapshots[0].Account != "U0000000" || !recs.Snapshots[0].Date.Equal(day) {
		t.Fatalf("snapshots %+v", recs.Snapshots)
	}
	if len(recs.Positions) != 2 {
		t.Fatalf("%d positions", len(recs.Positions))
	}
	p := recs.Positions[0]
	if p.Symbol != "ACME" || p.ISIN != "US0000000001" || p.AssetClass != model.Stock || p.Currency != "USD" ||
		p.Quantity.String() != "10" || p.Price.String() != "100" || p.Equity.String() != "1000" || p.Exposure.String() != "1000" ||
		p.Cost.Decimal.String() != "800" || p.UnrealisedPnL.Decimal.String() != "200" || p.Side != "long" || p.Leverage != 1 {
		t.Errorf("position %+v", p)
	}
	if recs.Positions[1].AssetClass != model.ETF {
		t.Errorf("ETF asset class %q", recs.Positions[1].AssetClass)
	}
	// Cash per real currency, zero balances and the base summary left out.
	if len(recs.Cash) != 2 || recs.Cash[0].Currency != "EUR" || recs.Cash[0].Amount.String() != "12" || recs.Cash[1].Currency != "USD" {
		t.Errorf("cash %+v", recs.Cash)
	}
	// One total per day of the equity summary; the snapshot day also has
	// what was read: 1000*0.9 + 210*1 + 30 = 1140, equal to IBKR's figure.
	if len(recs.Totals) != 2 {
		t.Fatalf("%d totals", len(recs.Totals))
	}
	hist, snap := recs.Totals[0], recs.Totals[1]
	if hist.Source != model.FromHistory || hist.Broker.Decimal.String() != "1020" || hist.Computed.Valid || hist.Currency != "EUR" {
		t.Errorf("history total %+v", hist)
	}
	if snap.Source != model.FromSnapshot || snap.Broker.Decimal.String() != "1140" || !snap.Computed.Valid || !snap.Computed.Decimal.Equal(snap.Broker.Decimal) {
		t.Errorf("snapshot total %+v (computed %s)", snap, snap.Computed.Decimal)
	}
}

func TestNormaliseTransactions(t *testing.T) {
	recs := normaliseText(t, fullStatement)
	byID := map[string]model.Transaction{}
	for _, x := range recs.Transactions {
		byID[x.ExternalID] = x
	}
	if len(recs.Transactions) != 7 {
		t.Fatalf("%d transactions, want 7 (the ORDER-level row is not one)", len(recs.Transactions))
	}
	buy := byID["5001"]
	// 09:30 in New York in December is 14:30 UTC.
	if buy.Type != model.Buy || !buy.Time.Equal(time.Date(2026, 12, 10, 14, 30, 0, 0, time.UTC)) || buy.Quantity.Decimal.String() != "10" ||
		buy.Price.Decimal.String() != "80" || buy.Amount.Decimal.String() != "-800" || buy.Fee.Decimal.String() != "1.5" || buy.FeeCurrency != "USD" || buy.AssetClass != model.Stock {
		t.Errorf("buy %+v", buy)
	}
	if fx := byID["5002"]; fx.Type != model.FX || fx.AssetClass != model.Currency || fx.Symbol != "EUR.USD" {
		t.Errorf("fx %+v", fx)
	}
	want := map[string]string{"6001": model.Dividend, "6002": model.WHT, "6003": model.Deposit, "6004": model.Withdrawal, "6005": model.Other}
	for id, typ := range want {
		if byID[id].Type != typ {
			t.Errorf("%s: type %q, want %q", id, byID[id].Type, typ)
		}
	}
	if byID["6005"].BrokerType != "Something New" || recs.Unknown != 1 {
		t.Errorf("unknown row: %+v, Unknown=%d", byID["6005"], recs.Unknown)
	}
	if !byID["6003"].Time.Equal(time.Date(2026, 12, 1, 5, 0, 0, 0, time.UTC)) {
		t.Errorf("date-only time %v", byID["6003"].Time)
	}
}

func TestNormaliseStatementWithoutPositionSections(t *testing.T) {
	recs := normaliseText(t, `<FlexQueryResponse><FlexStatements><FlexStatement accountId="U0000000" fromDate="20261201" toDate="20261216"><Trades/></FlexStatement></FlexStatements></FlexQueryResponse>`)
	if len(recs.Snapshots) != 0 || len(recs.Empty) != 0 {
		t.Errorf("a statement without position or cash sections made a snapshot: %+v", recs)
	}
}

func TestNormaliseEmptyAccount(t *testing.T) {
	recs := normaliseText(t, `<FlexQueryResponse><FlexStatements><FlexStatement accountId="U0000000" fromDate="20261201" toDate="20261216"><OpenPositions/><CashReport><CashReportCurrency currency="BASE_SUMMARY" endingCash="0"/></CashReport></FlexStatement></FlexStatements></FlexQueryResponse>`)
	if len(recs.Snapshots) != 1 || len(recs.Empty) != 1 {
		t.Errorf("empty account: %+v", recs)
	}
}

func TestNormaliseBadNumber(t *testing.T) {
	bad := strings.Replace(fullStatement, `positionValue="1000"`, `positionValue="a lot"`, 1)
	_, err := ibkr{}.Normalise(source.Stored{Content: []byte(bad)}, source.Env{})
	if err == nil || !strings.Contains(err.Error(), "positionValue") || !strings.Contains(err.Error(), "ACME") {
		t.Errorf("err = %v", err)
	}
}

// A value the total depends on must be there: read as zero it would make
// the total silently wrong.
func TestNormaliseMissingValueFailsTheDocument(t *testing.T) {
	for _, attr := range []string{` positionValue="1000"`, ` fxRateToBase="0.9"`, ` endingCash="30"`} {
		broken := strings.Replace(fullStatement, attr, "", 1)
		if _, err := (ibkr{}).Normalise(source.Stored{Content: []byte(broken)}, source.Env{}); err == nil {
			t.Errorf("no error without%s", attr)
		}
	}
}

// One odd row must not cost the day's positions.
func TestNormaliseUndatableRowIsKeptAsOther(t *testing.T) {
	odd := strings.Replace(fullStatement, `<CorporateActions/>`,
		`<CorporateActions><CorporateAction accountId="U0000000" symbol="ACME" description="SPLIT 2 FOR 1" type="FS" quantity="10" dateTime="some day" transactionID="7001"/></CorporateActions>`, 1)
	odd = strings.Replace(odd, `dateTime="20261203" amount="-1"`, `dateTime="" amount="-1"`, 1)
	recs := normaliseText(t, odd)
	if len(recs.Positions) != 2 || len(recs.Transactions) != 8 {
		t.Fatalf("%d positions, %d transactions", len(recs.Positions), len(recs.Transactions))
	}
	for _, x := range recs.Transactions {
		if x.ExternalID == "7001" || x.ExternalID == "6005" {
			if x.Type != model.Other || x.Time.Format(time.DateOnly) != "2026-12-16" {
				t.Errorf("%s: type %s on %s", x.ExternalID, x.Type, x.Time.Format(time.DateOnly))
			}
		}
	}
	if recs.Unknown != 2 {
		t.Errorf("unknown %d", recs.Unknown)
	}
}

func TestNormaliseDescribesInstruments(t *testing.T) {
	with := strings.Replace(fullStatement, `symbol="ACME" description="ACME CORP" conid="111"`, `symbol="ACME" description="ACME CORP" conid="111" listingExchange="NASDAQ"`, 1)
	recs := normaliseText(t, with)
	got := recs.Positions[0].Instrument
	want := model.InstrumentRef{Key: "111", ISIN: "US0000000001", Ticker: "ACME", Market: "US", Name: "ACME CORP", Kind: model.Stock, Currency: "USD"}
	if got != want || recs.Positions[0].Form != model.FormAsset {
		t.Errorf("instrument %+v form %q", got, recs.Positions[0].Form)
	}
	for _, x := range recs.Transactions {
		if x.Type == model.FX && x.Instrument.Known() {
			t.Errorf("a currency conversion names an instrument: %+v", x.Instrument)
		}
		if x.ExternalID == "6001" && x.Instrument.ISIN != "US0000000001" {
			t.Errorf("the dividend does not name its share: %+v", x.Instrument)
		}
	}
	if model.Ticker("brk b") != "BRK.B" || model.Ticker("BRK-B") != "BRK.B" {
		t.Error("share classes are not spelled alike")
	}
}

// A split and a transfer of shares name what they are about, so that the
// shares they move can be followed; a transfer of shares carries their
// value, which is money brought into or taken out of the account.
func TestNormaliseCorporateActionsAndTransfersKeepTheirInstrument(t *testing.T) {
	with := strings.Replace(fullStatement, `<CorporateActions/><Transfers/>`,
		`<CorporateActions><CorporateAction accountId="U0000000" assetCategory="STK" symbol="ACME" isin="US0000000001" conid="111" currency="USD" description="ACME SPLIT 4 FOR 1" type="FS" quantity="30" dateTime="20261202;000000" transactionID="7001"/></CorporateActions>`+
			`<Transfers><Transfer accountId="U0000000" assetCategory="STK" symbol="WIDG" isin="US0000000002" conid="222" currency="USD" description="WIDGET CO" type="ACATS" direction="IN" quantity="5" positionAmount="500" cashTransfer="0" dateTime="20261202;100000" transactionID="7002"/></Transfers>`, 1)
	recs := normaliseText(t, with)
	byID := map[string]model.Transaction{}
	for _, x := range recs.Transactions {
		byID[x.ExternalID] = x
	}
	split, moved := byID["7001"], byID["7002"]
	if split.Type != model.CorpAction || split.Instrument.Key != "111" || split.Instrument.ISIN != "US0000000001" {
		t.Errorf("split %+v", split)
	}
	decimalIs(t, "split quantity", split.Quantity, "30")
	if moved.Type != model.Transfer || moved.Instrument.Key != "222" {
		t.Errorf("transfer %+v", moved)
	}
	decimalIs(t, "transfer amount", moved.Amount, "500")
}

// The same statement gives the same rows in the same order, every time.
func TestNormaliseGivesTheSameOrderEachTime(t *testing.T) {
	with := strings.Replace(fullStatement, `<CorporateActions/><Transfers/>`,
		`<CorporateActions><CorporateAction accountId="U0000000" assetCategory="STK" symbol="ACME" isin="US0000000001" conid="111" currency="USD" description="ACME SPLIT 4 FOR 1" type="FS" quantity="30" dateTime="20261202;000000" transactionID="7001"/></CorporateActions>`+
			`<Transfers><Transfer accountId="U0000000" assetCategory="STK" symbol="WIDG" isin="US0000000002" conid="222" currency="USD" description="WIDGET CO" type="ACATS" direction="IN" quantity="5" positionAmount="500" cashTransfer="0" dateTime="20261202;100000" transactionID="7002"/></Transfers>`, 1)
	order := func() string {
		var ids []string
		for _, x := range normaliseText(t, with).Transactions {
			ids = append(ids, x.ExternalID)
		}
		return strings.Join(ids, " ")
	}
	first := order()
	for range 50 {
		if got := order(); got != first {
			t.Fatalf("order %q, then %q", first, got)
		}
	}
}

// A statement that names no account, or is dated before there were
// statements, is not read: its rows would belong to no account.
func TestAStatementWithoutItsAccountOrDateIsRefused(t *testing.T) {
	for name, xml := range map[string]string{
		"no account": strings.Replace(fullStatement, `accountId="U0000000"`, `accountId=""`, 1),
		"year zero": `<FlexQueryResponse><FlexStatements><FlexStatement accountId="U1"><OpenPositions>` +
			`<A fxRateToBase="0" reportDate="00000101" position="0" markPrice="0" positionValue="0"/>` +
			`</OpenPositions></FlexStatement></FlexStatements></FlexQueryResponse>`,
	} {
		if _, err := (ibkr{}).Normalise(source.Stored{Content: []byte(xml)}, source.Env{}); err == nil {
			t.Errorf("%s: read", name)
		}
	}
}

func decimalIs(t *testing.T, what string, d decimal.NullDecimal, want string) {
	t.Helper()
	if !d.Valid || d.Decimal.String() != want {
		t.Errorf("%s = %v (valid %v), want %s", what, d.Decimal, d.Valid, want)
	}
}
