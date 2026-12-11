-- +goose Up
CREATE TABLE delivery.item_tombstones (
    item_id uuid PRIMARY KEY,
    item_version bigint NOT NULL CHECK (item_version >= 0),
    deleted_at timestamptz NOT NULL,
    recorded_at timestamptz NOT NULL
);
CREATE INDEX item_tombstones_recorded_idx ON delivery.item_tombstones (recorded_at, item_id);

CREATE TABLE delivery.lifecycle_quarantine (
    partition integer NOT NULL,
    record_offset bigint NOT NULL,
    recorded_at timestamptz NOT NULL,
    PRIMARY KEY (partition, record_offset)
);
CREATE INDEX lifecycle_quarantine_recorded_idx ON delivery.lifecycle_quarantine (recorded_at, partition, record_offset);

-- +goose Down
DROP TABLE delivery.lifecycle_quarantine;
DROP TABLE delivery.item_tombstones;
