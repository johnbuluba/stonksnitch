-- Everything below is derived from raw_documents and can be rebuilt from it.

CREATE TABLE position_snapshots (
    connection     text    NOT NULL,
    account_id     text    NOT NULL,
    day            date    NOT NULL,
    position_key   text    NOT NULL,
    symbol         text    NOT NULL DEFAULT '',
    isin           text    NOT NULL DEFAULT '',
    name           text    NOT NULL DEFAULT '',
    asset_class    text    NOT NULL,
    quantity       numeric NOT NULL,
    price          numeric NOT NULL,
    currency       text    NOT NULL,
    equity         numeric NOT NULL,
    exposure       numeric NOT NULL,
    cost           numeric,
    unrealised_pnl numeric,
    leverage       integer NOT NULL DEFAULT 1,
    side           text    NOT NULL DEFAULT 'long',
    copied_from    text    NOT NULL DEFAULT '',
    raw_id         bigint  NOT NULL REFERENCES raw_documents (id),
    PRIMARY KEY (connection, account_id, day, position_key)
);

--bun:split

CREATE TABLE cash_snapshots (
    connection  text    NOT NULL,
    account_id  text    NOT NULL,
    day         date    NOT NULL,
    currency    text    NOT NULL,
    bucket      text    NOT NULL,
    copied_from text    NOT NULL DEFAULT '',
    amount      numeric NOT NULL,
    raw_id      bigint  NOT NULL REFERENCES raw_documents (id),
    PRIMARY KEY (connection, account_id, day, currency, bucket)
);

--bun:split

-- One row per account, day and currency: the broker's own total and the sum
-- of what was read, when either is known in that currency.
CREATE TABLE account_totals (
    connection     text    NOT NULL,
    account_id     text    NOT NULL,
    day            date    NOT NULL,
    currency       text    NOT NULL,
    broker_total   numeric,
    computed_total numeric,
    source         text    NOT NULL,
    PRIMARY KEY (connection, account_id, day, currency)
);

--bun:split

CREATE TABLE transactions (
    id           bigserial PRIMARY KEY,
    connection   text        NOT NULL,
    account_id   text        NOT NULL,
    external_id  text        NOT NULL,
    ts           timestamptz NOT NULL,
    type         text        NOT NULL,
    broker_type  text        NOT NULL DEFAULT '',
    asset_class  text        NOT NULL DEFAULT '',
    symbol       text        NOT NULL DEFAULT '',
    isin         text        NOT NULL DEFAULT '',
    name         text        NOT NULL DEFAULT '',
    quantity     numeric,
    price        numeric,
    currency     text        NOT NULL DEFAULT '',
    amount       numeric,
    fee          numeric,
    fee_currency text        NOT NULL DEFAULT '',
    copied       boolean     NOT NULL DEFAULT false,
    raw_id       bigint      NOT NULL REFERENCES raw_documents (id),
    UNIQUE (connection, account_id, external_id)
);

--bun:split

CREATE INDEX transactions_ts ON transactions (ts);

--bun:split

CREATE TABLE instruments (
    connection  text NOT NULL,
    external_id text NOT NULL,
    symbol      text NOT NULL DEFAULT '',
    name        text NOT NULL DEFAULT '',
    type        text NOT NULL DEFAULT '',
    PRIMARY KEY (connection, external_id)
);

--bun:split

-- ECB reference rates: one euro is `rate` units of the currency.
CREATE TABLE fx_rates (
    day      date    NOT NULL,
    currency text    NOT NULL,
    rate     numeric NOT NULL,
    PRIMARY KEY (currency, day)
);

--bun:split

-- Which raw documents have been turned into the rows above, by which
-- version of the mapping, and whether that worked.
CREATE TABLE normalised_documents (
    raw_id  bigint      PRIMARY KEY REFERENCES raw_documents (id),
    version integer     NOT NULL,
    ok      boolean     NOT NULL,
    error   text        NOT NULL DEFAULT '',
    unknown integer     NOT NULL DEFAULT 0,
    at      timestamptz NOT NULL
);

--bun:split

CREATE TABLE derived_meta (
    key   text PRIMARY KEY,
    value text NOT NULL
);
