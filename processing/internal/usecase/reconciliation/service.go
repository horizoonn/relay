package reconciliation

import (
	"context"
	"errors"
	"time"
	"uuid"

	"go.uber.org/zap"

	"github.com/horizoonn/relay/processing/internal/domain"
)

const MinimumAge = 2 * time.Minute

type Stats struct {
	Scanned   int
	Replaced  int
	Completed int
	Cancelled int
	Failures  int
}

type action string

const (
	actionReplaced  action = "replaced"
	actionCompleted action = "completed"
	actionCancelled action = "cancelled"
)

type Service struct {
	store   Store
	content Content
	log     *zap.Logger
}

func NewService(store Store, content Content, log *zap.Logger) *Service {
	if log == nil {
		log = zap.NewNop()
	}
	return &Service{
		store:   store,
		content: content,
		log:     log,
	}
}

func (s *Service) Pass(ctx context.Context, now time.Time) (Stats, error) {
	var stats Stats
	var cursor *domain.RunScanCursor
	var passErr error
	through := now.Add(-MinimumAge)
	for {
		page, err := s.store.ScanUnfinishedRuns(ctx, domain.RunScanParams{
			CreatedThrough: through,
			After:          cursor,
			Limit:          domain.MaxRunScanBatch,
		})
		if err != nil {
			return stats, errors.Join(passErr, err)
		}
		if len(page.Runs) == 0 {
			return stats, passErr
		}
		targets := make([]domain.Target, len(page.Runs))
		for i, candidate := range page.Runs {
			targets[i] = candidate.Target
		}
		states, err := s.content.States(ctx, targets)
		if err != nil {
			return stats, errors.Join(passErr, err)
		}
		if err = validateStates(targets, states); err != nil {
			return stats, errors.Join(passErr, err)
		}
		for _, state := range states {
			stats.Scanned++
			outcome, err := s.reconcile(ctx, state, now)
			if ctx.Err() != nil {
				return stats, errors.Join(passErr, ctx.Err())
			}
			if isLocalRunError(err) {
				s.log.Error(
					"reconciliation skipped damaged run",
					zap.String("run_id", state.RunID.String()),
					zap.String("reason", localErrorReason(err)),
				)
				stats.Failures++
				passErr = errors.Join(passErr, err)
				continue
			}
			if err != nil {
				stats.Failures++
				return stats, errors.Join(passErr, err)
			}
			switch outcome {
			case actionReplaced:
				stats.Replaced++
			case actionCompleted:
				stats.Completed++
			case actionCancelled:
				stats.Cancelled++
			}
		}
		if page.Next == nil {
			return stats, passErr
		}
		cursor = page.Next
	}
}

func (s *Service) reconcile(ctx context.Context, state State, now time.Time) (action, error) {
	var result action
	err := s.store.WithinTransaction(ctx, func(ctx context.Context, tx Transaction) error {
		run, err := tx.LockRun(ctx, state.RunID)
		if err != nil {
			return err
		}
		result, err = decide(ctx, tx, run, state, now)
		return err
	})
	if err == nil || isRoutineError(err) {
		return result, nil
	}
	return "", err
}

func decide(
	ctx context.Context,
	tx Transaction,
	run domain.Run,
	state State,
	now time.Time,
) (action, error) {
	if run.ItemID() != state.ItemID || run.Generation() != state.Generation {
		return "", ErrInvalidStates
	}
	if run.State() == domain.RunCompleted || run.State() == domain.RunCancelled {
		return "", nil
	}
	if state.Status == Obsolete || state.Status == NotFound {
		if _, err := tx.CancelRun(ctx, run.ID(), now); err != nil {
			return "", err
		}
		return actionCancelled, cancelJobs(ctx, tx, run)
	}
	if state.Receipt != nil {
		if err := tx.CompleteReconciled(ctx, run.ID(), *state.Receipt, now); err != nil {
			return "", err
		}
		return actionCompleted, cancelJobs(ctx, tx, run)
	}
	return repair(ctx, tx, run, now)
}

