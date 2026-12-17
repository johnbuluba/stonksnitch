package store

import (
	"context"
	"fmt"
)

// HoldingRow is one instrument held in one form, across every account that
// holds it. The same share at two brokers is one row; a contract on it is
// another.
type HoldingRow struct {
	Symbol string `bun:"symbol" json:"symbol"`
	Name   string `bun:"name" json:"name"`
	ISIN   string `bun:"isin" json:"isin"`
	// Market is the country of the listing, "EU" for an unnamed European
	// venue, or empty.
	Market     string `bun:"market" json:"market"`
	AssetClass string `bun:"asset_class" json:"asset_class"`
	// Form is "asset" for the thing itself, "contract" for a CFD on it.
	Form string `bun:"form" json:"form"`
	// MatchedBy says what ties the brokers' descriptions together when
	// there is more than one: "isin", "ticker+market", or "ticker" when a
	// country was not known and the ticker alone decided.
	MatchedBy    string  `bun:"matched_by" json:"matched_by"`
	Brokers      string  `bun:"brokers" json:"brokers"`
	Positions    int     `bun:"positions" json:"positions"`
	Quantity     string  `bun:"quantity" json:"quantity"`
	EquityBase   *string `bun:"equity_base" json:"equity_base"`
	ExposureBase *string `bun:"exposure_base" json:"exposure_base"`
	PnLBase      *string `bun:"pnl_base" json:"unrealised_pnl_base"`
	// Share is the holding's part of all positions' equity, 0 to 1.
	Share *string `bun:"share" json:"share"`
}

// Holdings returns the latest positions merged by instrument, largest
// first. A position whose broker did not describe its instrument goes by
// the broker's symbol.
func (s *Store) Holdings(ctx context.Context) ([]HoldingRow, error) {
	rows := []HoldingRow{}
	err := s.db.NewRaw(`WITH `+latestDays+`,
		p AS (
			SELECT coalesce('i:' || ps.instrument_id, 's:' || upper(ps.symbol)) AS held, ps.instrument_id, ps.form,
				upper(ps.symbol) AS symbol, ps.name, ps.asset_class, ps.connection, ps.quantity,
				`+toBase("ps.equity", "ps.currency", "ps.day")+` AS equity_base,
				`+toBase("ps.exposure", "ps.currency", "ps.day")+` AS exposure_base,
				`+toBase("ps.unrealised_pnl", "ps.currency", "ps.day")+` AS pnl_base
			FROM position_snapshots ps JOIN days d USING (connection, account_id, day)),
		tie AS (
			SELECT instrument_id, CASE
				WHEN count(*) < 2 THEN ''
				WHEN bool_or(rule = 'ticker') THEN 'ticker'
				WHEN bool_and(isin <> '') THEN 'isin'
				ELSE 'ticker+market' END AS matched_by
			FROM instrument_aliases GROUP BY instrument_id)
		SELECT coalesce(nullif(max(i.ticker), ''), max(p.symbol)) AS symbol, coalesce(nullif(max(i.name), ''), max(p.name)) AS name,
			coalesce(max(i.isin), '') AS isin, coalesce(max(i.market), '') AS market, min(p.asset_class) AS asset_class, p.form,
			coalesce(max(tie.matched_by), '') AS matched_by,
			string_agg(DISTINCT p.connection, ', ' ORDER BY p.connection) AS brokers, count(*)::int AS positions,
			trim_scale(sum(p.quantity))::text AS quantity,
			round(sum(p.equity_base), 2)::text AS equity_base, round(sum(p.exposure_base), 2)::text AS exposure_base,
			round(sum(p.pnl_base), 2)::text AS pnl_base,
			round(sum(p.equity_base) / nullif((SELECT sum(equity_base) FROM p), 0), 4)::text AS share
		FROM p LEFT JOIN instruments i ON i.id = p.instrument_id LEFT JOIN tie ON tie.instrument_id = p.instrument_id
		GROUP BY p.held, p.form
		ORDER BY sum(p.equity_base) DESC NULLS LAST, 1, p.form, p.held`, nil, nil).Scan(ctx, &rows)
	if err != nil {
		return nil, fmt.Errorf("store: holdings: %w", err)
	}
	return rows, nil
}

// AllocationRow is one slice of everything held, cash included.
type AllocationRow struct {
	Bucket    string  `bun:"bucket" json:"bucket"`
	ValueBase *string `bun:"value_base" json:"value_base"`
	Share     *string `bun:"share" json:"share"`
}

