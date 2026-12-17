-- What each account was worth per day, in euro: the view dashboards and
-- the value-history endpoint read. It prefers the broker's own total for
-- the day, then the sum read in the broker's currency, then the day's
-- positions and cash converted one by one. A rate older than ten days is
-- not used; an account with anything unpriced has no figure.
CREATE VIEW portfolio_daily AS
WITH totals AS (
    SELECT DISTINCT ON (connection, account_id, day) connection, account_id, day, currency,
        coalesce(broker_total, computed_total) AS total, (broker_total IS NOT NULL) AS from_broker
    FROM account_totals
    WHERE coalesce(broker_total, computed_total) IS NOT NULL
    ORDER BY connection, account_id, day, (broker_total IS NULL), currency),
priced AS (
    SELECT ps.connection, ps.account_id, ps.day,
        CASE WHEN ps.currency = 'EUR' THEN ps.equity ELSE ps.equity / (
            SELECT f.rate FROM fx_rates f WHERE f.currency = ps.currency AND f.day <= ps.day AND f.day >= ps.day - 10
            ORDER BY f.day DESC LIMIT 1) END AS value
    FROM position_snapshots ps
    UNION ALL
    SELECT cs.connection, cs.account_id, cs.day,
        CASE WHEN cs.currency = 'EUR' THEN cs.amount ELSE cs.amount / (
            SELECT f.rate FROM fx_rates f WHERE f.currency = cs.currency AND f.day <= cs.day AND f.day >= cs.day - 10
            ORDER BY f.day DESC LIMIT 1) END
    FROM cash_snapshots cs),
snaps AS (
    SELECT sd.connection, sd.account_id, sd.day,
        CASE WHEN count(x.day) = count(x.value) THEN coalesce(sum(x.value), 0) END AS value
    FROM snapshot_days sd
    LEFT JOIN priced x ON x.connection = sd.connection AND x.account_id = sd.account_id AND x.day = sd.day
    GROUP BY 1, 2, 3)
SELECT j.day, j.connection, j.account_id,
    round(coalesce(
        CASE WHEN j.currency = 'EUR' THEN j.total ELSE j.total / (
            SELECT f.rate FROM fx_rates f WHERE f.currency = j.currency AND f.day <= j.day AND f.day >= j.day - 10
            ORDER BY f.day DESC LIMIT 1) END,
        j.snapshot_value), 2) AS total_eur,
    CASE WHEN j.from_broker THEN 'broker' WHEN j.total IS NOT NULL THEN 'computed' ELSE 'snapshot' END AS source
FROM (
    SELECT coalesce(t.connection, s.connection) AS connection, coalesce(t.account_id, s.account_id) AS account_id,
        coalesce(t.day, s.day) AS day, t.currency, t.total, t.from_broker, s.value AS snapshot_value
    FROM totals t FULL JOIN snaps s
        ON s.connection = t.connection AND s.account_id = t.account_id AND s.day = t.day) j;