func repair(ctx context.Context, tx Transaction, run domain.Run, now time.Time) (action, error) {
	phase, oldID := reference(run)
	if phase == domain.PhaseExtract && run.FetchAttempts() >= domain.MaxFetchAttempts {
		changed, err := tx.SaveExhaustedFetchResult(ctx, run.ID(), oldID, uuid.New(), now)
		if err != nil || !changed {
			return "", err
		}
		stored, err := tx.GetResult(ctx, run.ID())
		if err != nil {
			return "", err
		}
		jobID, err := tx.InsertDelivery(ctx, run.ID())
		if err != nil {
			return "", err
		}
		return actionReplaced, tx.BindRecoveredDeliveryJob(ctx, run.ID(), stored.ID, stored.Hash, jobID)
	}
	if err := tx.LockJobReplacement(ctx, run.ID(), phase, oldID); err != nil {
		return "", err
	}
	var jobID int64
	var err error
	if phase == domain.PhaseExtract {
		jobID, err = tx.InsertExtract(ctx, run.ID())
	} else {
		jobID, err = tx.InsertDelivery(ctx, run.ID())
	}
	if err != nil {
		return "", err
	}
	return actionReplaced, tx.ReplaceJob(ctx, run.ID(), phase, oldID, jobID, now)
}

func reference(run domain.Run) (domain.Phase, int64) {
	if run.State() == domain.RunPending {
		return domain.PhaseExtract, run.ExtractJobID()
	}
	return domain.PhaseDeliver, run.DeliveryJobID()
}

func cancelJobs(ctx context.Context, tx Transaction, run domain.Run) error {
	for _, ref := range []struct {
		phase domain.Phase
		id    int64
	}{
		{domain.PhaseExtract, run.ExtractJobID()},
		{domain.PhaseDeliver, run.DeliveryJobID()},
	} {
		if ref.id > 0 {
			if err := tx.CancelJob(ctx, run.ID(), ref.phase, ref.id); err != nil {
				return err
			}
		}
	}
	return nil
}

func validateStates(targets []domain.Target, states []State) error {
	if len(states) != len(targets) {
		return ErrInvalidStates
	}
	for i, state := range states {
		validStatus := state.Status == Current || state.Status == Obsolete || state.Status == NotFound
		if state.Target != targets[i] || !validStatus || (state.Status != Current && state.Receipt != nil) {
			return ErrInvalidStates
		}
		if state.Receipt != nil {
			validOutcome := state.Receipt.Outcome == domain.OutcomeReady || state.Receipt.Outcome == domain.OutcomeFailed
			if state.Receipt.ID == uuid.Nil() || !validOutcome {
				return ErrInvalidStates
			}
		}
	}
	return nil
}

func isRoutineError(err error) bool {
	return errors.Is(err, domain.ErrJobRunnable) ||
		errors.Is(err, domain.ErrStaleExecution) ||
		errors.Is(err, domain.ErrStaleAttempt) ||
		errors.Is(err, domain.ErrRunCancelled)
}

func isLocalRunError(err error) bool {
	return errors.Is(err, domain.ErrInvalidRun) ||
		errors.Is(err, domain.ErrInvalidAttempt) ||
		errors.Is(err, domain.ErrInvalidResult) ||
		errors.Is(err, domain.ErrCorruptResult) ||
		errors.Is(err, domain.ErrResultConflict) ||
		errors.Is(err, domain.ErrInvalidNativeJobIdentity)
}

func localErrorReason(err error) string {
	switch {
	case errors.Is(err, domain.ErrCorruptResult):
		return "corrupt_result"
	case errors.Is(err, domain.ErrResultConflict):
		return "result_conflict"
	case errors.Is(err, domain.ErrInvalidNativeJobIdentity):
		return "invalid_job"
	default:
		return "invalid_run"
	}
}
