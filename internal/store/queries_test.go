package store

import (
	"testing"
	"time"

	"github.com/johnbuluba/stonksnitch/internal/model"
)

// seed stores two accounts: a USD one with a leveraged position and cash,
// reconciled against a broker total, and one in a currency the ECB does
// not publish.
func seed(t *testing.T, s *Store) time.Time {
	t.Helper()
	day := date(2026, 12, 19) // a Saturday: the rate is Friday's
	if err := s.UpsertRates(ctx, []Rate{
		{Day: date(2026, 12, 17), Currency: "USD", Rate: dec("1.25")},
		{Day: date(2026, 12, 18), Currency: "USD", Rate: dec("1.10")},
		{Day: date(2026, 12, 21), Currency: "USD", Rate: dec("9")},
		// Another currency's rates must never be picked up for USD or XYZ.
		{Day: date(2026, 12, 18), Currency: "GBP", Rate: dec("0.5")},
		{Day: date(2026, 12, 19), Currency: "GBP", Rate: dec("0.5")},
	}); err != nil {
		t.Fatal(err)
	}
	lev := pos("main", day, "GOLD", "1120")
	lev.Exposure, lev.Leverage, lev.AssetClass, lev.CopiedFrom = dec("5600"), 5, model.CFD, "some_trader"
	odd := pos("odd", day, "COIN", "5")
	odd.Currency = "XYZ"
	recs := model.Records{
		Snapshots: []model.AccountDate{{Account: "main", Date: day}, {Account: "odd", Date: day}},
		Positions: []model.Position{pos("main", day, "ACME", "110"), lev, odd},
		Cash: []model.Cash{{Account: "main", Date: day, Currency: "USD", Bucket: model.BucketAvailable, Amount: dec("220")},
			{Account: "main", Date: day, Currency: "EUR", Bucket: model.BucketAvailable, Amount: dec("50")}},
		Totals: []model.Total{{Account: "main", Date: day, Currency: "USD", Broker: ndec("1500"), Computed: ndec("1505"), Source: model.FromSnapshot},
			{Account: "main", Date: date(2026, 12, 18), Currency: "USD", Broker: ndec("1100"), Source: model.FromHistory}},
		Transactions: []model.Transaction{
			{Account: "main", ExternalID: "1", Time: time.Date(2026, 12, 18, 15, 0, 0, 0, time.UTC), Type: model.Buy, Symbol: "ACME", Currency: "USD", Amount: ndec("-110"), Quantity: ndec("1"), Price: ndec("110.00")},
			{Account: "main", ExternalID: "2", Time: time.Date(2026, 12, 10, 15, 0, 0, 0, time.UTC), Type: model.Deposit, Currency: "EUR", Amount: ndec("1000")}},
	}
	if err := s.ApplyRecords(ctx, "c", rawDoc(t, s, "c", "seed"), 1, recs); err != nil {
		t.Fatal(err)
	}
	return day
}

func str(p *string) string {
	if p == nil {
		return "<nil>"
	}
	return *p
}

func TestPositionsAndCashInEuro(t *testing.T) {
	s := testStore(t)
	seed(t, s)
	rows, err := s.Positions(ctx, nil)
	if err != nil || len(rows) != 3 {
		t.Fatalf("%d rows, %v", len(rows), err)
	}
	// Ordered by account, then own before copied, then symbol.
	acme, gold, coin := rows[0], rows[1], rows[2]
	if acme.Symbol != "ACME" || acme.Day != "2026-12-19" || str(acme.EquityEUR) != "100.00" || acme.Equity != "110" {
		t.Errorf("ACME on a Saturday uses Friday's rate 1.10: %+v (eur %s)", acme, str(acme.EquityEUR))
	}
	if gold.CopiedFrom != "some_trader" || str(gold.EquityEUR) != "1018.18" || str(gold.ExposureEUR) != "5090.91" || gold.Leverage != 5 {
		t.Errorf("leveraged: equity %s exposure %s", str(gold.EquityEUR), str(gold.ExposureEUR))
	}
	if coin.EquityEUR != nil || coin.Equity != "5" {
		t.Errorf("a currency without a rate must have no euro value, got %s", str(coin.EquityEUR))
	}
	cash, err := s.Cash(ctx, nil)
	if err != nil || len(cash) != 2 || cash[0].Currency != "EUR" || str(cash[0].AmountEUR) != "50.00" || str(cash[1].AmountEUR) != "200.00" {
		t.Errorf("cash %+v, %v", cash, err)
	}
}

