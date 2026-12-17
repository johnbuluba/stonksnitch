ALTER TABLE transactions DROP COLUMN instrument_id;

--bun:split

ALTER TABLE position_snapshots DROP COLUMN instrument_id, DROP COLUMN form;

--bun:split

DROP TABLE instrument_aliases;

--bun:split

DROP TABLE instruments;

--bun:split

ALTER TABLE broker_instruments RENAME TO instruments;
