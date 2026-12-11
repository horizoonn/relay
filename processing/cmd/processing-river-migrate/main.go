package main

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"
	"github.com/riverqueue/river/rivermigrate"

	"github.com/horizoonn/relay/processing/internal/repository/riverqueue"
)

func main() {
	if err := run(); err != nil {
		_, _ = io.WriteString(os.Stderr, "Processing River migration failed\n")
		os.Exit(1)
	}
}

func run() error {
	parent, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithTimeout(parent, 2*time.Minute)
	defer cancel()
	dsn := os.Getenv("GOOSE_DBSTRING")
	if dsn == "" || len(os.Args) != 1 {
		return errors.New("explicit migration DSN and no arguments required")
	}
	config, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return err
	}
	config.MaxConns = 2
	config.ConnConfig.ConnectTimeout = 5 * time.Second
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		return err
	}
	defer pool.Close()
	guard, err := pool.Acquire(ctx)
	if err != nil {
		return err
	}
	defer guard.Release()
	if _, lockErr := guard.Exec(ctx, `SELECT pg_advisory_lock(7105,1)`); lockErr != nil {
		return lockErr
	}
	defer func() {
		cleanup, cancelCleanup := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancelCleanup()
		_ = guard.Conn().Close(cleanup)
	}()
	migrator, err := rivermigrate.New(riverpgxv5.New(pool), &rivermigrate.Config{
		Schema: riverqueue.Schema,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		return err
	}
	_, err = migrator.Migrate(ctx, rivermigrate.DirectionUp, nil)
	return err
}
