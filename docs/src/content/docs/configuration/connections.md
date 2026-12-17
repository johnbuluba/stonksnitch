---
title: Connections
description: How to describe your broker logins in the config.
---

A **connection** is one login at one broker. You can have several connections of the
same broker, for example two Interactive Brokers accounts with their own keys.

```yaml
connections:
  - name: ibkr-main          # your name for it
    kind: ibkr               # which broker
    interval: 6h             # how often to sync
    settings:                # that broker's settings
      query_id: "123456"
      key_expires_on: "2027-12-01"
    secrets:                 # that broker's keys
      token: IBKR_FLEX_TOKEN
```

## The fields

| Field | Meaning |
|---|---|
| `name` | Your own name for the connection. It appears on the status page, in the API, in the logs and in the metrics. Lower-case letters, digits and dashes, at most 63 characters. |
| `kind` | The broker: `ibkr`, `freedom24`, `etoro` or `trading212`. |
| `interval` | How often to sync. The default is `6h`, the minimum `15m`. Brokers update their figures a few times a day at most, so a short interval gains little. |
| `settings` | Settings that are not secret. Which ones exist depends on the broker. |
| `secrets` | The keys the broker needs. On the left is the key's name, which is fixed per broker; on the right the **name of the environment variable** that holds the key, which you choose. |

:::caution
Choose the name once. Everything stored is filed under it, so a renamed connection
starts again as a new, empty one: its history is read again from the broker as far
back as the broker gives it, and files you uploaded (eToro's statement) have to be
uploaded again. What is stored under the old name is kept but no longer shown.
:::

## What each broker needs

| Broker | `kind` | `settings` | `secrets` |
|---|---|---|---|
| [Interactive Brokers](/stonksnitch/brokers/interactive-brokers/) | `ibkr` | `query_id` (required), `opened_on` (optional) | `token` |
| [Freedom24](/stonksnitch/brokers/freedom24/) | `freedom24` | none | `public_key`, `private_key` |
| [eToro](/stonksnitch/brokers/etoro/) | `etoro` | none | `api_key`, `user_key` |
| [Trading 212](/stonksnitch/brokers/trading212/) | `trading212` | `base_url` (optional) | `api_key`, `api_secret` |

Write setting values in quotes (`"123456"`, `"2027-12-01"`), so that YAML reads them
as text.

## Key expiry warnings

Brokers do not say when a key will expire. For any broker you can note the date
yourself:

```yaml
    settings:
      key_expires_on: "2027-12-01"
```

stonksnitch then warns 14 days ahead: on the status page, in the health answer of the
API and through a metric that an alert is built on.

## Not configured

A connection whose environment variable is unset, empty or still `REPLACE_ME` shows as
**not configured**. It is skipped and the other connections keep running. The status
page and `stonksnitch config check` say which variable is missing.

## Adding and removing

- **Add** a connection to the file and restart the service. Its first sync starts
  right away.
- **Remove** a connection from the file and, after a restart, it is no longer synced
  and **no longer in any figure**: not in the overview, the totals, the history or the
  transactions. Nothing is deleted: what was stored stays in the database and is
  shown again if you add the connection back under the same name.
