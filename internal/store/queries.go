package store

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// Amounts leave the store as text, exactly as PostgreSQL holds them; values
// in the base currency are rounded to cents. A nil value means "not known",
// which for a base value means the ECB publishes no rate for the currency.

// toBase is the SQL for an amount in the base currency: the database's
// to_base, which the portfolio_daily view uses too.
func toBase(amount, currency, day string) string {
	return fmt.Sprintf(`to_base(%s, %s, %s)`, amount, currency, day)
}

// baseSetting is the SQL for the code of the base currency.
const baseSetting = `(SELECT value FROM settings WHERE key = 'base_currency')`

// configured narrows a query to the connections the configuration names:
// what is stored for a removed or renamed connection is in no figure.
const configured = `(SELECT name FROM configured_connections)`

// latestDays is a CTE: each account's latest snapshot day, on or before
// the day asked for when one is.
const latestDays = `days AS (
	SELECT connection, account_id, max(day) AS day FROM snapshot_days
	WHERE (?::date IS NULL OR day <= ?::date) AND connection IN ` + configured + `
	GROUP BY connection, account_id)`

func optionalDay(t *time.Time) any {
	if t == nil {
		return nil
	}
	return dayArg(*t)
}

// PositionRow is one position of an account's latest snapshot.
type PositionRow struct {
	Connection string `bun:"connection" json:"connection"`
	Account    string `bun:"account_id" json:"account"`
	Day        string `bun:"day" json:"as_of"`
	Symbol     string `bun:"symbol" json:"symbol"`
	ISIN       string `bun:"isin" json:"isin"`
	Name       string `bun:"name" json:"name"`
	AssetClass string `bun:"asset_class" json:"asset_class"`
	Side       string `bun:"side" json:"side"`
	Leverage   int    `bun:"leverage" json:"leverage"`
	CopiedFrom string `bun:"copied_from" json:"copied_from"`
	Quantity   string `bun:"quantity" json:"quantity"`
	Price      string `bun:"price" json:"price"`
	Currency   string `bun:"currency" json:"currency"`
	// PriceCurrency is what Price is quoted in; Currency is the value's.
	PriceCurrency string  `bun:"price_currency" json:"price_currency"`
	Equity        string  `bun:"equity" json:"equity"`
	Exposure      string  `bun:"exposure" json:"exposure"`
	Cost          *string `bun:"cost" json:"cost"`
	UnrealisedPnL *string `bun:"unrealised_pnl" json:"unrealised_pnl"`
	EquityBase    *string `bun:"equity_base" json:"equity_base"`
	ExposureBase  *string `bun:"exposure_base" json:"exposure_base"`
}

// Positions returns every account's positions as of its latest snapshot,
// or its latest on or before the given day.
func (s *Store) Positions(ctx context.Context, asOf *time.Time) ([]PositionRow, error) {
	rows := []PositionRow{}
	err := s.db.NewRaw(`WITH `+latestDays+`
		SELECT p.connection, p.account_id, p.day::text AS day, p.symbol, p.isin, p.name, p.asset_class, p.side, p.leverage, p.copied_from,
			trim_scale(p.quantity)::text AS quantity, trim_scale(p.price)::text AS price, p.currency,
			coalesce(nullif(p.price_currency, ''), p.currency) AS price_currency,
			trim_scale(p.equity)::text AS equity, trim_scale(p.exposure)::text AS exposure,
			trim_scale(p.cost)::text AS cost, trim_scale(p.unrealised_pnl)::text AS unrealised_pnl,
			round(`+toBase("p.equity", "p.currency", "p.day")+`, 2)::text AS equity_base,
			round(`+toBase("p.exposure", "p.currency", "p.day")+`, 2)::text AS exposure_base
		FROM position_snapshots p JOIN days d USING (connection, account_id, day)
		ORDER BY p.connection, p.account_id, p.copied_from, p.symbol, p.position_key`, optionalDay(asOf), optionalDay(asOf)).Scan(ctx, &rows)
	if err != nil {
		return nil, fmt.Errorf("store: positions: %w", err)
	}
	return rows, nil
}

// CashRow is one cash balance of an account's latest snapshot.
type CashRow struct {
	Connection string  `bun:"connection" json:"connection"`
	Account    string  `bun:"account_id" json:"account"`
	Day        string  `bun:"day" json:"as_of"`
	Currency   string  `bun:"currency" json:"currency"`
	Bucket     string  `bun:"bucket" json:"bucket"`
	CopiedFrom string  `bun:"copied_from" json:"copied_from"`
	Amount     string  `bun:"amount" json:"amount"`
	AmountBase *string `bun:"amount_base" json:"amount_base"`
}

