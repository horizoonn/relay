package postgres

import (
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"time"
	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/horizoonn/relay/content/internal/domain"
	"github.com/horizoonn/relay/content/internal/usecase"
	"github.com/horizoonn/relay/content/internal/usecase/capture"
	"github.com/horizoonn/relay/content/internal/usecase/processing"
)

const processingReadColumns = `
	p.run_id, p.generation, p.state, p.outcome, p.limitations, p.error_code,
	e.run_id, e.generation, e.result_id, e.title, e.description, e.site_name, e.author,
	e.image_url, e.favicon_url, e.canonical_url, e.published_at,
	e.metadata_available, e.body_available, e.text_truncated, e.limitations,
	e.extractor_version, e.processed_at`

const processingReadJoins = `
	LEFT JOIN content.item_processing p ON p.item_id = i.id
	LEFT JOIN content.item_enrichments e ON e.item_id = i.id`

type processingViewRow struct {
	runID                 *uuid.UUID
	generation            sql.NullInt64
	state                 sql.NullString
	outcome               sql.NullString
	limitations           []string
	errorCode             sql.NullString
	enrichmentRunID       *uuid.UUID
	enrichmentGeneration  sql.NullInt64
	resultID              *uuid.UUID
	title                 sql.NullString
	description           sql.NullString
	siteName              sql.NullString
	author                sql.NullString
	imageURL              sql.NullString
	faviconURL            sql.NullString
	canonicalURL          sql.NullString
	publishedAt           sql.NullTime
	metadataAvailable     sql.NullBool
	bodyAvailable         sql.NullBool
	textTruncated         sql.NullBool
	enrichmentLimitations []string
	extractorVersion      sql.NullString
	processedAt           sql.NullTime
}

func (v *processingViewRow) scanTargets() []any {
	return []any{
		&v.runID, &v.generation, &v.state, &v.outcome, &v.limitations, &v.errorCode,
		&v.enrichmentRunID, &v.enrichmentGeneration, &v.resultID, &v.title, &v.description,
		&v.siteName, &v.author, &v.imageURL, &v.faviconURL, &v.canonicalURL, &v.publishedAt,
		&v.metadataAvailable, &v.bodyAvailable, &v.textTruncated, &v.enrichmentLimitations,
		&v.extractorVersion, &v.processedAt,
	}
}

func (v *processingViewRow) toProcessing() *usecase.ProcessingView {
	if v.runID == nil {
		return nil
	}
	return &usecase.ProcessingView{
		RunID:       *v.runID,
		Generation:  v.generation.Int64,
		State:       domain.ProcessingState(v.state.String),
		Outcome:     domain.ProcessingOutcome(v.outcome.String),
		Limitations: stringsToLimitations(v.limitations),
		ErrorCode:   domain.ProcessingErrorCode(v.errorCode.String),
	}
}

func (v *processingViewRow) toEnrichment() *usecase.EnrichmentSummary {
	if v.enrichmentRunID == nil {
		return nil
	}
	return &usecase.EnrichmentSummary{
		RunID:      *v.enrichmentRunID,
		Generation: v.enrichmentGeneration.Int64,
		ResultID:   *v.resultID,
		Metadata: domain.EnrichmentMetadata{
			Title:        v.title.String,
			Description:  v.description.String,
			SiteName:     v.siteName.String,
			Author:       v.author.String,
			ImageURL:     v.imageURL.String,
			FaviconURL:   v.faviconURL.String,
			CanonicalURL: v.canonicalURL.String,
			PublishedAt:  v.publishedAt.Time,
		},
		Coverage: domain.EnrichmentCoverage{
			MetadataAvailable: v.metadataAvailable.Bool,
			BodyAvailable:     v.bodyAvailable.Bool,
			TextTruncated:     v.textTruncated.Bool,
		},
		Limitations:      stringsToLimitations(v.enrichmentLimitations),
		ExtractorVersion: v.extractorVersion.String,
		ProcessedAt:      v.processedAt.Time,
	}
}

type processingIntentRow struct {
	itemID           uuid.UUID
	runID            uuid.UUID
	generation       int64
	state            string
	attemptNo        int64
	attemptToken     pgtype.UUID
	attemptPhase     sql.NullString
	outcome          sql.NullString
	limitations      []string
	errorCode        sql.NullString
	resultID         pgtype.UUID
	resultHash       []byte
	snapshotDecision sql.NullString
	requestedAt      time.Time
	startedAt        sql.NullTime
	completedAt      sql.NullTime
}

