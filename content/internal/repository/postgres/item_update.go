package postgres

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/horizoonn/relay/content/internal/domain"
)

func (r *Repository) Update(ctx context.Context, record domain.Item) error {
	ctx, cancel := r.withTimeout(ctx)
	defer cancel()

	const query = `
		UPDATE content.items
		SET review_status = $3, display_title = $4, updated_at = $5,
			last_captured_at = $6, kept_at = $7, later_at = $8
		WHERE owner_id = $1 AND id = $2
	`
	stored, err := itemFromDomain(record)
	if err != nil {
		return fmt.Errorf("prepare item update: %w", err)
	}
	tag, err := r.executor(ctx).Exec(
		ctx,
		query,
		stored.ownerID,
		stored.id,
		stored.reviewStatus,
		stored.displayTitle,
		stored.updatedAt,
		stored.lastCapturedAt,
		stored.keptAt,
		stored.laterAt,
	)
	if err != nil {
		return fmt.Errorf("update item: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return pgx.ErrNoRows
	}
	return nil
}
