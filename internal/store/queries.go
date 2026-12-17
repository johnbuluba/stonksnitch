package store

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// Amounts leave the store as text, exactly as PostgreSQL holds them; EUR
// values are rounded to cents. A nil value means "not known", which for a
// EUR value means the ECB publishes no rate for the currency.

// eur is the SQL for an amount converted to euro with the ECB rate of the
// day, or the latest earlier one. The three arguments must be qualified
// column names: inside the subquery a bare "currency" or "day" would mean
// the rate table's own column.
func eur(amount, currency, day string) string {
	return fmt.Sprintf(`CASE WHEN %[2]s = 'EUR' THEN %[1]s ELSE %[1]s / (
		SELECT f.rate FROM fx_rates f WHERE f.currency = %[2]s AND f.day <= %[3]s AND f.day >= %[3]s - %[4]d
		ORDER BY f.day DESC LIMIT 1) END`, amount, currency, day, maxRateAgeDays)
}

// maxRateAgeDays is how old a rate may be: enough for holidays, not enough
// for a currency the ECB stopped publishing to keep its last rate for ever.
const maxRateAgeDays = 10

// latestDays is a CTE: each account's latest snapshot day, on or before
// the day asked for when one is.
const latestDays = `days AS (
	SELECT connection, account_id, max(day) AS day FROM snapshot_days
	WHERE (?::date IS NULL OR day <= ?::date)
	GROUP BY connection, account_id)`

func optionalDay(t *time.Time) any {
	if t == nil {
		return nil
	}
	return dayArg(*t)
}

// PositionRow is one position of an account's latest snapshot.
type PositionRow struct {
	Connection    string  `bun:"connection" json:"connection"`
	Account       string  `bun:"account_id" json:"account"`
	Day           string  `bun:"day" json:"as_of"`
	Symbol        string  `bun:"symbol" json:"symbol"`
	ISIN          string  `bun:"isin" json:"isin"`
	Name          string  `bun:"name" json:"name"`
	AssetClass    string  `bun:"asset_class" json:"asset_class"`
	Side          string  `bun:"side" json:"side"`
	Leverage      int     `bun:"leverage" json:"leverage"`
	CopiedFrom    string  `bun:"copied_from" json:"copied_from"`
	Quantity      string  `bun:"quantity" json:"quantity"`
	Price         string  `bun:"price" json:"price"`
	Currency      string  `bun:"currency" json:"currency"`
	Equity        string  `bun:"equity" json:"equity"`
	Exposure      string  `bun:"exposure" json:"exposure"`
	Cost          *string `bun:"cost" json:"cost"`
	UnrealisedPnL *string `bun:"unrealised_pnl" json:"unrealised_pnl"`
	EquityEUR     *string `bun:"equity_eur" json:"equity_eur"`
	ExposureEUR   *string `bun:"exposure_eur" json:"exposure_eur"`
}

