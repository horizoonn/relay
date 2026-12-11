-- +goose Up

CREATE TABLE content.item_tombstones (
    item_id            UUID        PRIMARY KEY,
    deleted_generation BIGINT      NOT NULL,
    event_version      BIGINT      NOT NULL,
    deleted_at         TIMESTAMPTZ NOT NULL,

    CONSTRAINT item_tombstones_generation_chk CHECK (deleted_generation > 0),
    CONSTRAINT item_tombstones_event_version_chk CHECK (event_version > 0)
);

CREATE INDEX item_tombstones_deleted_idx
    ON content.item_tombstones (deleted_at);

-- +goose Down

DROP TABLE content.item_tombstones;
