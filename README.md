# stonksnitch

[![ci](https://github.com/johnbuluba/stonksnitch/actions/workflows/ci.yml/badge.svg)](https://github.com/johnbuluba/stonksnitch/actions/workflows/ci.yml)
[![release](https://img.shields.io/github/v/release/johnbuluba/stonksnitch)](https://github.com/johnbuluba/stonksnitch/releases)
[![licence](https://img.shields.io/github/license/johnbuluba/stonksnitch)](LICENSE)

It tells on all your brokers.

A read-only, self-hosted gateway to your broker accounts. Brokers plug in on
one side; on the other, one service holds what they report and hands it to
whatever wants to read it. Think of what Prowlarr is for indexers.

**Status: stage 1.** stonksnitch connects to the brokers on a schedule, stores
every answer untouched in PostgreSQL, and turns those answers into
positions, cash, account totals with their history, and transactions, all
valued in one base currency (the euro unless you set another). The mappings were written against real answers of the
three brokers below. What eToro's API does not have (dividends, deposits,
fees, trades older than a year) comes from its account statement, a file
you download and hand over.

| Broker | How | What is fetched |
|---|---|---|
| Interactive Brokers | Flex Web Service | Activity Flex statements (trades, cash, positions, corporate actions) |
| Freedom24 | Tradernet API, signed key pair | positions and cash, trades, cash flows, monthly broker report |
| eToro | public API, Real key with Read permission | portfolio (incl. CFDs and copies), balances, trade history, instruments |

## What you get

- **Positions** valued by the broker itself, so nothing depends on a price
  feed. A leveraged position has two figures: its *equity* (what it adds to
  your account: the money put in plus the result so far) and its *exposure*
  (its size in the market). Totals add up equity, never exposure.
- **Copies** (eToro): every copied position, marked with the trader it is
  copied from, plus the money the copy holds uninvested.
- **Cash** in the currency it is held in, per account and added up per
  currency over all brokers (never only as a figure in the base currency).
- **Account totals in the base currency**, with history: the broker's own daily figure
  where it has one (IBKR and eToro go back a year), otherwise the sum of
  what was read.
- **A check**: positions plus cash are compared with the broker's own total
  for the account. The difference is shown on the page, exported and
  available as a metric. It is normally a few hundredths of a percent.
- **Holdings and allocation**: the same share held at two brokers is one
  holding, whatever each broker calls it (see [Instruments](#instruments));
  everything is split by kind, broker or currency.
- **Movers**: which holdings gained and lost most over a day, a week or a
  month, from the brokers' own prices.
- **Changes**: the value against one, seven and thirty days earlier. A
  change is left empty when no figure is close enough to that day.
- **Transactions**: trades, currency conversions, deposits, withdrawals,
  dividends, withholding tax, fees.

Figures ending in `_base` are in the base currency, `base_currency` in the
config (`EUR` by default; any currency the ECB publishes a rate for). They
use the European Central Bank's daily reference rates of the day, or the
latest earlier ones up to ten days back; a base other than the euro crosses
over the euro. A holding in a currency the ECB does not publish has no base
value and is counted as "unpriced", never as zero. Nothing stored is in the
base currency, so changing it changes every figure, history included, at
the next start. Each data answer names the currency in the header
`X-Stonksnitch-Base-Currency`, and the overview has it in a column.

Transactions keep each broker's own notion of an amount, so do not add them
up across brokers yet: for IBKR and Freedom24 the amount of a trade is the
price paid or received without the commission (which is in `fee`); for
eToro the amount of a closing trade is what came back, the result included.
A fee is always a positive cost.

Two kinds of Freedom24 cash rows are left out on purpose: the commission of
a trade (it is already that trade's fee) and holds with their releases (no
money moves). A row whose type is not known is kept as `OTHER` with the
broker's own label and counted in a metric.

An account that suddenly reports nothing at all keeps its last snapshot for
two days before the emptiness is believed: an empty answer is also what a
broker sends when its systems are down.

## Safety model

- **Read-only by construction.** Every request to a broker goes through one
  client that refuses, before sending, anything that is not on a short
  hard-coded list of reading endpoints. There is no code path that places an
  order or moves money. Redirects are never followed.
- **Raw data is never changed.** Stored answers are append-only: the code
  contains no statement that updates or deletes them.
- **Secrets stay in the environment.** Keys are read from environment
  variables, never from the config file, and are removed from every log
  line, stored error and API answer.

## Run it

You need PostgreSQL 16 or newer and a config file (see
[`examples/config.yaml`](examples/config.yaml)).

```sh
docker run -d --name stonksnitch -p 8080:8080 \
  -v "$PWD/config.yaml:/config/config.yaml:ro" \
  -e STONKSNITCH_CONFIG=/config/config.yaml \
  -e STONKSNITCH_DATABASE__URL='postgres://user:password@host:5432/stonksnitch' \
  -e STONKSNITCH_API__READ_TOKEN='choose-a-long-random-string' \
  -e STONKSNITCH_API__ADMIN_TOKEN='choose-another-one' \
  -e IBKR_FLEX_TOKEN='...' \
  ghcr.io/johnbuluba/stonksnitch:latest serve
```

Open <http://localhost:8080/> for the status page. The service creates its
tables at start. It runs as a non-root user and needs no writable disk.

### Kubernetes

A Helm chart is published next to the image:

```sh
kubectl create secret generic stonksnitch \
  --from-literal=STONKSNITCH_DATABASE__URL='postgres://user:password@host:5432/stonksnitch' \
  --from-literal=STONKSNITCH_API__READ_TOKEN='choose-a-long-random-string' \
  --from-literal=STONKSNITCH_API__ADMIN_TOKEN='choose-another-one' \
  --from-literal=IBKR_FLEX_TOKEN='...'

helm install stonksnitch oci://ghcr.io/johnbuluba/charts/stonksnitch \
  --set existingSecret=stonksnitch -f values.yaml
```

`values.yaml` carries the same `config` as the config file; see
[`charts/stonksnitch/values.yaml`](charts/stonksnitch/values.yaml). Set
`serviceMonitor.enabled` and `prometheusRule.enabled` when you run the
Prometheus Operator.

Commands:

| Command | What it does |
|---|---|
| `stonksnitch serve` | the service: scheduled syncs, API, status page, metrics |
| `stonksnitch sync [--connection NAME]` | sync once and exit; safe beside a running service (a connection is only ever synced by one process at a time) |
| `stonksnitch normalise [--rebuild]` | read stored answers not yet turned into records; with `--rebuild`, all of them again |
| `stonksnitch config check` | print the effective configuration with secrets masked, and each connection's state |
| `stonksnitch migrate up \| down \| status` | database migrations (also applied by `serve` and `sync`) |
| `stonksnitch version` | print the version |

## Configuration

Settings come from three layers, later ones winning: built-in defaults, the
YAML file named by `--config` or `STONKSNITCH_CONFIG`, and environment
variables with the prefix `STONKSNITCH_` and a double underscore between
levels (`STONKSNITCH_DATABASE__URL` sets `database.url`). An unknown key in
the file is an error; prefixed environment variables that name no setting
are ignored, because Kubernetes injects some next to a Service of the same
name.

| Setting | Default | Meaning |
|---|---|---|
| `listen` | `:8080` | address of the HTTP server |
| `base_currency` | `EUR` | currency of every total and `_base` figure: a three-letter code the ECB publishes rates for |
| `log.level` | `info` | `debug`, `info`, `warn` or `error` |
| `log.format` | `json` | `json` or `text` |
| `database.url` | — | PostgreSQL URL; required |
| `database.connect_wait` | `60s` | how long to wait for the database at start |
| `database.slow_query` | `500ms` | statements slower than this are logged as warnings |
| `database.read_role` | — | an existing database role that is given read access to the normalised data at start (for a dashboard); never to the raw answers |
| `api.read_token` | — | bearer token for reading |
| `api.admin_token` | — | bearer token for triggering syncs and reading raw answers |

Without tokens the API refuses every request.

### Connections

A connection is one login at one broker; a broker may appear several times.

```yaml
connections:
  - name: ibkr-main          # lower-case letters, digits, dashes
    kind: ibkr               # ibkr, freedom24 or etoro
    interval: 6h             # how often to sync (minimum 15m)
    settings:
      query_id: "123456"
      key_expires_on: "2027-12-01"   # optional, any broker: warns 14 days ahead
    secrets:
      token: IBKR_FLEX_TOKEN         # the NAME of an environment variable
```

A connection whose variable is unset, empty or still `REPLACE_ME` shows as
"not configured" and is skipped; the others keep running. You can add
brokers one at a time.

### Instruments

Every broker names things its own way: `ACME`, `ACME.US`, a contract
number. Each broker's module translates what it gets into one description
(ISIN when the broker gives one, plain ticker, country of the listing,
kind), and stonksnitch decides which descriptions are the same instrument:

- the same ISIN is the same instrument, under whatever ticker;
- without an ISIN, the same ticker in the same country is the same
  instrument (`ACME` on eToro and `ACME.US` on Freedom24), unless the two
  carry different ISINs;
- when one side does not name a country (Freedom24's `.EU`), the ticker
  alone decides, only if exactly one instrument fits and only between
  shares and funds. That is a guess: the holding says `matched_by: ticker`
  and the page marks it.

The first two rules give the same result whatever order the brokers are
read in. The guess does not, and neither does the rare ticker that two
ISINs share in one country; pin an ISIN (below) to settle such a case.

A CFD is held on the same instrument as the share and shown as its own row
(`form: contract`). The tables `instruments` and `instrument_aliases` show
what was matched to what, and by which rule.

Where a broker gives no ISIN and the guess is wrong or missing, say it:

```yaml
instruments:
  - connection: etoro        # the connection that uses this ticker
    ticker: WRLD             # as that broker spells it, without the exchange suffix
    market: DE               # optional: only this listing (wins over an entry without one)
    isin: IE00B4L5Y983
```

Changing this list makes the normalised data be built again at the next
start.

## Getting read-only keys

### Interactive Brokers

1. Client Portal → **Performance & Reports → Flex Queries** → create an
   **Activity Flex Query**, format **XML**, with the sections Trades
   (**Executions** only: orders and closed lots would duplicate rows), Cash
   Transactions, Corporate Actions, Transfers, Open Positions, Cash Report,
   Net Asset Value (NAV) in Base, Financial Instrument Information. The
   period you pick does not matter; stonksnitch asks for the dates it needs.
   Note the **Query ID**: it is the `query_id` setting.
2. **Flex Web Service Configuration** → enable it and generate a token with
   the longest expiry offered, restricted to your IP address when you can.
   It is the `token` secret. Put the expiry date into `key_expires_on`.
3. Optional: set `opened_on: "YYYY-MM-DD"` to read the whole history on the
   first sync. Without it the first sync reads the last 365 days.

Statements are complete up to the previous day's close.

### Freedom24

Profile settings → API keys → generate a public and a private key:
`public_key` and `private_key`. The private key only signs requests and is
never sent. Freedom24 does not offer read-only keys, so the restriction is
in stonksnitch: it sends only `getPositionJson`, `getTradesHistory`,
`getUserCashFlows` and `getBrokerReport`.

### eToro

Settings → Trading → **API Key Management** → Create New Key with
environment **Real** and permission **Read** only. The public API key is
`api_key`, the generated user key is `user_key`.

eToro's API has no dividends, deposits, withdrawals or overnight fees, and
its trade history goes back one year. (For a closed position it gives one
total of what the position was paid and charged while it was open; that is
left out, because the money moved on other days.) The **account statement**
has all of it since the account was opened. Download it from eToro's site
as **XLSX** (the *Account statement* is reached from the portfolio's
history), for any dates, then

```sh
curl -X POST -H "Authorization: Bearer $ADMIN_TOKEN" --data-binary @etoro-account-statement.xlsx \
  "http://localhost:8080/api/v1/connections/etoro/statements?filename=statement-2026.xlsx"
```

The file is stored like any broker answer and read in the background:

- deposits, withdrawals and their fee, transfers to and from eToro Money,
  dividends (net, as paid), interest, overnight fees and refunds, the
  commission of a trade where it was charged, stamp duty, adjustments,
  splits;
- every position opened and closed, as the API tells them: a position
  closed in parts is a trade for each part. Where the API reports the same
  trade, the API's row is kept;
- the ISIN of what was traded, which the API never gives: eToro holdings
  are from then on matched with other brokers by ISIN.

Statements may overlap and can be uploaded again: a row is recognised by
what it says, so nothing is counted twice. Rows that only explain another
row (the conversion fee inside a deposit or a withdrawal) or move no money
are left out and counted in the log. A file that cannot be read is refused
with `400` and not stored. eToro has given some symbols to another share
over the years: each ISIN is its own instrument, and an entry under
`instruments:` settles a symbol that ends up with the wrong one. The statement holds your name: it is
stored with the raw answers, which only the admin token can read.

## API

`Authorization: Bearer <token>`. Read routes accept either token.

The API is described in [`api/openapi.yaml`](api/openapi.yaml) (OpenAPI
3.0), and the routes, parameters and response types in the code are
generated from that file, so the two cannot differ. A running service
serves the description at `/api/v1/openapi.yaml` and a page to read it and
try calls on at `/api/docs/`. Both are open; a call made from the page
needs a token like any other (press *Authorize*). The page's scripts are
part of the binary: nothing is loaded from another site.

| Route | Token | Answer |
|---|---|---|
| `GET /` | none | status page |
| `GET /healthz`, `GET /readyz` | none | liveness; readiness (database reachable) |
| `GET /metrics` | none | Prometheus metrics |
| `GET /api/v1/openapi.yaml`, `GET /api/docs/` | none | the description of this API, and a page to try it on |
| `GET /api/v1/connections` | read | every connection: state, last and next sync, failures, key expiry |
| `GET /api/v1/health` | read | `ok` or `degraded`, with the list of what needs you |
| `POST /api/v1/sync[?connection=NAME]` | admin | start a sync now (`202`); `409` if it is running or not usable |
| `GET /api/v1/overview[?date=]` | read | one row per account: positions, cash and total in the base currency, the broker's own total, the difference |
| `GET /api/v1/positions[?date=]` | read | every position of each account's latest snapshot (or the latest on or before `date`) |
| `GET /api/v1/cash[?date=][&by=currency]` | read | cash balances, each in its own currency; with `by=currency` one row per currency over all brokers |
| `GET /api/v1/value-history[?from=&to=]` | read | each account's value per day; the last 365 days by default |
| `GET /api/v1/transactions[?connection=&from=&to=&limit=]` | read | movements, newest first |
| `GET /api/v1/holdings` | read | what you hold, merged across brokers by instrument (a contract on a share is its own row), with ISIN, market and what the match rests on, largest first, with each holding's share |
| `GET /api/v1/allocation[?by=asset_class\|broker\|currency]` | read | everything held, cash included, split one way |
| `GET /api/v1/changes` | read | each account's latest value against one, seven and thirty days earlier |
| `GET /api/v1/movers?days=1` | read | how each holding moved over 1, 7 or 30 days: the price in its own currency and the value in the base currency, over the positions held in the same quantity on both days; largest gain first |
| `POST /api/v1/connections/{name}/statements[?filename=]` | admin | upload a file downloaded from the broker (eToro's account statement, XLSX)as the request body, at most 32 MiB; `201` when new, `200` when it was already stored (it is read again) |
| `GET /api/v1/raw?connection=&endpoint=&limit=` | admin | stored answers, newest first, without content |
| `GET /api/v1/raw/{id}` | admin | one stored answer, exactly as the broker sent it |

Add `?format=csv` to any of the data routes for CSV: the same rows and
columns as the JSON, amounts as exact decimal text, an empty cell where a
value is not known.

```sh
curl -H "Authorization: Bearer $READ_TOKEN" "http://localhost:8080/api/v1/positions?format=csv" > positions.csv
```

The status page shows sync state to anyone who can reach it. Account values
appear after logging in on the page with the read token, and so does the
text of a broker's error message (it can name the account). The browser
keeps a value derived from the token, not the token. Keep the service
behind your VPN or an authenticating proxy anyway.

## Monitoring

Every failed sync is classified where the failure is detected, and the class
shows on the status page, in the API, in the logs and in the metrics:

| Class | Page says | Meaning | What to do |
|---|---|---|---|
| `auth` | key problem | the broker refuses the key: expired, revoked, IP-restricted | create a new key |
| `config` | settings problem | a setting is wrong, e.g. an unknown query id | fix the configuration |
| `unavailable` | broker unavailable | network error or the broker is down | nothing; it is retried |
| `rate_limited` | broker unavailable | still throttled after waiting | nothing; it is retried |
| `bad_response` | unexpected answer | the broker answered something its API does not document | check the log; the module may need an update |
| `internal` | failed | a fault in stonksnitch or its database | check the log |

A failed sync is tried again after 30 minutes. Key and settings problems
wait a whole interval instead: retrying cannot fix them, and Interactive
Brokers blocks a token after repeated failures.

Brokers do not say when a key will expire. Set `key_expires_on` on a
connection and stonksnitch warns 14 days ahead.

Metrics (all prefixed `stonksnitch_`; labels are connection names, broker
kinds and classes, never account data):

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
| `broker_requests_total{kind,method,status}`, `broker_request_duration_seconds{kind}`, `broker_retries_total{kind,reason}` | every request sent to a broker |
| `normalise_errors{connection}` | stored answers that could not be read |
| `unknown_rows{connection}` | rows kept as `OTHER` |
| `reconciliation_difference_ratio{connection}` | what was read minus the broker's total, as a fraction; no amount of money is ever a metric |
| `scheduler_last_tick_timestamp_seconds` | the scheduler is alive |
| `http_requests_total{route,status}` | requests to stonksnitch itself |
| `build_info{version}` | always 1 |

[`charts/stonksnitch/files/alert-rules.yaml`](charts/stonksnitch/files/alert-rules.yaml)
has eight alerts built on them: key problem, key expiring, sync failing,
sync stale, scheduler stuck, service down, answers that cannot be read, and
a reconciliation that is off. The chart installs them with
`prometheusRule.enabled`; without the chart, load the file with `rule_files:`.

### Dashboards

The view `portfolio_daily` (`day, connection, account_id, total_base,
source`) is what the value-history endpoint serves; a Grafana PostgreSQL
data source can chart it directly. Create a login role for the dashboard
and name it in `database.read_role`: it can then read the view and the
normalised tables, not the stored broker answers.

While the normalised data is being rebuilt (after an upgrade that changes
the mappings, or `normalise --rebuild`), data answers carry the header
`X-Stonksnitch-Rebuilding: true` and the page says so.

## Logging

Structured logs on standard error, JSON by default (`log.format: text` for
reading by eye), times in UTC. Every line written during a sync carries
`connection`, `kind` and `run_id`; every HTTP request has a `request_id`,
also returned as `X-Request-Id`.

| Level | Shows |
|---|---|
| `error` | failed syncs, failed database statements, recovered panics |
| `warn` | retries, connections that cannot be used, slow queries, refused API tokens |
| `info` | start-up, migrations, each sync's start and result, API requests |
| `debug` | every request to a broker (method, path, status, size, duration) and every SQL statement, without arguments |

Query strings, request headers, request bodies and SQL arguments are never
logged, and known secrets are removed from whatever is.

## Development

With [Task](https://taskfile.dev) (`task` lists everything):

```sh
task test      # starts a PostgreSQL in Docker for the database tests, then go test -race ./...
task check     # what CI checks: generated code, formatting, lint, tests
task generate  # after a change to api/openapi.yaml
task run CONFIG=examples/config.yaml
```

Or by hand:

```sh
docker run -d --rm --name stonk-pg -e POSTGRES_PASSWORD=test -p 127.0.0.1:55432:5432 postgres:17
export STONKSNITCH_TEST_DATABASE_URL=postgres://postgres:test@127.0.0.1:55432/postgres
go vet ./... && go test -race ./...
```

The image is built with [ko](https://ko.build), not a Dockerfile
([`.ko.yaml`](.ko.yaml)): `VERSION=dev ko build --local ./cmd/stonksnitch`
makes one in your local Docker.

Without `STONKSNITCH_TEST_DATABASE_URL` the database tests are skipped.
Tests never call a real broker, and fixtures are invented: do not commit
real account data.

Layout: `internal/source` is the broker interface, the read-only HTTP client
and the failure classes; each broker is a package below it that registers
itself and maps its own answers (`normalise.go`). `internal/normalise` runs
the mappings over stored answers; raising its `Version` makes every answer
be read again, which is how a corrected mapping reaches old data.
`internal/engine` runs and schedules syncs, `internal/store` is
PostgreSQL (Bun over raw SQL, migrations in `internal/store/migrations`),
`internal/server` is HTTP. A new broker is one package plus a blank import
in `cmd/stonksnitch/commands.go`.

## Versions and releases

Versions follow [Semantic Versioning](https://semver.org). The image, the
chart and the chart's `appVersion` always carry the same version.

| You get | Where |
|---|---|
| a release `X.Y.Z` | `ghcr.io/johnbuluba/stonksnitch:X.Y.Z`, `:X.Y`, `:latest`; chart `oci://ghcr.io/johnbuluba/charts/stonksnitch` version `X.Y.Z` |
| the tip of `main` | `ghcr.io/johnbuluba/stonksnitch:edge` and `:sha-<commit>` |

The next version is decided from the commit messages on `main`
([Conventional Commits](https://www.conventionalcommits.org)): `fix:` is a
patch, `feat:` a minor, and a breaking change (`feat!:` or a
`BREAKING CHANGE:` footer) a major, or a minor while the project is below
1.0. release-please keeps a pull request open with the next version and the
changelog; merging it tags the release and publishes the image and the
chart. Below 1.0, a minor version may change the API or the configuration.

### Checking a release

Since the repository is public, every released image and chart is signed by
the release workflow itself ([cosign](https://docs.sigstore.dev), keyless:
there is no key to steal), and the image carries a build provenance
attestation and an SBOM. The image has the binary as its entrypoint and no
default command: say `serve` (the chart does).

```sh
cosign verify ghcr.io/johnbuluba/stonksnitch:X.Y.Z \
  --certificate-identity-regexp '^https://github.com/johnbuluba/stonksnitch/\.github/workflows/release\.yml@refs/' \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com

gh attestation verify oci://ghcr.io/johnbuluba/stonksnitch:X.Y.Z --repo johnbuluba/stonksnitch
```

The chart is verified the same way under
`ghcr.io/johnbuluba/charts/stonksnitch:X.Y.Z`; Flux does it with
`verify.provider: cosign` on the `OCIRepository`. Releases up to 0.8.0 were
made while the repository was private and are not signed.

## Contributing and security

See [CONTRIBUTING.md](CONTRIBUTING.md). Report a security problem privately:
[SECURITY.md](SECURITY.md).

## Disclaimer

stonksnitch is not affiliated with, endorsed by or supported by Interactive
Brokers, Freedom24, eToro or any other broker; their names are used only to
say what it connects to. It shows what the brokers report and can be wrong:
it is not financial, investment or tax advice, and no substitute for your
brokers' own statements. You use your own keys, under your brokers' terms,
at your own risk.

## License

[MIT](LICENSE).
