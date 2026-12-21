package store

import (
	"context"
	"fmt"
	"regexp"
	"time"

	"github.com/shopspring/decimal"
	"github.com/uptrace/bun"

	"github.com/johnbuluba/stonksnitch/internal/model"
)

// num and nnum turn decimals into SQL arguments: the exact text, or NULL.
func num(d decimal.Decimal) string { return d.String() }

func nnum(d decimal.NullDecimal) any {
	if !d.Valid {
		return nil
	}
	return d.Decimal.String()
}

func dayArg(t time.Time) string { return t.UTC().Format(time.DateOnly) }

// ApplyRecords writes what one raw document yielded and notes the document
// as normalised, all or nothing. The snapshots the document describes
// replace what was stored for those account-days.
func (s *Store) ApplyRecords(ctx context.Context, connection string, rawID int64, version int, recs model.Records) error {
	return s.applyRecords(ctx, connection, rawID, version, true, recs)
}

// ApplyDay writes what one raw document yielded for one of the earlier
// days it was received on, as ApplyRecords does, without noting the
// document as normalised: that waits for its last day.
func (s *Store) ApplyDay(ctx context.Context, connection string, rawID int64, recs model.Records) error {
	return s.applyRecords(ctx, connection, rawID, 0, false, recs)
}

func (s *Store) applyRecords(ctx context.Context, connection string, rawID int64, version int, mark bool, recs model.Records) error {
	// Positions and cash may only be written for the account-days the
	// document declares as snapshots: those are emptied first, so a replay
	// replaces them. Anything else would pile up on every replay.
	declared := map[string]bool{}
	for _, snap := range recs.Snapshots {
		declared[snap.Account+"|"+dayArg(snap.Date)] = true
	}
	for _, p := range recs.Positions {
		if !declared[p.Account+"|"+dayArg(p.Date)] {
			return fmt.Errorf("store: document %d has a position outside its snapshots (%s, %s)", rawID, p.Account, dayArg(p.Date))
		}
	}
	// Balances that share a bucket (two copies of one trader) are one row.
	type cashKey struct{ account, day, currency, bucket string }
	cashSum := map[cashKey]model.Cash{}
	var cashOrder []cashKey
	for _, c := range recs.Cash {
		if !declared[c.Account+"|"+dayArg(c.Date)] {
			return fmt.Errorf("store: document %d has cash outside its snapshots (%s, %s)", rawID, c.Account, dayArg(c.Date))
		}
		k := cashKey{c.Account, dayArg(c.Date), c.Currency, c.Bucket}
		if prev, seen := cashSum[k]; seen {
			c.Amount = c.Amount.Add(prev.Amount)
		} else {
			cashOrder = append(cashOrder, k)
		}
		cashSum[k] = c
	}
	err := s.db.RunInTx(ctx, nil, func(ctx context.Context, tx bun.Tx) error {
		for _, snap := range recs.Snapshots {
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO snapshot_days (connection, account_id, day, raw_id) VALUES (?, ?, ?::date, ?)
				ON CONFLICT (connection, account_id, day) DO UPDATE SET raw_id = EXCLUDED.raw_id`,
				connection, snap.Account, dayArg(snap.Date), rawID); err != nil {
				return err
			}
			for _, table := range []string{"position_snapshots", "cash_snapshots"} {
				if _, err := tx.ExecContext(ctx, `DELETE FROM `+table+` WHERE connection = ? AND account_id = ? AND day = ?::date`,
					connection, snap.Account, dayArg(snap.Date)); err != nil {
					return err
				}
			}
		}
		instruments := newInstrumentResolver(tx, connection)
		for _, p := range recs.Positions {
			instrument, err := instruments.resolve(ctx, p.Instrument)
			if err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO position_snapshots (connection, account_id, day, position_key, symbol, isin, name, asset_class,
					quantity, price, currency, price_currency, equity, exposure, cost, unrealised_pnl, leverage, side, copied_from, raw_id,
					instrument_id, form)
				VALUES (?, ?, ?::date, ?, ?, ?, ?, ?, ?::numeric, ?::numeric, ?, ?, ?::numeric, ?::numeric, ?::numeric, ?::numeric, ?, ?, ?, ?, ?, ?)`,
				connection, p.Account, dayArg(p.Date), p.Key, p.Symbol, p.ISIN, p.Name, p.AssetClass,
				num(p.Quantity), num(p.Price), p.Currency, p.PriceCurrency, num(p.Equity), num(p.Exposure), nnum(p.Cost), nnum(p.UnrealisedPnL),
				max(p.Leverage, 1), sideOrLong(p.Side), p.CopiedFrom, rawID, instrument, formOrAsset(p.Form)); err != nil {
				return fmt.Errorf("position %s: %w", p.Key, err)
			}
		}
		for _, k := range cashOrder {
			c := cashSum[k]
			// A plain insert: a row that is already there is an error,
			// never a doubled amount.
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO cash_snapshots (connection, account_id, day, currency, bucket, copied_from, amount, raw_id)
				VALUES (?, ?, ?::date, ?, ?, ?, ?::numeric, ?)`,
				connection, c.Account, dayArg(c.Date), c.Currency, c.Bucket, c.CopiedFrom, num(c.Amount), rawID); err != nil {
				return fmt.Errorf("cash %s %s: %w", c.Currency, c.Bucket, err)
			}
		}
		for _, t := range recs.Totals {
			// Figures from different documents meet in one row. A figure
			// that came with a snapshot is not replaced by one from a
			// history list; otherwise the newer document wins.
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO account_totals (connection, account_id, day, currency, broker_total, computed_total, source)
				VALUES (?, ?, ?::date, ?, ?::numeric, ?::numeric, ?)
				ON CONFLICT (connection, account_id, day, currency) DO UPDATE SET
					broker_total = CASE
						WHEN EXCLUDED.broker_total IS NULL THEN account_totals.broker_total
						WHEN account_totals.source = 'snapshot' AND EXCLUDED.source <> 'snapshot'
							AND account_totals.broker_total IS NOT NULL THEN account_totals.broker_total
						ELSE EXCLUDED.broker_total END,
					computed_total = COALESCE(EXCLUDED.computed_total, account_totals.computed_total),
					source = CASE WHEN account_totals.source = 'snapshot' THEN 'snapshot' ELSE EXCLUDED.source END`,
				connection, t.Account, dayArg(t.Date), t.Currency, nnum(t.Broker), nnum(t.Computed), t.Source); err != nil {
				return fmt.Errorf("total %s: %w", dayArg(t.Date), err)
			}
		}
		for _, x := range recs.Transactions {
			instrument, err := instruments.resolve(ctx, x.Instrument)
			if err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO transactions (connection, account_id, external_id, ts, type, broker_type, asset_class, symbol, isin, name,
					quantity, price, currency, price_currency, amount, fee, fee_currency, copied, raw_id, instrument_id, supplementary)
				VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?::numeric, ?::numeric, ?, ?, ?::numeric, ?::numeric, ?, ?, ?, ?, ?)
				ON CONFLICT (connection, account_id, external_id) DO UPDATE SET
					ts = EXCLUDED.ts, type = EXCLUDED.type, broker_type = EXCLUDED.broker_type, asset_class = EXCLUDED.asset_class,
					symbol = EXCLUDED.symbol, isin = EXCLUDED.isin, name = EXCLUDED.name, quantity = EXCLUDED.quantity,
					price = EXCLUDED.price, currency = EXCLUDED.currency, price_currency = EXCLUDED.price_currency,
					amount = EXCLUDED.amount, fee = EXCLUDED.fee,
					fee_currency = EXCLUDED.fee_currency, copied = EXCLUDED.copied, raw_id = EXCLUDED.raw_id,
					instrument_id = EXCLUDED.instrument_id, supplementary = EXCLUDED.supplementary
				WHERE NOT EXCLUDED.supplementary OR transactions.supplementary`,
				connection, x.Account, x.ExternalID, x.Time.UTC(), x.Type, x.BrokerType, x.AssetClass, x.Symbol, x.ISIN, x.Name,
				nnum(x.Quantity), nnum(x.Price), x.Currency, x.PriceCurrency, nnum(x.Amount), nnum(x.Fee), x.FeeCurrency, x.Copied, rawID, instrument, x.Supplementary); err != nil {
				return fmt.Errorf("transaction %s: %w", x.ExternalID, err)
			}
		}
		for _, i := range recs.Instruments {
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO broker_instruments (connection, external_id, symbol, name, type) VALUES (?, ?, ?, ?, ?)
				ON CONFLICT (connection, external_id) DO UPDATE SET symbol = EXCLUDED.symbol, name = EXCLUDED.name, type = EXCLUDED.type`,
				connection, i.ExternalID, i.Symbol, i.Name, i.Type); err != nil {
				return fmt.Errorf("instrument %s: %w", i.ExternalID, err)
			}
		}
		if !mark {
			return nil
		}
		return markNormalised(ctx, tx, rawID, version, true, "", recs.Unknown)
	})
	if err != nil {
		return fmt.Errorf("store: apply records of document %d: %w", rawID, err)
	}
	return nil
}

