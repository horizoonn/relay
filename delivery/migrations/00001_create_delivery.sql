-- +goose Up
CREATE TABLE delivery.clients (
    id uuid PRIMARY KEY,
    owner_id uuid NOT NULL,
    name text NOT NULL CHECK (char_length(name) BETWEEN 1 AND 100),
    registered_at timestamptz NOT NULL,
    revoked_at timestamptz,
    last_delivery_id uuid,
    UNIQUE (owner_id, id)
);

CREATE INDEX clients_active_idx ON delivery.clients (owner_id, registered_at DESC, id DESC)
    WHERE revoked_at IS NULL;

CREATE INDEX clients_revoked_idx ON delivery.clients (revoked_at, id)
    WHERE revoked_at IS NOT NULL;

CREATE TABLE delivery.deliveries (
    id uuid PRIMARY KEY,
    owner_id uuid NOT NULL,
    target_client_id uuid NOT NULL,
    item_id uuid NOT NULL,
    state text NOT NULL CHECK (state IN ('pending', 'received', 'dismissed', 'cancelled')),
    created_at timestamptz NOT NULL,
    received_at timestamptz,
    dismissed_at timestamptz,
    cancelled_at timestamptz,
    FOREIGN KEY (owner_id, target_client_id) REFERENCES delivery.clients (owner_id, id),
    CHECK ((received_at IS NOT NULL) = (state IN ('received', 'dismissed'))),
    CHECK ((dismissed_at IS NOT NULL) = (state = 'dismissed')),
    CHECK ((cancelled_at IS NOT NULL) = (state = 'cancelled'))
);

CREATE INDEX deliveries_inbox_idx ON delivery.deliveries (owner_id, target_client_id, created_at DESC, id DESC)
    WHERE state IN ('pending', 'received');

CREATE INDEX deliveries_pending_stream_idx
    ON delivery.deliveries (owner_id, target_client_id, created_at DESC, id DESC)
    WHERE state = 'pending';

CREATE INDEX deliveries_active_item_idx ON delivery.deliveries (item_id)
    WHERE state IN ('pending', 'received');

CREATE INDEX deliveries_client_idx ON delivery.deliveries (owner_id, target_client_id);

CREATE INDEX deliveries_terminal_idx ON delivery.deliveries (COALESCE(dismissed_at, cancelled_at), id)
    WHERE state IN ('dismissed', 'cancelled');

CREATE TABLE delivery.send_receipts (
    owner_id uuid NOT NULL,
    key text NOT NULL,
    fingerprint bytea NOT NULL CHECK (octet_length(fingerprint) = 32),
    delivery_id uuid NOT NULL REFERENCES delivery.deliveries (id) DEFERRABLE INITIALLY DEFERRED,
    expires_at timestamptz NOT NULL,
    PRIMARY KEY (owner_id, key)
);

CREATE INDEX send_receipts_expiry_idx ON delivery.send_receipts (expires_at);
CREATE INDEX send_receipts_delivery_idx ON delivery.send_receipts (delivery_id);

-- +goose Down
DROP TABLE delivery.send_receipts;
DROP TABLE delivery.deliveries;
DROP TABLE delivery.clients;
