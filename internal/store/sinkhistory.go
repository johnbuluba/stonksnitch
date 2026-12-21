package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/uptrace/bun"
)

// ErrRebuilding says the figures are being rebuilt: what could be read
// now is incomplete.
var ErrRebuilding = errors.New("store: the figures are being rebuilt")

// SinkRow is one movement as a sink that copies the history reads it.
type SinkRow struct {
	ExternalID string `bun:"external_id"`
	// Time is in UTC, as 2006-01-02T15:04:05Z.
	Time       string `bun:"ts"`
	Account    string `bun:"account_id"`
	Type       string `bun:"type"`
	BrokerType string `bun:"broker_type"`
	AssetClass string `bun:"asset_class"`
	// Instrument names the instrument the same way across rebuilds: its
	// ISIN, or else ticker:market; empty for plain cash.
	Instrument string `bun:"instrument"`
	ISIN       string `bun:"isin"`
	Ticker     string `bun:"ticker"`
	// Market is the country of the listing, as model.InstrumentRef has it.
	Market string `bun:"market"`
	// BrokerSymbol is the symbol as the broker spells it (VOD.L).
	BrokerSymbol string `bun:"broker_symbol"`
	Name         string `bun:"name"`
	// InstrumentCurrency is the currency the instrument is quoted in, when
	// known.
	InstrumentCurrency string  `bun:"instrument_currency"`
	Quantity           *string `bun:"quantity"`
	Price              *string `bun:"price"`
	Currency           string  `bun:"currency"`
	Amount             *string `bun:"amount"`
	Fee                *string `bun:"fee"`
	FeeCurrency        string  `bun:"fee_currency"`
	Copied             bool    `bun:"copied"`
}

// SinkPrice is an instrument's price on a day, as a broker valued a
// holding: the value of one unit, in the currency of the value. (A broker
// can quote the price itself in another currency than the value.)
type SinkPrice struct {
	Instrument string `bun:"instrument"`
	Day        string `bun:"day"`
	Price      string `bun:"price"`
	Currency   string `bun:"currency"`
}

// SinkHistory is everything a sink that copies the history needs of one
// connection, read at one moment.
type SinkHistory struct {
	Connection string
	Rows       []SinkRow
	// Day is the latest day of the connection's snapshots; empty when
	// there is none.
	Day string
	// Cash is the money on Day that is not held as an asset: cash, and
	// what contracts (CFDs) are worth, in the base currency. Nil when a
	// rate is missing.
	Cash *string
	// Prices are the prices of the instruments held as assets, one per
	// instrument and day.
	Prices []SinkPrice
	// ContractPrices are what one unit of margin in the contracts (CFDs) on
	// an instrument was worth to the broker, one per instrument and day:
	// their equity over the margin they opened with, longs and shorts and
	// every leverage together. A contract without its margin is left out.
	ContractPrices []SinkPrice
	// Held lists the symbols of the positions on Day, as the broker spells
	// them, sorted.
	Held []string
}

// instrumentKey is the SQL for SinkRow.Instrument of instrument i.
const instrumentKey = `CASE WHEN coalesce(i.isin, '') <> '' THEN i.isin
	WHEN coalesce(i.ticker, '') <> '' THEN i.ticker || ':' || i.market ELSE '' END`

