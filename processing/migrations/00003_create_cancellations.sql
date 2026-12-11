-- +goose Up

CREATE TABLE processing.cancellations (
    item_id UUID PRIMARY KEY,
    deleted_generation BIGINT NOT NULL,
    received_at TIMESTAMPTZ NOT NULL,
    CONSTRAINT cancellations_generation_chk CHECK (deleted_generation > 0),
    CONSTRAINT cancellations_identity_chk CHECK (item_id <> '00000000-0000-0000-0000-000000000000'::UUID)
);

CREATE INDEX cancellations_retention_idx ON processing.cancellations (received_at,item_id);

-- +goose Down
DROP TABLE processing.cancellations;
