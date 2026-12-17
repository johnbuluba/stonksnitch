---
title: Docker
description: Run stonksnitch as a container, with Docker Compose or plain Docker.
---

The image is `ghcr.io/johnbuluba/stonksnitch`, for `linux/amd64` and `linux/arm64`.

- It runs as a non-root user and needs **no writable disk**: everything is in the
  database.
- Its entrypoint is the `stonksnitch` binary, with no default command. Say what to
  run: `serve` for the service.

## With Docker Compose

The [quick start](/stonksnitch/start/quick-start/) has a complete `compose.yaml` with
its own PostgreSQL. That is the recommended way to run it on a single machine.

## With plain Docker

If you already have a PostgreSQL (16 or newer), one container is enough:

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

The database must exist and the user must be allowed to create tables in it. The
service creates and upgrades its tables itself at start.

## Which tag to use

| Tag | What it is |
|---|---|
| `X.Y.Z` | one exact release; use this when you want upgrades to be your decision |
| `X.Y` | the latest patch of a minor version |
| `latest` | the latest release |
| `edge`, `sha-<commit>` | the tip of the `main` branch, for testing |

See [Upgrading and releases](/stonksnitch/operations/upgrading/) for what may change
between versions and how to verify an image's signature.

## Running a command

Every [command](/stonksnitch/reference/commands/) is available in the container. With
Compose:

```sh
docker compose exec stonksnitch /ko-app/stonksnitch config check
docker compose exec stonksnitch /ko-app/stonksnitch sync --connection ibkr
```

## Backups

Everything stonksnitch knows is in its PostgreSQL database, so backing up that
database (for example with `pg_dump`) backs up everything. The stored broker answers
are the part worth keeping: all other tables can be made again from them.
