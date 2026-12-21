---
title: Ghostfolio
description: Copy each broker's trades, dividends and fees into Ghostfolio, with the cash as the account's balance.
---

[Ghostfolio](https://ghostfol.io/) works out performance, dividends and allocation
from a portfolio's activities. This sink fills a Ghostfolio account per connection
with those activities, from the history stonksnitch has read, and keeps them up to
date. You no longer import CSV files by hand.

## What it writes

| In stonksnitch | In Ghostfolio |
|---|---|
| Buys and sells of shares, ETFs and crypto | `BUY` and `SELL`, with the trade's fee |
| Dividends | `DIVIDEND`, one per holding and pay date, with the tax withheld as its fee |
| Fees (overnight fees, stamp duty, spreads) | `FEE`, one per month |
| Money back (refunded fees, tax given back) and interest | `INTEREST`, one per month, as Ghostfolio has no negative fee |
| Shares a corporate action moves, when the broker gives their number (Trading 212's and Interactive Brokers' splits and share handouts) | `SELL` of the old shares and `BUY` of the new, at the broker's price, which carries their cost across; shares handed out arrive at no cost |
| A closed CFD | its result on the day it closed: `INTEREST` for a profit, `FEE` for a loss |
| An option no longer held | its result on its last trade: `INTEREST` for a profit, `FEE` for a loss |
| Shares moved into or out of the account by a transfer (Interactive Brokers) | `BUY` or `SELL` at the value they were moved at |
| Deposits, withdrawals, money transfers, exchanges | nothing: they are part of the account's **cash balance** |

Every run also sets the account's cash balance for the day: the cash at the broker
plus what open CFDs are worth. The account's total in Ghostfolio is then the
connection's value in stonksnitch.

Prices are in the currency the broker charged, and Ghostfolio converts them. A trade
in dollars on a London listing is sent in dollars, which Ghostfolio turns into pence.

### Instruments

Each instrument is looked up in Ghostfolio by its ISIN, which finds its Yahoo listing.
Of several listings, the one in the instrument's own currency wins, then the home
listing over a foreign exchange. An instrument without an ISIN, or one that Ghostfolio
doesn't know, becomes a manual instrument of the sink's making, named after its trades
or its ticker. It is priced as the broker valued it on the days stonksnitch saw it held.

Ghostfolio's search asks Yahoo, which now and then answers with nothing. An instrument
then keeps the listing its activities already have, instead of switching to a manual
one until the next run.

The connection's fees and interest go on a manual instrument called
`<connection>: fees and interest`, and the results of its CFDs and options on
`<connection>: results of CFDs and options`.

### CFDs and options are results, not holdings

A CFD can be leveraged or short, and the broker reports the margin put up, not the
size of the position. Ghostfolio has no activity for either. Sent as trades, CFDs
would show holdings several times their real worth, and shorts as negative
quantities. So a closed CFD becomes one activity for what it gained or lost, and an
open one counts as cash. Your totals and income stay right, but CFDs don't appear
as holdings or in the allocation charts.

Options that stonksnitch can't tie to an instrument are treated the same way. Once an
option is no longer held, sold or expired, its trades become one result.

### Trades one by one, bookkeeping added up

Every trade is an activity of its own, at its own time and price. The bookkeeping rows
are added up, as Ghostfolio can't show them any finer:

- **Dividends** per holding and pay date. eToro pays a dividend per position, and
  Ghostfolio keeps one holding per instrument, so ten rows of 0.30 say what one of 3.00
  says.
- **Fees, money back and interest** per month, dated at the month's last row. eToro
  charges an overnight fee per CFD per night, a few cents each.

This keeps an eToro account to about half the activities, and Ghostfolio works out the
whole portfolio from its activities, so it is that much faster. Every row stays in
stonksnitch. To send each row as it is, set `combine: "false"`; switching either way
replaces the sink's activities on the next run (see the note on removals below).

Activities made by copying another trader on eToro carry the tag **Copy trading**, so
you can filter them, and are added up apart from your own.

## Keeping it in sync

Each activity's comment holds the sink's name for it and a short hash of what it says,
such as `stonksnitch:etoro:…#3f9a…`. On each run the sink lists the account's
activities, adds the ones that are missing and removes its own ones that have changed
or are gone. A changed activity is removed and added again.

- **Activities you enter yourself are never touched**, in the same account or any other.
- **It stops instead of emptying the account.** A run that would remove more than half
  of the sink's activities (and more than 100) is refused, as that looks like lost
  history rather than changed history. To copy an account afresh, delete it in
  Ghostfolio; the next run makes it again.
- **Nothing is removed while stonksnitch rebuilds its figures**, as they are incomplete
  then.
- **A long first run carries on.** The first copy of a long history can take many
  minutes. Activities go in batches of 500, and a run that stops part way is carried
  on by the next one.

## What you need

1. **Ghostfolio's access token.** It's the security token Ghostfolio showed when the
   user was made, the one you sign in with. The sink signs in with it too. The user needs to be allowed to create activities, as every
   user is on a self-hosted instance.
2. **Enough memory for Ghostfolio.** Node.js gives Ghostfolio about 1 GiB of heap by
   default, which about 2,000 activities exceed while it works out a portfolio. Raise
   it with `NODE_OPTIONS=--max-old-space-size=<MiB>` and a memory limit about 1 GiB
   above that. Measured on one instance (Ghostfolio 3.106): about 8,000 activities ran
   a 3 GiB heap out of memory, and about 21,600 a 10 GiB one, both while Ghostfolio
   recalculated in the background after the import. At that size a recalculation
   takes one to two minutes and some of Ghostfolio's pages answer with errors, so a
   history of tens of thousands of activities is more than Ghostfolio handles well.
3. **Configure the sink:**

   ```yaml
   sinks:
     - name: folio
       kind: ghostfolio
       interval: 6h
       settings:
         url: http://ghostfolio:3333
       secrets:
         access_token: GHOSTFOLIO_ACCESS_TOKEN
       accounts:
         - connection: etoro
           to: eToro
         - connection: ibkr
           to: Interactive Brokers
   ```

   and set `GHOSTFOLIO_ACCESS_TOKEN` in the environment.

| Setting | Meaning |
|---|---|
| `url` | where Ghostfolio answers. **Required.** |
| `combine` | `"true"` (the default) adds up dividends per holding and pay date, and fees and interest per month; `"false"` sends every row as it is. Trades are always sent one by one. |

| Secret | Meaning |
|---|---|
| `access_token` | the Ghostfolio user's access (security) token. **Required.** |

`to` is the Ghostfolio account's name, or its id when two accounts share a name. An
account that doesn't exist yet is made, in your
[base currency](/stonksnitch/configuration/base-currency/).

## Good to know

- **Holdings the history doesn't explain.** Ghostfolio works out holdings from
  activities alone, so a gap in what the broker reports shows as a holding that isn't
  there: shares bought before the history the broker gives, a split the broker's trades
  don't reflect (Ghostfolio has no split activity, and a split is only sent when the
  broker gives the number of shares), or shares that arrived by a corporate action
  the broker doesn't report. stonksnitch's own figures are right, as they come from what the
  broker holds. In Ghostfolio, add the missing activity by hand, such as the purchase,
  or a sale at price 0 for the shares a reverse split took away. **The sink never
  touches activities it didn't write**, so a hand-made correction stays.
- **Splits and prices.** Yahoo's past prices are adjusted for splits, so a holding
  bought and sold entirely before a split is valued against the adjusted prices, and
  the history chart dips over that stretch.
- **Some rows are left out.** A trade without an instrument or without a quantity
  can't be expressed in Ghostfolio. A fee charged in another currency than its trade
  goes in as a fee of its own, as Ghostfolio takes a trade's fee in the trade's
  currency only.
- **It is slower than the other sinks.** A run reads the whole history and lists the
  account's activities, so an interval of a few hours suits it better than `5m`.
