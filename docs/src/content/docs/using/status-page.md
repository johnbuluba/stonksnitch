---
title: Status page
description: The built-in page that shows sync state and, after login, your figures.
---

The service has one built-in page, at its root address (`http://localhost:8080/` in
the quick start).

## Without logging in

Anyone who can reach the page sees the **state of each connection**:

| State | Meaning |
|---|---|
| ok | the last sync succeeded |
| running | a sync is in progress |
| waiting for the first sync | the connection is new and has not been synced yet |
| not configured | a key is missing; the page says which environment variable |
| key problem, settings problem, broker unavailable, unexpected answer, failed | the last sync failed; see [When a sync fails](/stonksnitch/operations/troubleshooting/) |

together with the time of the last successful and the next sync, the number of stored
broker answers and the key's expiry date, if you set one. No account data is shown.

Below them come the [sinks](/stonksnitch/sinks/), when you configured any: each one's
state (ok, failed, not configured, or waiting for the first run) and its last
successful run. Why a run failed is shown after logging in, as the tool's message may
name an account. A sink's runs are kept in memory, so after a restart every sink is
waiting for its first run, which comes within a minute.

## After logging in

Log in on the page with the **read token** (`api.read_token`). The browser keeps a
value derived from the token, not the token itself. You then also see:

- **Accounts**: positions, cash and total per account in the base currency, next to
  the broker's own total and the difference between the two.
- **Cash by currency**: each currency's amount in that currency and in the base
  currency, and where it is held.
- **Moved most in a day**: the holdings that gained and lost most.
- **Largest holdings**, merged across brokers, with each one's share.
- **Where it is**: allocation by kind of asset.
- The text of a broker's error message, when a sync failed. It is shown only after
  login because it can name the account.

The terms are explained under [How to read the figures](/stonksnitch/start/figures/).

## Notices on the page

- **"The figures are being rebuilt"** appears while the normalised data is made again
  from the stored answers, after an upgrade or a change to
  [`instruments`](/stonksnitch/configuration/instruments/). Figures are incomplete
  until it is done.
- **"… holdings are in a currency without an ECB rate"** counts holdings that have no
  value in the base currency and are therefore not in the totals.
