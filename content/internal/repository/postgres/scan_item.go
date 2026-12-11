package postgres

import (
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"time"
	"uuid"

	"github.com/jackc/pgx/v5"

	"github.com/horizoonn/relay/content/internal/domain"
	"github.com/horizoonn/relay/content/internal/usecase"
	itemusecase "github.com/horizoonn/relay/content/internal/usecase/item"
)

const itemColumns = `id, owner_id, source_type, original_url, normalized_url, source_text,
	display_title, review_status, created_at, updated_at, last_captured_at, kept_at, later_at`

type itemRow struct {
	id                uuid.UUID
	ownerID           uuid.UUID
	sourceType        string
	originalURL       sql.NullString
	normalizedURL     sql.NullString
	normalizedURLHash []byte
	sourceText        sql.NullString
	displayTitle      sql.NullString
	reviewStatus      string
	createdAt         time.Time
	updatedAt         time.Time
	lastCapturedAt    time.Time
	keptAt            sql.NullTime
	laterAt           sql.NullTime
}

func itemFromDomain(item domain.Item) (itemRow, error) {
	if err := item.Validate(); err != nil {
		return itemRow{}, err
	}

	source := item.Source()
	row := itemRow{
		id:             item.ID(),
		ownerID:        item.OwnerID(),
		sourceType:     string(source.Type),
		reviewStatus:   string(item.ReviewStatus()),
		createdAt:      item.CreatedAt(),
		updatedAt:      item.UpdatedAt(),
		lastCapturedAt: item.LastCapturedAt(),
	}
	if source.Type == domain.SourceURL {
		row.originalURL = sql.NullString{String: source.OriginalURL, Valid: true}
		row.normalizedURL = sql.NullString{String: source.NormalizedURL, Valid: true}
		hash := sha256.Sum256([]byte(source.NormalizedURL))
		row.normalizedURLHash = hash[:]
	} else {
		row.sourceText = sql.NullString{String: source.Text, Valid: true}
	}
	if item.DisplayTitle() != "" {
		row.displayTitle = sql.NullString{String: item.DisplayTitle(), Valid: true}
	}
	if keptAt, ok := item.KeptAt(); ok {
		row.keptAt = sql.NullTime{Time: keptAt, Valid: true}
	}
	if laterAt, ok := item.LaterAt(); ok {
		row.laterAt = sql.NullTime{Time: laterAt, Valid: true}
	}
	return row, nil
}

func (i *itemRow) scan(row pgx.Row) error {
	return row.Scan(i.scanTargets()...)
}

func (i *itemRow) scanTargets() []any {
	return []any{
		&i.id, &i.ownerID, &i.sourceType, &i.originalURL, &i.normalizedURL,
		&i.sourceText, &i.displayTitle, &i.reviewStatus, &i.createdAt,
		&i.updatedAt, &i.lastCapturedAt, &i.keptAt, &i.laterAt,
	}
}

func (i *itemRow) toDomain() (domain.Item, error) {
	state := domain.ItemState{
		ID:      i.id,
		OwnerID: i.ownerID,
		Source: domain.Source{
			Type:          domain.SourceType(i.sourceType),
			OriginalURL:   i.originalURL.String,
			NormalizedURL: i.normalizedURL.String,
			Text:          i.sourceText.String,
		},
		DisplayTitle:   i.displayTitle.String,
		ReviewStatus:   domain.ReviewStatus(i.reviewStatus),
		CreatedAt:      i.createdAt,
		UpdatedAt:      i.updatedAt,
		LastCapturedAt: i.lastCapturedAt,
	}
	if i.keptAt.Valid {
		state.KeptAt = &i.keptAt.Time
	}
	if i.laterAt.Valid {
		state.LaterAt = &i.laterAt.Time
	}
	return domain.RestoreItem(state)
}

func scanItem(row pgx.Row, action string) (domain.Item, error) {
	var stored itemRow
	if err := stored.scan(row); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return domain.Item{}, itemusecase.ErrItemNotFound
		}
		return domain.Item{}, fmt.Errorf("%s: %w", action, err)
	}
	record, err := stored.toDomain()
	if err != nil {
		return domain.Item{}, fmt.Errorf("restore item (%s): %w", action, err)
	}
	return record, nil
}

type summaryRow struct {
	processingViewRow
	id             uuid.UUID
	sourceType     string
	originalURL    sql.NullString
	sourceText     sql.NullString
	displayTitle   sql.NullString
	keptAt         sql.NullTime
	reviewStatus   string
	createdAt      time.Time
	updatedAt      time.Time
	lastCapturedAt time.Time
	sortAt         time.Time
}

func (s *summaryRow) scan(row pgx.Row) error {
	return row.Scan(s.scanTargets()...)
}

func (s *summaryRow) scanTargets() []any {
	return append([]any{
		&s.id, &s.sourceType, &s.originalURL, &s.sourceText,
		&s.displayTitle, &s.keptAt, &s.reviewStatus, &s.createdAt, &s.updatedAt,
		&s.lastCapturedAt, &s.sortAt,
	}, s.processingViewRow.scanTargets()...)
}

func (s *summaryRow) toSummary() usecase.ItemSummary {
	preview := s.sourceText.String
	if s.sourceType == string(domain.SourceURL) {
		preview = s.originalURL.String
	}
	runes := []rune(preview)
	truncated := len(runes) > 512
	if truncated {
		preview = string(runes[:512])
	}
	return usecase.ItemSummary{
		ID:               s.id,
		Processing:       s.toProcessing(),
		Enrichment:       s.toEnrichment(),
		SourceType:       domain.SourceType(s.sourceType),
		DisplayTitle:     s.displayTitle.String,
		Preview:          preview,
		PreviewTruncated: truncated,
		ReviewStatus:     domain.ReviewStatus(s.reviewStatus),
		Keep:             s.keptAt.Valid,
		CreatedAt:        s.createdAt,
		UpdatedAt:        s.updatedAt,
		LastCapturedAt:   s.lastCapturedAt,
	}
}

type detailRow struct {
	itemRow
	processingViewRow
	plainText sql.NullString
}

func (d *detailRow) scan(row pgx.Row) error {
	targets := append(d.itemRow.scanTargets(), d.processingViewRow.scanTargets()...)
	return row.Scan(append(targets, &d.plainText)...)
}

func (d *detailRow) toDetail() (usecase.ItemDetail, error) {
	item, err := d.toDomain()
	if err != nil {
		return usecase.ItemDetail{}, err
	}
	return usecase.ItemDetail{
		Item:       item,
		Processing: d.toProcessing(),
		Enrichment: d.toEnrichment(),
		PlainText:  d.plainText.String,
	}, nil
}

type searchRow struct {
	summaryRow
	tier int32
}

func (r *searchRow) scan(row pgx.Row) error {
	return row.Scan(append(r.scanTargets(), &r.tier)...)
}
