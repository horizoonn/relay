package postgres

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	platformpg "github.com/horizoonn/relay/platform/pkg/postgres"

	"github.com/horizoonn/relay/delivery/internal/domain"
)

const (
	advisoryLockItem              = 8101
	advisoryLockClientRegister    = 8102
	advisoryLockLifecycleQuaran   = 8103
	maxLifecycleQuarantineRecords = 1000
	retentionBatchSize            = 1000
	lifecycleRetention            = 30 * 24 * time.Hour
	defaultOperationTimeout       = 5 * time.Second
)

type Repository struct {
	executor         platformpg.ExecutorFunc
	operationTimeout time.Duration
}

func NewRepository(executor platformpg.ExecutorFunc, operationTimeout time.Duration) *Repository {
	if operationTimeout <= 0 {
		operationTimeout = defaultOperationTimeout
	}
	return &Repository{
		executor:         executor,
		operationTimeout: operationTimeout,
	}
}

func (r *Repository) withTimeout(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, r.operationTimeout)
}

func (r *Repository) txWithTimeout(ctx context.Context) (context.Context, context.CancelFunc, error) {
	if err := platformpg.RequireTransaction(ctx, r.executor); err != nil {
		return nil, nil, err
	}
	opCtx, cancel := r.withTimeout(ctx)
	return opCtx, cancel, nil
}

func found(err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.ErrNotFound
	}
	return err
}
