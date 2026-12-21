---
title: Commands
description: The commands of the stonksnitch binary.
---

The image's entrypoint is the `stonksnitch` binary. In a container it is at
`/ko-app/stonksnitch`.

| Command | What it does |
|---|---|
| `stonksnitch serve` | the service: scheduled syncs, API, status page, metrics |
| `stonksnitch sync [--connection NAME]` | sync once and exit: every usable connection, or one |
| `stonksnitch normalise [--rebuild]` | read stored answers not yet turned into records; with `--rebuild`, empty the derived data and read all of them again |
| `stonksnitch config check` | print the effective configuration with secrets masked, and whether each connection and sink can be used |
| `stonksnitch migrate up` | apply pending database migrations |
| `stonksnitch migrate down` | roll back the last applied group of migrations (for development) |
| `stonksnitch migrate status` | list applied and pending migrations |
| `stonksnitch version` | print the version |

Every command takes `--config FILE`; without it, the file named by the environment
variable `STONKSNITCH_CONFIG` is used.

## Notes

- **`sync` is safe beside a running service.** A connection is only ever synced by one
  process at a time.
- **`serve` and `sync` apply migrations themselves.** You need `migrate` only to
  look.
- **`normalise --rebuild` loses nothing.** It makes the positions, cash, totals and
  transactions again from the stored broker answers, which are never touched. Use it
  if the derived data ever looks wrong.

## Examples

```sh
# Docker Compose
docker compose exec stonksnitch /ko-app/stonksnitch config check

# Kubernetes
kubectl exec deploy/stonksnitch -- /ko-app/stonksnitch sync --connection ibkr
```