func formOrAsset(form string) string {
	if form == "" {
		return model.FormAsset
	}
	return form
}

func sideOrLong(side string) string {
	if side == "" {
		return "long"
	}
	return side
}

func markNormalised(ctx context.Context, db bun.IDB, rawID int64, version int, ok bool, errText string, unknown int) error {
	_, err := db.ExecContext(ctx, `
		INSERT INTO normalised_documents (raw_id, version, ok, error, unknown, at) VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT (raw_id) DO UPDATE SET version = EXCLUDED.version, ok = EXCLUDED.ok, error = EXCLUDED.error,
			unknown = EXCLUDED.unknown, at = EXCLUDED.at`,
		rawID, version, ok, errText, unknown, now())
	return err
}

// MarkNormaliseError notes that a document could not be turned into records.
func (s *Store) MarkNormaliseError(ctx context.Context, rawID int64, version int, errText string) error {
	if err := markNormalised(ctx, s.db, rawID, version, false, errText, 0); err != nil {
		return fmt.Errorf("store: mark normalise error: %w", err)
	}
	return nil
}

// RawRef names a raw document without its content.
type RawRef struct {
	ID         int64  `bun:"id"`
	Connection string `bun:"connection"`
	Endpoint   string `bun:"endpoint"`
}

// Unnormalised returns the raw documents not yet handled by this version of
// the mapping: instrument descriptions first, because the other documents
// of the same sync refer to them, then oldest first.
func (s *Store) Unnormalised(ctx context.Context, version, limit int) ([]RawRef, error) {
	var refs []RawRef
	err := s.db.NewRaw(`
		SELECT r.id, r.connection, r.endpoint FROM raw_documents r
		LEFT JOIN normalised_documents n ON n.raw_id = r.id AND n.version = ?
		WHERE n.raw_id IS NULL ORDER BY (r.endpoint = 'instruments') DESC, r.id LIMIT ?`, version, limit).Scan(ctx, &refs)
	if err != nil {
		return nil, fmt.Errorf("store: unnormalised documents: %w", err)
	}
	return refs, nil
}

