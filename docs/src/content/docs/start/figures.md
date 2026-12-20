---
title: How to read the figures
description: What each number means, where it comes from and what is left out on purpose.
---

Everything stonksnitch shows comes from the brokers' own answers. This page explains
the terms you meet on the status page, in the API and in the CSV files.

## Base currency

Figures whose name ends in `_base` are in your **base currency**: `EUR` unless you set
[`base_currency`](/stonksnitch/configuration/base-currency/). Everything else is in the
currency the broker reported.

## Positions: equity and exposure

A position is valued by the broker itself, so nothing depends on a price feed. A
leveraged position (a CFD, for example) has two figures:

| Figure | Meaning |
|---|---|
| **equity** | what the position adds to your account: the money put in plus the result so far |
| **exposure** | the position's size in the market |

For an ordinary share the two are the same. **Totals always add up equity, never
exposure.**

**Copies** (eToro): every copied position is listed and marked with the trader it is
copied from, together with the money the copy holds uninvested.

## Cash

Cash is kept in the currency it is held in, per account, and can be added up per
currency over all brokers. It is never shown only as a figure in the base currency.

## Account totals and their history

Each account has a total per day in the base currency. Where the broker publishes its
own daily figure, that figure is used (Interactive Brokers and eToro go back a year);
otherwise the total is the sum of the positions and cash that were read.

## The check ("difference")

For each account, positions plus cash are compared with the broker's own total. The
difference is shown on the page, exported, and available as a metric. It is normally a
few hundredths of a percent. A larger difference means something was read wrongly or
is missing, and an [alert](/stonksnitch/operations/monitoring/) exists for it.

## Holdings and allocation

A **holding** is everything you own of one instrument, merged across brokers: the same
share held at two brokers is one holding, whatever each broker calls it. How that
matching works, and how to correct it, is under
[Instruments](/stonksnitch/configuration/instruments/). A contract (CFD) on a share is
shown as its own row next to the share.

**Allocation** splits everything held, cash included, one way at a time: by kind of
asset, by broker or by currency.

## Movers and changes

- **Movers**: how each holding moved over 1, 7 or 30 days, from the brokers' own
  prices. Only positions held in the same quantity on both days are compared.
- **Changes**: each account's latest value against one, seven and thirty days earlier.
  A change is left empty when no figure is close enough to that day.

## Returns since the first deposit

`/api/v1/returns` and the status page show, per account and for all accounts together,
what was earned since the first deposit:

| Figure | Meaning |
| --- | --- |
| `invested_base` | Money paid in: deposits and incoming transfers, each at its own day's rate. |
| `withdrawn_base` | Money taken out: withdrawals and outgoing transfers. |
| `value_base` | What the account is worth on its latest day. |
| `gain_base` | The value plus what was taken out, less what was paid in. |
| `annual_return` | The money-weighted return a year (what spreadsheets call XIRR): the one yearly rate at which every payment in, payment out and the value come out even. |

Dividends, interest, fees and taxes are not money paid in or taken out: they are part
of the gain. Currency moves count too, since each payment is converted on its own day
and the value on the latest one.

The return is on the money that reached the broker account and left it. A fee charged
outside the amount, such as an eToro currency conversion fee, is on neither side: a
deposit counts what arrived after the fee, a withdrawal what left before it. Measured
from your bank account, the gain would be lower by those fees.

Transfers between a broker's own accounts count as money in or out of each. eToro
counts moves to and from eToro Money this way, so money that went back and forth adds
to both what was paid in and what was taken out; the gain is the same.

An account only has these figures when its stored history **starts with money paid
in**. If the first thing stonksnitch has is a trade, the deposits before it were never
read and everything the account holds would look like gain, so the account shows its
value and a note instead. For Interactive Brokers, set
[`opened_on`](/stonksnitch/brokers/interactive-brokers/) to read the whole history.
The total covers only the accounts with figures and names the ones it leaves out.

Where deposits come from a file, as eToro's come from its account statement, they are
known only up to the end of the latest file. When the value is newer than that, the
account's figures carry a note: money paid in since then counts as gain until a newer
statement is imported. The total names those accounts too.

A yearly rate from a few months says little, so `annual_return` is empty until a year
has passed since the first deposit.

## Transactions

Trades, currency conversions, deposits, withdrawals, dividends, withholding tax and
fees. A fee is always a positive cost.

:::caution[Do not add transactions up across brokers]
Each broker's own notion of an amount is kept. For Interactive Brokers, Freedom24 and
Trading 212 the amount of a trade is the price paid or received **without** the
commission or fees (which are in `fee`). For eToro the amount of a closing trade is what
came back, the result included. An eToro deposit, withdrawal or transfer carries its
currency conversion fee in `fee`, **outside** the amount, and an eToro dividend is
before tax, with the tax withheld as its own `WHT` row.
:::

A row whose type is not known is kept as `OTHER` with the broker's own label, and
counted in a metric, so nothing disappears silently.

## Things that are deliberately so

- **"Unpriced" is not zero.** A holding in a currency the European Central Bank
  publishes no rate for has no base value. It is counted as unpriced, never as zero.
- **An empty answer is not believed at once.** An account that suddenly reports
  nothing at all keeps its last snapshot for two days: an empty answer is also what a
  broker sends when its systems are down.
- **Interactive Brokers is a day behind.** Its statements are complete up to the
  previous day's close.
- **Two kinds of Freedom24 cash rows are left out**: the commission of a trade (it is
  already that trade's fee) and holds with their releases (no money moves).
- **eToro needs its account statement** for dividends, deposits, withdrawals and
  overnight fees. See [eToro](/stonksnitch/brokers/etoro/).
