# AGENTS.md

Guidance for coding agents (and people in a hurry) working in this repository.
[CONTRIBUTING.md](CONTRIBUTING.md) is the long form; where the two differ, it wins.

## What this is

stonksnitch is a self-hosted, **read-only** gateway to broker accounts, in Go. It syncs
on a schedule, stores every broker answer untouched in PostgreSQL, turns the answers
into positions, cash, totals and transactions, and serves them (status page, JSON/CSV
API, a database view, Prometheus metrics). It is an overview across accounts, not a
tax or bookkeeping tool.

## Layout

| Path | What |
|---|---|
| `cmd/stonksnitch` | the binary: `serve`, `sync`, `normalise`, `migrate`, `config` |
| `internal/source` | the broker interface, and the one HTTP client brokers may use |
| `internal/source/<broker>` | one package per broker: `ibkr`, `freedom24`, `etoro`, `trading212` |
| `internal/engine` | scheduler and syncs |
| `internal/sink` | the sink interface and runner; `internal/sink/<tool>` one package per tool (`actual`, `ghostfolio`, `wealthfolio`) |
| `internal/returns` | the money-weighted return (XIRR) |
| `internal/normalise` | runs each broker's mapping over the stored answers |
| `internal/store` | PostgreSQL: queries and `migrations/` |
| `internal/server` | API handlers, status page, metrics |
| `api/openapi.yaml` | the API; `api/api.gen.go` is generated from it |
| `charts/stonksnitch` | the Helm chart |
| `docs/` | the documentation site (Starlight); `docs/brand` holds the logo sources |

## Commands

```sh
task check        # what CI checks: spec, generated code, gofmt, lint, tests
task test         # tests, with the database tests against a local PostgreSQL
task generate     # after changing api/openapi.yaml
task docs:build   # build the docs and check their links
```

Without [Task](https://taskfile.dev): `gofmt -l . && go vet ./... && go test -race ./...`.
`gofmt -l .` must print nothing for the whole tree; CI fails otherwise.

## Rules that are not negotiable

- **Read-only.** A broker module only reads. Every request goes through
  `source.Client`, which refuses any method and path not on that module's list. Never
  add a path that places, changes or cancels anything, or that moves money.
- **No real account data, anywhere.** Not in tests, fixtures, docs, images, commit
  messages or issues: no account numbers, names, balances or holdings. Fixtures are
  invented, in the broker's real shape (`ACME`, `U0000000`, `US0000000001`).
- **Secrets never reach a log, an error or a stored document.** Log through `log/slog`
  only, and redact broker text before it goes into an error.
- **Do not guess what a broker means.** A field a mapping needs and does not find stops
  that document with an error; it is never read as zero. No ISIN is better than a
  guessed one.

## Conventions

- Write the test first and watch it fail. Tests never call a broker.
- A change to how stored answers are mapped needs a higher `Version` in
  `internal/normalise`, or old answers keep their old reading. A new broker does not.
- The API changes in `api/openapi.yaml` first, then `task generate`. A new route also
  needs its line in the `routes` table of `internal/server/api.go`.
- Database changes are new files in `internal/store/migrations`, never edits to old
  ones.
- Behaviour, a setting or a broker's setup changed? Its page under
  `docs/src/content/docs/` changes in the same pull request.
- Commit messages and pull-request titles are
  [Conventional Commits](https://www.conventionalcommits.org): `feat:` and `fix:` cut
  a release (release-please), `docs:`, `ci:`, `chore:`, `test:`, `refactor:` do not.
- Plain words in docs and messages; say what was checked and what could not be.

## Adding a broker

New brokers are the most welcome contribution. One is a single package:

1. `internal/source/<broker>/`: register in `init()`, implement `source.Source`
   (`Collect`: fetch and store answers as received) and `source.Normaliser`
   (`Normalise`: answers to `model.Records`). `trading212` is the smallest complete
   example; `etoro` shows paging and an extra statement file.
2. Tests against invented answers in the broker's real shape: the requests sent, paging,
   failure classes, and each kind of answer mapped.
3. A blank import in `cmd/stonksnitch/commands.go`, and the kind in the `kind` enum of
   `charts/stonksnitch/values.schema.json` (a test fails until both agree).
4. A page in `docs/src/content/docs/brokers/` on getting a read-only key, plus the
   broker in the tables there, in `configuration/connections.md` and in the README.

The engine, storage, API and status page need no change. Say in the pull request
whether the mapping was checked against a real account, and what the broker's
documentation left unsaid.

## Adding a sink

A sink pushes the stored figures to another tool, and is a single package too:

1. `internal/sink/<tool>/`: register in `init()`, implement `sink.Sink` (`Check` the
   settings and secrets, `Push` the values). A tool that needs the history rather than
   today's value implements `sink.HistorySink` too, and the runner calls `PushHistory`
   with `store.SinkHistory` to read (`ghostfolio`, `wealthfolio`). Running it twice must change
   nothing: `actual` keeps one row a day and corrects it, `ghostfolio` and `wealthfolio` tag their
   activities with a key and a hash and only replaces what changed.
2. Tests against a fake of the tool's API with invented figures; `actual` also has a
   test that only runs when pointed at a throwaway instance.
3. A blank import in `cmd/stonksnitch/commands.go`, and the kind in the sinks' `kind`
   enum of `charts/stonksnitch/values.schema.json` (a test fails until both agree).
4. A page in `docs/src/content/docs/sinks/` and a row in the table there.

