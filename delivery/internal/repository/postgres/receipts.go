package postgres

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"time"
	"uuid"

	"github.com/jackc/pgx/v5"

	"github.com/horizoonn/relay/delivery/internal/domain"
)

func (r *Repository) FindReceipt(
	ctx context.Context,
	ownerID uuid.UUID,
	key string,
	fingerprint [32]byte,
	now time.Time,
) (uuid.UUID, error) {
	opCtx, cancel := r.withTimeout(ctx)
	defer cancel()

	const query = `
		SELECT delivery_id, fingerprint
		FROM delivery.send_receipts
		WHERE owner_id = $1 AND key = $2 AND expires_at > $3
	`
	var id uuid.UUID
	var stored []byte
	err := r.executor(opCtx).QueryRow(opCtx, query, ownerID, key, now).Scan(&id, &stored)
	if errors.Is(err, pgx.ErrNoRows) {
		return uuid.Nil(), nil
	}
	if err != nil {
		return uuid.Nil(), fmt.Errorf("find send receipt: %w", err)
	}
	if !bytes.Equal(stored, fingerprint[:]) {
		return uuid.Nil(), domain.ErrKeyConflict
	}
	return id, nil
}

func (r *Repository) ClaimReceipt(
	ctx context.Context,
	ownerID uuid.UUID,
	key string,
	fingerprint [32]byte,
	deliveryID uuid.UUID,
	now time.Time,
) (bool, error) {
	opCtx, cancel := r.withTimeout(ctx)
	defer cancel()

	const query = `
		INSERT INTO delivery.send_receipts (owner_id, key, fingerprint, delivery_id, expires_at)
		VALUES ($1, $2, $3, $4, $5)
		ON CONFLICT (owner_id, key) DO UPDATE
		SET fingerprint = EXCLUDED.fingerprint,
		    delivery_id = EXCLUDED.delivery_id,
		    expires_at = EXCLUDED.expires_at
		WHERE send_receipts.expires_at <= $6
	`
	tag, err := r.executor(opCtx).Exec(
		opCtx,
		query,
		ownerID,
		key,
		fingerprint[:],
		deliveryID,
		now.Add(domain.ReceiptLifetime),
		now,
	)
	if err != nil {
		return false, fmt.Errorf("claim send receipt: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}
