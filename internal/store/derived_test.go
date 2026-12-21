package store

import (
	"fmt"
	"testing"
	"time"

	"github.com/shopspring/decimal"
	"github.com/uptrace/bun"

	"github.com/johnbuluba/stonksnitch/internal/model"
)

func dec(s string) decimal.Decimal { return decimal.RequireFromString(s) }

func ndec(s string) decimal.NullDecimal { return decimal.NewNullDecimal(dec(s)) }

func date(y int, m time.Month, d int) time.Time { return time.Date(y, m, d, 0, 0, 0, 0, time.UTC) }

func rawDoc(t *testing.T, s *Store, conn, body string) int64 {
	t.Helper()
	id, _, err := s.AddRaw(ctx, startRun(t, s, conn), doc(conn, "e", []byte(body)))
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func pos(account string, day time.Time, key, equity string) model.Position {
	return model.Position{Account: account, Date: day, Key: key, Symbol: key, AssetClass: model.Stock,
		Quantity: dec("1"), Price: dec(equity), Currency: "USD", Equity: dec(equity), Exposure: dec(equity), Leverage: 1, Side: "long"}
}

func count(t *testing.T, s *Store, table, where string, args ...any) int {
	t.Helper()
	var n int
	if err := s.db.NewRaw("SELECT count(*) FROM "+table+" WHERE "+where, args...).Scan(ctx, &n); err != nil {
		t.Fatal(err)
	}
	return n
}

// An earlier day of a document is written without the document being
// done: that waits for its last day.
func TestApplyDayLeavesTheDocumentToDo(t *testing.T) {
	s := testStore(t)
	day := date(2026, 12, 16)
	id := rawDoc(t, s, "c", "1")
	recs := model.Records{Snapshots: []model.AccountDate{{Account: "a", Date: day}}, Positions: []model.Position{pos("a", day, "AAA", "100")}}
	if err := s.ApplyDay(ctx, "c", id, recs); err != nil {
		t.Fatal(err)
	}
	if n := count(t, s, "position_snapshots", "day = ?", "2026-12-16"); n != 1 {
		t.Errorf("%d positions written, want 1", n)
	}
	if n := count(t, s, "normalised_documents", "raw_id = ?", id); n != 0 {
		t.Errorf("the document is noted as normalised after an earlier day")
	}
}

func TestApplyRecordsReplacesTheSnapshotOfADay(t *testing.T) {
	s := testStore(t)
	day := date(2026, 12, 17)
	first := model.Records{
		Snapshots: []model.AccountDate{{Account: "a", Date: day}},
		Positions: []model.Position{pos("a", day, "AAA", "100"), pos("a", day, "BBB", "50")},
		Cash:      []model.Cash{{Account: "a", Date: day, Currency: "USD", Bucket: model.BucketAvailable, Amount: dec("10")}},
	}
	if err := s.ApplyRecords(ctx, "c", rawDoc(t, s, "c", "1"), 1, first); err != nil {
		t.Fatal(err)
	}
	// Another account and another day are not touched by what follows.
	other := model.Records{
		Snapshots: []model.AccountDate{{Account: "b", Date: day}, {Account: "a", Date: day.AddDate(0, 0, -1)}},
		Positions: []model.Position{pos("b", day, "ZZZ", "7"), pos("a", day.AddDate(0, 0, -1), "OLD", "1")},
	}
	if err := s.ApplyRecords(ctx, "c", rawDoc(t, s, "c", "2"), 1, other); err != nil {
		t.Fatal(err)
	}
	second := model.Records{
		Snapshots: []model.AccountDate{{Account: "a", Date: day}},
		Positions: []model.Position{pos("a", day, "AAA", "120")},
	}
	if err := s.ApplyRecords(ctx, "c", rawDoc(t, s, "c", "3"), 1, second); err != nil {
		t.Fatal(err)
	}
	if n := count(t, s, "position_snapshots", "account_id = 'a' AND day = ?", "2026-12-17"); n != 1 {
		t.Errorf("%d positions for a on the day, want 1 (BBB sold)", n)
	}
	if n := count(t, s, "position_snapshots", "equity = 120"); n != 1 {
		t.Error("AAA not updated")
	}
	if n := count(t, s, "cash_snapshots", "account_id = 'a'"); n != 0 {
		t.Errorf("%d cash rows, want 0: the new snapshot has no cash", n)
	}
	if n := count(t, s, "position_snapshots", "account_id = 'b' OR day = ?", "2026-12-16"); n != 2 {
		t.Errorf("other account or day touched: %d rows", n)
	}
}

func TestTotalsFromTwoDocumentsMerge(t *testing.T) {
	s := testStore(t)
	day := date(2026, 12, 17)
	computed := model.Records{Totals: []model.Total{{Account: "a", Date: day, Currency: "USD", Computed: ndec("99.5"), Source: model.FromSnapshot}}}
	broker := model.Records{Totals: []model.Total{{Account: "a", Date: day, Currency: "USD", Broker: ndec("100"), Source: model.FromSnapshot}}}
	if err := s.ApplyRecords(ctx, "c", rawDoc(t, s, "c", "1"), 1, computed); err != nil {
		t.Fatal(err)
	}
	if err := s.ApplyRecords(ctx, "c", rawDoc(t, s, "c", "2"), 1, broker); err != nil {
		t.Fatal(err)
	}
	if n := count(t, s, "account_totals", "broker_total = 100 AND computed_total = 99.5"); n != 1 {
		t.Error("the two documents' figures were not merged into one row")
	}
	// A history figure does not overwrite the one that came with a snapshot.
	history := model.Records{Totals: []model.Total{{Account: "a", Date: day, Currency: "USD", Broker: ndec("98"), Source: model.FromHistory}}}
	if err := s.ApplyRecords(ctx, "c", rawDoc(t, s, "c", "3"), 1, history); err != nil {
		t.Fatal(err)
	}
	if n := count(t, s, "account_totals", "broker_total = 100 AND source = 'snapshot'"); n != 1 {
		t.Error("a history total replaced the snapshot total")
	}
}

func TestTransactionsAreUpserted(t *testing.T) {
	s := testStore(t)
	tx := model.Transaction{Account: "a", ExternalID: "1:open", Time: time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC),
		Type: model.Buy, AssetClass: model.Stock, Symbol: "AAA", Quantity: ndec("2"), Price: ndec("10"), Currency: "USD", Amount: ndec("-20")}
	for i, name := range []string{"first", "second"} {
		tx.Name = name
		if err := s.ApplyRecords(ctx, "c", rawDoc(t, s, "c", name), 1, model.Records{Transactions: []model.Transaction{tx}}); err != nil {
			t.Fatalf("apply %d: %v", i, err)
		}
	}
	if n := count(t, s, "transactions", "true"); n != 1 {
		t.Errorf("%d transactions, want 1", n)
	}
	if n := count(t, s, "transactions", "name = 'second' AND amount = -20 AND fee IS NULL"); n != 1 {
		t.Error("the later document did not win, or values are wrong")
	}
}

