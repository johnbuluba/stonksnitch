package store

import (
	"strings"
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
	if acme.Symbol != "ACME" || acme.Day != "2026-12-19" || str(acme.EquityBase) != "100.00" || acme.Equity != "110" {
		t.Errorf("ACME on a Saturday uses Friday's rate 1.10: %+v (eur %s)", acme, str(acme.EquityBase))
	}
	if gold.CopiedFrom != "some_trader" || str(gold.EquityBase) != "1018.18" || str(gold.ExposureBase) != "5090.91" || gold.Leverage != 5 {
		t.Errorf("leveraged: equity %s exposure %s", str(gold.EquityBase), str(gold.ExposureBase))
	}
	if coin.EquityBase != nil || coin.Equity != "5" {
		t.Errorf("a currency without a rate must have no euro value, got %s", str(coin.EquityBase))
	}
	cash, err := s.Cash(ctx, nil)
	if err != nil || len(cash) != 2 || cash[0].Currency != "EUR" || str(cash[0].AmountBase) != "50.00" || str(cash[1].AmountBase) != "200.00" {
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
	if str(main.PositionsBase) != "1118.18" || str(main.CashBase) != "250.00" || str(main.TotalBase) != "1368.18" || main.Positions != 2 || main.Unpriced != 0 {
		t.Errorf("main %+v", main)
	}
	if str(main.BrokerTotal) != "1500" || str(main.BrokerTotalBase) != "1363.64" || str(main.Difference) != "5" || str(main.DifferenceRatio) != "0.003333" || str(main.Currency) != "USD" {
		t.Errorf("reconciliation: broker %s (%s EUR) diff %s ratio %s", str(main.BrokerTotal), str(main.BrokerTotalBase), str(main.Difference), str(main.DifferenceRatio))
	}
	if odd.TotalBase != nil || odd.Unpriced != 1 || odd.BrokerTotal != nil || odd.Difference != nil {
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
	if rows[0].Day != "2026-12-18" || str(rows[0].TotalBase) != "1000.00" || rows[0].Source != "broker" {
		t.Errorf("history day %+v (%s)", rows[0], str(rows[0].TotalBase))
	}
	if rows[1].Account != "main" || str(rows[1].TotalBase) != "1363.64" || rows[1].Source != "broker" {
		t.Errorf("snapshot day %+v (%s)", rows[1], str(rows[1].TotalBase))
	}
	if rows[2].Account != "odd" || rows[2].Source != "snapshot" || rows[2].TotalBase != nil {
		t.Errorf("unpriced account %+v (%s)", rows[2], str(rows[2].TotalBase))
	}
}

func TestTransactionsNewestFirstWithFilters(t *testing.T) {
	s := testStore(t)
	seed(t, s)
	rows, _, err := s.Transactions(ctx, TransactionFilter{})
	if err != nil || len(rows) != 2 || rows[0].ExternalID != "1" {
		t.Fatalf("%+v, %v", rows, err)
	}
	buy := rows[0]
	if buy.Time != "2026-12-18T15:00:00Z" || str(buy.Amount) != "-110" || str(buy.AmountBase) != "-100.00" || str(buy.Price) != "110" || buy.Fee != nil {
		t.Errorf("buy %+v (amount %s eur %s price %s)", buy, str(buy.Amount), str(buy.AmountBase), str(buy.Price))
	}
	if only, _, _ := s.Transactions(ctx, TransactionFilter{From: time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC)}); len(only) != 1 {
		t.Errorf("from filter: %d", len(only))
	}
	if only, _, _ := s.Transactions(ctx, TransactionFilter{To: time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC), Limit: 5}); len(only) != 1 || only[0].Type != model.Deposit {
		t.Errorf("to filter: %+v", only)
	}
	if none, _, _ := s.Transactions(ctx, TransactionFilter{Connection: "other"}); len(none) != 0 {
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
	if err != nil || len(rows) != 1 || rows[0].Day != "2026-12-15" || str(rows[0].TotalBase) != "0.00" {
		t.Fatalf("overview %+v (total %s), %v", rows, str(rows[0].TotalBase), err)
	}
	if cash, _ := s.Cash(ctx, nil); len(cash) != 0 {
		t.Errorf("cash rows of the old day are shown: %+v", cash)
	}
	hist, _ := s.ValueHistory(ctx, monday, tuesday)
	if len(hist) != 2 || str(hist[0].TotalBase) != "500.00" || str(hist[1].TotalBase) != "0.00" {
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
	if len(rows) != 1 || rows[0].TotalBase != nil || rows[0].PositionsBase != nil || str(rows[0].CashBase) != "0.00" || rows[0].Unpriced != 1 {
		t.Errorf("row %+v: total %s positions %s cash %s", rows[0], str(rows[0].TotalBase), str(rows[0].PositionsBase), str(rows[0].CashBase))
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
	if str(rows[0].EquityBase) != "100.00" || rows[1].EquityBase != nil {
		t.Errorf("ACME %s (a six-day-old rate is fine), RUBY %s (a rate from 2022 is not)", str(rows[0].EquityBase), str(rows[1].EquityBase))
	}
}

// With another base currency every figure is in it: its own amounts are
// untouched, euro amounts go by its rate and others cross over the euro.
func TestFiguresInAnotherBaseCurrency(t *testing.T) {
	s := testStore(t)
	seed(t, s)
	if base, err := s.BaseCurrency(ctx); err != nil || base != "EUR" {
		t.Fatalf("the base starts as the euro: %q, %v", base, err)
	}
	if err := s.SetBaseCurrency(ctx, "USD"); err != nil {
		t.Fatal(err)
	}
	rows, _ := s.Positions(ctx, nil)
	if str(rows[0].EquityBase) != "110.00" || str(rows[1].ExposureBase) != "5600.00" || rows[2].EquityBase != nil {
		t.Errorf("positions in dollars: %s, %s, %s", str(rows[0].EquityBase), str(rows[1].ExposureBase), str(rows[2].EquityBase))
	}
	// 50 EUR at Friday's 1.10 is 55 USD.
	cash, _ := s.Cash(ctx, nil)
	if str(cash[0].AmountBase) != "55.00" || str(cash[1].AmountBase) != "220.00" {
		t.Errorf("cash in dollars: %s, %s", str(cash[0].AmountBase), str(cash[1].AmountBase))
	}
	over, _ := s.Overview(ctx, nil)
	if str(over[0].TotalBase) != "1505.00" || str(over[0].BrokerTotalBase) != "1500.00" || over[0].BaseCurrency != "USD" {
		t.Errorf("overview in dollars: %+v (total %s broker %s)", over[0], str(over[0].TotalBase), str(over[0].BrokerTotalBase))
	}
	history, _ := s.ValueHistory(ctx, date(2026, 12, 1), date(2026, 12, 31))
	if str(history[0].TotalBase) != "1100.00" || str(history[1].TotalBase) != "1500.00" {
		t.Errorf("the view follows the base too: %s, %s", str(history[0].TotalBase), str(history[1].TotalBase))
	}

	// GBP is 0.5 a euro and USD 1.10: 55 USD is 25 GBP; 220 USD is 100 GBP.
	if err := s.SetBaseCurrency(ctx, "GBP"); err != nil {
		t.Fatal(err)
	}
	cash, _ = s.Cash(ctx, nil)
	if str(cash[0].AmountBase) != "25.00" || str(cash[1].AmountBase) != "100.00" {
		t.Errorf("cash in pounds: %s, %s", str(cash[0].AmountBase), str(cash[1].AmountBase))
	}
}

// A base the ECB has no rate for values only what is already in it.
func TestBaseCurrencyWithoutRates(t *testing.T) {
	s := testStore(t)
	seed(t, s)
	if known, _ := s.BaseCurrencyHasRates(ctx); !known {
		t.Error("the euro needs no rates")
	}
	if err := s.SetBaseCurrency(ctx, "XYZ"); err != nil {
		t.Fatal(err)
	}
	if known, _ := s.BaseCurrencyHasRates(ctx); known {
		t.Error("XYZ has no rates")
	}
	rows, _ := s.Positions(ctx, nil)
	if rows[0].EquityBase != nil || str(rows[2].EquityBase) != "5.00" {
		t.Errorf("only XYZ amounts have a value: %s, %s", str(rows[0].EquityBase), str(rows[2].EquityBase))
	}
	for _, bad := range []string{"", "usd", "EURO", "E R"} {
		if err := s.SetBaseCurrency(ctx, bad); err == nil {
			t.Errorf("%q is not a currency code", bad)
		}
	}
}

// A connection taken out of the configuration must leave every figure: its
// last snapshot would otherwise stay in the totals for ever. Nothing is
// deleted, so it comes back when it is configured again.
func TestRemovedConnectionLeavesTheFigures(t *testing.T) {
	s := testStore(t)
	day := seed(t, s)
	recs := model.Records{
		Snapshots: []model.AccountDate{{Account: "acc", Date: day}},
		Positions: []model.Position{pos("acc", day, "ACME", "55")},
		Cash:      []model.Cash{{Account: "acc", Date: day, Currency: "EUR", Bucket: model.BucketAvailable, Amount: dec("7")}},
		Totals:    []model.Total{{Account: "acc", Date: day, Currency: "EUR", Broker: ndec("57"), Source: model.FromSnapshot}},
		Transactions: []model.Transaction{
			{Account: "acc", ExternalID: "9", Time: time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC), Type: model.Deposit, Currency: "EUR", Amount: ndec("7")}},
	}
	if err := s.ApplyRecords(ctx, "gone", rawDoc(t, s, "gone", "seed"), 1, recs); err != nil {
		t.Fatal(err)
	}
	seen := func() map[string]int {
		t.Helper()
		n := map[string]int{}
		overview, err := s.Overview(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range overview {
			if r.Connection == "gone" {
				n["overview"]++
			}
		}
		positions, _ := s.Positions(ctx, nil)
		for _, r := range positions {
			if r.Connection == "gone" {
				n["positions"]++
			}
		}
		cash, _ := s.Cash(ctx, nil)
		for _, r := range cash {
			if r.Connection == "gone" {
				n["cash"]++
			}
		}
		history, _ := s.ValueHistory(ctx, date(2026, 12, 1), date(2026, 12, 31))
		for _, r := range history {
			if r.Connection == "gone" {
				n["history"]++
			}
		}
		txs, _, _ := s.Transactions(ctx, TransactionFilter{})
		for _, r := range txs {
			if r.Connection == "gone" {
				n["transactions"]++
			}
		}
		holdings, _ := s.Holdings(ctx)
		for _, r := range holdings {
			if strings.Contains(r.Brokers, "gone") {
				n["holdings"]++
			}
		}
		return n
	}
	if err := s.SetConnections(ctx, []string{"c", "gone"}); err != nil {
		t.Fatal(err)
	}
	if n := seen(); n["overview"] != 1 || n["positions"] != 1 || n["cash"] != 1 || n["history"] != 1 || n["transactions"] != 1 || n["holdings"] != 1 {
		t.Fatalf("configured, it must be everywhere: %v", n)
	}
	if err := s.SetConnections(ctx, []string{"c"}); err != nil {
		t.Fatal(err)
	}
	if n := seen(); len(n) != 0 {
		t.Errorf("removed from the configuration, it is still in: %v", n)
	}
	if rest, _ := s.Overview(ctx, nil); len(rest) != 2 {
		t.Errorf("the configured connection lost rows: %d", len(rest))
	}
	if err := s.SetConnections(ctx, []string{"c", "gone"}); err != nil {
		t.Fatal(err)
	}
	if n := seen(); n["overview"] != 1 || n["transactions"] != 1 {
		t.Errorf("configured again, its stored figures must be back: %v", n)
	}
}

// One answer holds at most Limit rows; the caller must learn that there
// are more, or a cut-off list looks complete.
func TestTransactionsSayWhenThereAreMore(t *testing.T) {
	s := testStore(t)
	seed(t, s)
	rows, more, err := s.Transactions(ctx, TransactionFilter{Limit: 1})
	if err != nil || len(rows) != 1 || !more {
		t.Errorf("limit 1 of 2: %d rows, more %v, %v", len(rows), more, err)
	}
	rows, more, err = s.Transactions(ctx, TransactionFilter{Limit: 2})
	if err != nil || len(rows) != 2 || more {
		t.Errorf("limit 2 of 2: %d rows, more %v, %v", len(rows), more, err)
	}
	if _, more, _ = s.Transactions(ctx, TransactionFilter{}); more {
		t.Error("without a limit there is never more")
	}
}
