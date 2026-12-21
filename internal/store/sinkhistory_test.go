package store

import (
	"errors"
	"testing"

	"github.com/johnbuluba/stonksnitch/internal/model"
)

func TestSinkHistoryReadsRowsCashAndPricesOfOneConnection(t *testing.T) {
	s := testStore(t)
	if err := s.UpsertRates(ctx, []Rate{{Day: date(2026, 1, 2), Currency: "USD", Rate: dec("1.25")}}); err != nil {
		t.Fatal(err)
	}
	day := date(2026, 1, 2)
	share := model.InstrumentRef{Key: "1", ISIN: "US0000000001", Ticker: "ABC", Market: "US", Name: "Abc", Kind: model.Stock, Currency: "USD"}
	unlisted := model.InstrumentRef{Key: "2", Ticker: "XYZ", Market: "GB", Name: "Xyz", Kind: model.Stock, Currency: "GBP"}
	recs := model.Records{
		Snapshots: []model.AccountDate{{Account: "a", Date: day}},
		Positions: []model.Position{
			{Account: "a", Date: day, Key: "p1", Symbol: "ABC", AssetClass: model.Stock, Quantity: dec("2"), Price: dec("50"),
				Currency: "USD", Equity: dec("100"), Exposure: dec("100"), Leverage: 1, Side: "long", Instrument: share, Form: model.FormAsset},
			// A second lot of the same share, valued a little higher.
			{Account: "a", Date: day, Key: "p3", Symbol: "ABC", AssetClass: model.Stock, Quantity: dec("2"), Price: dec("60"),
				Currency: "USD", Equity: dec("120"), Exposure: dec("120"), Leverage: 1, Side: "long", Instrument: share, Form: model.FormAsset},
			// A contract counts as money, not as a holding.
			{Account: "a", Date: day, Key: "p2", Symbol: "ABC", AssetClass: model.CFD, Quantity: dec("10"), Price: dec("50"),
				Currency: "USD", Equity: dec("25"), Exposure: dec("500"), Cost: ndec("20"), Leverage: 5, Side: "short", Instrument: share, Form: model.FormContract},
		},
		Cash: []model.Cash{{Account: "a", Date: day, Currency: "USD", Bucket: model.BucketAvailable, Amount: dec("100")}},
		Transactions: []model.Transaction{
			{Account: "a", ExternalID: "t2", Time: at(2025, 6, 1), Type: model.Buy, AssetClass: model.Stock, Symbol: "XYZ.L",
				Quantity: ndec("3"), Price: ndec("1.5"), Currency: "GBP", Amount: ndec("-4.5"), Instrument: unlisted},
			{Account: "a", ExternalID: "t1", Time: at(2025, 5, 1), Type: model.Buy, AssetClass: model.Stock, Symbol: "ABC",
				Quantity: ndec("2"), Price: ndec("40"), Currency: "USD", Amount: ndec("-80"), Fee: ndec("1"), FeeCurrency: "USD",
				Copied: true, Instrument: share},
			{Account: "a", ExternalID: "t3", Time: at(2025, 7, 1), Type: model.Deposit, Currency: "USD", Amount: ndec("200")},
		},
	}
	if err := s.ApplyRecords(ctx, "c", rawDoc(t, s, "c", "sink"), 1, recs); err != nil {
		t.Fatal(err)
	}
	if err := s.ApplyRecords(ctx, "other", rawDoc(t, s, "other", "sink"), 1, model.Records{Transactions: []model.Transaction{
		{Account: "a", ExternalID: "o1", Time: at(2025, 5, 1), Type: model.Deposit, Currency: "USD", Amount: ndec("1")}}}); err != nil {
		t.Fatal(err)
	}

	h, err := s.SinkHistory(ctx, "c")
	if err != nil {
		t.Fatal(err)
	}
	if len(h.Rows) != 3 {
		t.Fatalf("rows %+v", h.Rows)
	}
	first, second, cash := h.Rows[0], h.Rows[1], h.Rows[2]
	if first.ExternalID != "t1" || first.Time != "2025-05-01T12:00:00Z" || first.Instrument != "US0000000001" ||
		first.InstrumentCurrency != "USD" || str(first.Quantity) != "2" || str(first.Amount) != "-80" || str(first.Fee) != "1" || !first.Copied {
		t.Errorf("first %+v", first)
	}
	// Without an ISIN, the ticker and the market name the instrument.
	if second.Instrument != "XYZ:GB" || second.ISIN != "" || second.Name != "Xyz" || second.Market != "GB" || second.BrokerSymbol != "XYZ.L" {
		t.Errorf("second %+v", second)
	}
	if cash.Type != model.Deposit || cash.Instrument != "" {
		t.Errorf("cash %+v", cash)
	}
	// 100 USD of cash and 25 USD of contract, at 1.25: 100 EUR.
	if h.Day != "2026-01-02" || str(h.Cash) != "100.00" {
		t.Errorf("day %s cash %v", h.Day, str(h.Cash))
	}
	// The share's price is what all its lots are worth over their units.
	if len(h.Prices) != 1 || h.Prices[0] != (SinkPrice{Instrument: "US0000000001", Day: "2026-01-02", Price: "55", Currency: "USD"}) {
		t.Errorf("prices %+v", h.Prices)
	}
	// A contract's value of one unit of its margin: 25 USD over 20.
	if len(h.ContractPrices) != 1 || h.ContractPrices[0] != (SinkPrice{Instrument: "US0000000001", Day: "2026-01-02", Price: "1.25", Currency: "USD"}) {
		t.Errorf("contract prices %+v", h.ContractPrices)
	}
	if len(h.Held) != 1 || h.Held[0] != "ABC" {
		t.Errorf("held %v", h.Held)
	}
}

