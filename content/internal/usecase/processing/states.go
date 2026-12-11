package processing

import (
	"context"
	"fmt"
	"uuid"
)

func (s *InternalService) States(ctx context.Context, targets []Target) ([]TargetState, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(targets) == 0 || len(targets) > 100 {
		return nil, ErrInvalidRequest
	}
	ids := make([]uuid.UUID, 0, len(targets))
	for _, target := range targets {
		if !target.Valid() {
			return nil, ErrInvalidRequest
		}
		ids = append(ids, target.ItemID)
	}
	records, err := s.repository.ListProcessingStates(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("read processing states: %w", err)
	}
	byItem := make(map[uuid.UUID]StateRecord, len(records))
	for _, record := range records {
		byItem[record.ItemID] = record
	}
	states := make([]TargetState, 0, len(targets))
	for _, target := range targets {
		state := TargetState{
			Target: target,
			Status: TargetNotFound,
		}
		if record, exists := byItem[target.ItemID]; exists {
			state.Status = TargetObsolete
			if record.RunID == target.RunID && record.Generation == target.Generation {
				state.Status = TargetCurrent
				state.State = record.State
				state.CurrentAttemptNo = record.CurrentAttemptNo
				state.Receipt = record.Receipt
			}
		}
		states = append(states, state)
	}
	return states, nil
}
