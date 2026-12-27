package postgres

import (
	"context"
	"fmt"

	"github.com/horizoonn/relay/content/internal/usecase"
	"github.com/horizoonn/relay/content/internal/usecase/collection"
)

func summarySelectFrom(sortColumn string) string {
	return `
		SELECT i.id, i.source_type, left(i.original_url, 513), left(i.source_text, 513), i.display_title,
			i.kept_at, i.review_status, i.created_at, i.updated_at, i.last_captured_at,
			` + sortColumn + ` AS sort_at,` + processingReadColumns + `
		FROM content.items i` + processingReadJoins
}

func (r *Repository) ListRecent(
	ctx context.Context,
	params collection.ListParams,
) (collection.Page, error) {
	ctx, cancel := r.withTimeout(ctx)
	defer cancel()

	firstPage := summarySelectFrom("i.last_captured_at") + `
		WHERE i.owner_id = $1
		ORDER BY i.last_captured_at DESC, i.id DESC
		LIMIT $2
	`
	cursorPage := summarySelectFrom("i.last_captured_at") + `
		WHERE i.owner_id = $1
			AND (i.last_captured_at, i.id) < ($2, $3)
		ORDER BY i.last_captured_at DESC, i.id DESC
		LIMIT $4
	`
	return r.listCollection(ctx, firstPage, cursorPage, params)
}

func (r *Repository) ListLibrary(
	ctx context.Context,
	params collection.ListParams,
) (collection.Page, error) {
	ctx, cancel := r.withTimeout(ctx)
	defer cancel()

	firstPage := summarySelectFrom("i.kept_at") + `
		WHERE i.owner_id = $1 AND i.kept_at IS NOT NULL
		ORDER BY i.kept_at DESC, i.id DESC
		LIMIT $2
	`
	cursorPage := summarySelectFrom("i.kept_at") + `
		WHERE i.owner_id = $1 AND i.kept_at IS NOT NULL
			AND (i.kept_at, i.id) < ($2, $3)
		ORDER BY i.kept_at DESC, i.id DESC
		LIMIT $4
	`
	return r.listCollection(ctx, firstPage, cursorPage, params)
}

func (r *Repository) ListLater(
	ctx context.Context,
	params collection.ListParams,
) (collection.Page, error) {
	ctx, cancel := r.withTimeout(ctx)
	defer cancel()

	firstPage := summarySelectFrom("i.later_at") + `
		WHERE i.owner_id = $1 AND i.review_status = 'later'
		ORDER BY i.later_at DESC, i.id DESC
		LIMIT $2
	`
	cursorPage := summarySelectFrom("i.later_at") + `
		WHERE i.owner_id = $1 AND i.review_status = 'later'
			AND (i.later_at, i.id) < ($2, $3)
		ORDER BY i.later_at DESC, i.id DESC
		LIMIT $4
	`
	return r.listCollection(ctx, firstPage, cursorPage, params)
}

func (r *Repository) listCollection(
	ctx context.Context,
	firstPageQuery, cursorPageQuery string,
	params collection.ListParams,
) (collection.Page, error) {
	var (
		query string
		args  []any
	)
	if params.After == nil {
		query = firstPageQuery
		args = []any{params.OwnerID, params.Limit + 1}
	} else {
		query = cursorPageQuery
		args = []any{params.OwnerID, params.After.At, params.After.ID, params.Limit + 1}
	}

	rows, err := r.executor(ctx).Query(ctx, query, args...)
	if err != nil {
		return collection.Page{}, fmt.Errorf("query item collection: %w", err)
	}
	defer rows.Close()

	models := make([]summaryRow, 0, params.Limit+1)
	for rows.Next() {
		var summary summaryRow
		if err := summary.scan(rows); err != nil {
			return collection.Page{}, fmt.Errorf("scan collection item: %w", err)
		}
		models = append(models, summary)
	}
	if err := rows.Err(); err != nil {
		return collection.Page{}, fmt.Errorf("iterate item collection: %w", err)
	}

	var next *collection.Anchor
	if len(models) > params.Limit {
		models = models[:params.Limit]
		last := models[len(models)-1]
		next = &collection.Anchor{
			At: last.sortAt,
			ID: last.id,
		}
	}
	items := make([]usecase.ItemSummary, 0, len(models))
	for _, summary := range models {
		items = append(items, summary.toSummary())
	}
	return collection.Page{
		Items: items,
		Next:  next,
	}, nil
}
