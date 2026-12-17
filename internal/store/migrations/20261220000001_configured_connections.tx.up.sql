-- The connections the configuration names, written at every start. What is
-- stored under any other name (a connection that was removed or renamed)
-- stays stored but is left out of every figure.
CREATE TABLE configured_connections (
    name text PRIMARY KEY
);

--bun:split

-- Until the service has started once on this version, every connection
-- with data counts as configured, so that nothing disappears in between.
INSERT INTO configured_connections (name)
SELECT connection FROM snapshot_days
UNION SELECT connection FROM account_totals
UNION SELECT connection FROM transactions;

--bun:split

DROP VIEW portfolio_daily;

--bun:split

-- What each account was worth per day, in the base currency: the view
-- dashboards and the value-history endpoint read. It prefers the broker's
-- own total for the day, then the sum read in the broker's currency, then
-- the day's positions and cash converted one by one. An account with
-- anything unpriced has no figure. Only connections the configuration
-- names are in it.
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
        ON s.connection = t.connection AND s.account_id = t.account_id AND s.day = t.day) j
WHERE j.connection IN (SELECT name FROM configured_connections);

--bun:split

-- What a connection's settings and keys looked like when a run started, as
-- a short digest: a failed sync is tried again at once when they changed.
ALTER TABLE runs ADD COLUMN config_fingerprint text NOT NULL DEFAULT '';
