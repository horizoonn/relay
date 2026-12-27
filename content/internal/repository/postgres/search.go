package postgres

import (
	"context"
	"fmt"
	"strings"
	"uuid"

	"github.com/horizoonn/relay/content/internal/usecase"
	"github.com/horizoonn/relay/content/internal/usecase/search"
)

func (r *Repository) Search(ctx context.Context, params search.Params) (search.Page, error) {
	ctx, cancel := r.withTimeout(ctx)
	defer cancel()

	escaped := escapeLike(params.Query)
	var afterTier any
	var afterAt any
	afterID := uuid.Nil()
	if params.After != nil {
		afterTier = int(params.After.Tier)
		afterAt = params.After.LastCapturedAt
		afterID = params.After.ID
	}

	query := searchFullQuery
	args := []any{
		params.OwnerID,
		params.Query,
		escaped + "%",
		"%" + escaped + "%",
		afterTier,
		afterAt,
		afterID,
		params.Limit + 1,
	}
	if len([]rune(params.Query)) <= 2 {
		query = searchShortPrefixQuery
		args = []any{
			params.OwnerID,
			params.Query,
			escaped + "%",
			afterTier,
			afterAt,
			afterID,
			params.Limit + 1,
		}
	}

	rows, err := r.executor(ctx).Query(ctx, query, args...)
	if err != nil {
		return search.Page{}, fmt.Errorf("query search items: %w", err)
	}
	defer rows.Close()

	models := make([]searchRow, 0, params.Limit+1)
	for rows.Next() {
		var result searchRow
		if err := result.scan(rows); err != nil {
			return search.Page{}, fmt.Errorf("scan search item: %w", err)
		}
		models = append(models, result)
	}
	if err := rows.Err(); err != nil {
		return search.Page{}, fmt.Errorf("iterate search items: %w", err)
	}

	var next *search.Anchor
	if len(models) > params.Limit {
		models = models[:params.Limit]
		last := models[len(models)-1]
		if last.tier < int32(search.MatchTitleExact) || last.tier > int32(search.MatchBody) {
			return search.Page{}, fmt.Errorf("invalid search rank %d", last.tier)
		}
		next = &search.Anchor{
			Tier:           search.MatchTier(last.tier),
			LastCapturedAt: last.lastCapturedAt,
			ID:             last.id,
		}
	}
	items := make([]usecase.ItemSummary, 0, len(models))
	for _, result := range models {
		items = append(items, result.toSummary())
	}
	return search.Page{
		Items: items,
		Next:  next,
	}, nil
}

func escapeLike(value string) string {
	value = strings.ReplaceAll(value, `\`, `\\`)
	value = strings.ReplaceAll(value, `%`, `\%`)
	return strings.ReplaceAll(value, `_`, `\_`)
}