// Cash returns every account's cash as of its latest snapshot.
func (s *Store) Cash(ctx context.Context, asOf *time.Time) ([]CashRow, error) {
	rows := []CashRow{}
	err := s.db.NewRaw(`WITH `+latestDays+`
		SELECT c.connection, c.account_id, c.day::text AS day, c.currency, c.bucket, c.copied_from,
			trim_scale(c.amount)::text AS amount, round(`+toBase("c.amount", "c.currency", "c.day")+`, 2)::text AS amount_base
		FROM cash_snapshots c JOIN days d USING (connection, account_id, day)
		ORDER BY c.connection, c.account_id, c.bucket, c.currency`, optionalDay(asOf), optionalDay(asOf)).Scan(ctx, &rows)
	if err != nil {
		return nil, fmt.Errorf("store: cash: %w", err)
	}
	return rows, nil
}

// OverviewRow is one account: what it is worth in the base currency, and how what was
// read compares with the broker's own figure.
type OverviewRow struct {
	Connection    string  `bun:"connection" json:"connection"`
	Account       string  `bun:"account_id" json:"account"`
	Day           string  `bun:"day" json:"as_of"`
	Positions     int     `bun:"positions" json:"positions"`
	PositionsBase *string `bun:"positions_base" json:"positions_base"`
	CashBase      *string `bun:"cash_base" json:"cash_base"`
	TotalBase     *string `bun:"total_base" json:"total_base"`
	// Unpriced counts the positions and cash balances left out of the
	// base figures because their currency has no ECB rate.
	Unpriced        int     `bun:"unpriced" json:"unpriced"`
	Currency        *string `bun:"currency" json:"broker_currency"`
	BrokerTotal     *string `bun:"broker_total" json:"broker_total"`
	BrokerTotalBase *string `bun:"broker_total_base" json:"broker_total_base"`
	// BaseCurrency is what the base figures are in.
	BaseCurrency  string  `bun:"base_currency" json:"base_currency"`
	ComputedTotal *string `bun:"computed_total" json:"computed_total"`
	// Difference is computed minus broker, in the broker's currency.
	Difference      *string `bun:"difference" json:"difference"`
	DifferenceRatio *string `bun:"difference_ratio" json:"difference_ratio"`
}

// Overview returns one row per account, as of its latest snapshot.
func (s *Store) Overview(ctx context.Context, asOf *time.Time) ([]OverviewRow, error) {
	rows := []OverviewRow{}
	err := s.db.NewRaw(`WITH `+latestDays+`,
		pos AS (
			SELECT p.connection, p.account_id, count(*) AS n, sum(`+toBase("p.equity", "p.currency", "p.day")+`) AS value,
				count(*) FILTER (WHERE `+toBase("p.equity", "p.currency", "p.day")+` IS NULL) AS unpriced
			FROM position_snapshots p JOIN days d USING (connection, account_id, day) GROUP BY 1, 2),
		cash AS (
			SELECT c.connection, c.account_id, count(*) AS n, sum(`+toBase("c.amount", "c.currency", "c.day")+`) AS value,
				count(*) FILTER (WHERE `+toBase("c.amount", "c.currency", "c.day")+` IS NULL) AS unpriced
			FROM cash_snapshots c JOIN days d USING (connection, account_id, day) GROUP BY 1, 2)
		SELECT d.connection, d.account_id, d.day::text AS day, coalesce(pos.n, 0)::int AS positions,
			-- Nothing held is 0; holdings none of which has a rate is unknown.
			round(CASE WHEN pos.n IS NULL THEN 0 ELSE pos.value END, 2)::text AS positions_base,
			round(CASE WHEN cash.n IS NULL THEN 0 ELSE cash.value END, 2)::text AS cash_base,
			round(CASE WHEN pos.n IS NULL THEN 0 ELSE pos.value END + CASE WHEN cash.n IS NULL THEN 0 ELSE cash.value END, 2)::text AS total_base,
			(coalesce(pos.unpriced, 0) + coalesce(cash.unpriced, 0))::int AS unpriced,
			t.currency, trim_scale(t.broker_total)::text AS broker_total,
			round(`+toBase("t.broker_total", "t.currency", "d.day")+`, 2)::text AS broker_total_base,
			`+baseSetting+` AS base_currency,
			trim_scale(t.computed_total)::text AS computed_total,
			trim_scale(round(t.computed_total - t.broker_total, 4))::text AS difference,
			CASE WHEN t.broker_total <> 0 THEN round((t.computed_total - t.broker_total) / t.broker_total, 6)::text END AS difference_ratio
		FROM days d
		LEFT JOIN pos USING (connection, account_id)
		LEFT JOIN cash USING (connection, account_id)
		LEFT JOIN LATERAL (
			SELECT currency, broker_total, computed_total FROM account_totals a
			WHERE a.connection = d.connection AND a.account_id = d.account_id AND a.day = d.day
			ORDER BY (a.broker_total IS NULL), a.currency LIMIT 1) t ON true
		ORDER BY d.connection, d.account_id`, optionalDay(asOf), optionalDay(asOf)).Scan(ctx, &rows)
	if err != nil {
		return nil, fmt.Errorf("store: overview: %w", err)
	}
	return rows, nil
}

