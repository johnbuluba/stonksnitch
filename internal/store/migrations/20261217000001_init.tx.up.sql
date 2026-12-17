-- One row per sync of one connection.
CREATE TABLE runs (
    id             bigserial PRIMARY KEY,
    connection     text        NOT NULL,
    started_at     timestamptz NOT NULL,
    ended_at       timestamptz,
    ok             boolean,
    documents_new  integer     NOT NULL DEFAULT 0,
    documents_seen integer     NOT NULL DEFAULT 0,
    error_class    text        NOT NULL DEFAULT '',
    error          text        NOT NULL DEFAULT ''
);

--bun:split

CREATE INDEX runs_connection_id ON runs (connection, id);

--bun:split

-- Every broker response and imported file, unchanged. Append-only: rows are
-- never updated or deleted.
CREATE TABLE raw_documents (
    id           bigserial PRIMARY KEY,
    connection   text        NOT NULL,
    endpoint     text        NOT NULL,
    account_id   text        NOT NULL DEFAULT '',
    content_type text        NOT NULL,
    period_start date,
    period_end   date,
    sha256       bytea       NOT NULL,
    content      bytea       NOT NULL,
    meta         jsonb       NOT NULL DEFAULT '{}',
    fetched_at   timestamptz NOT NULL,
    UNIQUE (connection, endpoint, sha256)
);

--bun:split

CREATE INDEX raw_documents_connection_id ON raw_documents (connection, id);

--bun:split

-- Each run in which a document was received, including runs that got a
-- document already stored.
CREATE TABLE raw_sightings (
    raw_id  bigint      NOT NULL REFERENCES raw_documents (id),
    run_id  bigint      NOT NULL REFERENCES runs (id),
    seen_at timestamptz NOT NULL,
    PRIMARY KEY (raw_id, run_id)
);
