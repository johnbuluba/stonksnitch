package normalise

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/shopspring/decimal"

	"github.com/johnbuluba/stonksnitch/internal/model"
	"github.com/johnbuluba/stonksnitch/internal/source"
	"github.com/johnbuluba/stonksnitch/internal/store"
)

const kind = "normalise-test"

// The fake source: the document's content says what its mapping does.
type fakeSource struct{}

func (fakeSource) Kind() string          { return kind }
func (fakeSource) Name() string          { return "Fake" }
func (fakeSource) Schema() source.Schema { return source.Schema{} }
func (fakeSource) Collect(context.Context, source.Connection, time.Time, source.RawStore) error {
	return nil
}

var day = time.Date(2026, 12, 17, 0, 0, 0, 0, time.UTC)

func (fakeSource) Normalise(doc source.Stored, env source.Env) (model.Records, error) {
	switch {
	case doc.Endpoint == "instruments":
		return model.Records{Instruments: []model.Instrument{{ExternalID: "7", Symbol: "ACME"}}}, nil
	case string(doc.Content) == "bad":
		return model.Records{}, errors.New("unexpected shape")
	case string(doc.Content) == "panic":
		panic("boom")
	case string(doc.Content) == "held":
		return model.Records{
			Snapshots: []model.AccountDate{{Account: "a", Date: day}},
			Positions: []model.Position{
				{Account: "a", Date: day, Key: "1", Instrument: model.InstrumentRef{Key: "7", Ticker: "ACME", Market: "US"}},
				{Account: "a", Date: day, Key: "2", Instrument: model.InstrumentRef{Key: "8", Ticker: "ACME", Market: "DE"}},
				{Account: "a", Date: day, Key: "3", Instrument: model.InstrumentRef{Key: "9", Ticker: "WRLD", ISIN: "IE0000000002"}},
			},
			Transactions: []model.Transaction{{Account: "a", ExternalID: "x", Instrument: model.InstrumentRef{Key: "7", Ticker: "ACME", Market: "US"}}},
		}, nil
	case string(doc.Content) == "dated":
		d := model.Day(doc.FetchedAt)
		return model.Records{
			Snapshots:    []model.AccountDate{{Account: "a", Date: d}},
			Positions:    []model.Position{{Account: "a", Date: d, Key: "1"}},
			Transactions: []model.Transaction{{Account: "a", ExternalID: "t"}},
		}, nil
	case string(doc.Content) == "empty":
		return model.Records{
			Snapshots: []model.AccountDate{{Account: "a", Date: day}, {Account: "b", Date: day}},
			Empty:     []model.AccountDate{{Account: "a", Date: day}},
			Totals:    []model.Total{{Account: "a", Date: day, Currency: "USD", Computed: decimal.NewNullDecimal(decimal.Zero), Source: model.FromSnapshot}},
		}, nil
	}
	ins, _ := env.Instrument("7")
	return model.Records{Transactions: []model.Transaction{{Account: "a", ExternalID: string(doc.Content), Symbol: ins.Symbol}}}, nil
}

func init() { source.Register(fakeSource{}) }

type fakeDB struct {
	docs    []store.RawDocument
	done    map[int64]string // raw id -> "ok" or the error
	applied []model.Records
	order   []int64
	meta    map[string]string
	resets  int
	had     bool
	ins     map[string]model.Instrument
	// applyErr fails ApplyRecords; down makes Ping fail too.
	applyErr  error
	down      bool
	locked    bool
	flags     []bool // every SetRebuilding call
	unwritten map[int64][]time.Time
	// failAt fails the write with this number (from 1), the database away.
	failAt, writes int
}

func newDB(docs ...store.RawDocument) *fakeDB {
	for i := range docs {
		docs[i].ID, docs[i].Connection = int64(i+1), "c"
	}
	return &fakeDB{docs: docs, done: map[int64]string{}, meta: map[string]string{}, ins: map[string]model.Instrument{}}
}

func (d *fakeDB) Unnormalised(context.Context, int, int) ([]store.RawRef, error) {
	var first, rest []store.RawRef
	for _, doc := range d.docs {
		if _, ok := d.done[doc.ID]; ok {
			continue
		}
		ref := store.RawRef{ID: doc.ID, Connection: doc.Connection, Endpoint: doc.Endpoint}
		if doc.Endpoint == "instruments" {
			first = append(first, ref)
		} else {
			rest = append(rest, ref)
		}
	}
	return append(first, rest...), nil
}
func (d *fakeDB) GetRaw(_ context.Context, id int64) (*store.RawDocument, error) {
	doc := d.docs[id-1]
	return &doc, nil
}
func (d *fakeDB) LockConnection(context.Context, string) (func(), bool, error) {
	if d.locked {
		return nil, false, nil
	}
	return func() {}, true, nil
}
func (d *fakeDB) UnwrittenDays(_ context.Context, id int64) ([]time.Time, error) {
	return d.unwritten[id], nil
}
func (d *fakeDB) Ping(context.Context) error {
	if d.down {
		return errors.New("database is away")
	}
	return nil
}

