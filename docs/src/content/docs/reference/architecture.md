---
title: Architecture
description: How stonksnitch is put together, for people who want to read or change the code.
---

```
 brokers (sources)        stonksnitch (one service)            consumers
 ┌────────────┐  raw   ┌────────────────────────────┐   ┌────────────────────┐
 │ ibkr       │───────▶│ engine: scheduler, syncs   │   │ status page        │
 │ etoro      │        │   raw_documents (as sent)  │◀──│ read API (JSON/CSV)│
 │ freedom24  │        │ normalise: mappings        │   │ SQL, Prometheus    │
 │ trading212 │        │   positions, cash, totals, │   └────────────────────┘
 └────────────┘        │   transactions, fx_rates   │
        ECB rates ────▶│                            │
                       └────────────────────────────┘
```

## The path of an answer

1. **Sync** (`internal/engine`). Each connection is synced on its interval.
   Its source (`internal/source/<broker>`) asks the broker through
   `source.Client`, which refuses anything outside a hard-coded list of
   reading endpoints. Every answer is stored unchanged in `raw_documents`
   (`internal/store`); an answer identical to a stored one is not stored
   again, only noted as seen.
2. **Normalise** (`internal/normalise`). After each sync the answers not yet
   read go through the source's `Normalise`, a pure function from one stored
   answer to records (`internal/model`): positions, cash, totals,
   transactions, instruments. The records of one answer are written in one
   transaction; a day's snapshot of an account is replaced whole.
   A position or transaction carries a `model.InstrumentRef`: the module's
   description of what it is about, in shared terms (the broker's own id,
   ISIN, plain ticker, country of the listing, kind). The module only
   describes; `internal/store/instrument.go` decides which descriptions are
   one row of `instruments`, joining two rows when a later description ties
   them, so the result does not depend on the order of arrival (the
   ticker-only guess excepted). `instrument_aliases` keeps every
   description and the rule that placed it.
3. **Read** (`internal/store/queries.go`, `internal/server`). Queries add
   values in the base currency from the ECB rates (`internal/fx`) at read
   time, through the database function `to_base` that the view
   `portfolio_daily` uses too. The base currency is copied from the config
   into the `settings` table at start, and the names of the configured
   connections into `configured_connections`: what is stored for any other
   connection is left out of every figure. The HTTP API is described in
   `api/openapi.yaml`; the routes, parameter parsing and response types
   (`api/api.gen.go`) are generated from it with oapi-codegen, and
   `internal/server/api.go` is the behaviour behind them. CSV columns still
   come from the stored rows, whose field order is the order export files
   have always had; a test holds them against the described fields.

## Rules the code keeps

- **Raw answers are the truth.** Everything else can be thrown away and
  made again: `stonksnitch normalise --rebuild`, or automatically when
  `normalise.Version` is raised. A corrected mapping therefore reaches old
  data by raising the version.
- **Values are the broker's.** No price feed. `equity` is what a position
  adds to the account, `exposure` its size in the market; totals add equity.
- **Nothing is guessed to be zero.** A value a total depends on must be in
  the answer, or that answer is recorded as unreadable. A holding without an
  exchange rate has no value in the base currency.
- **Failures have a class** (`source.Class`): auth, config, unavailable,
  rate_limited, bad_response, internal. It decides the retry pace and what
  the page, the API and the metrics say.
- **Secrets** come from the environment and are removed from logs by the
  log handler itself.

## Files

What a broker only gives as a download (eToro's account statement) enters
through `source.Importer`: the module checks the file and returns it as a
raw document, the engine stores it without a sync run, and `Normalise`
gets it back like any other answer. Its transactions are marked
`Supplementary`: they never replace a row the broker's interface reported
under the same id. `internal/xlsx` reads the workbook, values only.

## Adding a broker

One package under `internal/source/` that registers itself in `init()` and
implements `source.Source` (`Collect`: fetch and store answers) and
`source.Normaliser` (`Normalise`: answers to records), with tests against
invented answers in the broker's real shape. Its `Normalise` describes each
instrument as a `model.InstrumentRef`: the broker's decoration removed from
the ticker, the listing's country worked out from whatever the broker
gives, and nothing invented (no ISIN is better than a guessed one). Plus a blank import in
`cmd/stonksnitch/commands.go`, the kind in the chart's `values.schema.json` (a test
checks the two agree), and a page under `docs/src/content/docs/brokers/`
on getting a read-only key. The engine, storage, API and page need no change.
