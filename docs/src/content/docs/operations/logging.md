---
title: Logging
description: What is logged at each level, and what never is.
---

stonksnitch writes structured logs to standard error: JSON by default, times in UTC.

```yaml
log:
  level: info      # debug, info, warn, error
  format: json     # json, or text for reading by eye
```

## Levels

| Level | Shows |
|---|---|
| `error` | failed syncs, failed database statements, recovered panics |
| `warn` | retries, connections that cannot be used, slow queries, refused API tokens |
| `info` | start-up, migrations, each sync's start and result, API requests |
| `debug` | every request to a broker (method, path, status, size, duration) and every SQL statement, without arguments |

## Finding your way

- Every line written during a sync carries `connection`, `kind` and `run_id`, so one
  sync can be followed from start to end.
- Every HTTP request has a `request_id`, which is also returned to the caller in the
  header `X-Request-Id`.

## What is never logged

- Query strings, request headers and request bodies.
- The arguments of SQL statements.
- Secrets: every known key, token and the database password is removed from whatever
  is logged, by the log handler itself.

This makes the log safe to ship to a central log store, and safe to paste into a bug
report. Glance over it first all the same: a broker's own error message is logged as
it came.
