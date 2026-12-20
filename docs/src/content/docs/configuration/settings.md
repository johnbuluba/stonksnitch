---
title: All settings
description: Every setting of the config file, with its default and meaning.
---

Every setting below can be written in the YAML file or given as an environment
variable ([how the names map](/stonksnitch/configuration/overview/#environment-variable-names)).

## General

| Setting | Default | Meaning |
|---|---|---|
| `listen` | `:8080` | address of the HTTP server (status page, API, metrics) |
| `base_currency` | `EUR` | currency of every total and `_base` figure: a three-letter code the European Central Bank publishes a rate for. See [Base currency](/stonksnitch/configuration/base-currency/). |

## Logging

| Setting | Default | Meaning |
|---|---|---|
| `log.level` | `info` | `debug`, `info`, `warn` or `error` |
| `log.format` | `json` | `json`, or `text` for reading by eye |

What each level shows is under [Logging](/stonksnitch/operations/logging/).

## Database

| Setting | Default | Meaning |
|---|---|---|
| `database.url` | — | PostgreSQL URL, for example `postgres://user:password@host:5432/stonksnitch`. **Required.** Keep it in the environment. |
| `database.connect_wait` | `1m` | how long to keep trying while the database is not up at start |
| `database.slow_query` | `500ms` | statements slower than this are logged as warnings |
| `database.read_role` | — | an existing database role that is given read access to the normalised data at start, for a dashboard. It never gets access to the stored broker answers. See [Grafana](/stonksnitch/using/grafana/). |
| `database.max_open_conns` | `10` | most connections to the database at once, at least 4. A running sync holds one for its lock, so syncs that are due together run (this − 2) ÷ 2 at a time: 4 with the default |
| `database.max_idle_conns` | `2` | connections kept open while idle |
| `database.conn_max_lifetime` | `30m` | a connection is replaced after this long |

You rarely need to touch the last three.

## API tokens

| Setting | Default | Meaning |
|---|---|---|
| `api.read_token` | — | bearer token for reading data; also the login of the status page |
| `api.admin_token` | — | bearer token for everything the read token may do, plus starting a sync, uploading a statement and reading the stored broker answers |

**Without tokens the API refuses every request.** Use long random strings, for example
from `openssl rand -hex 32`, and keep them in the environment.

## Connections

A list, one entry per login at a broker. Explained in detail under
[Connections](/stonksnitch/configuration/connections/).

| Setting | Default | Meaning |
|---|---|---|
| `connections[].name` | — | your name for the connection: lower-case letters, digits and dashes, at most 63 characters, unique. **Required.** |
| `connections[].kind` | — | the broker: `ibkr`, `freedom24`, `etoro` or `trading212`. **Required.** |
| `connections[].interval` | `6h` | how often to sync; at least `15m` |
| `connections[].settings` | — | settings of that broker, as text. `key_expires_on` works for every broker; the rest is on each [broker's page](/stonksnitch/brokers/). |
| `connections[].secrets` | — | maps each key the broker needs to the **name of the environment variable** that holds it |

## Instruments

A list of corrections for the matching of holdings across brokers. Explained under
[Instruments](/stonksnitch/configuration/instruments/).

| Setting | Meaning |
|---|---|
| `instruments[].connection` | the connection that uses this ticker. **Required.** |
| `instruments[].ticker` | the ticker as that broker spells it, without the exchange suffix. **Required.** |
| `instruments[].market` | optional two-letter country of the listing: the entry then applies to that listing only |
| `instruments[].isin` | the ISIN this ticker stands for. **Required.** |

## Sinks

Each entry of `sinks:` pushes the figures to another tool; see
[Sinks](/stonksnitch/sinks/).

| Key | Meaning |
|---|---|
| `sinks[].name` | your name for it: lower-case letters, digits and dashes. **Required.** |
| `sinks[].kind` | `actual` or `ghostfolio`. **Required.** |
| `sinks[].interval` | time between runs, at least `5m`; `1h` when left out |
| `sinks[].settings` | the sink's settings, as strings |
| `sinks[].secrets` | each secret the sink needs, mapped to an environment variable |
| `sinks[].accounts[].connection` | a connection whose figures are sent. **Required.** |
| `sinks[].accounts[].to` | the tool's account it goes to. **Required.** |

## Durations

Durations are written as a number with a unit: `30s`, `15m`, `6h`, `1h30m`.
