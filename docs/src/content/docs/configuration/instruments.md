---
title: Instruments
description: How the same share at two brokers becomes one holding, and how to correct a wrong match.
---

Every broker names things its own way: `ACME`, `ACME.US`, a contract number.
stonksnitch works out which of them are the same instrument, so that a share you hold
at two brokers is **one holding**.

Most of the time this just works and you need nothing on this page. Read on when a
holding is split in two, or two different things were merged.

## How instruments are matched

Each broker's answers are translated into one description: the ISIN when the broker
gives one, the plain ticker, the country of the listing, and the kind of instrument.
Then:

1. **The same ISIN is the same instrument**, under whatever ticker.
2. **Without an ISIN, the same ticker in the same country is the same instrument**
   (`ACME` on eToro and `ACME.US` on Freedom24), unless the two carry different ISINs.
3. **When one side names no country** (Freedom24's `.EU`), the ticker alone decides,
   but only if exactly one instrument fits, and only between shares and funds.

The third rule is a **guess**. A holding matched that way says `matched_by: ticker` in
the API, and the status page marks it.

A CFD is held on the same instrument as the share and shown as its own row
(`form: contract`).

:::tip[eToro]
eToro's API gives no ISINs. Uploading the
[account statement](/stonksnitch/brokers/etoro/#the-account-statement) supplies them,
after which eToro holdings are matched by ISIN like the others.
:::

## Correcting a match

Where a broker gives no ISIN and the guess is wrong or missing, say which ISIN a
ticker stands for:

```yaml
instruments:
  - connection: etoro        # the connection that uses this ticker
    ticker: WRLD             # as that broker spells it, without the exchange suffix
    market: DE               # optional: only this listing
    isin: IE00B4L5Y983
```

| Field | Meaning |
|---|---|
| `connection` | The name of the connection whose ticker you are pinning. |
| `ticker` | The ticker as that broker writes it, without an exchange suffix such as `.US`. |
| `market` | Optional. The two-letter country of the listing. With it, the entry applies only to that listing, and it wins over an entry for the same ticker without a market. |
| `isin` | The ISIN the ticker stands for. |

After you change this list, the normalised data is built again at the next start. That
takes a moment; meanwhile the page says it is rebuilding.

## Seeing what was matched

The database tables `instruments` and `instrument_aliases` show what was matched to
what, and by which rule. The holdings answer of the API carries the ISIN, the market
and `matched_by` for each holding.
