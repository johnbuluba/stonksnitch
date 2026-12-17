-- What a broker says about its own instrument ids keeps its table under a
-- name that says so; "instruments" becomes the shared list below.
ALTER TABLE instruments RENAME TO broker_instruments;

--bun:split

-- One row per thing that can be held, whatever each broker calls it.
-- Derived data: rebuilt from the raw answers. The descriptive columns are
-- copied from the best of its aliases.
CREATE TABLE instruments (
    id       bigserial PRIMARY KEY,
    isin     text NOT NULL DEFAULT '',
    ticker   text NOT NULL DEFAULT '',
    market   text NOT NULL DEFAULT '',
    name     text NOT NULL DEFAULT '',
    kind     text NOT NULL DEFAULT '',
    currency text NOT NULL DEFAULT ''
);

--bun:split

CREATE UNIQUE INDEX instruments_isin ON instruments (isin) WHERE isin <> '';

--bun:split

-- What each connection calls an instrument, as its module described it,
-- and the weakest rule that tied the description to the instrument: new,
-- isin, ticker+market, ticker (a guess: one market was not known) or
-- override.
CREATE TABLE instrument_aliases (
    connection    text   NOT NULL,
    broker_key    text   NOT NULL,
    instrument_id bigint NOT NULL REFERENCES instruments (id),
    isin          text   NOT NULL DEFAULT '',
    ticker        text   NOT NULL DEFAULT '',
    market        text   NOT NULL DEFAULT '',
    name          text   NOT NULL DEFAULT '',
    kind          text   NOT NULL DEFAULT '',
    currency      text   NOT NULL DEFAULT '',
    rule          text   NOT NULL,
    PRIMARY KEY (connection, broker_key)
);

--bun:split

CREATE INDEX instrument_aliases_ticker ON instrument_aliases (ticker);

--bun:split

CREATE INDEX instrument_aliases_instrument ON instrument_aliases (instrument_id);

--bun:split

ALTER TABLE position_snapshots ADD COLUMN instrument_id bigint REFERENCES instruments (id), ADD COLUMN form text NOT NULL DEFAULT 'asset';

--bun:split

CREATE INDEX position_snapshots_instrument ON position_snapshots (instrument_id);

--bun:split

ALTER TABLE transactions ADD COLUMN instrument_id bigint REFERENCES instruments (id);

--bun:split

CREATE INDEX transactions_instrument ON transactions (instrument_id);
