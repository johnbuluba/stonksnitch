---
title: Grafana dashboards
description: Chart your portfolio's value from the database with a read-only role.
---

The value of your accounts over time is available as a database view, which Grafana's
PostgreSQL data source can chart directly.

## 1. Create a read-only database role

Create a login role for the dashboard in PostgreSQL:

```sql
CREATE ROLE grafana_stonksnitch LOGIN PASSWORD 'choose-a-password';
```

and name it in the config:

```yaml
database:
  read_role: grafana_stonksnitch
```

At every start, stonksnitch gives that role read access to the **normalised data**:
the view below and the tables behind it. It never gets access to the stored broker
answers, which can hold your name and account numbers.

## 2. Add the data source

In Grafana, add a **PostgreSQL** data source that points at the stonksnitch database
and logs in as that role.

## 3. Chart the view

The view `portfolio_daily` has one row per account and day:

| Column | Meaning |
|---|---|
| `day` | the day |
| `connection` | the connection's name |
| `account_id` | the account at that broker |
| `total_base` | the account's value in the base currency; empty when it cannot be valued |
| `source` | where the figure comes from: `broker` is the broker's own daily figure, `computed` and `snapshot` are sums of what was read |

The view covers the connections of your configuration only: a connection you removed
is no longer in it. The tables behind the view (`position_snapshots`, `transactions`
and the others) hold everything that was ever stored; if you query them directly, add
`WHERE connection IN (SELECT name FROM configured_connections)`.

The latest value of each account, for a table or stat panel:

```sql
SELECT DISTINCT ON (connection, account_id)
       connection, day AS as_of, total_base, source
FROM portfolio_daily
WHERE total_base IS NOT NULL
ORDER BY connection, account_id, day DESC;
```

The value per connection over time, for a time series panel:

```sql
SELECT day::timestamp AS time, connection AS metric, sum(total_base) AS value
FROM portfolio_daily
WHERE total_base IS NOT NULL AND $__timeFilter(day)
GROUP BY day, connection
ORDER BY day;
```

:::note
Brokers do not report on the same days: one may have a figure for every day, another
only for the days it was synced. When you add accounts up into one total, carry each
account's last known value forward over the days it has none, or the total will dip on
those days.
:::

## Sync state on a dashboard

The state of the service itself (failing syncs, key expiry, the reconciliation
difference) is in the [Prometheus metrics](/stonksnitch/operations/monitoring/). No
amount of money is ever a metric; amounts come only from the database.

## After changing the base currency

`total_base` is in the configured
[base currency](/stonksnitch/configuration/base-currency/). If you change it, the
whole history changes with it: update the unit and titles of your panels.