func TestOverviewSumsEquityNotExposure(t *testing.T) {
	s := testStore(t)
	seed(t, s)
	rows, err := s.Overview(ctx, nil)
	if err != nil || len(rows) != 2 {
		t.Fatalf("%d rows, %v", len(rows), err)
	}
	main, odd := rows[0], rows[1]
	// (110 + 1120) / 1.10 = 1118.18; cash 200 + 50 = 250.
	if str(main.PositionsEUR) != "1118.18" || str(main.CashEUR) != "250.00" || str(main.TotalEUR) != "1368.18" || main.Positions != 2 || main.Unpriced != 0 {
		t.Errorf("main %+v", main)
	}
	if str(main.BrokerTotal) != "1500" || str(main.BrokerTotalEUR) != "1363.64" || str(main.Difference) != "5" || str(main.DifferenceRatio) != "0.003333" || str(main.Currency) != "USD" {
		t.Errorf("reconciliation: broker %s (%s EUR) diff %s ratio %s", str(main.BrokerTotal), str(main.BrokerTotalEUR), str(main.Difference), str(main.DifferenceRatio))
	}
	if odd.TotalEUR != nil || odd.Unpriced != 1 || odd.BrokerTotal != nil || odd.Difference != nil {
		t.Errorf("account without rates or broker total: %+v", odd)
	}
}

func TestOverviewAsOfAnEarlierDay(t *testing.T) {
	s := testStore(t)
	day := seed(t, s)
	earlier := day.AddDate(0, 0, -1)
	if rows, err := s.Overview(ctx, &earlier); err != nil || len(rows) != 0 {
		t.Errorf("no snapshot existed the day before: %d rows, %v", len(rows), err)
	}
	later := day.AddDate(0, 0, 5)
	if rows, _ := s.Overview(ctx, &later); len(rows) != 2 || rows[0].Day != "2026-12-19" {
		t.Errorf("as of a later day gives the latest snapshot: %+v", rows)
	}
}

func TestValueHistoryPrefersTheBrokersFigure(t *testing.T) {
	s := testStore(t)
	seed(t, s)
	rows, err := s.ValueHistory(ctx, date(2026, 12, 1), date(2026, 12, 31))
	if err != nil || len(rows) != 3 {
		t.Fatalf("%d rows, %v: %+v", len(rows), err, rows)
	}
	// 18th: broker history 1100 USD at 1.10. 19th: broker 1500 at Friday's 1.10; the odd account from its snapshot.
	if rows[0].Day != "2026-12-18" || str(rows[0].TotalEUR) != "1000.00" || rows[0].Source != "broker" {
		t.Errorf("history day %+v (%s)", rows[0], str(rows[0].TotalEUR))
	}
	if rows[1].Account != "main" || str(rows[1].TotalEUR) != "1363.64" || rows[1].Source != "broker" {
		t.Errorf("snapshot day %+v (%s)", rows[1], str(rows[1].TotalEUR))
	}
	if rows[2].Account != "odd" || rows[2].Source != "snapshot" || rows[2].TotalEUR != nil {
		t.Errorf("unpriced account %+v (%s)", rows[2], str(rows[2].TotalEUR))
	}
}

func TestTransactionsNewestFirstWithFilters(t *testing.T) {
	s := testStore(t)
	seed(t, s)
	rows, err := s.Transactions(ctx, TransactionFilter{})
	if err != nil || len(rows) != 2 || rows[0].ExternalID != "1" {
		t.Fatalf("%+v, %v", rows, err)
	}
	buy := rows[0]
	if buy.Time != "2026-12-18T15:00:00Z" || str(buy.Amount) != "-110" || str(buy.AmountEUR) != "-100.00" || str(buy.Price) != "110" || buy.Fee != nil {
		t.Errorf("buy %+v (amount %s eur %s price %s)", buy, str(buy.Amount), str(buy.AmountEUR), str(buy.Price))
	}
	if only, _ := s.Transactions(ctx, TransactionFilter{From: time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC)}); len(only) != 1 {
		t.Errorf("from filter: %d", len(only))
	}
	if only, _ := s.Transactions(ctx, TransactionFilter{To: time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC), Limit: 5}); len(only) != 1 || only[0].Type != model.Deposit {
		t.Errorf("to filter: %+v", only)
	}
	if none, _ := s.Transactions(ctx, TransactionFilter{Connection: "other"}); len(none) != 0 {
		t.Errorf("connection filter: %d", len(none))
	}
}