// write is one write of records; it fails as failAt and applyErr say.
func (d *fakeDB) write(recs model.Records) error {
	d.writes++
	if d.failAt != 0 && d.writes == d.failAt {
		d.down = true
		return errors.New("connection refused")
	}
	if d.applyErr != nil {
		return d.applyErr
	}
	d.applied = append(d.applied, recs)
	return nil
}
func (d *fakeDB) ApplyDay(_ context.Context, _ string, _ int64, recs model.Records) error {
	return d.write(recs)
}
func (d *fakeDB) ApplyRecords(_ context.Context, _ string, id int64, _ int, recs model.Records) error {
	if err := d.write(recs); err != nil {
		return err
	}
	d.done[id], d.order = "ok", append(d.order, id)
	for _, i := range recs.Instruments {
		d.ins[i.ExternalID] = i
	}
	return nil
}
func (d *fakeDB) MarkNormaliseError(_ context.Context, id int64, _ int, text string) error {
	d.done[id] = text
	return nil
}
func (d *fakeDB) Instruments(context.Context, string) (map[string]model.Instrument, error) {
	out := map[string]model.Instrument{}
	for k, v := range d.ins {
		out[k] = v
	}
	return out, nil
}
func (d *fakeDB) HadHoldings(context.Context, string, string, time.Time, int) (bool, error) {
	return d.had, nil
}
func (d *fakeDB) Meta(_ context.Context, k string) (string, error) { return d.meta[k], nil }
func (d *fakeDB) SetMeta(_ context.Context, k, v string) error     { d.meta[k] = v; return nil }
func (d *fakeDB) SetRebuilding(_ context.Context, on bool) error {
	d.flags = append(d.flags, on)
	return nil
}
func (d *fakeDB) ResetDerived(context.Context) error {
	d.resets++
	d.done, d.applied, d.order = map[int64]string{}, nil, nil
	return nil
}

func runner(db *fakeDB) *Runner {
	return New(db, map[string]string{"c": kind}, slog.New(slog.NewTextHandler(io.Discard, nil)))
}

var ctx = context.Background()

func raw(endpoint, content string) store.RawDocument {
	return store.RawDocument{Endpoint: endpoint, Content: []byte(content)}
}

func TestRunContinuesPastBadDocuments(t *testing.T) {
	db := newDB(raw("e", "one"), raw("e", "bad"), raw("e", "panic"), raw("e", "two"))
	res, err := runner(db).Run(ctx)
	if err != nil || res.Documents != 4 || res.Failed != 2 {
		t.Fatalf("result %+v, %v", res, err)
	}
	if db.done[1] != "ok" || db.done[4] != "ok" || db.done[2] != "unexpected shape" || !strings.Contains(db.done[3], "panic") {
		t.Errorf("done %v", db.done)
	}
	// Nothing is pending afterwards, the failed ones included.
	if res, _ := runner(db).Run(ctx); res.Documents != 0 {
		t.Errorf("second run handled %d documents", res.Documents)
	}
}

func TestInstrumentsOfTheSameSyncAreReadFirst(t *testing.T) {
	// The portfolio is stored before the instruments it refers to.
	db := newDB(raw("portfolio", "p"), raw("instruments", "i"))
	if _, err := runner(db).Run(ctx); err != nil {
		t.Fatal(err)
	}
	if len(db.order) != 2 || db.order[0] != 2 {
		t.Fatalf("order %v, want the instruments first", db.order)
	}
	if got := db.applied[1].Transactions[0].Symbol; got != "ACME" {
		t.Errorf("the portfolio did not see the instrument: symbol %q", got)
	}
}

func TestEmptyAccountKeepsItsLastSnapshotForAWhile(t *testing.T) {
	db := newDB(raw("e", "empty"))
	db.had = true
	res, _ := runner(db).Run(ctx)
	// The document is used; only the suspicious account is left as it was.
	if res.Failed != 0 || len(db.applied) != 1 {
		t.Fatalf("result %+v, applied %d", res, len(db.applied))
	}
	got := db.applied[0]
	if len(got.Snapshots) != 1 || got.Snapshots[0].Account != "b" || len(got.Totals) != 0 {
		t.Errorf("snapshots %+v totals %+v: account a must be left out, b kept", got.Snapshots, got.Totals)
	}
	// An account that held nothing lately is believed.
	fresh := newDB(raw("e", "empty"))
	if _, err := runner(fresh).Run(ctx); err != nil || len(fresh.applied[0].Snapshots) != 2 {
		t.Errorf("an empty account without recent holdings was not stored: %+v", fresh.applied)
	}
}

