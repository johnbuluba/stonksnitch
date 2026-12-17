package store

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/uptrace/bun"

	"github.com/johnbuluba/stonksnitch/internal/model"
)

// Rules that tie a broker's description to an instrument, weakest last.
const (
	ruleNew          = "new"
	ruleOverride     = "override"
	ruleISIN         = "isin"
	ruleTickerMarket = "ticker+market"
	ruleTicker       = "ticker" // a guess: one of the two did not name a country
)

// european are the countries a "European venue" may be in.
var european = map[string]bool{
	"AT": true, "BE": true, "CH": true, "CZ": true, "DE": true, "DK": true, "ES": true, "FI": true, "FR": true, "GB": true,
	"GR": true, "HU": true, "IE": true, "IT": true, "LU": true, "NL": true, "NO": true, "PL": true, "PT": true, "SE": true,
}

// marketsMayMatch reports whether two markets that are not equal could
// still be the same listing: one is not known, or one is "somewhere in
// Europe" and the other a European country.
func marketsMayMatch(a, b string) bool {
	switch {
	case a == "" || b == "":
		return true
	case a == model.MarketEurope:
		return european[b]
	case b == model.MarketEurope:
		return european[a]
	}
	return false
}

// sameFamily reports whether two kinds can be one instrument when only the
// ticker ties them: brokers disagree on whether a fund is a share, on
// nothing else.
func sameFamily(a, b string) bool {
	fund := func(k string) bool { return k == model.Stock || k == model.ETF }
	return a == b || (fund(a) && fund(b))
}

// instrumentResolver finds, within one transaction, the instrument each
// description belongs to, creating and joining instruments as it goes.
//
// Two descriptions are the same instrument when they carry the same ISIN,
// or the same ticker in the same market unless their ISINs differ. That
// does not depend on the order they arrive in: a description that ties two
// existing instruments together joins them. Where one side does not name
// its country the ticker alone decides, but only when exactly one
// instrument fits and nothing it is already known by under that ticker
// says otherwise; that is a guess and is recorded as one.
//
// Two things do depend on what was seen first: such a guess, and a
// description without an ISIN whose ticker and market fit two instruments
// with different ISINs. A pinned ISIN settles either.
type instrumentResolver struct {
	tx         bun.Tx
	connection string
	seen       map[model.InstrumentRef]int64
}

func newInstrumentResolver(tx bun.Tx, connection string) *instrumentResolver {
	return &instrumentResolver{tx: tx, connection: connection, seen: map[model.InstrumentRef]int64{}}
}

// resolve returns the instrument's id as a query argument: NULL for a
// description that names nothing.
func (r *instrumentResolver) resolve(ctx context.Context, ref model.InstrumentRef) (any, error) {
	ref.ISIN = strings.ToUpper(strings.TrimSpace(ref.ISIN))
	ref.Ticker = model.Ticker(ref.Ticker)
	ref.Market = strings.ToUpper(strings.TrimSpace(ref.Market))
	if !ref.Known() {
		return nil, nil
	}
	if ref.Key == "" {
		if ref.Key = ref.ISIN; ref.Key == "" {
			ref.Key = ref.Ticker + "@" + ref.Market
		}
	}
	if id, ok := r.seen[ref]; ok {
		return id, nil
	}
	id, err := r.find(ctx, ref)
	if err != nil {
		return nil, fmt.Errorf("instrument %s: %w", ref.Key, err)
	}
	r.seen[ref] = id
	return id, nil
}