func processingIntentFromDomain(intent domain.ProcessingIntent) (processingIntentRow, error) {
	if err := intent.Validate(); err != nil {
		return processingIntentRow{}, err
	}
	s := intent.State()
	stored := processingIntentRow{
		itemID:           s.ItemID,
		runID:            s.RunID,
		generation:       s.Generation,
		state:            string(s.Status),
		attemptNo:        s.AttemptNo,
		attemptToken:     nullableUUID(s.AttemptToken),
		attemptPhase:     nullableString(string(s.AttemptPhase)),
		outcome:          nullableString(string(s.Outcome)),
		limitations:      limitationsToStrings(s.Limitations),
		errorCode:        nullableString(string(s.ErrorCode)),
		resultID:         nullableUUID(s.ResultID),
		snapshotDecision: nullableString(string(s.SnapshotDecision)),
		requestedAt:      s.RequestedAt,
		startedAt:        nullableTime(s.StartedAt),
		completedAt:      nullableTime(s.CompletedAt),
	}
	if s.ResultID != uuid.Nil() {
		stored.resultHash = s.ResultHash[:]
	}
	return stored, nil
}

func (s *processingIntentRow) scan(row pgx.Row) error {
	return row.Scan(
		&s.itemID, &s.runID, &s.generation, &s.state, &s.attemptNo, &s.attemptToken,
		&s.attemptPhase, &s.outcome, &s.limitations, &s.errorCode, &s.resultID, &s.resultHash,
		&s.snapshotDecision, &s.requestedAt, &s.startedAt, &s.completedAt,
	)
}

func (s *processingIntentRow) toDomain() (domain.ProcessingIntent, error) {
	state := domain.ProcessingIntentState{
		ItemID:           s.itemID,
		RunID:            s.runID,
		Generation:       s.generation,
		Status:           domain.ProcessingState(s.state),
		AttemptNo:        s.attemptNo,
		AttemptPhase:     domain.ProcessingPhase(s.attemptPhase.String),
		Outcome:          domain.ProcessingOutcome(s.outcome.String),
		Limitations:      stringsToLimitations(s.limitations),
		ErrorCode:        domain.ProcessingErrorCode(s.errorCode.String),
		SnapshotDecision: domain.SnapshotDecision(s.snapshotDecision.String),
		RequestedAt:      s.requestedAt,
	}
	if s.attemptToken.Valid {
		state.AttemptToken = uuid.UUID(s.attemptToken.Bytes)
	}
	if s.resultID.Valid {
		if len(s.resultHash) != sha256.Size {
			return domain.ProcessingIntent{}, errors.New("invalid stored result hash size")
		}
		state.ResultID = uuid.UUID(s.resultID.Bytes)
		copy(state.ResultHash[:], s.resultHash)
	} else if len(s.resultHash) != 0 {
		return domain.ProcessingIntent{}, errors.New("stored result hash without result identity")
	}
	if s.startedAt.Valid {
		state.StartedAt = s.startedAt.Time
	}
	if s.completedAt.Valid {
		state.CompletedAt = s.completedAt.Time
	}
	return domain.RestoreProcessingIntent(state)
}

type enrichmentSnapshotRow struct {
	itemID            uuid.UUID
	runID             uuid.UUID
	generation        int64
	resultID          uuid.UUID
	title             sql.NullString
	description       sql.NullString
	siteName          sql.NullString
	author            sql.NullString
	imageURL          sql.NullString
	faviconURL        sql.NullString
	canonicalURL      sql.NullString
	publishedAt       sql.NullTime
	plainText         sql.NullString
	metadataAvailable bool
	bodyAvailable     bool
	textTruncated     bool
	limitations       []string
	extractorVersion  string
	processedAt       time.Time
}

func enrichmentSnapshotFromDomain(snapshot domain.EnrichmentSnapshot) (enrichmentSnapshotRow, error) {
	if err := snapshot.Validate(); err != nil {
		return enrichmentSnapshotRow{}, err
	}
	r := snapshot.Result
	m := r.Metadata
	return enrichmentSnapshotRow{
		itemID:            snapshot.ItemID,
		runID:             snapshot.RunID,
		generation:        snapshot.Generation,
		resultID:          snapshot.ResultID,
		title:             nullableString(m.Title),
		description:       nullableString(m.Description),
		siteName:          nullableString(m.SiteName),
		author:            nullableString(m.Author),
		imageURL:          nullableString(m.ImageURL),
		faviconURL:        nullableString(m.FaviconURL),
		canonicalURL:      nullableString(m.CanonicalURL),
		publishedAt:       nullableTime(m.PublishedAt),
		plainText:         nullableString(r.PlainText),
		metadataAvailable: r.Coverage.MetadataAvailable,
		bodyAvailable:     r.Coverage.BodyAvailable,
		textTruncated:     r.Coverage.TextTruncated,
		limitations:       limitationsToStrings(r.Limitations),
		extractorVersion:  r.ExtractorVersion,
		processedAt:       snapshot.ProcessedAt,
	}, nil
}

func (s *enrichmentSnapshotRow) scan(row pgx.Row) error {
	return row.Scan(
		&s.itemID, &s.runID, &s.generation, &s.resultID, &s.title, &s.description, &s.siteName, &s.author,
		&s.imageURL, &s.faviconURL, &s.canonicalURL, &s.publishedAt, &s.plainText,
		&s.metadataAvailable, &s.bodyAvailable, &s.textTruncated, &s.limitations, &s.extractorVersion, &s.processedAt,
	)
}

