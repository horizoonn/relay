package postgres

import (
	"context"
	"fmt"
	"uuid"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/horizoonn/relay/processing/internal/domain"
)

func (t *Tx) RecordInbox(ctx context.Context, receipt domain.InboxReceipt) (bool, error) {
	if err := receipt.Validate(); err != nil {
		return false, err
	}
	ctx, cancel := context.WithTimeout(ctx, t.repo.operationTimeout)
	defer cancel()
	var runID any
	if receipt.RunID != uuid.Nil() {
		runID = receipt.RunID
	}
	tag, err := t.tx.Exec(
		ctx,
		`
			INSERT INTO processing.inbox (
				event_id, event_type, item_id, item_version, run_id, generation, deleted_generation, received_at
			)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
			ON CONFLICT (event_id) DO NOTHING
		`,
		receipt.EventID,
		string(receipt.EventType),
		receipt.ItemID,
		receipt.ItemVersion,
		runID,
		receipt.Generation,
		receipt.DeletedGeneration,
		receipt.ReceivedAt,
	)
	if err != nil {
		return false, fmt.Errorf("insert inbox receipt: %w", err)
	}
	if tag.RowsAffected() == 1 {
		return true, nil
	}
	var eventType string
	var itemID uuid.UUID
	var itemVersion, generation, deletedGeneration int64
	var storedRun pgtype.UUID
	err = t.tx.QueryRow(
		ctx,
		`
			SELECT event_type, item_id, item_version, run_id, generation, deleted_generation
			FROM processing.inbox
			WHERE event_id = $1
		`,
		receipt.EventID,
	).Scan(
		&eventType,
		&itemID,
		&itemVersion,
		&storedRun,
		&generation,
		&deletedGeneration,
	)
	if err != nil {
		return false, fmt.Errorf("read inbox receipt: %w", err)
	}
	if eventType != string(receipt.EventType) ||
		itemID != receipt.ItemID ||
		itemVersion != receipt.ItemVersion ||
		generation != receipt.Generation ||
		deletedGeneration != receipt.DeletedGeneration ||
		(storedRun.Valid && uuid.UUID(storedRun.Bytes) != receipt.RunID) ||
		(!storedRun.Valid && receipt.RunID != uuid.Nil()) {
		return false, domain.ErrReceiptConflict
	}
	return false, nil
}
