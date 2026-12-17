---
title: CSV and spreadsheets
description: Get any data route as CSV, for a spreadsheet or a script.
---

Add `?format=csv` to any data route of the [API](/stonksnitch/using/api/) and the
answer is CSV: the same rows and columns as the JSON.

```sh
curl -H "Authorization: Bearer $READ_TOKEN" \
  "http://localhost:8080/api/v1/positions?format=csv" > positions.csv
```

- The first line holds the column names.
- Amounts are exact decimal text with a dot, for example `1234.56`.
- A value that is not known is an **empty cell**, never `0`.
- Dates are `YYYY-MM-DD`; times are in UTC.

## Useful files

| File | Route |
|---|---|
| what each account is worth | `/api/v1/overview?format=csv` |
| every position | `/api/v1/positions?format=csv` |
| cash per currency | `/api/v1/cash?by=currency&format=csv` |
| holdings merged across brokers | `/api/v1/holdings?format=csv` |
| value per day | `/api/v1/value-history?from=2020-01-01&format=csv` |
| transactions of one year | `/api/v1/transactions?from=2026-01-01&to=2026-12-31&format=csv` |

The overview has a `base_currency` column. For the other files the currency of the
`_base` columns is in the answer's header `X-Stonksnitch-Base-Currency`.

## In a spreadsheet

Download a file as above and open it, or let the spreadsheet fetch it. The request
needs the `Authorization` header, which rules out simple import functions that take
only an address (such as `IMPORTDATA` in Google Sheets); use a data connector that can
send a header, for example Power Query in Excel.

## Keeping a history of exports

Because unchanged data gives byte-for-byte the same file, the exports work well with
version control: a small scheduled script that downloads the files and commits them to
a private Git repository gives you a history you can diff.

Two things to know when you write one:

- **Transactions are capped at 10,000 rows per answer**, and a cut-off answer says so
  in the header `X-Stonksnitch-More`. Ask per month or per year with `from` and `to`,
  or page as described under
  [API](/stonksnitch/using/api/#transactions-are-capped-at-10000-per-answer).
- **Value history defaults to the last 365 days.** Give `from` for more.
