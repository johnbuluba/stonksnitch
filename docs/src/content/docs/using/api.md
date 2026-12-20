---
title: API
description: Read everything stonksnitch knows as JSON or CSV.
---

Everything on the status page, and more, is available over HTTP. This page is the
introduction; the [API reference](/stonksnitch/reference/api/) has every route with
its parameters and fields.

## Tokens

Send a token with every request:

```sh
curl -H "Authorization: Bearer $READ_TOKEN" http://localhost:8080/api/v1/overview
```

| Token | Setting | May |
|---|---|---|
| read | `api.read_token` | read the data and the state of the service |
| admin | `api.admin_token` | everything the read token may, plus start a sync, upload a statement and read the stored broker answers |

Without tokens configured, the API refuses every request.

## The routes at a glance

| Route | Token | Answer |
|---|---|---|
| `GET /api/v1/overview` | read | one row per account: positions, cash and total in the base currency, the broker's own total, the difference |
| `GET /api/v1/positions` | read | every position of each account's latest snapshot |
| `GET /api/v1/cash` | read | cash balances, each in its own currency; `?by=currency` adds them up per currency |
| `GET /api/v1/holdings` | read | what you hold, merged across brokers, largest first |
| `GET /api/v1/allocation` | read | everything held, split `?by=asset_class`, `broker` or `currency` |
| `GET /api/v1/value-history` | read | each account's value per day; the last 365 days unless you give `from` and `to` |
| `GET /api/v1/changes` | read | each account's value against 1, 7 and 30 days earlier |
| `GET /api/v1/movers` | read | how each holding moved over `?days=1`, `7` or `30` |
| `GET /api/v1/transactions` | read | movements, newest first; filter with `connection`, `from`, `to`, `limit` |
| `GET /api/v1/connections` | read | every connection: state, last and next sync, failures, key expiry |
| `GET /api/v1/sinks` | read | every [sink](/stonksnitch/sinks/): state, last run and last success, what it wrote and left out |
| `GET /api/v1/health` | read | `ok` or `degraded`, with the list of what needs you: connections, and sinks that fail or cannot run (with `sink` set) |
| `POST /api/v1/sync` | admin | start a sync now, of all connections or `?connection=NAME` |
| `POST /api/v1/connections/{name}/statements` | admin | upload a file downloaded from the broker ([eToro's statement](/stonksnitch/brokers/etoro/#the-account-statement)) |
| `GET /api/v1/raw`, `GET /api/v1/raw/{id}` | admin | the stored broker answers, exactly as sent |

These need no token:

| Route | Answer |
|---|---|
| `GET /` | the [status page](/stonksnitch/using/status-page/) |
| `GET /healthz`, `GET /readyz` | liveness; readiness (the database is reachable) |
| `GET /metrics` | [Prometheus metrics](/stonksnitch/operations/monitoring/) |
| `GET /api/v1/openapi.yaml` | the OpenAPI description of the API |
| `GET /api/docs/` | a page to read the API and try calls on |

## Try it in the browser

A running service has an interactive page at `/api/docs/`. Press **Authorize**, paste
a token, and make calls from the page. The page's scripts are part of the binary:
nothing is loaded from another site.

## Things that hold for every data route

- **`?date=YYYY-MM-DD`** on overview, positions and cash gives the latest snapshot on
  or before that day, instead of today's.
- **`?format=csv`** gives CSV instead of JSON; see
  [CSV and spreadsheets](/stonksnitch/using/csv/).
- **Amounts are exact decimal text**, not floating-point numbers. A value that is not
  known is `null`.
- The header **`X-Stonksnitch-Base-Currency`** names the currency of the `_base`
  figures.
- The header **`X-Stonksnitch-Rebuilding: true`** is present while the data is being
  rebuilt and is therefore incomplete.
- Every answer carries **`X-Request-Id`**, which is also in the log line of that
  request.

## Transactions are capped at 10,000 per answer

`limit` is at most 10,000, which is also what you get when you leave it out. When
older rows exist beyond the limit, the answer carries the header
**`X-Stonksnitch-More: true`**. To read on, ask again with `to` set to the day of the
oldest row you received, until an answer comes without that header. The rows of that
day come a second time: drop the ones you already have.

## Start a sync now

```sh
curl -X POST -H "Authorization: Bearer $ADMIN_TOKEN" \
  "http://localhost:8080/api/v1/sync?connection=ibkr"
```

The answer is `202` when the sync was started, and `409` when it is already running or
the connection cannot be used.

## Generating a client

The API is described in OpenAPI 3.0, and the server's routes and types are generated
from that same file, so the description cannot drift from the behaviour. Use
`/api/v1/openapi.yaml` from your running service, or
[`api/openapi.yaml`](https://github.com/johnbuluba/stonksnitch/blob/main/api/openapi.yaml)
in the repository, with any OpenAPI client generator.
