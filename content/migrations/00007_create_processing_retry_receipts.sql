-- +goose Up

CREATE TABLE content.processing_retry_receipts (
    owner_id            UUID        NOT NULL,
    operation           TEXT        NOT NULL DEFAULT 'processing_retry',
    idempotency_key     TEXT        NOT NULL,
    item_id             UUID        NOT NULL,
    fingerprint_version SMALLINT    NOT NULL,
    request_fingerprint BYTEA       NOT NULL,
    run_id              UUID,
    generation          BIGINT,
    outcome             TEXT,
    http_status         SMALLINT,
    created_at          TIMESTAMPTZ NOT NULL,
    expires_at          TIMESTAMPTZ NOT NULL,

    CONSTRAINT processing_retry_receipts_pkey PRIMARY KEY (owner_id, operation, idempotency_key),
    CONSTRAINT processing_retry_receipts_operation_chk CHECK (operation = 'processing_retry'),
    CONSTRAINT processing_retry_receipts_fingerprint_version_chk CHECK (fingerprint_version > 0),
    CONSTRAINT processing_retry_receipts_fingerprint_size_chk CHECK (octet_length(request_fingerprint) = 32),
    CONSTRAINT processing_retry_receipts_expiry_chk CHECK (expires_at > created_at),
    CONSTRAINT processing_retry_receipts_result_shape_chk
        CHECK (
            (run_id IS NULL AND generation IS NULL AND outcome IS NULL AND http_status IS NULL)
            OR (
                run_id IS NOT NULL AND generation IS NOT NULL AND generation > 0
                AND outcome IS NOT NULL AND http_status IS NOT NULL
                AND ((outcome = 'started' AND http_status = 202) OR (outcome = 'coalesced' AND http_status = 200))
            )
        )
);

CREATE INDEX processing_retry_receipts_expires_idx
    ON content.processing_retry_receipts (expires_at);

-- +goose Down

DROP TABLE content.processing_retry_receipts;
