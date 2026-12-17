-- The days an account's holdings were read for. A snapshot may hold nothing
-- (an emptied account), so the position and cash rows alone cannot say
-- which day is the latest.
CREATE TABLE snapshot_days (
    connection text   NOT NULL,
    account_id text   NOT NULL,
    day        date   NOT NULL,
    raw_id     bigint NOT NULL REFERENCES raw_documents (id),
    PRIMARY KEY (connection, account_id, day)
);