// The database being away is not the document's fault.
func TestDatabaseErrorDoesNotMarkTheDocument(t *testing.T) {
	db := newDB(raw("e", "one"), raw("e", "two"))
	db.applyErr, db.down = errors.New("connection refused"), true
	res, err := runner(db).Run(ctx)
	if err == nil || res.Failed != 0 || len(db.done) != 0 {
		t.Errorf("result %+v, err %v, done %v", res, err, db.done)
	}
	// With the database back, both are read.
	db.applyErr, db.down = nil, false
	if res, err := runner(db).Run(ctx); err != nil || res.Documents != 2 || res.Failed != 0 {
		t.Errorf("after recovery: %+v, %v", res, err)
	}
	// A failure that is the data's own (the database is fine) is recorded.
	bad := newDB(raw("e", "one"))
	bad.applyErr = errors.New("duplicate key")
	if res, err := runner(bad).Run(ctx); err != nil || res.Failed != 1 || bad.done[1] != "duplicate key" {
		t.Errorf("data fault: %+v, %v, %v", res, err, bad.done)
	}
}

func TestOnlyOneProcessNormalises(t *testing.T) {
	db := newDB(raw("e", "one"))
	db.locked = true
	if res, err := runner(db).Run(ctx); err != nil || res.Documents != 0 || len(db.done) != 0 {
		t.Errorf("ran although another process holds the lock: %+v, %v", res, err)
	}
}

// current is Version as it is stored.
var current = strconv.Itoa(Version)

func TestVersionChangeRebuilds(t *testing.T) {
	db := newDB(raw("e", "one"))
	db.meta[metaVersion] = "3"
	db.done[1] = "ok"
	res, err := runner(db).Run(ctx)
	if err != nil || db.resets != 1 || res.Documents != 1 || db.meta[metaVersion] != current {
		t.Errorf("resets %d, result %+v, meta %v, %v", db.resets, res, db.meta, err)
	}
	// A first start has nothing to throw away.
	first := newDB(raw("e", "one"))
	if _, err := runner(first).Run(ctx); err != nil || first.resets != 0 || first.meta[metaVersion] != current {
		t.Errorf("first start: resets %d, meta %v", first.resets, first.meta)
	}
}

func TestRebuildAndUnconfiguredConnection(t *testing.T) {
	db := newDB(raw("e", "one"))
	r := runner(db)
	_, _ = r.Run(ctx)
	if res, err := r.Rebuild(ctx); err != nil || db.resets != 1 || res.Documents != 1 {
		t.Errorf("rebuild: %+v, %v, resets %d", res, err, db.resets)
	}
	gone := newDB(raw("e", "one"))
	gone.docs[0].Connection = "removed"
	if res, _ := runner(gone).Run(ctx); res.Failed != 1 || !strings.Contains(gone.done[1], "not configured") {
		t.Errorf("document of a removed connection: %+v %v", res, gone.done)
	}
}

func TestRebuildTellsReadersWhileItRuns(t *testing.T) {
	db := newDB(raw("e", "one"))
	if _, err := runner(db).Rebuild(ctx); err != nil {
		t.Fatal(err)
	}
	if len(db.flags) < 2 || !db.flags[0] || db.flags[len(db.flags)-1] {
		t.Errorf("flag calls %v, want on first and off last", db.flags)
	}
}

// A rebuild the database interrupts leaves the derived data half made:
// readers and sinks must still be told so.
func TestARebuildStoppedByTheDatabaseKeepsTheFlag(t *testing.T) {
	db := newDB(raw("e", "one"))
	db.applyErr, db.down = errors.New("connection refused"), true
	if _, err := runner(db).Rebuild(ctx); err == nil {
		t.Fatal("rebuild succeeded with the database away")
	}
	if len(db.flags) == 0 || !db.flags[len(db.flags)-1] {
		t.Errorf("flag calls %v, want it left on", db.flags)
	}
	// The next run that finishes clears it.
	db.applyErr, db.down = nil, false
	if _, err := runner(db).Run(ctx); err != nil {
		t.Fatal(err)
	}
	if db.flags[len(db.flags)-1] {
		t.Errorf("flag calls %v, want it off after a finished run", db.flags)
	}
}

