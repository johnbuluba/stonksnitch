---
title: Brokers
description: Which brokers are supported, what each one gives, and how to connect them.
---

Each broker is connected with a **read-only key that you create** in the broker's own
settings. stonksnitch never asks for your password and cannot trade.

| Broker | `kind` | Key you need | Goes back |
|---|---|---|---|
| [Interactive Brokers](/stonksnitch/brokers/interactive-brokers/) | `ibkr` | a Flex Query id and a Flex Web Service token | 365 days, or everything with `opened_on` |
| [Freedom24](/stonksnitch/brokers/freedom24/) | `freedom24` | an API key pair (public and private) | everything the API returns |
| [Trading 212](/stonksnitch/brokers/trading212/) | `trading212` | an API key and its secret, with read permissions | everything the API returns |
| [eToro](/stonksnitch/brokers/etoro/) | `etoro` | an API key and a user key with Read permission | one year by API; everything with the account statement |

## What each broker provides

| | Interactive Brokers | Freedom24 | eToro | Trading 212 |
|---|---|---|---|---|
| Positions and cash | yes | yes | yes, including CFDs and copies | yes |
| The broker's own daily total | yes, a year back | no (the sum of what was read is used) | yes, a year back | yes, from the day it is connected |
| Trades | yes | yes | one year by API; all with the statement | yes |
| Dividends, deposits, withdrawals, fees | yes | yes | only with the statement | yes |
| ISIN of each instrument | yes | yes | only with the statement | yes |

## The same three steps for every broker

1. **Create a read-only key** at the broker (each page says where).
2. **Add a connection** to `config.yaml`, naming the environment variables that hold
   the key.
3. **Set those environment variables** and restart stonksnitch.

A broker whose key is missing shows as "not configured" and does not disturb the
others, so you can connect them one at a time.

## Is your broker missing?

Pull requests for new brokers are very welcome. A broker is one self-contained
package in the code that can only read. See
[Architecture](/stonksnitch/reference/architecture/#adding-a-broker) for what it
takes, or open an issue on
[GitHub](https://github.com/johnbuluba/stonksnitch/issues) to discuss it first.
