package postgres

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

var ErrTransactionRequired = errors.New("PostgreSQL transaction is required")

func RequireTransaction(ctx context.Context, executor ExecutorFunc) error {
	if executor == nil {
		return ErrTransactionRequired
	}
	if _, ok := executor(ctx).(pgx.Tx); !ok {
		return ErrTransactionRequired
	}
	return nil
}

type Executor interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
	Query(context.Context, string, ...any) (pgx.Rows, error)
	QueryRow(context.Context, string, ...any) pgx.Row
}

type ExecutorFunc func(context.Context) Executor

type TxManager struct {
	pool *pgxpool.Pool
}

type txKey struct {
	manager *TxManager
}

func NewTxManager(pool *pgxpool.Pool) *TxManager {
	return &TxManager{
		pool: pool,
	}
}

func (m *TxManager) WithinTransaction(ctx context.Context, fn func(context.Context) error) error {
	if m.txFromContext(ctx) != nil {
		return fn(ctx)
	}
	err := pgx.BeginFunc(ctx, m.pool, func(tx pgx.Tx) error {
		return fn(m.contextWithTx(ctx, tx))
	})
	if err != nil {
		return fmt.Errorf("execute PostgreSQL transaction: %w", err)
	}
	return nil
}

func (m *TxManager) Executor(ctx context.Context) Executor {
	if tx := m.txFromContext(ctx); tx != nil {
		return tx
	}
	return m.pool
}

func (m *TxManager) txFromContext(ctx context.Context) pgx.Tx {
	tx, _ := ctx.Value(txKey{manager: m}).(pgx.Tx)
	return tx
}

func (m *TxManager) contextWithTx(ctx context.Context, tx pgx.Tx) context.Context {
	return context.WithValue(ctx, txKey{manager: m}, tx)
}
