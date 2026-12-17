package normalise

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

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
	case string(doc.Content) == "empty":
		return model.Records{Snapshots: []model.AccountDate{{Account: "a", Date: day}}, EmptySnapshot: true}, nil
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
func (d *fakeDB) ApplyRecords(_ context.Context, _ string, id int64, _ int, recs model.Records) error {
	d.done[id], d.applied, d.order = "ok", append(d.applied, recs), append(d.order, id)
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
func (d *fakeDB) HadPositions(context.Context, string, string, time.Time) (bool, error) {
	return d.had, nil
}
func (d *fakeDB) Meta(_ context.Context, k string) (string, error) { return d.meta[k], nil }
func (d *fakeDB) SetMeta(_ context.Context, k, v string) error     { d.meta[k] = v; return nil }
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

func TestEmptyPortfolioIsNotBelievedForAnAccountThatHeldSomething(t *testing.T) {
	db := newDB(raw("e", "empty"))
	db.had = true
	res, _ := runner(db).Run(ctx)
	if res.Failed != 1 || len(db.applied) != 0 || !strings.Contains(db.done[1], "empty portfolio") {
		t.Errorf("result %+v, done %v", res, db.done)
	}
	fresh := newDB(raw("e", "empty"))
	if res, _ := runner(fresh).Run(ctx); res.Failed != 0 || len(fresh.applied) != 1 {
		t.Errorf("a new, empty account was refused: %+v", res)
	}
}

func TestVersionChangeRebuilds(t *testing.T) {
	db := newDB(raw("e", "one"))
	db.meta[metaVersion] = "0"
	db.done[1] = "ok"
	res, err := runner(db).Run(ctx)
	if err != nil || db.resets != 1 || res.Documents != 1 || db.meta[metaVersion] != "1" {
		t.Errorf("resets %d, result %+v, meta %v, %v", db.resets, res, db.meta, err)
	}
	// A first start has nothing to throw away.
	first := newDB(raw("e", "one"))
	if _, err := runner(first).Run(ctx); err != nil || first.resets != 0 || first.meta[metaVersion] != "1" {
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