// An account that was emptied must show as empty, not as it last was.
func TestEmptiedAccountShowsAsEmpty(t *testing.T) {
	s := testStore(t)
	monday, tuesday := date(2026, 12, 14), date(2026, 12, 15)
	full := model.Records{Snapshots: []model.AccountDate{{Account: "cash", Date: monday}},
		Cash: []model.Cash{{Account: "cash", Date: monday, Currency: "EUR", Bucket: model.BucketAvailable, Amount: dec("500")}}}
	empty := model.Records{Snapshots: []model.AccountDate{{Account: "cash", Date: tuesday}}}
	if err := s.ApplyRecords(ctx, "c", rawDoc(t, s, "c", "1"), 1, full); err != nil {
		t.Fatal(err)
	}
	if err := s.ApplyRecords(ctx, "c", rawDoc(t, s, "c", "2"), 1, empty); err != nil {
		t.Fatal(err)
	}
	rows, err := s.Overview(ctx, nil)
	if err != nil || len(rows) != 1 || rows[0].Day != "2026-12-15" || str(rows[0].TotalEUR) != "0.00" {
		t.Fatalf("overview %+v (total %s), %v", rows, str(rows[0].TotalEUR), err)
	}
	if cash, _ := s.Cash(ctx, nil); len(cash) != 0 {
		t.Errorf("cash rows of the old day are shown: %+v", cash)
	}
	hist, _ := s.ValueHistory(ctx, monday, tuesday)
	if len(hist) != 2 || str(hist[0].TotalEUR) != "500.00" || str(hist[1].TotalEUR) != "0.00" {
		t.Errorf("history %+v", hist)
	}
}

// A total that cannot be known is empty, never 0.
func TestUnpricedAccountHasNoEuroTotal(t *testing.T) {
	s := testStore(t)
	day := date(2026, 12, 17)
	odd := pos("odd", day, "COIN", "5")
	odd.Currency = "XYZ"
	if err := s.ApplyRecords(ctx, "c", rawDoc(t, s, "c", "1"), 1, model.Records{
		Snapshots: []model.AccountDate{{Account: "odd", Date: day}}, Positions: []model.Position{odd}}); err != nil {
		t.Fatal(err)
	}
	rows, _ := s.Overview(ctx, nil)
	if len(rows) != 1 || rows[0].TotalEUR != nil || rows[0].PositionsEUR != nil || str(rows[0].CashEUR) != "0.00" || rows[0].Unpriced != 1 {
		t.Errorf("row %+v: total %s positions %s cash %s", rows[0], str(rows[0].TotalEUR), str(rows[0].PositionsEUR), str(rows[0].CashEUR))
	}
}

// A rate the ECB stopped publishing long ago is not a rate.
func TestStaleRateIsNotUsed(t *testing.T) {
	s := testStore(t)
	day := date(2026, 12, 17)
	_ = s.UpsertRates(ctx, []Rate{{Day: date(2022, 3, 1), Currency: "RUB", Rate: dec("117")}, {Day: date(2026, 12, 11), Currency: "USD", Rate: dec("1.1")}})
	rub, usd := pos("a", day, "RUBY", "117"), pos("a", day, "ACME", "110")
	rub.Currency = "RUB"
	if err := s.ApplyRecords(ctx, "c", rawDoc(t, s, "c", "1"), 1, model.Records{
		Snapshots: []model.AccountDate{{Account: "a", Date: day}}, Positions: []model.Position{rub, usd}}); err != nil {
		t.Fatal(err)
	}
	rows, _ := s.Positions(ctx, nil)
	if str(rows[0].EquityEUR) != "100.00" || rows[1].EquityEUR != nil {
		t.Errorf("ACME %s (a six-day-old rate is fine), RUBY %s (a rate from 2022 is not)", str(rows[0].EquityEUR), str(rows[1].EquityEUR))
	}
}
