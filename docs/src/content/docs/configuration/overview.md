---
title: How configuration works
description: The config file, environment variables, and where secrets go.
---

stonksnitch is configured by **one YAML file** for everything that is not secret, and
**environment variables** for everything that is.

## The three layers

Settings come from three places. A later one wins over an earlier one:

1. **Built-in defaults.**
2. **The YAML file** named by the `--config` flag or the `STONKSNITCH_CONFIG`
   environment variable.
3. **Environment variables** that start with `STONKSNITCH_`.

### Environment variable names

Take the setting's name, write it in capitals, put `STONKSNITCH_` in front, and use a
**double underscore** between levels:

| Setting | Environment variable |
|---|---|
| `database.url` | `STONKSNITCH_DATABASE__URL` |
| `api.read_token` | `STONKSNITCH_API__READ_TOKEN` |
| `log.level` | `STONKSNITCH_LOG__LEVEL` |
| `base_currency` | `STONKSNITCH_BASE_CURRENCY` |

## Where secrets go

Three settings are secret and belong in the environment, not in the file:

- `database.url` (it contains the database password),
- `api.read_token`,
- `api.admin_token`.

**Broker keys are never written into the config at all.** A connection names the
*environment variable* that holds each key:

```yaml
connections:
  - name: ibkr
    kind: ibkr
    secrets:
      token: IBKR_FLEX_TOKEN   # the NAME of a variable, not the token itself
```

and the token itself is given to the process as `IBKR_FLEX_TOKEN=...`. You choose the
variable names. This keeps the file safe to commit to a repository.

## A complete example

```yaml
listen: ":8080"
base_currency: EUR
log:
  level: info      # debug, info, warn, error
  format: json     # json, text

connections:
  - name: ibkr-main
    kind: ibkr
    interval: 6h
    settings:
      query_id: "123456"
      # opened_on: "2021-03-01"      # read the whole history from that day
      # key_expires_on: "2027-12-01" # warns 14 days before the token expires
    secrets:
      token: IBKR_FLEX_TOKEN

  - name: freedom24
    kind: freedom24
    secrets:
      public_key: FREEDOM24_PUBLIC_KEY
      private_key: FREEDOM24_PRIVATE_KEY

  - name: etoro
    kind: etoro
    secrets:
      api_key: ETORO_API_KEY
      user_key: ETORO_USER_KEY
```

with this environment:

```sh
STONKSNITCH_CONFIG=/config/config.yaml
STONKSNITCH_DATABASE__URL=postgres://user:password@host:5432/stonksnitch
STONKSNITCH_API__READ_TOKEN=...
STONKSNITCH_API__ADMIN_TOKEN=...
IBKR_FLEX_TOKEN=...
FREEDOM24_PUBLIC_KEY=...
FREEDOM24_PRIVATE_KEY=...
ETORO_API_KEY=...
ETORO_USER_KEY=...
```

## Mistakes are caught at start

- **An unknown key in the file is an error.** A typo such as `base_curency` stops the
  service with a message naming it, instead of being silently ignored.
- **An invalid value is an error**, with all problems listed at once.
- **A missing broker key is not an error.** That connection shows as "not configured"
  and the others keep running, so you can add brokers one at a time.
- **`REPLACE_ME` counts as not set**, for broker keys and for the API tokens, so a
  template that was never filled in cannot become a guessable token.
- An environment variable with the prefix that names no setting is ignored, because
  Kubernetes injects some of its own next to a Service called `stonksnitch`. If it
  contains a double underscore it is probably a typo, and a warning says so at start.

## See what is in effect

```sh
stonksnitch config check
```

prints the merged configuration with every secret masked, followed by one line
for each connection and each sink: `ok`, or why it cannot be used. These are the
same checks `serve` runs at start, so a line that says `ok` here is not refused
there. Use it whenever something does not behave as you configured it.

```text
connection ibkr (ibkr): ok
sink folio (ghostfolio): cannot be used: secret access_token: required
```

## Next

- [All settings](/stonksnitch/configuration/settings/)
- [Connections](/stonksnitch/configuration/connections/)