// ValueRow is what one account was worth on one day.
type ValueRow struct {
	Day        string  `bun:"day" json:"date"`
	Connection string  `bun:"connection" json:"connection"`
	Account    string  `bun:"account_id" json:"account"`
	TotalBase  *string `bun:"total_base" json:"total_base"`
	// Source says where the figure comes from: "broker" (the broker's own
	// total), "computed" (positions plus cash in the broker's currency)
	// or "snapshot" (positions plus cash converted one by one).
	Source string `bun:"source" json:"source"`
}

// ValueHistory returns each account's value per day in a range, preferring
// the broker's own figure.
func (s *Store) ValueHistory(ctx context.Context, from, to time.Time) ([]ValueRow, error) {
	rows := []ValueRow{}
	// The view portfolio_daily holds the logic, so that a dashboard reading
	// the database sees the same figures as this endpoint.
	err := s.db.NewRaw(`
		SELECT day::text AS day, connection, account_id, total_base::text AS total_base, source
		FROM portfolio_daily WHERE day BETWEEN ?::date AND ?::date
		ORDER BY day, connection, account_id`, dayArg(from), dayArg(to)).Scan(ctx, &rows)
	if err != nil {
		return nil, fmt.Errorf("store: value history: %w", err)
	}
	return rows, nil
}

// TransactionRow is one movement.
type TransactionRow struct {
	Time       string  `bun:"ts" json:"time"`
	Connection string  `bun:"connection" json:"connection"`
	Account    string  `bun:"account_id" json:"account"`
	ExternalID string  `bun:"external_id" json:"id"`
	Type       string  `bun:"type" json:"type"`
	BrokerType string  `bun:"broker_type" json:"broker_type"`
	AssetClass string  `bun:"asset_class" json:"asset_class"`
	Symbol     string  `bun:"symbol" json:"symbol"`
	ISIN       string  `bun:"isin" json:"isin"`
	Name       string  `bun:"name" json:"name"`
	Quantity   *string `bun:"quantity" json:"quantity"`
	Price      *string `bun:"price" json:"price"`
	Currency   string  `bun:"currency" json:"currency"`
	// PriceCurrency is what Price is quoted in; Currency is the amount's.
	PriceCurrency string  `bun:"price_currency" json:"price_currency"`
	Amount        *string `bun:"amount" json:"amount"`
	AmountBase    *string `bun:"amount_base" json:"amount_base"`
	Fee           *string `bun:"fee" json:"fee"`
	FeeCurrency   string  `bun:"fee_currency" json:"fee_currency"`
	Copied        bool    `bun:"copied" json:"copied"`
}

// TransactionFilter narrows Transactions; zero values do not filter.
type TransactionFilter struct {
	Connection string
	From, To   time.Time
	Limit      int
}

// Transactions returns movements, newest first, and whether the limit cut
// the list short.
func (s *Store) Transactions(ctx context.Context, f TransactionFilter) ([]TransactionRow, bool, error) {
	where, args := []string{"x.connection IN " + configured}, []any{}
	if f.Connection != "" {
		where, args = append(where, "x.connection = ?"), append(args, f.Connection)
	}
	if !f.From.IsZero() {
		where, args = append(where, "x.ts >= ?"), append(args, f.From.UTC())
	}
	if !f.To.IsZero() {
		where, args = append(where, "x.ts < ?"), append(args, f.To.UTC())
	}
	// One row more than asked for is read, to know whether there are more.
	limit := ""
	if f.Limit > 0 {
		limit, args = " LIMIT ?", append(args, f.Limit+1)
	}
	rows := []TransactionRow{}
	err := s.db.NewRaw(`
		SELECT to_char(x.ts AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS"Z"') AS ts, x.connection, x.account_id, x.external_id, x.type,
			x.broker_type,
			-- A row read before anything said what its instrument is
			-- (Trading 212 describes only what is held) takes the kind
			-- learned since, from any broker.
			CASE WHEN x.asset_class = 'OTHER' AND coalesce(i.kind, '') <> '' THEN i.kind ELSE x.asset_class END AS asset_class,
			x.symbol, x.isin, x.name, trim_scale(x.quantity)::text AS quantity,
			trim_scale(x.price)::text AS price, x.currency,
			coalesce(nullif(x.price_currency, ''), x.currency) AS price_currency, trim_scale(x.amount)::text AS amount,
			round(`+toBase("x.amount", "x.currency", "(x.ts AT TIME ZONE 'UTC')::date")+`, 2)::text AS amount_base,
			trim_scale(x.fee)::text AS fee, x.fee_currency, x.copied
		FROM transactions x LEFT JOIN instruments i ON i.id = x.instrument_id WHERE `+strings.Join(where, " AND ")+`
		ORDER BY x.ts DESC, x.connection, x.account_id, x.external_id`+limit, args...).Scan(ctx, &rows)
	if err != nil {
		return nil, false, fmt.Errorf("store: transactions: %w", err)
	}
	more := f.Limit > 0 && len(rows) > f.Limit
	if more {
		rows = rows[:f.Limit]
	}
	return rows, more, nil
}
