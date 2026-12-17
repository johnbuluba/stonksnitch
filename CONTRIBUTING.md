# Contributing

Issues and pull requests are welcome, most of all support for **another
broker** and corrections to how an existing one is read. A broker is one
self-contained package; [AGENTS.md](AGENTS.md) lists the steps, and
`internal/source/trading212` is the smallest complete example.

## Never share real account data

Broker answers contain account numbers, names and holdings. Do not paste
them into an issue, a pull request or a test. Fixtures in this repository
are invented, in the broker's real shape (`ACME`, `U0000000`,
`US0000000001`). When a mapping is wrong, describe the field and what it
meant, or change the values before you share the answer.

## Working on it

```sh
docker run -d --rm --name stonk-pg -e POSTGRES_PASSWORD=test -p 127.0.0.1:55432:5432 postgres:17
export STONKSNITCH_TEST_DATABASE_URL=postgres://postgres:test@127.0.0.1:55432/postgres
gofmt -l . && go vet ./... && go test -race ./...
```

`task check` does the same and more, if you have [Task](https://taskfile.dev).

Without the variable the database tests are skipped; CI runs them, with
`golangci-lint` and `govulncheck`. Tests never call a broker.

- Write the test first, and watch it fail.
- Logging goes through `log/slog` only; a secret must never reach a log.
- A change to how answers are mapped needs a higher `Version` in
  `internal/normalise`, or stored answers keep their old reading.
- The API is changed in `api/openapi.yaml` first; `go generate ./...`
  (or `task generate`) then updates `api/api.gen.go`, which is committed.
  A new route also needs its line in the `routes` table of
  `internal/server/api.go`, which says who may call it.
- Database changes are new migration files in
  `internal/store/migrations`, never edits to old ones.

[Architecture](docs/src/content/docs/reference/architecture.md) explains the
parts and has a section on adding a broker. A broker module may only read: every request
goes through the client that refuses anything not on its list.

## Building the image

The image is built with [ko](https://ko.build), not a Dockerfile
([`.ko.yaml`](.ko.yaml)): `VERSION=dev ko build --local ./cmd/stonksnitch`
makes one in your local Docker (`task image`).

## Documentation

The user documentation is the site under `docs/` (Starlight, published to
<https://johnbuluba.github.io/stonksnitch/>); pages are Markdown in
`docs/src/content/docs/`. A change in behaviour, a setting or a broker's
setup changes its page in the same pull request. `task docs` serves the site
locally, `task docs:build` builds it and fails on a broken link. The API
reference is generated from `api/openapi.yaml`.

## Pull requests

Pull requests are squash-merged and the title becomes the commit, so it
must be a [Conventional Commit](https://www.conventionalcommits.org):
`fix: …` for a patch release, `feat: …` for a minor one, `docs:`, `ci:`,
`chore:`, `test:` or `refactor:` for none. Say in the description what you
checked and what you could not.

By contributing you agree that your work is published under the
[MIT licence](LICENSE).
