-- +goose Up

CREATE TABLE content.outbox (
    event_id        UUID        PRIMARY KEY,
    event_type      TEXT        NOT NULL,
    aggregate_id    UUID        NOT NULL,
    event_version   BIGINT      NOT NULL,
    payload         JSONB       NOT NULL,
    created_at        TIMESTAMPTZ NOT NULL,
    published_at      TIMESTAMPTZ,
    quarantined_at    TIMESTAMPTZ,
    quarantine_reason TEXT,
    attempts          INTEGER     NOT NULL DEFAULT 0,
    next_attempt_at   TIMESTAMPTZ NOT NULL,

    CONSTRAINT outbox_event_type_chk CHECK (char_length(event_type) > 0),
    CONSTRAINT outbox_event_version_chk CHECK (event_version > 0),
    CONSTRAINT outbox_payload_chk CHECK (jsonb_typeof(payload) = 'object'),
    CONSTRAINT outbox_attempts_chk CHECK (attempts >= 0),
    CONSTRAINT outbox_quarantine_chk CHECK (
        (quarantined_at IS NULL AND quarantine_reason IS NULL)
        OR (
            quarantined_at IS NOT NULL
            AND quarantine_reason = 'invalid_event'
            AND published_at IS NULL
        )
    )
);

CREATE INDEX outbox_pending_idx
    ON content.outbox (next_attempt_at, created_at, event_id)
    WHERE published_at IS NULL AND quarantined_at IS NULL;

CREATE INDEX outbox_published_idx
    ON content.outbox (published_at)
    WHERE published_at IS NOT NULL;

CREATE INDEX outbox_unpublished_aggregate_idx
    ON content.outbox (aggregate_id)
    WHERE published_at IS NULL;

-- +goose Down

DROP TABLE content.outbox;
