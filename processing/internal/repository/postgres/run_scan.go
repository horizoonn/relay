package postgres

import (
	"context"
	"fmt"

	"github.com/horizoonn/relay/processing/internal/domain"
)

func (r *Repository) ScanUnfinishedRuns(ctx context.Context, params domain.RunScanParams) (domain.RunScanPage, error) {
	var page domain.RunScanPage
	err := r.WithinReadOnlyTransaction(ctx, func(ctx context.Context, tx *Tx) error {
		var scanErr error
		page, scanErr = tx.ScanUnfinishedRuns(ctx, params)
		return scanErr
	})
	return page, err
}

func (t *Tx) ScanUnfinishedRuns(ctx context.Context, params domain.RunScanParams) (domain.RunScanPage, error) {
	if err := params.Validate(); err != nil {
		return domain.RunScanPage{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, t.repo.operationTimeout)
	defer cancel()
	query := `
		SELECT run_id, item_id, generation, state, created_at
		FROM processing.runs
		WHERE state NOT IN ('completed', 'cancelled') AND created_at <= $1
	`
	args := []any{params.CreatedThrough, params.Limit + 1}
	if params.After != nil {
		query += ` AND (created_at, run_id) > ($3, $4)`
		args = append(args, params.After.CreatedAt, params.After.RunID)
	}
	query += ` ORDER BY created_at, run_id LIMIT $2`
	rows, err := t.tx.Query(ctx, query, args...)
	if err != nil {
		return domain.RunScanPage{}, fmt.Errorf("query unfinished runs: %w", err)
	}
	defer rows.Close()
	runs := make([]domain.RunScanCandidate, 0, params.Limit+1)
	for rows.Next() {
		var candidate domain.RunScanCandidate
		if err := rows.Scan(
			&candidate.RunID,
			&candidate.ItemID,
			&candidate.Generation,
			&candidate.State,
			&candidate.CreatedAt,
		); err != nil {
			return domain.RunScanPage{}, fmt.Errorf("scan unfinished run: %w", err)
		}
		runs = append(runs, candidate)
	}
	if err := rows.Err(); err != nil {
		return domain.RunScanPage{}, fmt.Errorf("iterate unfinished runs: %w", err)
	}
	var next *domain.RunScanCursor
	if len(runs) > params.Limit {
		runs = runs[:params.Limit]
		last := runs[len(runs)-1]
		next = &domain.RunScanCursor{
			CreatedAt: last.CreatedAt,
			RunID:     last.RunID,
		}
	}
	return domain.RunScanPage{
		Runs: runs,
		Next: next,
	}, nil
}