func TestNormalisedTracking(t *testing.T) {
	s := testStore(t)
	a, b := rawDoc(t, s, "c", "1"), rawDoc(t, s, "c", "2")
	ids, err := s.UnnormalisedIDs(ctx, 1, 10)
	if err != nil || len(ids) != 2 || ids[0] != a || ids[1] != b {
		t.Fatalf("UnnormalisedIDs = %v, %v", ids, err)
	}
	if err := s.ApplyRecords(ctx, "c", a, 1, model.Records{Unknown: 2}); err != nil {
		t.Fatal(err)
	}
	if err := s.MarkNormaliseError(ctx, b, 1, "bad shape"); err != nil {
		t.Fatal(err)
	}
	if ids, _ := s.UnnormalisedIDs(ctx, 1, 10); len(ids) != 0 {
		t.Errorf("still unnormalised: %v", ids)
	}
	stats, err := s.NormaliseStats(ctx)
	if err != nil || stats["c"].Errors != 1 || stats["c"].Unknown != 2 {
		t.Errorf("stats %+v, %v", stats, err)
	}
	// A new version of the mapping makes every document due again.
	if ids, _ := s.UnnormalisedIDs(ctx, 2, 10); len(ids) != 2 {
		t.Errorf("version 2: %v", ids)
	}
}

