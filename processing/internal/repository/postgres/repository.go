package postgres

import (
	"context"
	"fmt"
	"time"
	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/horizoonn/relay/processing/internal/domain"
	"github.com/horizoonn/relay/processing/internal/repository/riverqueue"
)

type Repository struct {
	pool             *pgxpool.Pool
	queue            *riverqueue.Queue
	operationTimeout time.Duration
}

func NewRepository(pool *pgxpool.Pool, queue *riverqueue.Queue, operationTimeout time.Duration) *Repository {
	return &Repository{
		pool:             pool,
		queue:            queue,
		operationTimeout: operationTimeout,
	}
}

type Tx struct {
	tx   pgx.Tx
	repo *Repository
}

func (r *Repository) WithTx(tx pgx.Tx) *Tx {
	return &Tx{tx: tx, repo: r}
}

func (r *Repository) WithinTransaction(ctx context.Context, fn func(context.Context, *Tx) error) error {
	ctx, cancel := context.WithTimeout(ctx, 2*r.operationTimeout)
	defer cancel()
	return pgx.BeginTxFunc(ctx, r.pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		return fn(ctx, r.WithTx(tx))
	})
}

func (r *Repository) WithinReadOnlyTransaction(ctx context.Context, fn func(context.Context, *Tx) error) error {
	ctx, cancel := context.WithTimeout(ctx, r.operationTimeout)
	defer cancel()
	return pgx.BeginTxFunc(ctx, r.pool, pgx.TxOptions{
		IsoLevel:   pgx.ReadCommitted,
		AccessMode: pgx.ReadOnly,
	}, func(tx pgx.Tx) error {
		return fn(ctx, r.WithTx(tx))
	})
}

type TxStore[T any] struct {
	*Repository
	narrow func(*Tx) T
}

func NewTxStore[T any](repo *Repository, narrow func(*Tx) T) TxStore[T] {
	return TxStore[T]{
		Repository: repo,
		narrow:     narrow,
	}
}

func (s TxStore[T]) WithinTransaction(ctx context.Context, fn func(context.Context, T) error) error {
	return s.Repository.WithinTransaction(ctx, func(ctx context.Context, tx *Tx) error {
		return fn(ctx, s.narrow(tx))
	})
}

// Lock order: item advisory -> application run -> native River job.
func (t *Tx) lockItem(ctx context.Context, itemID uuid.UUID) error {
	_, err := t.tx.Exec(ctx, `SELECT pg_advisory_xact_lock(7102,hashtext($1))`, itemID.String())
	return err
}

func (t *Tx) checkRunCancellation(ctx context.Context, run domain.Run) error {
	if run.State() == domain.RunCancelled {
		return domain.ErrRunCancelled
	}
	var cancelled bool
	if err := t.tx.QueryRow(
		ctx,
		`SELECT EXISTS(SELECT 1 FROM processing.cancellations WHERE item_id=$1 AND deleted_generation >= $2)`,
		run.ItemID(),
		run.Generation(),
	).Scan(&cancelled); err != nil {
		return fmt.Errorf("check processing cancellation: %w", err)
	}
	if cancelled {
		return domain.ErrRunCancelled
	}
	return nil
}