// UnnormalisedIDs returns the ids of Unnormalised, in its order.
func (s *Store) UnnormalisedIDs(ctx context.Context, version, limit int) ([]int64, error) {
	refs, err := s.Unnormalised(ctx, version, limit)
	if err != nil {
		return nil, err
	}
	ids := make([]int64, len(refs))
	for i, r := range refs {
		ids[i] = r.ID
	}
	return ids, nil
}

// NormaliseStat counts, for one connection, the documents that could not
// be read and the rows kept without being understood.
type NormaliseStat struct {
	Errors  int
	Unknown int
}

// NormaliseStats returns the counts per connection.
func (s *Store) NormaliseStats(ctx context.Context) (map[string]NormaliseStat, error) {
	var rows []struct {
		Connection string `bun:"connection"`
		Errors     int    `bun:"errors"`
		Unknown    int    `bun:"unknown"`
	}
	err := s.db.NewRaw(`
		SELECT r.connection, count(*) FILTER (WHERE NOT n.ok) AS errors, coalesce(sum(n.unknown), 0)::int AS unknown
		FROM normalised_documents n JOIN raw_documents r ON r.id = n.raw_id GROUP BY r.connection`).Scan(ctx, &rows)
	if err != nil {
		return nil, fmt.Errorf("store: normalise stats: %w", err)
	}
	out := make(map[string]NormaliseStat, len(rows))
	for _, r := range rows {
		out[r.Connection] = NormaliseStat{Errors: r.Errors, Unknown: r.Unknown}
	}
	return out, nil
}

