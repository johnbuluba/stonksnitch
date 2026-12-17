package fx

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/johnbuluba/stonksnitch/internal/store"
)

const file = `<?xml version="1.0" encoding="UTF-8"?>
<gesmes:Envelope xmlns:gesmes="http://www.gesmes.org/xml/2002-08-01" xmlns="http://www.ecb.int/vocabulary/2002-08-01/eurofxref">
<gesmes:subject>Reference rates</gesmes:subject><gesmes:Sender><gesmes:name>European Central Bank</gesmes:name></gesmes:Sender>
<Cube>
<Cube time="2026-12-16"><Cube currency="USD" rate="1.0704"/><Cube currency="HKD" rate="8.3321"/></Cube>
<Cube time="2026-12-15"><Cube currency="USD" rate="1.0690"/><Cube currency="HKD" rate="8.3200"/></Cube>
</Cube></gesmes:Envelope>`

type fakeDB struct {
	latest time.Time
	stored []store.Rate
}

func (d *fakeDB) LatestRateDay(context.Context) (time.Time, error) { return d.latest, nil }
func (d *fakeDB) UpsertRates(_ context.Context, r []store.Rate) error {
	d.stored = append(d.stored, r...)
	return nil
}

func TestParse(t *testing.T) {
	rates, err := Parse([]byte(file))
	if err != nil || len(rates) != 4 {
		t.Fatalf("%d rates, %v", len(rates), err)
	}
	if r := rates[0]; r.Currency != "USD" || r.Rate.String() != "1.0704" || r.Day.Format(time.DateOnly) != "2026-12-16" {
		t.Errorf("first rate %+v", r)
	}
	for _, bad := range []string{"<html>maintenance</html>", "not xml", `<Envelope><Cube><Cube time="2026-12-16"><Cube currency="USD" rate="x"/></Cube></Cube></Envelope>`} {
		if _, err := Parse([]byte(bad)); err == nil {
			t.Errorf("no error for %q", bad)
		}
	}
}

func TestUpdateReadsWhatIsMissing(t *testing.T) {
	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		_, _ = w.Write([]byte(file))
	}))
	defer srv.Close()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	today := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)

	// Nothing stored: the whole history, everything in it kept.
	empty := &fakeDB{}
	u, err := New(empty, srv.URL, log)
	if err != nil {
		t.Fatal(err)
	}
	u.now = func() time.Time { return today }
	if n, err := u.Update(context.Background()); err != nil || n != 4 || paths[0] != pathAll {
		t.Errorf("first update: %d, %v, %v", n, err, paths)
	}
	// Rates up to the 15th stored: the short file, only the 16th kept.
	some := &fakeDB{latest: time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC)}
	u2, _ := New(some, srv.URL, log)
	u2.now = func() time.Time { return today }
	if n, err := u2.Update(context.Background()); err != nil || n != 2 || paths[1] != path90 || some.stored[0].Day.Day() != 16 {
		t.Errorf("later update: %d, %v, %v", n, err, paths)
	}
	// Rates months old: the whole history again.
	old := &fakeDB{latest: time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)}
	u3, _ := New(old, srv.URL, log)
	u3.now = func() time.Time { return today }
	if _, err := u3.Update(context.Background()); err != nil || paths[2] != pathAll {
		t.Errorf("stale update: %v, %v", err, paths)
	}
}