func TestSinkHistoryRefusesWhileRebuilding(t *testing.T) {
	s := testStore(t)
	if err := s.SetRebuilding(ctx, true); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SinkHistory(ctx, "c"); !errors.Is(err, ErrRebuilding) {
		t.Fatalf("err %v", err)
	}
}

func TestSinkHistoryOfAConnectionWithoutSnapshots(t *testing.T) {
	s := testStore(t)
	h, err := s.SinkHistory(ctx, "c")
	if err != nil || h.Day != "" || h.Cash != nil || len(h.Rows) != 0 {
		t.Fatalf("%+v %v", h, err)
	}
}

// A broker can give the price in the listing's currency and the value in
// the account's (eToro: pence and dollars): the price a sink gets is the
// value of one unit, in the currency of the value.
func TestSinkPricesAreTheValueOfOneUnit(t *testing.T) {
	s := testStore(t)
	day := date(2026, 1, 2)
	london := model.InstrumentRef{Key: "1", Ticker: "XYZ", Market: "GB", Name: "Xyz", Kind: model.Stock}
	recs := model.Records{
		Snapshots: []model.AccountDate{{Account: "a", Date: day}},
		Positions: []model.Position{{Account: "a", Date: day, Key: "p1", Symbol: "XYZ.L", AssetClass: model.Stock,
			Quantity: dec("4"), Price: dec("1465.2"), Currency: "USD", Equity: dec("74.4"), Exposure: dec("74.4"),
			Leverage: 1, Side: "long", Instrument: london, Form: model.FormAsset}},
	}
	if err := s.ApplyRecords(ctx, "c", rawDoc(t, s, "c", "sink"), 1, recs); err != nil {
		t.Fatal(err)
	}
	h, err := s.SinkHistory(ctx, "c")
	if err != nil {
		t.Fatal(err)
	}
	if len(h.Prices) != 1 || h.Prices[0] != (SinkPrice{Instrument: "XYZ:GB", Day: "2026-01-02", Price: "18.6", Currency: "USD"}) {
		t.Errorf("prices %+v", h.Prices)
	}
}

// A price can be quoted in another currency than the value it gives; a
// row that says nothing of it is priced in its own currency.
func TestPricesKeepTheCurrencyTheyAreQuotedIn(t *testing.T) {
	s := testStore(t)
	day := date(2026, 1, 2)
	london := model.InstrumentRef{Key: "1", Ticker: "XYZ", Market: "GB", Name: "Xyz", Kind: model.Stock}
	us := model.InstrumentRef{Key: "2", Ticker: "ABC", Market: "US", Name: "Abc", Kind: model.Stock}
	recs := model.Records{
		Snapshots: []model.AccountDate{{Account: "a", Date: day}},
		Positions: []model.Position{
			{Account: "a", Date: day, Key: "p1", Symbol: "XYZ.L", AssetClass: model.Stock, Quantity: dec("4"), Price: dec("1465.2"),
				Currency: "USD", PriceCurrency: "GBX", Equity: dec("74.4"), Exposure: dec("74.4"), Leverage: 1, Side: "long",
				Instrument: london, Form: model.FormAsset},
			{Account: "a", Date: day, Key: "p2", Symbol: "ABC", AssetClass: model.Stock, Quantity: dec("1"), Price: dec("40"),
				Currency: "USD", Equity: dec("40"), Exposure: dec("40"), Leverage: 1, Side: "long", Instrument: us, Form: model.FormAsset},
		},
		Transactions: []model.Transaction{
			{Account: "a", ExternalID: "t1", Time: at(2025, 6, 1), Type: model.Buy, AssetClass: model.Stock, Symbol: "XYZ.L",
				Quantity: ndec("4"), Price: ndec("1400"), Currency: "USD", PriceCurrency: "GBX", Amount: ndec("-71"), Instrument: london},
			{Account: "a", ExternalID: "t2", Time: at(2025, 6, 2), Type: model.Buy, AssetClass: model.Stock, Symbol: "ABC",
				Quantity: ndec("1"), Price: ndec("40"), Currency: "USD", Amount: ndec("-40"), Instrument: us},
		},
	}
	if err := s.ApplyRecords(ctx, "c", rawDoc(t, s, "c", "prices"), 1, recs); err != nil {
		t.Fatal(err)
	}
	ps, err := s.Positions(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	quoted := map[string]string{}
	for _, p := range ps {
		quoted[p.Symbol] = p.PriceCurrency + "/" + p.Currency
	}
	if quoted["XYZ.L"] != "GBX/USD" || quoted["ABC"] != "USD/USD" {
		t.Errorf("positions: price/value currencies %v", quoted)
	}
	xs, _, err := s.Transactions(ctx, TransactionFilter{})
	if err != nil {
		t.Fatal(err)
	}
	quoted = map[string]string{}
	for _, x := range xs {
		quoted[x.ExternalID] = x.PriceCurrency + "/" + x.Currency
	}
	if quoted["t1"] != "GBX/USD" || quoted["t2"] != "USD/USD" {
		t.Errorf("transactions: price/amount currencies %v", quoted)
	}
}