// ResetDerived empties everything that is made from raw documents, so that
// it can be made again. Exchange rates stay: they come from elsewhere.
func (s *Store) ResetDerived(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, `TRUNCATE snapshot_days, position_snapshots, cash_snapshots, account_totals, transactions, broker_instruments,
		instrument_aliases, instruments, normalised_documents RESTART IDENTITY`)
	if err != nil {
		return fmt.Errorf("store: reset derived data: %w", err)
	}
	return nil
}

// Instruments returns what a connection's broker said about its instruments,
// by the broker's id.
func (s *Store) Instruments(ctx context.Context, connection string) (map[string]model.Instrument, error) {
	var rows []struct {
		ExternalID string `bun:"external_id"`
		Symbol     string `bun:"symbol"`
		Name       string `bun:"name"`
		Type       string `bun:"type"`
	}
	if err := s.db.NewRaw(`SELECT external_id, symbol, name, type FROM broker_instruments WHERE connection = ?`, connection).Scan(ctx, &rows); err != nil {
		return nil, fmt.Errorf("store: instruments: %w", err)
	}
	out := make(map[string]model.Instrument, len(rows))
	for _, r := range rows {
		out[r.ExternalID] = model.Instrument{ExternalID: r.ExternalID, Symbol: r.Symbol, Name: r.Name, Type: r.Type}
	}
	return out, nil
}

// HadHoldings reports whether the account held any position or cash in a
// snapshot of the given day or of the `days` days before it.
func (s *Store) HadHoldings(ctx context.Context, connection, account string, on time.Time, days int) (bool, error) {
	from := dayArg(on.AddDate(0, 0, -days))
	var had bool
	err := s.db.NewRaw(`
		SELECT EXISTS (SELECT 1 FROM position_snapshots WHERE connection = ? AND account_id = ? AND day BETWEEN ?::date AND ?::date)
		    OR EXISTS (SELECT 1 FROM cash_snapshots WHERE connection = ? AND account_id = ? AND day BETWEEN ?::date AND ?::date AND amount <> 0)`,
		connection, account, from, dayArg(on), connection, account, from, dayArg(on)).Scan(ctx, &had)
	if err != nil {
		return false, fmt.Errorf("store: had holdings: %w", err)
	}
	return had, nil
}

// Meta returns a stored setting of the derived data, or "".
func (s *Store) Meta(ctx context.Context, key string) (string, error) {
	var value string
	err := s.db.NewRaw(`SELECT value FROM derived_meta WHERE key = ?`, key).Scan(ctx, &value)
	if noRows(err) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("store: meta: %w", err)
	}
	return value, nil
}

