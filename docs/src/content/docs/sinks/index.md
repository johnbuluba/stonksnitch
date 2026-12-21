---
title: Sinks
description: Push the figures to other tools, so your net worth there includes your brokers.
---

A **sink** sends what stonksnitch knows to another tool. It runs on its own schedule
and only reads what is already stored, so it never slows a sync down, and a sink that
fails never fails a sync.

| Sink | What it does |
|---|---|
| [Actual Budget](/stonksnitch/sinks/actual-budget/) | Keeps an off-budget account per broker at the broker's current value. |
| [Ghostfolio](/stonksnitch/sinks/ghostfolio/) | Copies each broker's trades, dividends and fees, with the cash as the account's balance. |
| [Wealthfolio](/stonksnitch/sinks/wealthfolio/) | Copies each broker's history, every row as an activity, deposits and withdrawals included. |

Sinks are configured under `sinks:`, next to `connections:`. Every sink names the
connections it sends and where each one goes:

```yaml
sinks:
  - name: budget            # your name for it, used in logs and metrics
    kind: actual            # which tool
    interval: 1h            # how often; at least 5m, 1h when left out
    settings: { ... }       # the tool's address and the like
    secrets: { ... }        # name → environment variable, as for connections
    accounts:
      - connection: etoro   # a connection from connections:
        to: eToro           # the tool's account
```

While stonksnitch rebuilds its figures after an upgrade, they are incomplete for a
moment, so no sink runs until the rebuild is over. A connection without a priced value
is left out of that run, and the log line `sink left connections out` names it. A run
that has nothing to send at all counts as failed, so the alert fires. The Ghostfolio
and Wealthfolio sinks copy the history rather than a value, so they send a connection
whatever its prices.

## Watching them

Each sink has the metrics `stonksnitch_sink_usable`, `stonksnitch_sink_runs_total`,
`stonksnitch_sink_last_run_ok` and `stonksnitch_sink_last_success_timestamp_seconds`,
and the chart's alerts `StonksnitchSinkFailing` and `StonksnitchSinkUnusable`. The log
line `sink failed` says which account failed and why.

## Writing a sink

A sink is a small Go package under `internal/sink/` that registers itself, like a
broker module. Pull requests for other tools are welcome; see the
[contributing guide](https://github.com/johnbuluba/stonksnitch/blob/main/CONTRIBUTING.md).
