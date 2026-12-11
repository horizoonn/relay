-- +goose Up

CREATE TABLE content.item_processing (
    item_id             UUID        PRIMARY KEY REFERENCES content.items (id) ON DELETE CASCADE,
    run_id              UUID        NOT NULL UNIQUE,
    generation          BIGINT      NOT NULL,
    state               TEXT        NOT NULL,
    attempt_no          BIGINT      NOT NULL DEFAULT 0,
    attempt_token       UUID,
    attempt_phase       TEXT,
    outcome             TEXT,
    limitations         TEXT[]      NOT NULL DEFAULT '{}',
    error_code          TEXT,
    result_id           UUID        UNIQUE,
    result_hash         BYTEA,
    snapshot_decision   TEXT,
    requested_at        TIMESTAMPTZ NOT NULL,
    last_republished_at TIMESTAMPTZ,
    started_at          TIMESTAMPTZ,
    completed_at        TIMESTAMPTZ,

    CONSTRAINT item_processing_generation_chk CHECK (generation > 0),
    CONSTRAINT item_processing_attempt_no_chk CHECK (attempt_no >= 0),
    CONSTRAINT item_processing_state_chk
        CHECK (state IN ('pending', 'processing', 'ready', 'failed')),
    CONSTRAINT item_processing_limitations_chk
        CHECK (
            limitations <@ ARRAY['parser_timeout', 'parser_error', 'body_rejected', 'text_truncated']::TEXT[]
            AND array_position(limitations, NULL) IS NULL
            AND cardinality(array_positions(limitations, 'parser_timeout')) <= 1
            AND cardinality(array_positions(limitations, 'parser_error')) <= 1
            AND cardinality(array_positions(limitations, 'body_rejected')) <= 1
            AND cardinality(array_positions(limitations, 'text_truncated')) <= 1
        ),
    CONSTRAINT item_processing_error_code_chk
        CHECK (error_code IS NULL OR error_code IN (
            'invalid_url', 'blocked_destination', 'fetch_timeout', 'fetch_unavailable',
            'http_access_denied', 'http_not_found', 'http_rate_limited',
            'unsupported_media_type', 'response_too_large', 'parser_timeout',
            'parser_error', 'no_useful_content', 'internal_error'
        )),
    CONSTRAINT item_processing_state_shape_chk
        CHECK (
            (
                state = 'pending'
                AND attempt_no = 0 AND attempt_token IS NULL AND attempt_phase IS NULL
                AND outcome IS NULL AND error_code IS NULL AND cardinality(limitations) = 0
                AND result_id IS NULL AND result_hash IS NULL AND snapshot_decision IS NULL
                AND started_at IS NULL AND completed_at IS NULL
            )
            OR (
                state = 'processing'
                AND attempt_no > 0 AND attempt_token IS NOT NULL
                AND attempt_phase IS NOT NULL AND attempt_phase IN ('extract', 'deliver')
                AND outcome IS NULL AND error_code IS NULL AND cardinality(limitations) = 0
                AND result_id IS NULL AND result_hash IS NULL AND snapshot_decision IS NULL
                AND started_at IS NOT NULL AND completed_at IS NULL
            )
            OR (
                state IN ('ready', 'failed')
                AND attempt_no > 0 AND attempt_token IS NOT NULL
                AND attempt_phase IS NOT NULL AND attempt_phase = 'deliver'
                AND outcome IS NOT NULL AND outcome = state
                AND result_id IS NOT NULL AND result_hash IS NOT NULL AND octet_length(result_hash) = 32
                AND snapshot_decision IS NOT NULL
                AND (
                    (state = 'ready' AND error_code IS NULL AND snapshot_decision IN ('accepted', 'retained'))
                    OR (state = 'failed' AND error_code IS NOT NULL AND snapshot_decision IN ('retained', 'none'))
                )
                AND started_at IS NOT NULL AND completed_at IS NOT NULL
            )
        )
);

CREATE INDEX item_processing_pending_idx
    ON content.item_processing (requested_at, item_id)
    WHERE state IN ('pending', 'processing');

CREATE INDEX item_processing_republish_idx
    ON content.item_processing (GREATEST(requested_at, last_republished_at), item_id)
    WHERE state IN ('pending', 'processing');

-- +goose Down

DROP TABLE content.item_processing;