// SetMeta stores a setting of the derived data.
func (s *Store) SetMeta(ctx context.Context, key, value string) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO derived_meta (key, value) VALUES (?, ?) ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value`, key, value)
	if err != nil {
		return fmt.Errorf("store: set meta: %w", err)
	}
	return nil
}

// Rate is an ECB reference rate: one euro is Rate units of Currency.
type Rate struct {
	Day      time.Time
	Currency string
	Rate     decimal.Decimal
}

// UpsertRates stores exchange rates.
func (s *Store) UpsertRates(ctx context.Context, rates []Rate) error {
	const batch = 500
	for start := 0; start < len(rates); start += batch {
		err := s.db.RunInTx(ctx, nil, func(ctx context.Context, tx bun.Tx) error {
			for _, r := range rates[start:min(start+batch, len(rates))] {
				if _, err := tx.ExecContext(ctx, `
					INSERT INTO fx_rates (day, currency, rate) VALUES (?::date, ?, ?::numeric)
					ON CONFLICT (currency, day) DO UPDATE SET rate = EXCLUDED.rate`, dayArg(r.Day), r.Currency, num(r.Rate)); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			return fmt.Errorf("store: upsert rates: %w", err)
		}
	}
	return nil
}

// LatestRateDay returns the most recent day rates are stored for, or the
// zero time.
func (s *Store) LatestRateDay(ctx context.Context) (time.Time, error) {
	var day *time.Time
	if err := s.db.NewRaw(`SELECT max(day) FROM fx_rates`).Scan(ctx, &day); err != nil {
		return time.Time{}, fmt.Errorf("store: latest rate day: %w", err)
	}
	if day == nil {
		return time.Time{}, nil
	}
	return day.UTC(), nil
}

// readable is what a read-only role may see: the normalised data, never the
// raw broker answers.
var readable = []string{"portfolio_daily", "snapshot_days", "position_snapshots", "cash_snapshots", "account_totals", "transactions", "instruments", "instrument_aliases", "broker_instruments", "fx_rates", "settings", "configured_connections"}

// GrantRead lets an existing database role read the normalised data, for a
// dashboard. It reports false when the role does not exist.
func (s *Store) GrantRead(ctx context.Context, role string) (bool, error) {
	var exists bool
	if err := s.db.NewRaw(`SELECT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = ?)`, role).Scan(ctx, &exists); err != nil {
		return false, fmt.Errorf("store: grant read: %w", err)
	}
	if !exists {
		return false, nil
	}
	for _, table := range readable {
		if _, err := s.db.ExecContext(ctx, `GRANT SELECT ON ? TO ?`, bun.Ident(table), bun.Ident(role)); err != nil {
			return false, fmt.Errorf("store: grant read on %s: %w", table, err)
		}
	}
	// A database created by an operator may not let every role connect.
	var database string
	if err := s.db.NewRaw(`SELECT current_database()`).Scan(ctx, &database); err != nil {
		return false, fmt.Errorf("store: grant read: %w", err)
	}
	if _, err := s.db.ExecContext(ctx, `GRANT CONNECT ON DATABASE ? TO ?`, bun.Ident(database), bun.Ident(role)); err != nil {
		return false, fmt.Errorf("store: grant connect: %w", err)
	}
	if _, err := s.db.ExecContext(ctx, `GRANT USAGE ON SCHEMA public TO ?`, bun.Ident(role)); err != nil {
		return false, fmt.Errorf("store: grant read: %w", err)
	}
	return true, nil
}

const metaRebuilding = "rebuilding"

// SetRebuilding notes that the derived data is being made again.
func (s *Store) SetRebuilding(ctx context.Context, on bool) error {
	value := ""
	if on {
		value = "1"
	}
	return s.SetMeta(ctx, metaRebuilding, value)
}

// Rebuilding reports whether the derived data is being made again, in which
// case what is read from it is incomplete.
func (s *Store) Rebuilding(ctx context.Context) (bool, error) {
	value, err := s.Meta(ctx, metaRebuilding)
	return value != "", err
}

// BaseCurrency is the code of the currency totals are given in.
func (s *Store) BaseCurrency(ctx context.Context) (string, error) {
	var code string
	if err := s.db.NewRaw(`SELECT `+baseSetting).Scan(ctx, &code); err != nil {
		return "", fmt.Errorf("store: base currency: %w", err)
	}
	return code, nil
}

// SetBaseCurrency changes the currency totals are given in. Nothing stored
// is in the base currency, so every figure follows at once.
func (s *Store) SetBaseCurrency(ctx context.Context, code string) error {
	if !currencyCode.MatchString(code) {
		return fmt.Errorf("store: base currency %q is not a three-letter code such as EUR", code)
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO settings (key, value) VALUES ('base_currency', ?) ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value`, code)
	if err != nil {
		return fmt.Errorf("store: set base currency: %w", err)
	}
	return nil
}

