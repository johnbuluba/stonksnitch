---
title: Base currency
description: Choose the currency your totals are shown in.
---

Your brokers report in several currencies. To add things up, stonksnitch converts to
one **base currency**:

```yaml
base_currency: EUR
```

`EUR` is the default. Any currency the European Central Bank publishes a reference
rate for works, written as its three-letter code: `USD`, `GBP`, `CHF`, `SEK`, `PLN`
and so on.

## What it affects

Every figure whose name ends in `_base`: account totals, the value of positions and
holdings, allocation, movers and changes, on the status page, in the API, in CSV files
and in the database view used for Grafana.

Figures without `_base` stay in the currency the broker reported. Cash in particular
is always also shown in its own currency.

## How the conversion works

- Rates are the **European Central Bank's daily reference rates**, which stonksnitch
  downloads itself.
- A value is converted with the rate **of its own day**. When there is none for that
  day (a weekend, a holiday), the latest earlier rate is used, up to ten days back.
- A base other than the euro is reached by crossing over the euro.
- A holding in a currency the ECB does not publish has **no base value**. It is
  counted as "unpriced" and never as zero, so a total is never silently too low.

## Changing it later

Nothing is stored in the base currency: the conversion happens when you look. So you
can change `base_currency` at any time. After a restart **every figure changes,
history included**.

If you chart or export the data, remember that old exports are then in the old
currency.

## Finding out which currency an answer is in

- Every data answer of the API carries the header `X-Stonksnitch-Base-Currency`.
- The overview has a `base_currency` column, also in CSV.
- The status page names the currency in its headings.

If the configured currency has no ECB rate (a typo such as `EUX` that still looks like
a code), the health answer reports a problem of class `base_currency`: amounts in
other currencies then have no value in the base currency.