// An unchanged answer received on several days is read once by a rebuild;
// it must still write a snapshot for each of those days, as the syncs did.
func TestARebuildWritesEveryDayAnAnswerWasReceived(t *testing.T) {
	doc := raw("e", "dated")
	doc.LastSeenAt = time.Date(2026, 12, 3, 8, 0, 0, 0, time.UTC)
	db := newDB(doc)
	db.unwritten = map[int64][]time.Time{1: {
		time.Date(2026, 12, 1, 20, 0, 0, 0, time.UTC),
		time.Date(2026, 12, 2, 8, 0, 0, 0, time.UTC),
	}}
	if _, err := runner(db).Rebuild(ctx); err != nil {
		t.Fatal(err)
	}
	var days []string
	transactions := 0
	for _, recs := range db.applied {
		for _, s := range recs.Snapshots {
			days = append(days, s.Date.Format(time.DateOnly))
		}
		transactions += len(recs.Transactions)
	}
	if strings.Join(days, " ") != "2026-12-01 2026-12-02 2026-12-03" || transactions != 1 {
		t.Errorf("snapshot days %v, transactions %d; want all three days and the transactions once", days, transactions)
	}
}

func TestPinsGiveAnISINWhereTheBrokerGivesNone(t *testing.T) {
	db := newDB(raw("e", "held"))
	r := runner(db)
	r.SetPins([]Pin{
		{Connection: "c", Ticker: "ACME", ISIN: "XX0000000000"}, // any market: the one below is more exact
		{Connection: "c", Ticker: "acme", Market: "US", ISIN: "US0000000001"},
		{Connection: "other", Ticker: "ACME", Market: "DE", ISIN: "DE0000000009"},
		{Connection: "c", Ticker: "WRLD", ISIN: "IE0000000008"},
	})
	if _, err := r.Run(ctx); err != nil || len(db.applied) != 1 {
		t.Fatalf("%v, %d applied", err, len(db.applied))
	}
	recs := db.applied[0]
	us, de, wrld := recs.Positions[0].Instrument, recs.Positions[1].Instrument, recs.Positions[2].Instrument
	if us.ISIN != "US0000000001" || !us.Pinned || recs.Transactions[0].Instrument != us {
		t.Errorf("the pinned share: %+v, its trade %+v", us, recs.Transactions[0].Instrument)
	}
	if de.ISIN != "XX0000000000" {
		t.Errorf("another market or another connection's pin was used: %+v", de)
	}
	if wrld.ISIN != "IE0000000002" || wrld.Pinned {
		t.Errorf("the broker's own ISIN was replaced: %+v", wrld)
	}
}

func TestChangedPinsRebuild(t *testing.T) {
	db := newDB(raw("e", "one"))
	db.meta[metaVersion] = current
	r := runner(db)
	pins := []Pin{{Connection: "c", Ticker: "ACME", ISIN: "US0000000001"}, {Connection: "c", Ticker: "WRLD", ISIN: "IE0000000002"}}
	r.SetPins(pins)
	if _, err := r.Run(ctx); err != nil || db.resets != 1 {
		t.Fatalf("new pins: %d resets, %v", db.resets, err)
	}
	// The same pins, in another order: nothing to do.
	r.SetPins([]Pin{pins[1], pins[0]})
	if _, err := r.Run(ctx); err != nil || db.resets != 1 {
		t.Errorf("same pins: %d resets, %v", db.resets, err)
	}
	r.SetPins(nil)
	if _, err := r.Run(ctx); err != nil || db.resets != 2 || db.meta[metaVersion] != current {
		t.Errorf("pins removed: %d resets, meta %v, %v", db.resets, db.meta, err)
	}
}

// A document that speaks for several days is done only once every day is
// written: stopped in between, it is read again.
func TestADocumentStoppedBetweenItsDaysIsNotDone(t *testing.T) {
	doc := raw("e", "dated")
	doc.LastSeenAt = time.Date(2026, 12, 3, 8, 0, 0, 0, time.UTC)
	db := newDB(doc)
	db.unwritten = map[int64][]time.Time{1: {
		time.Date(2026, 12, 1, 20, 0, 0, 0, time.UTC),
		time.Date(2026, 12, 2, 8, 0, 0, 0, time.UTC),
	}}
	db.failAt = 2
	if _, err := runner(db).Run(ctx); err == nil {
		t.Fatal("want the database error")
	}
	if _, ok := db.done[1]; ok {
		t.Fatalf("the document is marked %q after one of its three days", db.done[1])
	}
	db.down, db.failAt = false, 0
	if res, err := runner(db).Run(ctx); err != nil || res.Documents != 1 || db.done[1] != "ok" {
		t.Errorf("read again: %+v, %v, %v", res, err, db.done)
	}
}
