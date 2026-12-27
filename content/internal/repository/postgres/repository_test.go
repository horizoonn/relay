package postgres_test

import (
	"context"
	"errors"
	"testing"
	"time"
	"uuid"

	platformpg "github.com/horizoonn/relay/platform/pkg/postgres"

	"github.com/horizoonn/relay/content/internal/domain"
	contentpg "github.com/horizoonn/relay/content/internal/repository/postgres"
	"github.com/horizoonn/relay/content/internal/usecase"
	"github.com/horizoonn/relay/content/internal/usecase/capture"
	"github.com/horizoonn/relay/content/internal/usecase/republish"
)

func TestTransactionalOperationsRejectAutocommit(t *testing.T) {
	t.Parallel()
	nilExec := func(context.Context) platformpg.Executor { return nil }
	repo := contentpg.NewRepository(nilExec, time.Second)

	ctx := t.Context()
	for _, call := range []func() error{
		func() error { _, err := repo.GetForUpdate(ctx, uuid.New(), uuid.New()); return err },
		func() error { _, err := repo.FindByNormalizedURL(ctx, uuid.New(), "https://example.com/"); return err },
		func() error { _, err := repo.GetProcessingItemForUpdate(ctx, uuid.New()); return err },
		func() error { _, err := repo.GetProcessingIntentForUpdate(ctx, uuid.New()); return err },
		func() error { _, _, err := repo.Claim(ctx, capture.ClaimParams{}); return err },
		func() error { return repo.Complete(ctx, capture.CompleteParams{}) },
		func() error {
			_, _, err := repo.ClaimProcessingRetry(ctx, usecase.ProcessingRetryClaim{})
			return err
		},
		func() error {
			return repo.CompleteProcessingRetry(ctx, uuid.New(), "key", domain.ProcessingRetryReceipt{})
		},
		func() error { _, err := repo.LockRepublishItem(ctx, uuid.New()); return err },
		func() error {
			_, err := repo.ClaimRepublish(ctx, republish.Target{}, time.Now(), time.Now())
			return err
		},
	} {
		if err := call(); !errors.Is(err, platformpg.ErrTransactionRequired) {
			t.Fatal("autocommit call accepted", err)
		}
	}
}