// allocationBy maps a dimension to the column of positions and of cash.
var allocationBy = map[string][2]string{
	"asset_class": {"ps.asset_class", "'CASH'"},
	"broker":      {"ps.connection", "cs.connection"},
	"currency":    {"ps.currency", "cs.currency"},
}

// Allocation splits the latest positions and cash by asset class, broker
// or currency, largest first.
func (s *Store) Allocation(ctx context.Context, by string) ([]AllocationRow, error) {
	cols, ok := allocationBy[by]
	if !ok {
		return nil, fmt.Errorf("store: allocation by %q is not one of asset_class, broker, currency", by)
	}
	rows := []AllocationRow{}
	err := s.db.NewRaw(`WITH `+latestDays+`,
		x AS (
			SELECT `+cols[0]+` AS bucket, `+toBase("ps.equity", "ps.currency", "ps.day")+` AS value
			FROM position_snapshots ps JOIN days d USING (connection, account_id, day)
			UNION ALL
			SELECT `+cols[1]+`, `+toBase("cs.amount", "cs.currency", "cs.day")+`
			FROM cash_snapshots cs JOIN days d USING (connection, account_id, day))
		SELECT bucket, round(sum(value), 2)::text AS value_base,
			round(sum(value) / nullif((SELECT sum(value) FROM x), 0), 4)::text AS share
		FROM x GROUP BY bucket ORDER BY sum(value) DESC NULLS LAST, bucket`, nil, nil).Scan(ctx, &rows)
	if err != nil {
		return nil, fmt.Errorf("store: allocation: %w", err)
	}
	return rows, nil
}

// ChangeRow is one account's latest value against earlier days. A change is
// empty when there is no figure close enough to that day to compare with.
type ChangeRow struct {
	Connection string  `bun:"connection" json:"connection"`
	Account    string  `bun:"account_id" json:"account"`
	Day        string  `bun:"day" json:"as_of"`
	TotalBase  *string `bun:"total_base" json:"total_base"`
	Change1D   *string `bun:"change_1d" json:"change_1d"`
	Pct1D      *string `bun:"pct_1d" json:"pct_1d"`
	Change7D   *string `bun:"change_7d" json:"change_7d"`
	Pct7D      *string `bun:"pct_7d" json:"pct_7d"`
	Change30D  *string `bun:"change_30d" json:"change_30d"`
	Pct30D     *string `bun:"pct_30d" json:"pct_30d"`
}

// earlier is the SQL for an account's figure of `back` days before its
// latest one: the latest figure on or before that day, but not more than
// `slack` days older (a weekend for one day back, a little more further out).
func earlier(alias string, back, slack int) string {
	return fmt.Sprintf(`LEFT JOIN LATERAL (
		SELECT q.total_base FROM p q
		WHERE q.connection = a.connection AND q.account_id = a.account_id
		  AND q.day <= a.day - %[2]d AND q.day >= a.day - %[2]d - %[3]d
		ORDER BY q.day DESC LIMIT 1) %[1]s ON true`, alias, back, slack)
}

// Changes returns each account's latest value and how it moved over one,
// seven and thirty days.
func (s *Store) Changes(ctx context.Context) ([]ChangeRow, error) {
	change := func(alias, name string) string {
		return fmt.Sprintf(`(cur.total_base - %[1]s.total_base)::text AS change_%[2]s,
			round((cur.total_base - %[1]s.total_base) / nullif(%[1]s.total_base, 0), 4)::text AS pct_%[2]s`, alias, name)
	}
	rows := []ChangeRow{}
	err := s.db.NewRaw(`WITH p AS MATERIALIZED (SELECT * FROM portfolio_daily WHERE total_base IS NOT NULL),
		a AS (SELECT connection, account_id, max(day) AS day FROM p GROUP BY 1, 2)
		SELECT a.connection, a.account_id, a.day::text AS day, cur.total_base::text AS total_base,
			`+change("d1", "1d")+`, `+change("d7", "7d")+`, `+change("d30", "30d")+`
		FROM a JOIN p cur ON cur.connection = a.connection AND cur.account_id = a.account_id AND cur.day = a.day
		`+earlier("d1", 1, 4)+`
		`+earlier("d7", 7, 4)+`
		`+earlier("d30", 30, 7)+`
		ORDER BY a.connection, a.account_id`).Scan(ctx, &rows)
	if err != nil {
		return nil, fmt.Errorf("store: changes: %w", err)
	}
	return rows, nil
}