// SetConnections records which connections the configuration names. Data
// stored under any other name stays, but is left out of every figure.
func (s *Store) SetConnections(ctx context.Context, names []string) error {
	err := s.db.RunInTx(ctx, nil, func(ctx context.Context, tx bun.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM configured_connections`); err != nil {
			return err
		}
		for _, name := range names {
			if _, err := tx.ExecContext(ctx, `INSERT INTO configured_connections (name) VALUES (?) ON CONFLICT DO NOTHING`, name); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("store: set connections: %w", err)
	}
	return nil
}

var currencyCode = regexp.MustCompile(`^[A-Z]{3}$`)

// BaseCurrencyHasRates reports whether amounts in other currencies can be
// valued: the base is the euro, or the ECB published a rate for it lately.
func (s *Store) BaseCurrencyHasRates(ctx context.Context) (bool, error) {
	var known bool
	err := s.db.NewRaw(`SELECT `+baseSetting+` = 'EUR' OR EXISTS (
		SELECT 1 FROM fx_rates f WHERE f.currency = `+baseSetting+` AND f.day >= current_date - 10)`).Scan(ctx, &known)
	if err != nil {
		return false, fmt.Errorf("store: base currency rates: %w", err)
	}
	return known, nil
}

// UnwrittenDays returns, for an answer received on several days, the last
// time it was received on each earlier day for which it was the latest
// answer of its kind and has written no snapshot yet. A sync writes each
// day as it comes; after the derived data is emptied, a rebuild reads the
// answer once and needs these to write the other days again.
func (s *Store) UnwrittenDays(ctx context.Context, rawID int64) ([]time.Time, error) {
	var rows []struct {
		Last time.Time `bun:"last"`
	}
	err := s.db.NewRaw(`
		WITH doc AS (SELECT id, connection, endpoint, account_id FROM raw_documents WHERE id = ?),
		days AS (
			SELECT (s.seen_at AT TIME ZONE 'UTC')::date AS day, max(s.seen_at) AS last
			FROM raw_sightings s JOIN doc ON s.raw_id = doc.id GROUP BY 1)
		SELECT days.last FROM days, doc
		WHERE days.day < (SELECT max(day) FROM days)
		AND NOT EXISTS (
			SELECT 1 FROM raw_sightings s2 JOIN raw_documents r2 ON r2.id = s2.raw_id
			WHERE r2.connection = doc.connection AND r2.endpoint = doc.endpoint
				AND r2.account_id IS NOT DISTINCT FROM doc.account_id AND r2.id <> doc.id
				AND (s2.seen_at AT TIME ZONE 'UTC')::date = days.day AND s2.seen_at > days.last)
		AND NOT EXISTS (SELECT 1 FROM snapshot_days sd WHERE sd.raw_id = doc.id AND sd.day = days.day)
		ORDER BY days.last`, rawID).Scan(ctx, &rows)
	if err != nil {
		return nil, fmt.Errorf("store: unwritten days: %w", err)
	}
	out := make([]time.Time, len(rows))
	for i, r := range rows {
		out[i] = r.Last.UTC()
	}
	return out, nil
}
