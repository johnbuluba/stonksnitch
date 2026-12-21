-- What a price is quoted in, when a broker quotes it in another currency
-- than the value it gives (eToro: a London share's price in pence, its
-- value in dollars). Empty means the row's own currency.
ALTER TABLE position_snapshots ADD COLUMN price_currency text NOT NULL DEFAULT '';

--bun:split

ALTER TABLE transactions ADD COLUMN price_currency text NOT NULL DEFAULT '';
