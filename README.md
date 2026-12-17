<p align="center">
  <a href="https://johnbuluba.github.io/stonksnitch/"><img src="docs/public/banner.png" alt="stonksnitch: it tells on all your brokers" width="820"></a>
</p>

<p align="center">
  <a href="https://github.com/johnbuluba/stonksnitch/actions/workflows/ci.yml"><img src="https://github.com/johnbuluba/stonksnitch/actions/workflows/ci.yml/badge.svg" alt="ci"></a>
  <a href="https://johnbuluba.github.io/stonksnitch/"><img src="https://github.com/johnbuluba/stonksnitch/actions/workflows/docs.yml/badge.svg" alt="docs"></a>
  <a href="https://github.com/johnbuluba/stonksnitch/releases"><img src="https://img.shields.io/github/v/release/johnbuluba/stonksnitch" alt="release"></a>
  <a href="LICENSE"><img src="https://img.shields.io/github/license/johnbuluba/stonksnitch" alt="licence"></a>
</p>

<p align="center">
  <a href="https://johnbuluba.github.io/stonksnitch/"><b>Documentation</b></a> ·
  <a href="https://johnbuluba.github.io/stonksnitch/start/quick-start/">Quick start</a> ·
  <a href="https://johnbuluba.github.io/stonksnitch/brokers/">Brokers</a> ·
  <a href="https://johnbuluba.github.io/stonksnitch/reference/api/">API</a>
</p>

A read-only, self-hosted gateway to your broker accounts. It logs in to your
brokers with read-only keys on a schedule, keeps what they report in
PostgreSQL, and shows it in one place: positions, cash, account totals with
their history, and transactions, valued in one base currency. Think of what
Prowlarr is for indexers.

| Broker | How | What is read |
|---|---|---|
| [Interactive Brokers](https://johnbuluba.github.io/stonksnitch/brokers/interactive-brokers/) | Flex Web Service | trades, cash, positions, corporate actions |
| [Freedom24](https://johnbuluba.github.io/stonksnitch/brokers/freedom24/) | Tradernet API, signed key pair | positions and cash, trades, cash flows, monthly broker report |
| [Trading 212](https://johnbuluba.github.io/stonksnitch/brokers/trading212/) | public API (beta) with a read-only key | positions and cash, orders, dividends, deposits and withdrawals |
| [eToro](https://johnbuluba.github.io/stonksnitch/brokers/etoro/) | public API with a Read key, plus the account statement | portfolio (incl. CFDs and copies), balances, trade history, dividends and fees |

## What you get

- **One overview** of what you hold, across brokers: the same share at two
  brokers is one holding.
- **The brokers' own figures**, not a price feed, checked against each
  broker's own account total.
- **Cash per currency**, and totals in a base currency you choose (ECB
  reference rates).
- **A status page**, a JSON and CSV **API** described in OpenAPI, a database
  view for **Grafana**, and **Prometheus** metrics with ready-made alerts.
- **Read-only by construction**: every request to a broker passes one client
  that refuses anything not on a short list of reading endpoints. Nothing
  can place an order or move money.

## Quick start

You need Docker. Create `compose.yaml`, `config.yaml` and `.env` as shown in
the [quick start](https://johnbuluba.github.io/stonksnitch/start/quick-start/),
then:

```sh
docker compose up -d
```

and open <http://localhost:8080/>. Or, with a PostgreSQL (16 or newer) you
already have:

```sh
docker run -d --name stonksnitch -p 127.0.0.1:8080:8080 \
  -v "$PWD/config.yaml:/config/config.yaml:ro" \
  -e STONKSNITCH_CONFIG=/config/config.yaml \
  -e STONKSNITCH_DATABASE__URL='postgres://user:password@host:5432/stonksnitch' \
  -e STONKSNITCH_API__READ_TOKEN='choose-a-long-random-string' \
  -e STONKSNITCH_API__ADMIN_TOKEN='choose-another-one' \
  -e IBKR_FLEX_TOKEN='...' \
  ghcr.io/johnbuluba/stonksnitch:latest serve
```

[`examples/config.yaml`](examples/config.yaml) is a config to start from. On
Kubernetes, use the Helm chart `oci://ghcr.io/johnbuluba/charts/stonksnitch`.

## Documentation

| | |
|---|---|
| [Quick start](https://johnbuluba.github.io/stonksnitch/start/quick-start/) | from nothing to a running service |
| [How to read the figures](https://johnbuluba.github.io/stonksnitch/start/figures/) | equity and exposure, the check against the broker, what is left out |
| [Install](https://johnbuluba.github.io/stonksnitch/install/docker/) | Docker and [Kubernetes (Helm)](https://johnbuluba.github.io/stonksnitch/install/kubernetes/) |
| [Configuration](https://johnbuluba.github.io/stonksnitch/configuration/overview/) | how settings and secrets work, [every setting](https://johnbuluba.github.io/stonksnitch/configuration/settings/), connections, base currency, instruments |
| [Brokers](https://johnbuluba.github.io/stonksnitch/brokers/) | step by step: a read-only key for each broker |
| [API](https://johnbuluba.github.io/stonksnitch/using/api/) | the routes, CSV, and the [full reference](https://johnbuluba.github.io/stonksnitch/reference/api/) |
| [Monitoring](https://johnbuluba.github.io/stonksnitch/operations/monitoring/) | metrics, alerts, and [what to do when a sync fails](https://johnbuluba.github.io/stonksnitch/operations/troubleshooting/) |
| [Security](https://johnbuluba.github.io/stonksnitch/operations/security/) | the safety model and how to run it safely |
| [Upgrading and releases](https://johnbuluba.github.io/stonksnitch/operations/upgrading/) | versions, and how to verify a signed release |

## Development

With [Task](https://taskfile.dev) (`task` lists everything):

```sh
task test      # starts a PostgreSQL in Docker for the database tests, then go test -race ./...
task check     # what CI checks: generated code, formatting, lint, tests
task generate  # after a change to api/openapi.yaml
task run CONFIG=examples/config.yaml
task docs      # the documentation site, locally (docs/, Starlight)
```

[CONTRIBUTING.md](CONTRIBUTING.md) has the rules, and
[Architecture](https://johnbuluba.github.io/stonksnitch/reference/architecture/)
explains how the code is put together and how to add a broker. Tests never
call a real broker, and fixtures are invented: do not commit real account
data.

Versions follow [Semantic Versioning](https://semver.org); the next one is
decided from [Conventional Commits](https://www.conventionalcommits.org) by
release-please. Below 1.0, a minor version may change the API or the
configuration.

## Contributing

Pull requests are welcome, most of all for **new brokers**. A broker is one
self-contained package that can only read, and
[adding one](https://johnbuluba.github.io/stonksnitch/reference/architecture/#adding-a-broker)
needs no change to the rest. See [CONTRIBUTING.md](CONTRIBUTING.md); coding
agents start at [AGENTS.md](AGENTS.md).

## Security

Report a security problem privately: [SECURITY.md](SECURITY.md).

## Disclaimer

stonksnitch is not affiliated with, endorsed by or supported by Interactive
Brokers, Freedom24, eToro, Trading 212 or any other broker; their names are used only to
say what it connects to. It shows what the brokers report and can be wrong:
it is not financial, investment or tax advice, and no substitute for your
brokers' own statements. You use your own keys, under your brokers' terms,
at your own risk.

## License

[MIT](LICENSE).
