-- The currency every total is given in. It lives in the database, not only
-- in the program, so that the view a dashboard reads uses the same one.
CREATE TABLE settings (
    key   text PRIMARY KEY,
    value text NOT NULL
);

--bun:split

INSERT INTO settings (key, value) VALUES ('base_currency', 'EUR');

--bun:split

-- An amount in the base currency, with the ECB rates of the day or the
-- latest earlier ones. The rates are per euro, so another base crosses
-- over the euro. A rate older than ten days is not used: enough for
-- holidays, not enough for a currency the ECB stopped publishing to keep
-- its last rate for ever. Without a rate there is no figure.
CREATE FUNCTION to_base(amount numeric, currency text, day date) RETURNS numeric
LANGUAGE sql STABLE AS $$
    SELECT CASE WHEN $2 = b.code THEN $1 ELSE $1
        / CASE WHEN $2 = 'EUR' THEN 1 ELSE (
            SELECT f.rate FROM fx_rates f WHERE f.currency = $2 AND f.day <= $3 AND f.day >= $3 - 10
            ORDER BY f.day DESC LIMIT 1) END
        * CASE WHEN b.code = 'EUR' THEN 1 ELSE (
            SELECT f.rate FROM fx_rates f WHERE f.currency = b.code AND f.day <= $3 AND f.day >= $3 - 10
            ORDER BY f.day DESC LIMIT 1) END END
    FROM (SELECT value AS code FROM settings WHERE key = 'base_currency') b
$$;

--bun:split

DROP VIEW portfolio_daily;

--bun:split

-- What each account was worth per day, in the base currency: the view
-- dashboards and the value-history endpoint read. It prefers the broker's
-- own total for the day, then the sum read in the broker's currency, then
-- the day's positions and cash converted one by one. An account with
-- anything unpriced has no figure.
CREATE VIEW portfolio_daily AS
WITH totals AS (
    SELECT DISTINCT ON (connection, account_id, day) connection, account_id, day, currency,
        coalesce(broker_total, computed_total) AS total, (broker_total IS NOT NULL) AS from_broker
    FROM account_totals
    WHERE coalesce(broker_total, computed_total) IS NOT NULL
    ORDER BY connection, account_id, day, (broker_total IS NULL), currency),
priced AS (
    SELECT ps.connection, ps.account_id, ps.day, to_base(ps.equity, ps.currency, ps.day) AS value
    FROM position_snapshots ps
    UNION ALL
    SELECT cs.connection, cs.account_id, cs.day, to_base(cs.amount, cs.currency, cs.day)
    FROM cash_snapshots cs),
snaps AS (
    SELECT sd.connection, sd.account_id, sd.day,
        CASE WHEN count(x.day) = count(x.value) THEN coalesce(sum(x.value), 0) END AS value
    FROM snapshot_days sd
    LEFT JOIN priced x ON x.connection = sd.connection AND x.account_id = sd.account_id AND x.day = sd.day
    GROUP BY 1, 2, 3)
SELECT j.day, j.connection, j.account_id,
    round(coalesce(to_base(j.total, j.currency, j.day), j.snapshot_value), 2) AS total_base,
    CASE WHEN j.from_broker THEN 'broker' WHEN j.total IS NOT NULL THEN 'computed' ELSE 'snapshot' END AS source
FROM (
    SELECT coalesce(t.connection, s.connection) AS connection, coalesce(t.account_id, s.account_id) AS account_id,
        coalesce(t.day, s.day) AS day, t.currency, t.total, t.from_broker, s.value AS snapshot_value
    FROM totals t FULL JOIN snaps s
        ON s.connection = t.connection AND s.account_id = t.account_id AND s.day = t.day) j;