func TestResetDerivedKeepsRawDocuments(t *testing.T) {
	s := testStore(t)
	day := date(2026, 12, 17)
	id := rawDoc(t, s, "c", "1")
	recs := model.Records{
		Snapshots:   []model.AccountDate{{Account: "a", Date: day}},
		Positions:   []model.Position{pos("a", day, "AAA", "1")},
		Totals:      []model.Total{{Account: "a", Date: day, Currency: "USD", Broker: ndec("1"), Source: model.FromSnapshot}},
		Instruments: []model.Instrument{{ExternalID: "7", Symbol: "AAA"}},
	}
	if err := s.ApplyRecords(ctx, "c", id, 1, recs); err != nil {
		t.Fatal(err)
	}
	if err := s.UpsertRates(ctx, []Rate{{Day: day, Currency: "USD", Rate: dec("1.1")}}); err != nil {
		t.Fatal(err)
	}
	if err := s.ResetDerived(ctx); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"position_snapshots", "account_totals", "instruments", "normalised_documents"} {
		if n := count(t, s, table, "true"); n != 0 {
			t.Errorf("%s has %d rows after reset", table, n)
		}
	}
	if n := count(t, s, "raw_documents", "true"); n != 1 {
		t.Error("raw documents were touched")
	}
	if n := count(t, s, "fx_rates", "true"); n != 1 {
		t.Error("exchange rates were removed; they do not come from raw documents")
	}
}

func TestInstrumentsAndHadPositions(t *testing.T) {
	s := testStore(t)
	day := date(2026, 12, 16)
	recs := model.Records{
		Snapshots:   []model.AccountDate{{Account: "a", Date: day}},
		Positions:   []model.Position{pos("a", day, "AAA", "1")},
		Instruments: []model.Instrument{{ExternalID: "7", Symbol: "AAA", Name: "Triple A", Type: "Stocks"}},
	}
	if err := s.ApplyRecords(ctx, "c", rawDoc(t, s, "c", "1"), 1, recs); err != nil {
		t.Fatal(err)
	}
	ins, err := s.Instruments(ctx, "c")
	if err != nil || ins["7"].Symbol != "AAA" || ins["7"].Name != "Triple A" {
		t.Errorf("instruments %v, %v", ins, err)
	}
	if got, err := s.HadHoldings(ctx, "c", "b", day, 2); err != nil || got {
		t.Errorf("another account: %v, %v", got, err)
	}
}

func TestMeta(t *testing.T) {
	s := testStore(t)
	if v, err := s.Meta(ctx, "k"); err != nil || v != "" {
		t.Errorf("unset meta = %q, %v", v, err)
	}
	_ = s.SetMeta(ctx, "k", "1")
	_ = s.SetMeta(ctx, "k", "2")
	if v, _ := s.Meta(ctx, "k"); v != "2" {
		t.Errorf("meta = %q", v)
	}
}

// The same cash row applied twice must fail, never double.
func TestCashIsNeverAddedTwice(t *testing.T) {
	s := testStore(t)
	day := date(2026, 12, 17)
	// Two copies of the same trader: their idle cash is one bucket, summed.
	recs := model.Records{Snapshots: []model.AccountDate{{Account: "a", Date: day}}, Cash: []model.Cash{
		{Account: "a", Date: day, Currency: "USD", Bucket: "copy:t", Amount: dec("300")},
		{Account: "a", Date: day, Currency: "USD", Bucket: "copy:t", Amount: dec("50")}}}
	if err := s.ApplyRecords(ctx, "c", rawDoc(t, s, "c", "1"), 1, recs); err != nil {
		t.Fatal(err)
	}
	if n := count(t, s, "cash_snapshots", "amount = 350"); n != 1 {
		t.Error("duplicate buckets of one document were not summed")
	}
	// Cash for an account-day the document does not declare as a snapshot
	// would pile up on every replay: refused.
	stray := model.Records{Cash: []model.Cash{{Account: "a", Date: day, Currency: "USD", Bucket: "copy:t", Amount: dec("1")}}}
	if err := s.ApplyRecords(ctx, "c", rawDoc(t, s, "c", "2"), 1, stray); err == nil {
		t.Error("cash outside a declared snapshot was accepted")
	}
	if n := count(t, s, "cash_snapshots", "amount = 350"); n != 1 {
		t.Error("the stored cash changed")
	}
}

