package collection

import (
	"context"
	"errors"
	"fmt"
	"uuid"

	"github.com/horizoonn/relay/content/internal/usecase"
)

const maxLimit = 100

var ErrInvalidQuery = errors.New("invalid collection query")

type Service struct {
	reader Reader
}

func NewService(reader Reader) *Service {
	return &Service{
		reader: reader,
	}
}

func (s *Service) ListRecent(ctx context.Context, params ListParams) (Page, error) {
	return s.list(ctx, "recent", params, s.reader.ListRecent)
}

func (s *Service) ListLibrary(ctx context.Context, params ListParams) (Page, error) {
	return s.list(ctx, "library", params, s.reader.ListLibrary)
}

func (s *Service) ListLater(ctx context.Context, params ListParams) (Page, error) {
	return s.list(ctx, "later", params, s.reader.ListLater)
}

func (s *Service) list(
	ctx context.Context,
	surface string,
	params ListParams,
	fetch func(context.Context, ListParams) (Page, error),
) (Page, error) {
	if err := validateParams(params); err != nil {
		return Page{}, err
	}
	if err := ctx.Err(); err != nil {
		return Page{}, err
	}
	page, err := fetch(ctx, params)
	if err != nil {
		return Page{}, fmt.Errorf("list %s items: %w", surface, err)
	}
	if page.Items == nil {
		page.Items = []usecase.ItemSummary{}
	}
	return page, nil
}

func validateParams(params ListParams) error {
	if params.OwnerID == uuid.Nil() {
		return fmt.Errorf("%w: missing owner ID", ErrInvalidQuery)
	}
	if params.Limit < 1 || params.Limit > maxLimit {
		return fmt.Errorf("%w: limit must be between 1 and %d", ErrInvalidQuery, maxLimit)
	}
	if params.After != nil && (params.After.At.IsZero() || params.After.ID == uuid.Nil()) {
		return fmt.Errorf("%w: invalid page anchor", ErrInvalidQuery)
	}
	return nil
}
