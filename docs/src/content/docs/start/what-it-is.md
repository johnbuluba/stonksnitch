---
title: What it is
description: What stonksnitch does, what it deliberately does not do, and how it works.
---

stonksnitch is a small service you run yourself. It logs in to your broker accounts
with **read-only keys**, on a schedule, and keeps what they report in a PostgreSQL
database. From that it builds one overview: what you hold, how much cash you have and
what your accounts are worth, across all brokers.

If you know Prowlarr, which puts many indexers behind one interface, this is the same
idea for brokers.

## How it works

```
 brokers                   stonksnitch                      you
 ┌────────────┐        ┌──────────────────────────┐   ┌──────────────────┐
 │ IBKR       │───────▶│ 1. sync on a schedule    │   │ status page      │
 │ Freedom24  │        │ 2. store every answer    │◀──│ API (JSON, CSV)  │
 │ eToro      │        │ 3. turn answers into     │   │ Grafana, metrics │
 │ Trading 212│        │    positions, cash,      │   └──────────────────┘
 └────────────┘        │    totals, transactions  │
      ECB rates ──────▶│ 4. value in one currency │
                       └──────────────────────────┘
```

1. **Sync.** Each broker connection is read on its interval (every six hours unless
   you say otherwise).
2. **Store.** Every answer is stored exactly as the broker sent it, and never changed
   afterwards.
3. **Normalise.** The answers are turned into positions, cash balances, account totals
   and transactions in one common shape. Because the original answers are kept, this
   step can be repeated at any time, for example after an upgrade that improves it.
4. **Read.** When you look, values are converted to your base currency with the
   European Central Bank's daily reference rates.

## What you get

- **Positions**, valued by the broker itself.
- **Cash** in the currency it is held in, per account and added up per currency.
- **Account totals** in your base currency, with their history.
- **Holdings** merged across brokers: the same share at two brokers is one holding.
- **Allocation** by kind of asset, by broker or by currency.
- **Movers and changes**: what moved most over a day, a week or a month.
- **Transactions**: trades, conversions, deposits, withdrawals, dividends, tax and fees.
- **A check** of what was read against each broker's own total.

[How to read the figures](/stonksnitch/start/figures/) explains each of these.

## What it is not

- **Not a trading tool.** It cannot place orders or move money, by design. See
  [Security](/stonksnitch/operations/security/).
- **Not a tax report.** It is an overview across accounts. Transactions keep each
  broker's own notion of an amount and are not meant to be added up across brokers.
- **Not a price feed.** Values are what the broker reported at the last sync, not live
  prices.

## What you need

- A place to run a container: Docker on any machine, or Kubernetes.
- PostgreSQL 16 or newer.
- A read-only API key for each broker you want to connect.

Continue with the [quick start](/stonksnitch/start/quick-start/).
