-- +goose Up

CREATE TABLE processing.inbox (
    event_id UUID PRIMARY KEY,
    event_type TEXT NOT NULL,
    item_id UUID NOT NULL,
    item_version BIGINT NOT NULL,
    run_id UUID,
    generation BIGINT NOT NULL DEFAULT 0,
    deleted_generation BIGINT NOT NULL DEFAULT 0,
    received_at TIMESTAMPTZ NOT NULL,
    CONSTRAINT inbox_item_version_chk CHECK (item_version > 0),
    CONSTRAINT inbox_identity_chk CHECK (
        event_id <> '00000000-0000-0000-0000-000000000000'::UUID
        AND item_id <> '00000000-0000-0000-0000-000000000000'::UUID
        AND (run_id IS NULL OR run_id <> '00000000-0000-0000-0000-000000000000'::UUID)
    ),
    CONSTRAINT inbox_event_shape_chk CHECK (
        (event_type = 'content.processing.requested.v1' AND run_id IS NOT NULL AND generation > 0 AND deleted_generation = 0)
        OR (event_type = 'content.item.deleted.v1' AND run_id IS NULL AND generation = 0 AND deleted_generation > 0)
    )
);

CREATE INDEX inbox_retention_idx ON processing.inbox (received_at,event_id);

-- +goose Down
DROP TABLE processing.inbox;
