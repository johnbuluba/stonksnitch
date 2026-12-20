package store

import (
	"strings"
	"testing"
	"time"

	"github.com/johnbuluba/stonksnitch/internal/model"
)

func at(y int, m time.Month, d int) time.Time { return time.Date(y, m, d, 12, 0, 0, 0, time.UTC) }

// seedReturns stores account a, whose history starts with a deposit, and
// account b, whose history starts with a buy (the deposits before it were
// never read), both valued in euros on 2026-01-02.
func seedReturns(t *testing.T, s *Store) {
	t.Helper()
	if err := s.UpsertRates(ctx, []Rate{{Day: date(2025, 3, 3), Currency: "USD", Rate: dec("1.10")}}); err != nil {
		t.Fatal(err)
	}
	end := date(2026, 1, 2)
	tx := func(account, id string, ts time.Time, typ, currency, amount string) model.Transaction {
		return model.Transaction{Account: account, ExternalID: id, Time: ts, Type: typ, Currency: currency, Amount: ndec(amount)}
	}
	recs := model.Records{
		Totals: []model.Total{
			{Account: "a", Date: end, Currency: "EUR", Broker: ndec("1050"), Source: model.FromSnapshot},
			{Account: "b", Date: end, Currency: "EUR", Broker: ndec("500"), Source: model.FromSnapshot}},
		Transactions: []model.Transaction{
			tx("a", "1", at(2025, 1, 2), model.Deposit, "EUR", "1000"),
			tx("a", "2", at(2025, 1, 2), model.Buy, "EUR", "-900"),
			// 110 USD at 1.10 is 100 EUR.
			tx("a", "3", at(2025, 3, 3), model.Transfer, "USD", "110"),
			tx("a", "4", at(2025, 7, 2), model.Withdrawal, "EUR", "-200"),
			// Dividends and fees are what the account earned, not money put in.
			tx("a", "5", at(2025, 8, 1), model.Dividend, "EUR", "15"),
			tx("a", "6", at(2025, 8, 1), model.Fee, "EUR", "-3"),
			tx("b", "1", at(2025, 2, 1), model.Buy, "EUR", "-400"),
			tx("b", "2", at(2025, 3, 1), model.Deposit, "EUR", "100"),
		},
	}
	if err := s.ApplyRecords(ctx, "c", rawDoc(t, s, "c", "returns"), 1, recs); err != nil {
		t.Fatal(err)
	}
}

func TestReturnsPerAccountAndInTotal(t *testing.T) {
	s := testStore(t)
	seedReturns(t, s)
	rows, err := s.Returns(ctx)
	if err != nil || len(rows) != 3 {
		t.Fatalf("%d rows, %v: %+v", len(rows), err, rows)
	}
	total, a, b := rows[0], rows[1], rows[2]

	// In 1100 (1000 EUR and 100 EUR of dollars), out 200, worth 1050:
	// a gain of 150.
	if a.Connection != "c" || a.Account != "a" || a.Since != "2025-01-02" || a.AsOf != "2026-01-02" ||
		str(a.InvestedBase) != "1100.00" || str(a.WithdrawnBase) != "200.00" || str(a.ValueBase) != "1050.00" ||
		str(a.GainBase) != "150.00" || a.Note != "" {
		t.Errorf("a: %+v (in %s out %s value %s gain %s)", a, str(a.InvestedBase), str(a.WithdrawnBase), str(a.ValueBase), str(a.GainBase))
	}
	// Roughly 150 on about 1000 for a year.
	if a.AnnualReturn == nil || *a.AnnualReturn < "0.14" || *a.AnnualReturn > "0.16" {
		t.Errorf("a's yearly return %s, want about 15 %%", str(a.AnnualReturn))
	}

	// b's money came in before anything was read: its figures would count
	// all of it as gain, so it has none, and says why.
	if b.Account != "b" || b.GainBase != nil || b.AnnualReturn != nil || !strings.Contains(b.Note, "does not start with money paid in") {
		t.Errorf("b: %+v (gain %s, return %s)", b, str(b.GainBase), str(b.AnnualReturn))
	}
	if str(b.ValueBase) != "500.00" {
		t.Errorf("b's value is still shown: %s", str(b.ValueBase))
	}

	// The total is a's alone, and names what it leaves out.
	if total.Connection != "" || total.Account != "" || str(total.GainBase) != "150.00" ||
		str(total.ValueBase) != "1050.00" || !strings.Contains(total.Note, "c/b") {
		t.Errorf("total: %+v (gain %s value %s)", total, str(total.GainBase), str(total.ValueBase))
	}
	if str(total.AnnualReturn) != str(a.AnnualReturn) {
		t.Errorf("the total of one account is that account: %s against %s", str(total.AnnualReturn), str(a.AnnualReturn))
	}
}