// A document seen again is due again, and carries the day it was last seen.
func TestSeenAgainIsDueAgain(t *testing.T) {
	s := testStore(t)
	id := rawDoc(t, s, "c", "same")
	if err := s.ApplyRecords(ctx, "c", id, 1, model.Records{}); err != nil {
		t.Fatal(err)
	}
	if ids, _ := s.UnnormalisedIDs(ctx, 1, 10); len(ids) != 0 {
		t.Fatal("not marked as normalised")
	}
	first, _ := s.GetRaw(ctx, id)
	time.Sleep(20 * time.Millisecond)
	again := rawDoc(t, s, "c", "same")
	if again != id {
		t.Fatal("stored twice")
	}
	if ids, _ := s.UnnormalisedIDs(ctx, 1, 10); len(ids) != 1 {
		t.Error("a document seen again is not due again")
	}
	second, _ := s.GetRaw(ctx, id)
	if !second.LastSeenAt.After(first.LastSeenAt) || !second.FetchedAt.Equal(first.FetchedAt) {
		t.Errorf("last seen %v -> %v, fetched %v -> %v", first.LastSeenAt, second.LastSeenAt, first.FetchedAt, second.FetchedAt)
	}
}

func TestHadHoldingsLooksAtRecentDaysOnly(t *testing.T) {
	s := testStore(t)
	day := date(2026, 12, 10)
	if err := s.ApplyRecords(ctx, "c", rawDoc(t, s, "c", "1"), 1, model.Records{
		Snapshots: []model.AccountDate{{Account: "a", Date: day}}, Positions: []model.Position{pos("a", day, "AAA", "1")}}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		on   time.Time
		want bool
	}{{day, true}, {day.AddDate(0, 0, 2), true}, {day.AddDate(0, 0, 3), false}, {day.AddDate(0, 0, -1), false}} {
		if got, err := s.HadHoldings(ctx, "c", "a", tc.on, 2); err != nil || got != tc.want {
			t.Errorf("HadHoldings on %s = %v, %v; want %v", tc.on.Format(time.DateOnly), got, err, tc.want)
		}
	}
}

func TestGrantReadAndRebuildingFlag(t *testing.T) {
	s := testStore(t)
	if ok, err := s.GrantRead(ctx, "no_such_role_here"); err != nil || ok {
		t.Errorf("missing role: %v, %v", ok, err)
	}
	role := "reader_" + time.Now().Format("150405.000000")[7:]
	if _, err := s.db.ExecContext(ctx, `CREATE ROLE ?`, bun.Ident(role)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, `REVOKE CONNECT ON DATABASE postgres FROM PUBLIC`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = s.db.ExecContext(ctx, `GRANT CONNECT ON DATABASE postgres TO PUBLIC`) })
	t.Cleanup(func() {
		_, _ = s.db.ExecContext(ctx, `DROP OWNED BY ?`, bun.Ident(role))
		_, _ = s.db.ExecContext(ctx, `DROP ROLE ?`, bun.Ident(role))
	})
	if ok, err := s.GrantRead(ctx, role); err != nil || !ok {
		t.Fatalf("GrantRead: %v, %v", ok, err)
	}
	var view, raw bool
	_ = s.db.NewRaw(`SELECT has_table_privilege(?, 'portfolio_daily', 'SELECT'), has_table_privilege(?, 'raw_documents', 'SELECT')`, role, role).Scan(ctx, &view, &raw)
	if !view || raw {
		t.Errorf("the role can read the view: %v; the raw answers: %v", view, raw)
	}
	// Databases made by an operator often do not let everyone connect.
	var connect bool
	_ = s.db.NewRaw(`SELECT has_database_privilege(?, current_database(), 'CONNECT')`, role).Scan(ctx, &connect)
	if !connect {
		t.Error("the role may not connect to the database")
	}
	if on, _ := s.Rebuilding(ctx); on {
		t.Error("rebuilding before anything")
	}
	_ = s.SetRebuilding(ctx, true)
	if on, _ := s.Rebuilding(ctx); !on {
		t.Error("flag not set")
	}
	_ = s.SetRebuilding(ctx, false)
	if on, _ := s.Rebuilding(ctx); on {
		t.Error("flag not cleared")
	}
}

