-- A transaction read from a statement file gives way to the same
-- transaction as the broker's interface reports it.
ALTER TABLE transactions ADD COLUMN supplementary boolean NOT NULL DEFAULT false;
