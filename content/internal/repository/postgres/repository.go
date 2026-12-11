package postgres

import (
	"context"
	"database/sql"
	"time"
	"uuid"

	"github.com/jackc/pgx/v5/pgtype"

	platformpg "github.com/horizoonn/relay/platform/pkg/postgres"

	"github.com/horizoonn/relay/content/internal/domain"
)

type Repository struct {
	executor         platformpg.ExecutorFunc
	operationTimeout time.Duration
}

func NewRepository(executor platformpg.ExecutorFunc, operationTimeout time.Duration) *Repository {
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
	ctx, cancel := context.WithTimeout(ctx, r.operationTimeout)
	return ctx, cancel, nil
}

func nullableString(value string) sql.NullString {
	return sql.NullString{
		String: value,
		Valid:  value != "",
	}
}

func nullableTime(value time.Time) sql.NullTime {
	return sql.NullTime{
		Time:  value,
		Valid: !value.IsZero(),
	}
}

func nullableUUID(value uuid.UUID) pgtype.UUID {
	return pgtype.UUID{
		Bytes: [16]byte(value),
		Valid: value != uuid.Nil(),
	}
}

func limitationsToStrings(values []domain.ProcessingLimitation) []string {
	result := make([]string, len(values))
	for i, v := range values {
		result[i] = string(v)
	}
	return result
}

func stringsToLimitations(values []string) []domain.ProcessingLimitation {
	result := make([]domain.ProcessingLimitation, len(values))
	for i, v := range values {
		result[i] = domain.ProcessingLimitation(v)
	}
	return result
}