func (r *instrumentResolver) find(ctx context.Context, ref model.InstrumentRef) (int64, error) {
	// A description seen before stays where it is, also when this document
	// says less about it (a trade list without ISINs).
	var known []struct {
		InstrumentID int64  `bun:"instrument_id"`
		ISIN         string `bun:"isin"`
		Ticker       string `bun:"ticker"`
		Market       string `bun:"market"`
		Rule         string `bun:"rule"`
		Whole        string `bun:"whole"` // the ISIN of the instrument
	}
	if err := r.tx.NewRaw(`
		SELECT a.instrument_id, a.isin, a.ticker, a.market, a.rule, i.isin AS whole
		FROM instrument_aliases a JOIN instruments i ON i.id = a.instrument_id WHERE a.connection = ? AND a.broker_key = ?`,
		r.connection, ref.Key).Scan(ctx, &known); err != nil {
		return 0, err
	}
	if len(known) == 1 && known[0].Ticker == ref.Ticker && known[0].Market == ref.Market && (ref.ISIN == "" || ref.ISIN == known[0].ISIN) {
		return known[0].InstrumentID, nil
	}

	// Instruments this description could be: isins maps each to its ISIN.
	isins := map[int64]string{}
	byISIN, exact, loose, differs := map[int64]bool{}, map[int64]bool{}, map[int64]bool{}, map[int64]bool{}
	// What the broker calls by one id is one instrument: where this
	// description stood until now is where it stays, with what was
	// recorded for it, unless that instrument has another ISIN.
	var was int64
	if len(known) == 1 && (ref.ISIN == "" || known[0].Whole == "" || known[0].Whole == ref.ISIN) {
		was = known[0].InstrumentID
		byISIN[was], isins[was] = true, known[0].Whole
	}
	if ref.ISIN != "" {
		var ids []int64
		if err := r.tx.NewRaw(`SELECT id FROM instruments WHERE isin = ?`, ref.ISIN).Scan(ctx, &ids); err != nil {
			return 0, err
		}
		for _, id := range ids {
			byISIN[id], isins[id] = true, ref.ISIN
		}
	}
	if ref.Ticker != "" {
		var rows []struct {
			InstrumentID int64  `bun:"instrument_id"`
			ISIN         string `bun:"isin"`
			Market       string `bun:"market"`
			Kind         string `bun:"kind"`
		}
		if err := r.tx.NewRaw(`
			SELECT a.instrument_id, i.isin, a.market, a.kind FROM instrument_aliases a JOIN instruments i ON i.id = a.instrument_id
			WHERE a.ticker = ? AND NOT (a.connection = ? AND a.broker_key = ?)`, ref.Ticker, r.connection, ref.Key).Scan(ctx, &rows); err != nil {
			return 0, err
		}
		for _, c := range rows {
			if ref.ISIN != "" && c.ISIN != "" && c.ISIN != ref.ISIN {
				continue // another instrument under the same ticker
			}
			switch {
			case ref.Market != "" && c.Market == ref.Market:
				exact[c.InstrumentID], isins[c.InstrumentID] = true, c.ISIN
			case !marketsMayMatch(ref.Market, c.Market):
				// Known under this ticker in another country: an
				// alias of it that names no country is no bridge.
				differs[c.InstrumentID] = true
			case sameFamily(ref.Kind, c.Kind):
				loose[c.InstrumentID], isins[c.InstrumentID] = true, c.ISIN
			}
		}
	}
	for id := range loose {
		if exact[id] || byISIN[id] || differs[id] {
			delete(loose, id)
		}
	}
	if len(loose) != 1 {
		loose = map[int64]bool{} // none, or no way to tell which
	}
	var found []int64
	distinct := map[string]bool{}
	for id, isin := range isins {
		if !byISIN[id] && !exact[id] && !loose[id] {
			continue
		}
		found = append(found, id)
		if isin != "" {
			distinct[isin] = true
		}
	}
	sort.Slice(found, func(i, j int) bool { return found[i] < found[j] })

	rule, target := ruleNew, int64(0)
	switch {
	case len(found) == 0:
	case len(distinct) > 1:
		// The ticker fits instruments with different ISINs and this
		// description has none: it is not known which one it is.
		for _, id := range found {
			if isins[id] == "" {
				target, rule = id, ruleTickerMarket
				break
			}
		}
	default:
		target = found[0]
		for _, id := range found {
			if isins[id] != "" {
				target = id
			}
		}
		for _, id := range found {
			if id == target {
				continue
			}
			if err := r.join(ctx, id, target); err != nil {
				return 0, err
			}
		}
		// The weakest tie this description made.
		rule = ruleISIN
		for id := range exact {
			if !byISIN[id] {
				rule = ruleTickerMarket
			}
		}
		if len(loose) > 0 {
			rule = ruleTicker
		}
		if len(found) == 1 && target == was {
			rule = known[0].Rule // nothing new was tied
		}
	}
	if target == 0 {
		if err := r.tx.NewRaw(`INSERT INTO instruments (isin) VALUES (?) RETURNING id`, ref.ISIN).Scan(ctx, &target); err != nil {
			return 0, err
		}
	} else if ref.ISIN != "" && isins[target] == "" {
		if _, err := r.tx.ExecContext(ctx, `UPDATE instruments SET isin = ? WHERE id = ?`, ref.ISIN, target); err != nil {
			return 0, err
		}
	}
	if ref.Pinned {
		rule = ruleOverride
	}
	if _, err := r.tx.ExecContext(ctx, `
		INSERT INTO instrument_aliases (connection, broker_key, instrument_id, isin, ticker, market, name, kind, currency, rule)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (connection, broker_key) DO UPDATE SET
			instrument_id = EXCLUDED.instrument_id, isin = EXCLUDED.isin, ticker = EXCLUDED.ticker, market = EXCLUDED.market,
			name = COALESCE(NULLIF(EXCLUDED.name, ''), instrument_aliases.name),
			kind = COALESCE(NULLIF(EXCLUDED.kind, ''), instrument_aliases.kind),
			currency = COALESCE(NULLIF(EXCLUDED.currency, ''), instrument_aliases.currency), rule = EXCLUDED.rule`,
		r.connection, ref.Key, target, ref.ISIN, ref.Ticker, ref.Market, ref.Name, ref.Kind, ref.Currency, rule); err != nil {
		return 0, err
	}
	return target, r.describe(ctx, target)
}