func TestSupplementaryTransactionDoesNotReplaceTheBrokersOwn(t *testing.T) {
	when := date(2026, 12, 1)
	own := model.Transaction{Account: "a", ExternalID: "7:close", Time: when, Type: model.Sell, Currency: "USD", Amount: ndec("110"), Fee: ndec("1")}
	extra := model.Transaction{Account: "a", ExternalID: "7:close", Time: when, Type: model.Sell, Currency: "USD", Amount: ndec("109"), Supplementary: true}
	later := extra
	later.Amount = ndec("108")
	for name, order := range map[string][]model.Transaction{"own first": {own, extra}, "own last": {extra, own}, "own between": {extra, own, later}} {
		s := testStore(t)
		for i, x := range order {
			if err := s.ApplyRecords(ctx, "c", rawDoc(t, s, "c", fmt.Sprint(i)), 1, model.Records{Transactions: []model.Transaction{x}}); err != nil {
				t.Fatal(err)
			}
		}
		if n := count(t, s, "transactions", "amount = 110 AND fee = 1 AND NOT supplementary"); n != 1 {
			t.Errorf("%s: the broker's own figures were replaced", name)
		}
	}
	// Between two statements the later one counts.
	s := testStore(t)
	for i, x := range []model.Transaction{extra, later} {
		if err := s.ApplyRecords(ctx, "c", rawDoc(t, s, "c", fmt.Sprint(i)), 1, model.Records{Transactions: []model.Transaction{x}}); err != nil {
			t.Fatal(err)
		}
	}
	if n := count(t, s, "transactions", "amount = 108 AND supplementary"); n != 1 {
		t.Error("a later statement did not replace an earlier one")
	}
}

func TestAddRawWithoutARun(t *testing.T) {
	s := testStore(t)
	id, isNew, err := s.AddRaw(ctx, 0, doc("c", "statement", []byte("uploaded")))
	if err != nil || !isNew || id == 0 {
		t.Fatalf("id %d, new %v, %v", id, isNew, err)
	}
	if _, again, err := s.AddRaw(ctx, 0, doc("c", "statement", []byte("uploaded"))); err != nil || again {
		t.Errorf("the same file again: new %v, %v", again, err)
	}
	if n := count(t, s, "raw_sightings", "true"); n != 0 {
		t.Errorf("%d sightings for a file no run fetched", n)
	}
	if got, err := s.GetRaw(ctx, id); err != nil || got == nil || string(got.Content) != "uploaded" {
		t.Errorf("stored document %+v, %v", got, err)
	}
}

// The days an unchanged answer was the latest of its kind and has not
// written a snapshot for: what a rebuild must replay it for.
func TestUnwrittenDaysOfAnAnswerSeenOnSeveralDays(t *testing.T) {
	s := testStore(t)
	id := rawDoc(t, s, "c", "same")
	other := rawDoc(t, s, "c", "other")
	at := func(d, h int) time.Time { return time.Date(2026, 12, d, h, 0, 0, 0, time.UTC) }
	sight := func(raw int64, seen time.Time) {
		t.Helper()
		if _, err := s.db.ExecContext(ctx, `INSERT INTO raw_sightings (raw_id, run_id, seen_at) VALUES (?, ?, ?)`,
			raw, startRun(t, s, "c"), seen); err != nil {
			t.Fatal(err)
		}
	}
	// Remove the sightings rawDoc made today, then set the history:
	// "same" on the 1st (twice), the 2nd and the 3rd; on the 2nd "other"
	// came later and speaks for that day.
	if _, err := s.db.ExecContext(ctx, `DELETE FROM raw_sightings`); err != nil {
		t.Fatal(err)
	}
	sight(id, at(1, 8))
	sight(id, at(1, 20))
	sight(id, at(2, 8))
	sight(other, at(2, 12))
	sight(id, at(3, 8))
	// The 3rd already has its snapshot from this answer.
	if err := s.ApplyRecords(ctx, "c", id, 1, model.Records{Snapshots: []model.AccountDate{{Account: "a", Date: date(2026, 12, 3)}}}); err != nil {
		t.Fatal(err)
	}
	got, err := s.UnwrittenDays(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || !got[0].Equal(at(1, 20)) {
		t.Errorf("unwritten days %v, want only the last sighting of the 1st", got)
	}
}
