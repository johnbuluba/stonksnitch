---
title: Actual Budget
description: Keep an off-budget account per broker in Actual Budget at the broker's current value.
---

[Actual Budget](https://actualbudget.org/) has no account type that follows a broker,
so investments are usually off-budget accounts updated by hand. This sink keeps them
up to date: each run makes the account's balance equal to the connection's value, in
your base currency.

## What it writes

For each connection and each day it has a value for, the sink keeps **one
transaction**, paid to `stonksnitch`, that brings the balance to the value. The first
run of a day adds it, later runs the same day correct its amount, so running every
hour adds nothing. The next day gets a transaction of its own, so the account's
history shows how the value moved.

Anything else in the account stays as it is. If you add or edit a transaction there
yourself, the next run takes it into account and the day's correction absorbs the
difference.

The sink only writes to **open off-budget accounts**. An on-budget account would count
the changes as spending, so it is refused, and the run reports it. It never creates,
renames or closes accounts.

:::caution[One currency]
Actual has no currencies. The values are in your
[base currency](/stonksnitch/configuration/base-currency/), so it should be the
currency of your budget.
:::

## What you need

Actual itself can only be reached through its Node.js library, so the sink talks to
[actual-http-api](https://github.com/jhonderson/actual-http-api), a small service that
puts an HTTP API in front of that library. Run it next to your Actual server, with
the version that matches your server's (`26.12.x` for Actual `26.12`).

1. **Make the off-budget accounts** in Actual, one per connection, for example
   `eToro` and `Interactive Brokers`. An existing account works too: its next
   transaction brings it to the broker's value.
2. **Run actual-http-api.** It needs your Actual server's address, a way to sign in
   (the server password, or an Actual API key that can write to the budget) and an
   `API_KEY` of your choosing that stonksnitch will send. stonksnitch only needs to
   reach it; nothing else should.
3. **Find the budget's sync id**: in Actual, *Settings → Show advanced settings →
   Sync ID*.
4. **Configure the sink:**

   ```yaml
   sinks:
     - name: budget
       kind: actual
       settings:
         url: http://actual-http-api:5007
         budget_sync_id: "1c7a…"
       secrets:
         api_key: ACTUAL_HTTP_API_KEY        # the API_KEY you gave actual-http-api
         # encryption_password: ACTUAL_E2E_PASSWORD   # only for an end-to-end encrypted budget
       accounts:
         - connection: etoro
           to: eToro
         - connection: ibkr
           to: Interactive Brokers
   ```

   and set `ACTUAL_HTTP_API_KEY` in the environment.

| Setting | Meaning |
|---|---|
| `url` | where actual-http-api answers. **Required.** |
| `budget_sync_id` | the budget's sync id. **Required.** |

| Secret | Meaning |
|---|---|
| `api_key` | the `API_KEY` of actual-http-api. **Required.** |
| `encryption_password` | the budget's end-to-end encryption password, if it has one |

`to` is the account's name as Actual shows it, or its id when two accounts share a
name.

## Good to know

- **The value is the whole connection.** A connection with several accounts at the
  broker (eToro's trading account and eToro Money, for example) goes to one Actual
  account as their sum. If any of them has no price on its latest day, the connection
  is left out of that run rather than sent too low.
- **The day is the broker's.** Interactive Brokers' figures are a day behind, so its
  transaction is dated the day before.
- **Deleting the sink's transactions is safe.** The next run writes the day again.