// join makes everything that pointed at one instrument point at another.
func (r *instrumentResolver) join(ctx context.Context, from, into int64) error {
	for _, table := range []string{"position_snapshots", "transactions", "instrument_aliases"} {
		if _, err := r.tx.ExecContext(ctx, `UPDATE ? SET instrument_id = ? WHERE instrument_id = ?`, bun.Ident(table), into, from); err != nil {
			return err
		}
	}
	if _, err := r.tx.ExecContext(ctx, `DELETE FROM instruments WHERE id = ?`, from); err != nil {
		return err
	}
	for ref, id := range r.seen {
		if id == from {
			r.seen[ref] = into
		}
	}
	return nil
}

// describe copies to an instrument the description of the best of its
// aliases: one with an ISIN, then one that names a country, then by name,
// so that it reads the same whatever order the brokers were heard in. A
// detail the best alias lacks comes from the best one that has it.
func (r *instrumentResolver) describe(ctx context.Context, id int64) error {
	_, err := r.tx.ExecContext(ctx, `
		WITH a AS (
			SELECT ticker, market, name, kind, currency,
				row_number() OVER (ORDER BY (isin <> '') DESC, (market NOT IN ('', ?)) DESC, connection, broker_key) AS n
			FROM instrument_aliases WHERE instrument_id = ?)
		UPDATE instruments i SET ticker = best.ticker, market = best.market,
			name = coalesce((SELECT name FROM a WHERE name <> '' ORDER BY n LIMIT 1), ''),
			kind = coalesce((SELECT kind FROM a WHERE kind <> '' ORDER BY n LIMIT 1), ''),
			currency = coalesce((SELECT currency FROM a WHERE currency <> '' ORDER BY n LIMIT 1), '')
		FROM a best WHERE best.n = 1 AND i.id = ?`, model.MarketEurope, id, id)
	return err
}
