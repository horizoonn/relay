-- +goose Up

CREATE TABLE processing.results (
    run_id UUID PRIMARY KEY REFERENCES processing.runs(run_id) ON DELETE CASCADE,
    result_id UUID NOT NULL UNIQUE,
    schema_version INTEGER NOT NULL,
    payload BYTEA NOT NULL,
    payload_hash BYTEA NOT NULL,
    created_at TIMESTAMPTZ NOT NULL,
    rejection_count INTEGER NOT NULL DEFAULT 0 CHECK (rejection_count >= 0),
    quarantined_at TIMESTAMPTZ,
    CONSTRAINT results_quarantine_chk CHECK (quarantined_at IS NULL OR rejection_count > 0),
    CONSTRAINT results_identity_chk CHECK (result_id <> '00000000-0000-0000-0000-000000000000'::UUID),
    CONSTRAINT results_schema_chk CHECK (schema_version = 1),
    CONSTRAINT results_payload_chk CHECK (octet_length(payload) BETWEEN 1 AND 524288),
    CONSTRAINT results_hash_chk CHECK (octet_length(payload_hash) = 32)
);

CREATE INDEX results_retention_idx ON processing.results (created_at, run_id);

-- +goose Down
DROP TABLE processing.results;