// SinkHistory reads a connection's history in one read-only transaction,
// so that the rows, the cash and the prices agree with each other. It
// returns ErrRebuilding while the figures are being rebuilt.
func (s *Store) SinkHistory(ctx context.Context, connection string) (SinkHistory, error) {
	h := SinkHistory{Connection: connection, Rows: []SinkRow{}, Prices: []SinkPrice{}, ContractPrices: []SinkPrice{}, Held: []string{}}
	opts := &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true}
	err := s.db.RunInTx(ctx, opts, func(ctx context.Context, tx bun.Tx) error {
		var rebuilding bool
		if err := tx.NewRaw(`SELECT EXISTS (SELECT 1 FROM derived_meta WHERE key = ? AND value <> '')`, metaRebuilding).
			Scan(ctx, &rebuilding); err != nil {
			return err
		}
		if rebuilding {
			return ErrRebuilding
		}
		if err := tx.NewRaw(`
			SELECT x.external_id, to_char(x.ts AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS"Z"') AS ts, x.account_id,
				x.type, x.broker_type,
				CASE WHEN x.asset_class = 'OTHER' AND coalesce(i.kind, '') <> '' THEN i.kind ELSE x.asset_class END AS asset_class,
				`+instrumentKey+` AS instrument,
				coalesce(nullif(i.isin, ''), x.isin) AS isin, coalesce(nullif(i.ticker, ''), x.symbol) AS ticker,
				coalesce(i.market, '') AS market, x.symbol AS broker_symbol,
				coalesce(nullif(i.name, ''), x.name) AS name, coalesce(i.currency, '') AS instrument_currency,
				trim_scale(x.quantity)::text AS quantity, trim_scale(x.price)::text AS price, x.currency,
				trim_scale(x.amount)::text AS amount, trim_scale(x.fee)::text AS fee, x.fee_currency, x.copied
			FROM transactions x LEFT JOIN instruments i ON i.id = x.instrument_id
			WHERE x.connection = ?
			ORDER BY x.ts, x.account_id, x.external_id`, connection).Scan(ctx, &h.Rows); err != nil {
			return err
		}
		var cash []struct {
			Day  string  `bun:"day"`
			Cash *string `bun:"cash"`
		}
		if err := tx.NewRaw(`
			WITH latest AS (SELECT account_id, max(day) AS day FROM snapshot_days WHERE connection = ? GROUP BY account_id),
			parts AS (
				SELECT l.day, `+toBase("c.amount", "c.currency", "c.day")+` AS v
				FROM latest l JOIN cash_snapshots c ON c.connection = ? AND c.account_id = l.account_id AND c.day = l.day
				UNION ALL
				SELECT l.day, `+toBase("p.equity", "p.currency", "p.day")+`
				FROM latest l JOIN position_snapshots p ON p.connection = ? AND p.account_id = l.account_id AND p.day = l.day
				WHERE p.form = 'contract')
			SELECT (SELECT max(day) FROM latest)::text AS day,
				CASE WHEN bool_and(v IS NOT NULL) OR count(*) = 0 THEN coalesce(sum(v), 0)::numeric(20, 2)::text END AS cash
			FROM parts`, connection, connection, connection).Scan(ctx, &cash); err != nil {
			return err
		}
		if len(cash) == 1 && cash[0].Day != "" {
			h.Day, h.Cash = cash[0].Day, cash[0].Cash
		}
		if err := tx.NewRaw(`
			WITH latest AS (SELECT account_id, max(day) AS day FROM snapshot_days WHERE connection = ? GROUP BY account_id)
			SELECT DISTINCT p.symbol FROM latest l
			JOIN position_snapshots p ON p.connection = ? AND p.account_id = l.account_id AND p.day = l.day
			WHERE p.symbol <> '' ORDER BY p.symbol`, connection, connection).Scan(ctx, &h.Held); err != nil {
			return err
		}
		if err := tx.NewRaw(`
			SELECT `+instrumentKey+` AS instrument, p.day::text AS day,
				trim_scale(round(sum(p.equity) / sum(abs(p.cost)), 8))::text AS price, p.currency
			FROM position_snapshots p JOIN instruments i ON i.id = p.instrument_id
			WHERE p.connection = ? AND p.form = 'contract' AND coalesce(p.cost, 0) <> 0 AND (`+instrumentKey+`) <> ''
			GROUP BY 1, 2, 4
			ORDER BY 1, 2, 4`, connection).Scan(ctx, &h.ContractPrices); err != nil {
			return err
		}
		// A share's price is what all its lots were worth over their units;
		// lots valued in different currencies give the price in the one
		// most units are valued in, one price a day.
		return tx.NewRaw(`
			WITH lots AS (
				SELECT `+instrumentKey+` AS instrument, p.day, p.currency, sum(p.equity) AS equity, sum(p.quantity) AS quantity
				FROM position_snapshots p JOIN instruments i ON i.id = p.instrument_id
				WHERE p.connection = ? AND p.form = 'asset' AND p.quantity <> 0 AND (`+instrumentKey+`) <> ''
				GROUP BY 1, 2, 3)
			SELECT DISTINCT ON (instrument, day) instrument, day::text AS day,
				trim_scale(round(equity / quantity, 8))::text AS price, currency
			FROM lots WHERE quantity <> 0
			ORDER BY instrument, day, abs(quantity) DESC, currency`, connection).Scan(ctx, &h.Prices)
	})
	if err != nil {
		if errors.Is(err, ErrRebuilding) {
			return SinkHistory{}, err
		}
		return SinkHistory{}, fmt.Errorf("store: sink history of %s: %w", connection, err)
	}
	return h, nil
}
