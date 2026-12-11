package delivery

import (
	"context"
	"uuid"

	"github.com/horizoonn/relay/delivery/internal/domain"
)

func (s *Service) PendingSnapshot(
	ctx context.Context,
	ownerID, clientID uuid.UUID,
) (PendingSnapshot, error) {
	return s.repo.PendingSnapshot(ctx, ownerID, clientID)
}

func (s *Service) Inbox(
	ctx context.Context,
	ownerID, clientID uuid.UUID,
	after *Cursor,
	limit int,
) ([]Entry, *Cursor, error) {
	if limit < 1 || limit > maxInboxLimit {
		return nil, nil, domain.ErrInvalid
	}
	if err := s.repo.RequireClient(ctx, ownerID, clientID, false); err != nil {
		return nil, nil, err
	}

	rows, err := s.repo.Inbox(ctx, ownerID, clientID, after, limit+1)
	if err != nil {
		return nil, nil, err
	}
	var next *Cursor
	if len(rows) > limit {
		last := rows[limit-1]
		next = &Cursor{
			CreatedAt: last.CreatedAt,
			ID:        last.ID,
		}
		rows = rows[:limit]
	}

	entries := make([]Entry, 0, len(rows))
	if len(rows) == 0 {
		return entries, next, nil
	}

	ids := make([]uuid.UUID, 0, len(rows))
	seen := make(map[uuid.UUID]bool, len(rows))
	for _, row := range rows {
		if !seen[row.ItemID] {
			ids = append(ids, row.ItemID)
			seen[row.ItemID] = true
		}
	}

	items, err := s.content.GetItems(ctx, ownerID, ids)
	if err != nil {
		return nil, nil, err
	}
	for _, row := range rows {
		if card, ok := items[row.ItemID]; ok {
			entries = append(entries, Entry{
				Delivery: row,
				Item:     card,
			})
		}
	}
	return entries, next, nil
}
