package postgres

import (
	"context"
	"errors"
	"fmt"
	"uuid"

	"github.com/jackc/pgx/v5"

	"github.com/horizoonn/relay/content/internal/domain"
	"github.com/horizoonn/relay/content/internal/usecase"
)

func (r *Repository) GetEnrichmentSnapshot(
	ctx context.Context,
	itemID uuid.UUID,
) (domain.EnrichmentSnapshot, error) {
	ctx, cancel := r.withTimeout(ctx)
	defer cancel()

	const query = `
		SELECT item_id, run_id, generation, result_id, title, description, site_name,
			author, image_url, favicon_url, canonical_url, published_at, plain_text,
			metadata_available, body_available, text_truncated, limitations,
			extractor_version, processed_at
		FROM content.item_enrichments
		WHERE item_id = $1
	`
	var stored enrichmentSnapshotRow
	if err := stored.scan(r.executor(ctx).QueryRow(ctx, query, itemID)); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return domain.EnrichmentSnapshot{}, usecase.ErrEnrichmentSnapshotNotFound
		}
		return domain.EnrichmentSnapshot{}, fmt.Errorf("query enrichment snapshot: %w", err)
	}
	snapshot, err := stored.toDomain()
	if err != nil {
		return domain.EnrichmentSnapshot{}, fmt.Errorf("restore enrichment snapshot: %w", err)
	}
	return snapshot, nil
}

func (r *Repository) SaveEnrichmentSnapshot(
	ctx context.Context,
	snapshot domain.EnrichmentSnapshot,
) error {
	ctx, cancel := r.withTimeout(ctx)
	defer cancel()

	const query = `
		INSERT INTO content.item_enrichments (
			item_id, run_id, generation, result_id, title, description, site_name,
			author, image_url, favicon_url, canonical_url, published_at, plain_text,
			metadata_available, body_available, text_truncated, limitations,
			extractor_version, processed_at
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19)
		ON CONFLICT (item_id) DO UPDATE SET
			run_id = EXCLUDED.run_id,
			generation = EXCLUDED.generation,
			result_id = EXCLUDED.result_id,
			title = EXCLUDED.title,
			description = EXCLUDED.description,
			site_name = EXCLUDED.site_name,
			author = EXCLUDED.author,
			image_url = EXCLUDED.image_url,
			favicon_url = EXCLUDED.favicon_url,
			canonical_url = EXCLUDED.canonical_url,
			published_at = EXCLUDED.published_at,
			plain_text = EXCLUDED.plain_text,
			metadata_available = EXCLUDED.metadata_available,
			body_available = EXCLUDED.body_available,
			text_truncated = EXCLUDED.text_truncated,
			limitations = EXCLUDED.limitations,
			extractor_version = EXCLUDED.extractor_version,
			processed_at = EXCLUDED.processed_at
	`
	s, err := enrichmentSnapshotFromDomain(snapshot)
	if err != nil {
		return fmt.Errorf("prepare enrichment snapshot: %w", err)
	}
	_, err = r.executor(ctx).Exec(
		ctx,
		query,
		s.itemID,
		s.runID,
		s.generation,
		s.resultID,
		s.title,
		s.description,
		s.siteName,
		s.author,
		s.imageURL,
		s.faviconURL,
		s.canonicalURL,
		s.publishedAt,
		s.plainText,
		s.metadataAvailable,
		s.bodyAvailable,
		s.textTruncated,
		s.limitations,
		s.extractorVersion,
		s.processedAt,
	)
	if err != nil {
		return fmt.Errorf("save enrichment snapshot: %w", err)
	}
	return nil
}
