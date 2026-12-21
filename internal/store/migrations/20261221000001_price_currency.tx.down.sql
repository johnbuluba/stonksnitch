ALTER TABLE transactions DROP COLUMN price_currency;

--bun:split

ALTER TABLE position_snapshots DROP COLUMN price_currency;
