---
title: Wealthfolio
description: Copy each broker's history into Wealthfolio, every row as an activity, with the cash worked out from them.
---

[Wealthfolio](https://wealthfolio.app/) tracks holdings, cash, performance and income
from a portfolio's activities. This sink fills a Wealthfolio account per connection
with those activities, from the history stonksnitch has read, and keeps them up to
date. It talks to the **web edition** (the server, not the desktop app).

## What it writes

Every row is an activity of its own, as the broker reported it: nothing is added up.

| In stonksnitch | In Wealthfolio |
|---|---|
| Buys and sells of shares, ETFs, crypto, options and CFDs | `BUY` and `SELL`, at their own time and price, with the trade's fee |
| Dividends | `DIVIDEND` on the holding |
| Tax withheld | `TAX`; tax given back is a `CREDIT` (refund) |
| Fees (overnight fees, stamp duty, spreads) | `FEE`; money back is a `CREDIT` (refund) |
| Interest | `INTEREST` |
| Deposits and withdrawals | `DEPOSIT` and `WITHDRAWAL` |
| A currency exchange | money out of one currency (`TRANSFER_OUT`) and into the other (`TRANSFER_IN`) in the same account |
| Shares moved into or out of the account, or by a corporate action | `TRANSFER_IN` or `TRANSFER_OUT` of the shares, at the value they were moved at |
| Money moved by a transfer | `TRANSFER_IN` or `TRANSFER_OUT`, from or to outside the account |

Wealthfolio works out an account's cash from its activities, in each currency
separately. With every money movement sent, the cash in Wealthfolio is the cash at the
broker, as far as the broker's history goes back.

A fee charged in another currency than its trade is a fee of its own, in that
currency. A conversion fee on a deposit or withdrawal (eToro) is noted on it, not
taken again: the amount already is what reached or left the account.

### Instruments

Each share or ETF is looked up in Wealthfolio, which finds its listing and prices it
from the market. The look-up asks for the ISIN, then the broker's own symbol, whose
exchange suffix names the market (`RR.L` is in London), then the ticker, and takes the
first listing that fits. A listing fits when it is on the instrument's market and quoted
in its currency, as far as stonksnitch knows them: a European fund isn't taken for the
American one with the same ticker, and an American share isn't taken for its German
listing in euros, which is what the look-up by ISIN often finds.

Anything else is an instrument priced by hand: one the look-up doesn't find on the right
market, an option, and every CFD. Its symbol is one no market knows, the ticker with the
market added (`RR:GB`), so that Wealthfolio doesn't put it on a market listing after
all. A CFD is an instrument of its own, apart from the company's shares, named after the
ticker with `.CFD` added. Its units are its margin, one unit per unit of money put in,
whatever its leverage: contracts with different leverage on one instrument share one
holding, and a unit has to be worth the same in all of them. A unit opens at 1 and
closes at what came back over the margin. Instruments priced by hand get the broker's
value of one unit on the days stonksnitch saw them held, in the currency of that value
(for a CFD, its equity over its margin), and that value replaces any price already there
for the day. (eToro quotes a
London share in pence but values it in dollars; the dollars are what count.) On the
days they were bought or sold they also get the trade's value of one unit, and the first
price known stands for the day they arrived. Without that, shares handed out for nothing
(a spin-off) and sold before stonksnitch ever saw them held would have no price, and
Wealthfolio leaves days with an unpriced holding out of its charts.

Once an instrument is on a listing, it stays there: a later look-up that finds a
different listing does not move it. The exception is a listing that cannot be the
instrument, on another market or in another currency: each run checks, and writes the
instrument's activities again, on a listing that fits or priced by hand. An instrument
priced by hand because no listing fitted is looked up again on each run, and moves to
its listing once one fits. The asset it leaves behind stays in Wealthfolio, with no
activities; delete it there if it is in the way.

## Keeping it in sync

Each activity carries the sink's name for it as its source record, and in its comment
that name and a short hash of what it says, such as `stonksnitch:etoro:…#3f9a…`. On
each run the sink lists the account's activities, adds the ones that are missing and
removes its own ones that have changed or are gone. A changed activity is removed and
added again.

- **Activities you enter yourself are never touched**, in the same account or any other.
- **It stops instead of emptying the account.** A run that would remove more than half
  of the sink's activities (and more than 100) is refused, as that looks like lost
  history rather than changed history. To copy an account afresh, delete it in
  Wealthfolio; the next run makes it again.
- **Nothing is removed while stonksnitch rebuilds its figures**, as they are incomplete
  then.
- **A long first run carries on.** Activities go in batches of 1,000, and a run that
  stops part way is carried on by the next one. The first copy of an eToro history of
  about 28,000 rows took six minutes; a run with nothing to change, about ten seconds.
  Wealthfolio then recalculates the account in the background for a few minutes, and
  its figures settle once it is done.

## What you need

1. **Wealthfolio's password.** The web edition has one password (`WF_AUTH_PASSWORD_HASH`
   on its side); the sink signs in with it. Wealthfolio allows five sign-ins a minute.
2. **Configure the sink:**

   ```yaml
   sinks:
     - name: wealth
       kind: wealthfolio
       interval: 6h
       settings:
         url: http://wealthfolio:8088
       secrets:
         password: WEALTHFOLIO_PASSWORD
       accounts:
         - connection: etoro
           to: eToro
         - connection: ibkr
           to: Interactive Brokers
   ```

   and set `WEALTHFOLIO_PASSWORD` in the environment.

| Setting | Meaning |
|---|---|
| `url` | where Wealthfolio answers. **Required.** |

| Secret | Meaning |
|---|---|
| `password` | Wealthfolio's sign-in password. **Required.** |

`to` is the Wealthfolio account's name, or its id when two accounts share a name. An
account that doesn't exist yet is made, in your
[base currency](/stonksnitch/configuration/base-currency/), tracking transactions.

## Good to know

- **Holdings the history doesn't explain.** Wealthfolio works out holdings from
  activities alone, so a gap in what the broker reports shows as a holding that isn't
  there, or as cash that differs from the broker's: shares bought before the history
  the broker gives, or a split the broker's trades don't reflect. stonksnitch's own
  figures are right, as they come from what the broker holds. Add the missing activity
  in Wealthfolio by hand; **the sink never touches activities it didn't write**, so a
  hand-made correction stays.
- **CFDs are holdings of their margin.** A CFD's opening is a `BUY` of the margin put
  up and its closing a `SELL` of what came back, for a short one as for a long one, so
  the cash and the results are right. While one is open it shows as a holding worth
  what the broker says it is worth that day, the margin with its gain or loss so far,
  not the size of the position. One that lost more than its margin closes
  at nothing, with the rest as a `FEE`.
- **Some rows are left out**: a trade without an instrument or a quantity, an exchange
  whose other currency stonksnitch can't tell, and rows the broker sent that stonksnitch
  doesn't understand.
- **It is slower than the value sinks.** A run reads the whole history and lists the
  account's activities, so an interval of a few hours suits it better than `5m`.
