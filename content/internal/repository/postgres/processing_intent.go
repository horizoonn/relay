package postgres

import (
	"context"
	"errors"
	"fmt"
	"uuid"

	"github.com/jackc/pgx/v5"

	"github.com/horizoonn/relay/content/internal/domain"
	"github.com/horizoonn/relay/content/internal/usecase"
	"github.com/horizoonn/relay/content/internal/usecase/processing"
)

const (
	maxStateBatchSize       = 100
	processingIntentColumns = `item_id, run_id, generation, state, attempt_no, attempt_token, attempt_phase,
		outcome, limitations, error_code, result_id, result_hash, snapshot_decision,
		requested_at, started_at, completed_at`
)

func (r *Repository) CreateProcessingIntent(
	ctx context.Context,
	intent domain.ProcessingIntent,
) error {
	ctx, cancel := r.withTimeout(ctx)
	defer cancel()

	const query = `
		INSERT INTO content.item_processing (item_id, run_id, generation, state, requested_at)
		VALUES ($1, $2, $3, $4, $5)
	`
	stored, err := processingIntentFromDomain(intent)
	if err != nil {
		return fmt.Errorf("prepare processing intent insert: %w", err)
	}
	if stored.state != string(domain.ProcessingPending) {
		return fmt.Errorf("%w: new intent must be pending", domain.ErrInvalidProcessingState)
	}
	_, err = r.executor(ctx).Exec(
		ctx,
		query,
		stored.itemID,
		stored.runID,
		stored.generation,
		stored.state,
		stored.requestedAt,
	)
	if err != nil {
		return fmt.Errorf("insert processing intent: %w", err)
	}
	return nil
}

func (r *Repository) GetProcessingIntent(
	ctx context.Context,
	itemID uuid.UUID,
) (domain.ProcessingIntent, error) {
	ctx, cancel := r.withTimeout(ctx)
	defer cancel()

	const query = `
		SELECT ` + processingIntentColumns + `
		FROM content.item_processing
		WHERE item_id = $1
	`
	return scanIntent(r.executor(ctx).QueryRow(ctx, query, itemID), "query processing intent")
}

func (r *Repository) GetProcessingIntentForUpdate(
	ctx context.Context,
	itemID uuid.UUID,
) (domain.ProcessingIntent, error) {
	ctx, cancel, err := r.txWithTimeout(ctx)
	if err != nil {
		return domain.ProcessingIntent{}, err
	}
	defer cancel()

	const query = `
		SELECT ` + processingIntentColumns + `
		FROM content.item_processing
		WHERE item_id = $1
		FOR UPDATE
	`
	return scanIntent(r.executor(ctx).QueryRow(ctx, query, itemID), "lock processing intent")
}

func (r *Repository) UpdateProcessingIntent(
	ctx context.Context,
	intent domain.ProcessingIntent,
) error {
	ctx, cancel := r.withTimeout(ctx)
	defer cancel()

	const query = `
		UPDATE content.item_processing
		SET run_id = $2, generation = $3, state = $4, attempt_no = $5,
			attempt_token = $6, attempt_phase = $7, outcome = $8, limitations = $9,
			error_code = $10, result_id = $11, result_hash = $12, snapshot_decision = $13,
			requested_at = $14, started_at = $15, completed_at = $16
		WHERE item_id = $1
	`
	s, err := processingIntentFromDomain(intent)
	if err != nil {
		return fmt.Errorf("prepare processing intent update: %w", err)
	}
	tag, err := r.executor(ctx).Exec(
		ctx,
		query,
		s.itemID,
		s.runID,
		s.generation,
		s.state,
		s.attemptNo,
		s.attemptToken,
		s.attemptPhase,
		s.outcome,
		s.limitations,
		s.errorCode,
		s.resultID,
		s.resultHash,
		s.snapshotDecision,
		s.requestedAt,
		s.startedAt,
		s.completedAt,
	)
	if err != nil {
		return fmt.Errorf("update processing intent: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return pgx.ErrNoRows
	}
	return nil
}

func (r *Repository) ListProcessingStates(
	ctx context.Context,
	itemIDs []uuid.UUID,
) ([]processing.StateRecord, error) {
	ctx, cancel := r.withTimeout(ctx)
	defer cancel()

	if len(itemIDs) == 0 || len(itemIDs) > maxStateBatchSize {
		return nil, processing.ErrInvalidRequest
	}

	const query = `
		SELECT i.id, p.run_id, p.generation, p.state, p.attempt_no,
			p.result_id, p.result_hash, p.outcome, p.snapshot_decision
		FROM content.items i
		LEFT JOIN content.item_processing p ON p.item_id = i.id
		WHERE i.id = ANY($1::uuid[])
	`
	rows, err := r.executor(ctx).Query(ctx, query, itemIDs)
	if err != nil {
		return nil, fmt.Errorf("query processing states: %w", err)
	}
	defer rows.Close()

	records := make([]processing.StateRecord, 0, len(itemIDs))
	for rows.Next() {
		var stored processingStateRow
		if err := stored.scan(rows); err != nil {
			return nil, fmt.Errorf("scan processing state: %w", err)
		}
		record, err := stored.toRecord()
		if err != nil {
			return nil, fmt.Errorf("restore processing state: %w", err)
		}
		records = append(records, record)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate processing states: %w", err)
	}
	return records, nil
}

func scanIntent(row pgx.Row, action string) (domain.ProcessingIntent, error) {
	var stored processingIntentRow
	if err := stored.scan(row); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return domain.ProcessingIntent{}, usecase.ErrProcessingIntentNotFound
		}
		return domain.ProcessingIntent{}, fmt.Errorf("%s: %w", action, err)
	}
	intent, err := stored.toDomain()
	if err != nil {
		return domain.ProcessingIntent{}, fmt.Errorf("restore processing intent (%s): %w", action, err)
	}
	return intent, nil
}