func (s *enrichmentSnapshotRow) toDomain() (domain.EnrichmentSnapshot, error) {
	metadata := domain.EnrichmentMetadata{
		Title:        s.title.String,
		Description:  s.description.String,
		SiteName:     s.siteName.String,
		Author:       s.author.String,
		ImageURL:     s.imageURL.String,
		FaviconURL:   s.faviconURL.String,
		CanonicalURL: s.canonicalURL.String,
	}
	if s.publishedAt.Valid {
		metadata.PublishedAt = s.publishedAt.Time
	}
	return domain.NewEnrichmentSnapshot(s.itemID, s.runID, s.generation, s.resultID, domain.ProcessingResult{
		Outcome:   domain.ProcessingOutcomeReady,
		Metadata:  metadata,
		PlainText: s.plainText.String,
		Coverage: domain.EnrichmentCoverage{
			MetadataAvailable: s.metadataAvailable,
			BodyAvailable:     s.bodyAvailable,
			TextTruncated:     s.textTruncated,
		},
		Limitations:      stringsToLimitations(s.limitations),
		ExtractorVersion: s.extractorVersion,
	}, s.processedAt)
}

type processingStateRow struct {
	itemID           uuid.UUID
	runID            *uuid.UUID
	generation       sql.NullInt64
	state            sql.NullString
	attemptNo        sql.NullInt64
	resultID         *uuid.UUID
	resultHash       []byte
	outcome          sql.NullString
	snapshotDecision sql.NullString
}

func (s *processingStateRow) scan(row pgx.Row) error {
	return row.Scan(
		&s.itemID, &s.runID, &s.generation, &s.state, &s.attemptNo,
		&s.resultID, &s.resultHash, &s.outcome, &s.snapshotDecision,
	)
}

func (s *processingStateRow) toRecord() (processing.StateRecord, error) {
	record := processing.StateRecord{ItemID: s.itemID}
	if s.runID == nil {
		return record, nil
	}
	record.RunID = *s.runID
	record.Generation = s.generation.Int64
	record.State = domain.ProcessingState(s.state.String)
	record.CurrentAttemptNo = s.attemptNo.Int64
	if s.resultID != nil {
		if len(s.resultHash) != sha256.Size {
			return processing.StateRecord{}, fmt.Errorf("%w: invalid terminal hash", domain.ErrInvalidProcessingState)
		}
		record.Receipt = &processing.TerminalReceipt{
			ResultID:         *s.resultID,
			ResultHash:       [sha256.Size]byte(s.resultHash),
			Outcome:          domain.ProcessingOutcome(s.outcome.String),
			SnapshotDecision: domain.SnapshotDecision(s.snapshotDecision.String),
		}
	}
	return record, nil
}

type processingRetryReceiptRow struct {
	itemID             uuid.UUID
	fingerprintVersion int16
	fingerprint        []byte
	runID              pgtype.UUID
	generation         sql.NullInt64
	outcome            sql.NullString
}

func (s *processingRetryReceiptRow) scan(row pgx.Row) error {
	return row.Scan(&s.itemID, &s.fingerprintVersion, &s.fingerprint, &s.runID, &s.generation, &s.outcome)
}

func (s *processingRetryReceiptRow) toDomain() (domain.ProcessingRetryReceipt, error) {
	if len(s.fingerprint) != sha256.Size {
		return domain.ProcessingRetryReceipt{}, errors.New("invalid stored Retry fingerprint size")
	}
	r := domain.ProcessingRetryReceipt{
		ItemID:             s.itemID,
		FingerprintVersion: s.fingerprintVersion,
	}
	copy(r.Fingerprint[:], s.fingerprint)
	if s.runID.Valid {
		r.RunID = uuid.UUID(s.runID.Bytes)
	}
	if s.generation.Valid {
		r.Generation = s.generation.Int64
	}
	if s.outcome.Valid {
		r.Outcome = domain.ProcessingRetryOutcome(s.outcome.String)
	}
	return r, nil
}

type idempotencyRow struct {
	fingerprintVersion int16
	fingerprint        []byte
	itemID             pgtype.UUID
	outcome            sql.NullString
}

func (r *idempotencyRow) scan(row pgx.Row) error {
	return row.Scan(&r.fingerprintVersion, &r.fingerprint, &r.itemID, &r.outcome)
}

func (r *idempotencyRow) toRecord() (capture.IdempotencyRecord, error) {
	var record capture.IdempotencyRecord
	if len(r.fingerprint) != len(record.Fingerprint) {
		return record, errors.New("invalid stored fingerprint size")
	}
	record.FingerprintVersion = r.fingerprintVersion
	copy(record.Fingerprint[:], r.fingerprint)
	if r.itemID.Valid {
		record.ItemID = uuid.UUID(r.itemID.Bytes)
	}
	if r.outcome.Valid {
		record.Outcome = capture.Outcome(r.outcome.String)
	}
	return record, nil
}
