// Package fx keeps the European Central Bank's daily reference rates, which
// turn every amount into euro.
package fx

import (
	"context"
	"encoding/xml"
	"fmt"
	"log/slog"
	"net/http"
	"sort"
	"time"

	"github.com/johnbuluba/stonksnitch/internal/source"
	"github.com/johnbuluba/stonksnitch/internal/store"
)

const (
	// DefaultBase is where the ECB publishes the rates.
	DefaultBase = "https://www.ecb.europa.eu"
	// pathAll has every day since 1999; path90 the last ninety days.
	pathAll = "/stats/eurofxref/eurofxref-hist.xml"
	path90  = "/stats/eurofxref/eurofxref-hist-90d.xml"
	// recent is how old the stored rates may be for the short file to
	// cover the gap.
	recent = 60 * 24 * time.Hour
)

// DB is the storage the updater needs; *store.Store implements it.
type DB interface {
	LatestRateDay(ctx context.Context) (time.Time, error)
	UpsertRates(ctx context.Context, rates []store.Rate) error
}

// Updater fetches the rates that are missing.
type Updater struct {
	db     DB
	client *source.Client
	log    *slog.Logger
	now    func() time.Time
}

// New returns an updater reading from base (DefaultBase outside tests).
func New(db DB, base string, log *slog.Logger) (*Updater, error) {
	client, err := source.NewClient("ecb", base, []source.Rule{
		{Method: http.MethodGet, Path: pathAll}, {Method: http.MethodGet, Path: path90},
	}, nil, nil)
	if err != nil {
		return nil, err
	}
	return &Updater{db: db, client: client, log: log, now: time.Now}, nil
}

// Update stores the rates published since the last stored day. It reads the
// whole history the first time and the ninety-day file afterwards.
func (u *Updater) Update(ctx context.Context) (int, error) {
	latest, err := u.db.LatestRateDay(ctx)
	if err != nil {
		return 0, err
	}
	path := path90
	if latest.IsZero() || u.now().Sub(latest) > recent {
		path = pathAll
	}
	resp, err := u.client.Do(ctx, source.Request{Method: http.MethodGet, Path: path})
	if err != nil {
		return 0, err
	}
	if resp.Status != http.StatusOK {
		return 0, source.Errorf(source.ClassifyStatus(resp.Status), "ECB rates: HTTP %d", resp.Status)
	}
	rates, err := Parse(resp.Body)
	if err != nil {
		return 0, source.Classify(source.ClassBadResponse, err)
	}
	fresh := rates[:0]
	for _, r := range rates {
		if r.Day.After(latest) {
			fresh = append(fresh, r)
		}
	}
	// Oldest first: if the import stops half-way, the latest stored day
	// is the last one written and the next run continues from it.
	sort.SliceStable(fresh, func(i, j int) bool { return fresh[i].Day.Before(fresh[j].Day) })
	if err := u.db.UpsertRates(ctx, fresh); err != nil {
		return 0, err
	}
	if len(fresh) > 0 {
		u.log.Info("exchange rates updated", "rates", len(fresh), "file", path)
	}
	return len(fresh), nil
}

// Parse reads an ECB reference-rate file: one euro is `rate` units of each
// currency, per day.
func Parse(body []byte) ([]store.Rate, error) {
	var doc struct {
		Days []struct {
			Time  string `xml:"time,attr"`
			Rates []struct {
				Currency string `xml:"currency,attr"`
				Rate     string `xml:"rate,attr"`
			} `xml:"Cube"`
		} `xml:"Cube>Cube"`
	}
	if err := xml.Unmarshal(body, &doc); err != nil {
		return nil, fmt.Errorf("ECB rates: the file is not XML: %w", err)
	}
	var out []store.Rate
	for _, d := range doc.Days {
		day, err := time.Parse(time.DateOnly, d.Time)
		if err != nil {
			return nil, fmt.Errorf("ECB rates: bad day %q", d.Time)
		}
		for _, r := range d.Rates {
			rate, err := source.Dec(r.Rate)
			if err != nil || !rate.IsPositive() {
				return nil, fmt.Errorf("ECB rates: bad rate %q for %s on %s", r.Rate, r.Currency, d.Time)
			}
			out = append(out, store.Rate{Day: day, Currency: r.Currency, Rate: rate})
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("ECB rates: the file holds no rates")
	}
	return out, nil
}