// Positions returns every account's positions as of its latest snapshot,
// or its latest on or before the given day.
func (s *Store) Positions(ctx context.Context, asOf *time.Time) ([]PositionRow, error) {
	rows := []PositionRow{}
	err := s.db.NewRaw(`WITH `+latestDays+`
		SELECT p.connection, p.account_id, p.day::text AS day, p.symbol, p.isin, p.name, p.asset_class, p.side, p.leverage, p.copied_from,
			trim_scale(p.quantity)::text AS quantity, trim_scale(p.price)::text AS price, p.currency,
			trim_scale(p.equity)::text AS equity, trim_scale(p.exposure)::text AS exposure,
			trim_scale(p.cost)::text AS cost, trim_scale(p.unrealised_pnl)::text AS unrealised_pnl,
			round(`+eur("p.equity", "p.currency", "p.day")+`, 2)::text AS equity_eur,
			round(`+eur("p.exposure", "p.currency", "p.day")+`, 2)::text AS exposure_eur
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
	AmountEUR  *string `bun:"amount_eur" json:"amount_eur"`
}

// Cash returns every account's cash as of its latest snapshot.
func (s *Store) Cash(ctx context.Context, asOf *time.Time) ([]CashRow, error) {
	rows := []CashRow{}
	err := s.db.NewRaw(`WITH `+latestDays+`
		SELECT c.connection, c.account_id, c.day::text AS day, c.currency, c.bucket, c.copied_from,
			trim_scale(c.amount)::text AS amount, round(`+eur("c.amount", "c.currency", "c.day")+`, 2)::text AS amount_eur
		FROM cash_snapshots c JOIN days d USING (connection, account_id, day)
		ORDER BY c.connection, c.account_id, c.bucket, c.currency`, optionalDay(asOf), optionalDay(asOf)).Scan(ctx, &rows)
	if err != nil {
		return nil, fmt.Errorf("store: cash: %w", err)
	}
	return rows, nil
}

// OverviewRow is one account: what it is worth in euro, and how what was
// read compares with the broker's own figure.
type OverviewRow struct {
	Connection   string  `bun:"connection" json:"connection"`
	Account      string  `bun:"account_id" json:"account"`
	Day          string  `bun:"day" json:"as_of"`
	Positions    int     `bun:"positions" json:"positions"`
	PositionsEUR *string `bun:"positions_eur" json:"positions_eur"`
	CashEUR      *string `bun:"cash_eur" json:"cash_eur"`
	TotalEUR     *string `bun:"total_eur" json:"total_eur"`
	// Unpriced counts the positions and cash balances left out of the
	// euro figures because their currency has no ECB rate.
	Unpriced       int     `bun:"unpriced" json:"unpriced"`
	Currency       *string `bun:"currency" json:"broker_currency"`
	BrokerTotal    *string `bun:"broker_total" json:"broker_total"`
	BrokerTotalEUR *string `bun:"broker_total_eur" json:"broker_total_eur"`
	ComputedTotal  *string `bun:"computed_total" json:"computed_total"`
	// Difference is computed minus broker, in the broker's currency.
	Difference      *string `bun:"difference" json:"difference"`
	DifferenceRatio *string `bun:"difference_ratio" json:"difference_ratio"`
}

// Overview returns one row per account, as of its latest snapshot.
func (s *Store) Overview(ctx context.Context, asOf *time.Time) ([]OverviewRow, error) {
	rows := []OverviewRow{}
	err := s.db.NewRaw(`WITH `+latestDays+`,
		pos AS (
			SELECT p.connection, p.account_id, count(*) AS n, sum(`+eur("p.equity", "p.currency", "p.day")+`) AS value,
				count(*) FILTER (WHERE `+eur("p.equity", "p.currency", "p.day")+` IS NULL) AS unpriced
			FROM position_snapshots p JOIN days d USING (connection, account_id, day) GROUP BY 1, 2),
		cash AS (
			SELECT c.connection, c.account_id, count(*) AS n, sum(`+eur("c.amount", "c.currency", "c.day")+`) AS value,
				count(*) FILTER (WHERE `+eur("c.amount", "c.currency", "c.day")+` IS NULL) AS unpriced
			FROM cash_snapshots c JOIN days d USING (connection, account_id, day) GROUP BY 1, 2)
		SELECT d.connection, d.account_id, d.day::text AS day, coalesce(pos.n, 0)::int AS positions,
			-- Nothing held is 0; holdings none of which has a rate is unknown.
			round(CASE WHEN pos.n IS NULL THEN 0 ELSE pos.value END, 2)::text AS positions_eur,
			round(CASE WHEN cash.n IS NULL THEN 0 ELSE cash.value END, 2)::text AS cash_eur,
			round(CASE WHEN pos.n IS NULL THEN 0 ELSE pos.value END + CASE WHEN cash.n IS NULL THEN 0 ELSE cash.value END, 2)::text AS total_eur,
			(coalesce(pos.unpriced, 0) + coalesce(cash.unpriced, 0))::int AS unpriced,
			t.currency, trim_scale(t.broker_total)::text AS broker_total,
			round(`+eur("t.broker_total", "t.currency", "d.day")+`, 2)::text AS broker_total_eur,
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
	TotalEUR   *string `bun:"total_eur" json:"total_eur"`
	// Source says where the figure comes from: "broker" (the broker's own
	// total), "computed" (positions plus cash in the broker's currency)
	// or "snapshot" (positions plus cash converted one by one).
	Source string `bun:"source" json:"source"`
}

// ValueHistory returns each account's value per day in a range, preferring
// the broker's own figure.
func (s *Store) ValueHistory(ctx context.Context, from, to time.Time) ([]ValueRow, error) {
	rows := []ValueRow{}
	err := s.db.NewRaw(`WITH totals AS (
			SELECT DISTINCT ON (connection, account_id, day) connection, account_id, day, currency,
				coalesce(broker_total, computed_total) AS total, (broker_total IS NOT NULL) AS from_broker
			FROM account_totals
			WHERE coalesce(broker_total, computed_total) IS NOT NULL AND day BETWEEN ?::date AND ?::date
			ORDER BY connection, account_id, day, (broker_total IS NULL), currency),
		snaps AS (
			-- Every day holdings were read for: an account that held nothing
			-- is worth 0, one with anything unpriced is not known.
			SELECT sd.connection, sd.account_id, sd.day,
				CASE WHEN count(x.day) = count(x.value) THEN coalesce(sum(x.value), 0) END AS value
			FROM snapshot_days sd LEFT JOIN (
				SELECT ps.connection, ps.account_id, ps.day, `+eur("ps.equity", "ps.currency", "ps.day")+` AS value FROM position_snapshots ps
				UNION ALL
				SELECT cs.connection, cs.account_id, cs.day, `+eur("cs.amount", "cs.currency", "cs.day")+` FROM cash_snapshots cs) x
				ON x.connection = sd.connection AND x.account_id = sd.account_id AND x.day = sd.day
			WHERE sd.day BETWEEN ?::date AND ?::date GROUP BY 1, 2, 3)
		SELECT j.day::text AS day, j.connection, j.account_id,
			round(coalesce(`+eur("j.total", "j.currency", "j.day")+`, j.snapshot_value), 2)::text AS total_eur,
			CASE WHEN j.from_broker THEN 'broker' WHEN j.total IS NOT NULL THEN 'computed' ELSE 'snapshot' END AS source
		FROM (
			SELECT coalesce(t.connection, s.connection) AS connection, coalesce(t.account_id, s.account_id) AS account_id,
				coalesce(t.day, s.day) AS day, t.currency, t.total, t.from_broker, s.value AS snapshot_value
			FROM totals t FULL JOIN snaps s
				ON s.connection = t.connection AND s.account_id = t.account_id AND s.day = t.day) j
		ORDER BY j.day, j.connection, j.account_id`, dayArg(from), dayArg(to), dayArg(from), dayArg(to)).Scan(ctx, &rows)
	if err != nil {
		return nil, fmt.Errorf("store: value history: %w", err)
	}
	return rows, nil
}

// TransactionRow is one movement.
type TransactionRow struct {
	Time        string  `bun:"ts" json:"time"`
	Connection  string  `bun:"connection" json:"connection"`
	Account     string  `bun:"account_id" json:"account"`
	ExternalID  string  `bun:"external_id" json:"id"`
	Type        string  `bun:"type" json:"type"`
	BrokerType  string  `bun:"broker_type" json:"broker_type"`
	AssetClass  string  `bun:"asset_class" json:"asset_class"`
	Symbol      string  `bun:"symbol" json:"symbol"`
	ISIN        string  `bun:"isin" json:"isin"`
	Name        string  `bun:"name" json:"name"`
	Quantity    *string `bun:"quantity" json:"quantity"`
	Price       *string `bun:"price" json:"price"`
	Currency    string  `bun:"currency" json:"currency"`
	Amount      *string `bun:"amount" json:"amount"`
	AmountEUR   *string `bun:"amount_eur" json:"amount_eur"`
	Fee         *string `bun:"fee" json:"fee"`
	FeeCurrency string  `bun:"fee_currency" json:"fee_currency"`
	Copied      bool    `bun:"copied" json:"copied"`
}

// TransactionFilter narrows Transactions; zero values do not filter.
type TransactionFilter struct {
	Connection string
	From, To   time.Time
	Limit      int
}

// Transactions returns movements, newest first.
func (s *Store) Transactions(ctx context.Context, f TransactionFilter) ([]TransactionRow, error) {
	where, args := []string{"true"}, []any{}
	if f.Connection != "" {
		where, args = append(where, "x.connection = ?"), append(args, f.Connection)
	}
	if !f.From.IsZero() {
		where, args = append(where, "x.ts >= ?"), append(args, f.From.UTC())
	}
	if !f.To.IsZero() {
		where, args = append(where, "x.ts < ?"), append(args, f.To.UTC())
	}
	limit := ""
	if f.Limit > 0 {
		limit, args = " LIMIT ?", append(args, f.Limit)
	}
	rows := []TransactionRow{}
	err := s.db.NewRaw(`
		SELECT to_char(x.ts AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS"Z"') AS ts, x.connection, x.account_id, x.external_id, x.type,
			x.broker_type, x.asset_class, x.symbol, x.isin, x.name, trim_scale(x.quantity)::text AS quantity,
			trim_scale(x.price)::text AS price, x.currency, trim_scale(x.amount)::text AS amount,
			round(`+eur("x.amount", "x.currency", "(x.ts AT TIME ZONE 'UTC')::date")+`, 2)::text AS amount_eur,
			trim_scale(x.fee)::text AS fee, x.fee_currency, x.copied
		FROM transactions x WHERE `+strings.Join(where, " AND ")+`
		ORDER BY x.ts DESC, x.connection, x.account_id, x.external_id`+limit, args...).Scan(ctx, &rows)
	if err != nil {
		return nil, fmt.Errorf("store: transactions: %w", err)
	}
	return rows, nil
}
