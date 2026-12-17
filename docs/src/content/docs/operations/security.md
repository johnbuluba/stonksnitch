---
title: Security
description: The safety model, what is exposed, and how to run the service safely.
---

stonksnitch holds keys to your broker accounts and a copy of what is in them. This
page says what protects them and what is left to you.

## The safety model

**Read-only by construction.**
Every request to a broker goes through one client that refuses, before sending,
anything that is not on a short hard-coded list of reading endpoints. There is no code
path that places an order or moves money. Redirects are never followed.

**Raw data is never changed.**
Stored broker answers are append-only: the code contains no statement that updates or
deletes them.

**Secrets stay in the environment.**
Keys are read from environment variables, never from the config file, and are removed
from every log line, stored error and API answer.

## Use read-only keys

The first line of defence is the key itself. Where the broker offers it, create a key
that can only read:

- **Interactive Brokers**: a Flex Web Service token can only download reports.
- **eToro**: create the key with permission **Read** only.
- **Trading 212**: tick only the read permissions when you create the key; see
  [Trading 212](/stonksnitch/brokers/trading212/).
- **Freedom24** offers no read-only keys. There the restriction is only inside
  stonksnitch; see [Freedom24](/stonksnitch/brokers/freedom24/).

## What is reachable without a token

| Address | Shows |
|---|---|
| `/` | the state of each connection (names, sync times), and a login form. No account data. |
| `/healthz`, `/readyz` | whether the process and the database are up |
| `/metrics` | sync and request counters; never account data or amounts |
| `/api/v1/openapi.yaml`, `/api/docs/` | the description of the API, which is public anyway |

Everything else needs the read token or the admin token.

## What the two tokens protect

- The **read token** reads positions, cash, totals and transactions. It is also the
  login of the status page.
- The **admin token** can additionally read the **stored broker answers**, which can
  contain your name and account numbers, start syncs and upload statements.

Use long random strings (`openssl rand -hex 32`), different for each, and give scripts
and dashboards only the read token.

## Keep it off the public internet

The tokens are the only protection of the API, and the status page shows your
connection names to anyone who can open it. **Run the service behind your VPN or an
authenticating reverse proxy**, not directly on the internet.

## The database

The database holds everything, including the raw broker answers. Protect it like the
service:

- give stonksnitch its own database and user;
- give a dashboard its own role through
  [`database.read_role`](/stonksnitch/using/grafana/), which cannot read the raw
  answers;
- encrypt backups.

## Check what you run

Released images and charts are signed; see
[Checking a release](/stonksnitch/operations/upgrading/#checking-a-release).

## Reporting a problem

Please report a security problem privately, not in a public issue:
[SECURITY.md](https://github.com/johnbuluba/stonksnitch/blob/main/SECURITY.md) says
how.
