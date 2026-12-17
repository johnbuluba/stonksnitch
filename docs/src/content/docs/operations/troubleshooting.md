---
title: When a sync fails
description: What each failure state means and what to do about it.
---

Every failed sync is given a **class** where the failure is detected. The class shows
on the status page, in the API, in the logs and in the metrics, and tells you whether
you need to do anything.

## The failure classes

| Page says | Class | Meaning | What to do |
|---|---|---|---|
| key problem | `auth` | the broker refuses the key: expired, revoked or restricted to another IP address | create a new key at the broker and replace the environment variable |
| settings problem | `config` | a setting is wrong, for example an unknown query id | fix the configuration |
| broker unavailable | `unavailable` | a network error, or the broker is down | nothing; it is retried |
| broker unavailable | `rate_limited` | still throttled after waiting | nothing; it is retried |
| unexpected answer | `bad_response` | the broker answered something its API does not document | check the log; the broker's module may need an update, so please [report it](https://github.com/johnbuluba/stonksnitch/issues) |
| failed | `internal` | a fault in stonksnitch or its database | check the log |

## When it is tried again

- A failed sync is tried again **after 30 minutes**.
- **Key and settings problems wait a whole interval** instead. Retrying cannot fix
  them, and Interactive Brokers blocks a token after repeated failures.
- **After you replaced a key or corrected a setting, restart the service**: a failed
  connection whose key or settings changed is tried again at once.
- If the cause was outside stonksnitch (an IP restriction lifted at the broker, for
  example), nothing changed that it could notice. Do not wait:
  [start a sync](/stonksnitch/using/api/#start-a-sync-now) through the API, or run
  `stonksnitch sync --connection NAME`.

## Common situations

### A connection says "not configured"

A key is missing. The status page and `stonksnitch config check` name the environment
variable. Check that:

- the variable is set **in the container** (in `.env` or the Kubernetes Secret), not
  only in your shell;
- its name is exactly the one under `secrets:` in the config;
- its value is not still `REPLACE_ME`;
- you restarted the service after changing it.

### The service does not start

The log's last lines say why. The usual causes:

- **`database.url: required`**: set `STONKSNITCH_DATABASE__URL`.
- **The database is not reachable**: the service waits `database.connect_wait` (one
  minute) for it, then gives up.
- **An unknown key in the config file**: a typo; the message names the key.

### The API answers 401

- No tokens are configured: without them the API refuses every request.
- The token is still `REPLACE_ME`, which counts as not configured.
- The route needs the **admin** token (starting a sync, uploading a statement, reading
  raw answers) and you sent the read token.

### The difference to the broker's total is large

A few hundredths of a percent is normal. A larger difference usually means a position
could not be valued (a currency without an ECB rate) or a kind of row is not
understood yet. Look for `unknown_rows` and `normalise_errors` in the
[metrics](/stonksnitch/operations/monitoring/#metrics) and at the log.

### A holding appears twice, or two were merged

The matching across brokers got it wrong. Pin the ISIN under
[`instruments`](/stonksnitch/configuration/instruments/#correcting-a-match).

### eToro shows no dividends or deposits

eToro's API does not have them. Upload the
[account statement](/stonksnitch/brokers/etoro/#the-account-statement).

### An account suddenly shows as empty, or does not

An account that reports nothing at all keeps its last snapshot for two days before the
emptiness is believed, because an empty answer is also what a broker sends when its
systems are down. If you really emptied the account, the figures follow after two days.

## Looking deeper

- Set `log.level: debug` to see every request to a broker (method, path, status,
  size, duration). See [Logging](/stonksnitch/operations/logging/).
- With the admin token, `GET /api/v1/raw` lists the stored broker answers and
  `GET /api/v1/raw/{id}` returns one exactly as the broker sent it.
- `stonksnitch sync --connection NAME` runs one sync in the foreground and prints what
  happens.