func TestReturnsUnderAYearAreNotMadeYearly(t *testing.T) {
	s := testStore(t)
	end := date(2026, 1, 2)
	if err := s.ApplyRecords(ctx, "c", rawDoc(t, s, "c", "short"), 1, model.Records{
		Totals: []model.Total{{Account: "a", Date: end, Currency: "EUR", Broker: ndec("110"), Source: model.FromSnapshot}},
		Transactions: []model.Transaction{{Account: "a", ExternalID: "1", Time: at(2025, 11, 2), Type: model.Deposit,
			Currency: "EUR", Amount: ndec("100")}},
	}); err != nil {
		t.Fatal(err)
	}
	rows, err := s.Returns(ctx)
	if err != nil || len(rows) != 2 {
		t.Fatalf("%d rows, %v", len(rows), err)
	}
	// Ten in two months would be about 77 % a year: not a figure to show.
	if a := rows[1]; str(a.GainBase) != "10.00" || a.AnnualReturn != nil || !strings.Contains(a.Note, "Under a year") {
		t.Errorf("%+v (gain %s return %s)", a, str(a.GainBase), str(a.AnnualReturn))
	}
}

func TestReturnsWithoutARateHaveNoFigure(t *testing.T) {
	s := testStore(t)
	end := date(2026, 1, 2)
	if err := s.ApplyRecords(ctx, "c", rawDoc(t, s, "c", "norate"), 1, model.Records{
		Totals: []model.Total{{Account: "a", Date: end, Currency: "EUR", Broker: ndec("110"), Source: model.FromSnapshot}},
		Transactions: []model.Transaction{
			{Account: "a", ExternalID: "1", Time: at(2024, 11, 2), Type: model.Deposit, Currency: "EUR", Amount: ndec("100")},
			// No XYZ rate exists: this deposit's worth in euros is unknown.
			{Account: "a", ExternalID: "2", Time: at(2025, 1, 2), Type: model.Deposit, Currency: "XYZ", Amount: ndec("5")}},
	}); err != nil {
		t.Fatal(err)
	}
	// No account has a figure, so there is no total either.
	rows, err := s.Returns(ctx)
	if err != nil || len(rows) != 1 {
		t.Fatalf("%d rows, %v", len(rows), err)
	}
	if rows[0].GainBase != nil || rows[0].AnnualReturn != nil || !strings.Contains(rows[0].Note, "no exchange rate") {
		t.Errorf("%+v (gain %s)", rows[0], str(rows[0].GainBase))
	}
}

func TestConnectionValuesSumTheLatestOfEachAccount(t *testing.T) {
	s := testStore(t)
	seedReturns(t, s)
	// Another connection with an account that has no price on its latest day.
	if err := s.ApplyRecords(ctx, "b", rawDoc(t, s, "b", "unpriced"), 1, model.Records{
		Totals: []model.Total{
			{Account: "x", Date: date(2026, 1, 1), Currency: "EUR", Broker: ndec("10"), Source: model.FromSnapshot},
			{Account: "y", Date: date(2026, 1, 1), Currency: "XYZ", Broker: ndec("10"), Source: model.FromSnapshot}},
	}); err != nil {
		t.Fatal(err)
	}
	values, err := s.ConnectionValues(ctx)
	if err != nil || len(values) != 2 {
		t.Fatalf("%+v, %v", values, err)
	}
	b, c := values[0], values[1]
	if b.Connection != "b" || b.ValueBase != nil || b.Day != "2026-01-01" {
		t.Errorf("an account without a price leaves its connection without a value: %+v (%s)", b, str(b.ValueBase))
	}
	// a 1050 and b 500, both on 2026-01-02.
	if c.Connection != "c" || str(c.ValueBase) != "1550.00" || c.Day != "2026-01-02" {
		t.Errorf("c: %+v (%s)", c, str(c.ValueBase))
	}
}

// Deposits that come from a file cover the file's period only: money paid
// in since would count as gain, which the figures must say.
func TestReturnsSayWhenDepositsAreKnownOnlyToAStatement(t *testing.T) {
	s := testStore(t)
	end := date(2026, 1, 2)
	statement := doc("c", "statement", []byte("statement"))
	statementEnd := date(2025, 12, 1)
	statement.PeriodEnd = &statementEnd
	id, _, err := s.AddRaw(ctx, startRun(t, s, "c"), statement)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.ApplyRecords(ctx, "c", id, 1, model.Records{Transactions: []model.Transaction{
		{Account: "a", ExternalID: "1", Time: at(2025, 1, 2), Type: model.Deposit, Currency: "EUR", Amount: ndec("1000"), Supplementary: true},
	}}); err != nil {
		t.Fatal(err)
	}
	if err := s.ApplyRecords(ctx, "c", rawDoc(t, s, "c", "value"), 1, model.Records{Totals: []model.Total{
		{Account: "a", Date: end, Currency: "EUR", Broker: ndec("1100"), Source: model.FromSnapshot}}}); err != nil {
		t.Fatal(err)
	}
	rows, err := s.Returns(ctx)
	if err != nil || len(rows) != 2 {
		t.Fatalf("%d rows, %v: %+v", len(rows), err, rows)
	}
	total, a := rows[0], rows[1]
	if str(a.GainBase) != "100.00" || !strings.Contains(a.Note, "known up to 2025-12-01") {
		t.Errorf("a: gain %s, note %q", str(a.GainBase), a.Note)
	}
	if !strings.Contains(total.Note, "c/a") || !strings.Contains(total.Note, "2025-12-01") {
		t.Errorf("total note %q", total.Note)
	}
}
