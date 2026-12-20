---
title: Monitoring and alerts
description: The health answer, Prometheus metrics and the ready-made alerts.
---

stonksnitch is built to tell you when it needs you: an expired key, a broker that
keeps failing, figures that do not add up.

## Three places to look

| Where | Good for |
|---|---|
| the [status page](/stonksnitch/using/status-page/) | a look by eye |
| `GET /api/v1/health` | a script or an uptime checker: `ok` or `degraded`, with the list of what needs you |
| `GET /metrics` | Prometheus, with the alerts below |

`/healthz` (the process is alive) and `/readyz` (the database is reachable) are for
container probes. They do not say whether syncs succeed; use `/api/v1/health` for
that.

## Key expiry

Brokers do not say when a key will expire. Set `key_expires_on` on a
[connection](/stonksnitch/configuration/connections/#key-expiry-warnings) and
stonksnitch warns 14 days ahead, in all three places.

## Alerts

Eleven alerts come with the project:

| Alert | Fires when |
|---|---|
| `StonksnitchKeyProblem` | a broker refuses the key of a connection |
| `StonksnitchKeyExpiring` | a key's `key_expires_on` is less than 14 days away |
| `StonksnitchSyncFailing` | a connection failed three syncs in a row (for another reason than its key) |
| `StonksnitchSyncStale` | a connection has had no successful sync for over twice its interval, and at least 26 hours |
| `StonksnitchSchedulerStuck` | the scheduler has not looked for due connections for five minutes |
| `StonksnitchDatabaseDown` | the service cannot reach its database (its other metrics keep their last values meanwhile) |
| `StonksnitchDown` | the service is not being scraped |
| `StonksnitchCannotReadAnswers` | stored answers of a connection cannot be read |
| `StonksnitchReconciliation` | positions and cash are more than 1% off the broker's own total |
| `StonksnitchSinkFailing` | a [sink](/stonksnitch/sinks/)'s runs have failed for three hours (a failed run is tried again every 30 minutes) |
| `StonksnitchSinkUnusable` | a sink's configuration is incomplete or wrong |

- **With the Helm chart** and the Prometheus Operator, set `serviceMonitor.enabled`
  and `prometheusRule.enabled` to `true`.
- **Without the chart**, load
  [`alert-rules.yaml`](https://github.com/johnbuluba/stonksnitch/blob/main/charts/stonksnitch/files/alert-rules.yaml)
  with `rule_files:` in your Prometheus configuration, and scrape `/metrics`.

## Metrics

All metrics are prefixed `stonksnitch_`. Labels are connection names, broker kinds and
failure classes, **never account data, and no amount of money is ever a metric**.

| Metric | Meaning |
|---|---|
| `connection_configured{connection,kind}` | 1 usable, 0 not configured or invalid |
| `sync_last_success_timestamp_seconds{connection}` | start of the last successful sync |
| `sync_last_run_timestamp_seconds{connection}`, `sync_last_run_ok{connection}` | the last sync and whether it succeeded |
| `sync_failing{connection,class}` | 1 while the last sync failed, with the reason |
| `sync_consecutive_failures{connection}` | failed syncs since the last good one |
| `sync_runs_total{connection,result}`, `sync_duration_seconds{connection}` | finished syncs by result; how long they took |
| `sync_running{connection}` | 1 while a sync is in progress |
| `raw_documents{connection}`, `raw_bytes{connection}`, `raw_documents_new_total{connection}` | what is stored |
| `connection_key_expiry_timestamp_seconds{connection}` | from `key_expires_on` |
| `sync_interval_seconds{connection}` | the connection's `interval` |
| `database_up` | 1 when the database answered at the last scrape |
| `broker_requests_total{kind,method,status}`, `broker_request_duration_seconds{kind}`, `broker_retries_total{kind,reason}` | every request sent to a broker |
| `normalise_errors{connection}` | stored answers that could not be read |
| `unknown_rows{connection}` | rows kept as `OTHER` |
| `reconciliation_difference_ratio{connection}` | what was read minus the broker's total, as a fraction |
| `scheduler_last_tick_timestamp_seconds` | the scheduler is alive |
| `sink_usable{sink,kind}` | 1 when a sink can run |
| `sink_runs_total{sink,result}`, `sink_last_run_ok{sink}`, `sink_last_success_timestamp_seconds{sink}` | a sink's runs and whether the last one worked |
| `http_requests_total{route,status}` | requests to stonksnitch itself |
| `build_info{version}` | always 1 |

`/metrics` needs no token. It holds no account data, but keep the service off the
public internet all the same; see [Security](/stonksnitch/operations/security/).