// MoverRow is how one holding moved over a period: each of its positions
// against the same position on the earlier day.
type MoverRow struct {
	Symbol  string `bun:"symbol" json:"symbol"`
	Name    string `bun:"name" json:"name"`
	ISIN    string `bun:"isin" json:"isin"`
	Market  string `bun:"market" json:"market"`
	Form    string `bun:"form" json:"form"`
	Brokers string `bun:"brokers" json:"brokers"`
	// Positions is how many positions the holding has now; Compared how
	// many of them were there, in the same quantity, on the earlier day.
	Positions  int     `bun:"positions" json:"positions"`
	Compared   int     `bun:"compared" json:"compared"`
	EquityBase *string `bun:"equity_base" json:"equity_base"`
	// PriceChange is the move of the price in its own currency, as a
	// fraction, in the holder's favour (a short gains when the price
	// falls), weighted by what each compared position is worth.
	PriceChange *string `bun:"price_change" json:"price_change"`
	// ValueChangeBase is what the compared positions gained in the base currency,
	// exchange rates included.
	ValueChangeBase *string `bun:"value_change_base" json:"value_change_base"`
}

// moverSlack is, per period in days, how much older than that the earlier
// snapshot may be: a weekend, or a little more further out.
var moverSlack = map[int]int{1: 4, 7: 4, 30: 7}

// Movers returns the holdings whose positions can be compared with the
// same positions `days` days before each account's latest snapshot, the
// largest gain in the base currency first. A position that is new or whose quantity
// changed is left out: its change in value is not a move of the price.
func (s *Store) Movers(ctx context.Context, days int) ([]MoverRow, error) {
	slack, ok := moverSlack[days]
	if !ok {
		return nil, fmt.Errorf("store: movers over %d days: the period is not one of 1, 7, 30", days)
	}
	rows := []MoverRow{}
	err := s.db.NewRaw(`WITH `+latestDays+`,
		earlier AS (
			SELECT d.connection, d.account_id, d.day, (
				SELECT max(sd.day) FROM snapshot_days sd
				WHERE sd.connection = d.connection AND sd.account_id = d.account_id
				  AND sd.day <= d.day - ?::int AND sd.day >= d.day - ?::int) AS then_day
			FROM days d),
		p AS (
			SELECT coalesce('i:' || ps.instrument_id, 's:' || upper(ps.symbol)) AS held, ps.instrument_id, ps.form,
				upper(ps.symbol) AS symbol, ps.name, ps.connection,
				`+toBase("ps.equity", "ps.currency", "ps.day")+` AS equity_base,
				(o.position_key IS NOT NULL) AS compared,
				(ps.price / o.price - 1) * CASE WHEN ps.side = 'short' THEN -1 ELSE 1 END AS pct,
				`+toBase("ps.equity", "ps.currency", "ps.day")+` - `+toBase("o.equity", "o.currency", "o.day")+` AS moved
			FROM position_snapshots ps JOIN earlier e USING (connection, account_id, day)
			LEFT JOIN position_snapshots o ON o.connection = ps.connection AND o.account_id = ps.account_id AND o.day = e.then_day
				AND o.position_key = ps.position_key AND o.quantity = ps.quantity AND o.price > 0)
		SELECT coalesce(nullif(max(i.ticker), ''), max(p.symbol)) AS symbol, coalesce(nullif(max(i.name), ''), max(p.name)) AS name,
			coalesce(max(i.isin), '') AS isin, coalesce(max(i.market), '') AS market, p.form,
			string_agg(DISTINCT p.connection, ', ' ORDER BY p.connection) AS brokers,
			count(*)::int AS positions, (count(*) FILTER (WHERE p.compared))::int AS compared,
			round(sum(p.equity_base), 2)::text AS equity_base,
			round(coalesce(sum(p.pct * p.equity_base) / nullif(sum(p.equity_base) FILTER (WHERE p.compared), 0), avg(p.pct)), 4)::text AS price_change,
			round(sum(p.moved), 2)::text AS value_change_base
		FROM p LEFT JOIN instruments i ON i.id = p.instrument_id
		GROUP BY p.held, p.form HAVING count(*) FILTER (WHERE p.compared) > 0
		ORDER BY sum(p.moved) DESC NULLS LAST, 1, p.form, p.held`, nil, nil, days, days+slack).Scan(ctx, &rows)
	if err != nil {
		return nil, fmt.Errorf("store: movers: %w", err)
	}
	return rows, nil
}
