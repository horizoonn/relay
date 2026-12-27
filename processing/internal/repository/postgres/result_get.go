package postgres

import (
	"bytes"
	"context"
	"fmt"
	"uuid"

	"github.com/horizoonn/relay/processing/internal/domain"
)

func (t *Tx) GetResult(ctx context.Context, runID uuid.UUID) (domain.StoredResult, error) {
	ctx, cancel := context.WithTimeout(ctx, t.repo.operationTimeout)
	defer cancel()
	var stored domain.StoredResult
	var schema int
	var quarantined bool
	var payload, hash, receiptHash []byte
	var receiptID uuid.UUID
	var outcome domain.Outcome
	err := t.tx.QueryRow(
		ctx,
		`
			SELECT r.run_id, r.result_id, r.schema_version, r.payload, r.payload_hash,
				r.created_at, r.quarantined_at IS NOT NULL, j.result_id, j.result_hash, j.result_outcome
			FROM processing.results r
			JOIN processing.runs j USING (run_id)
			WHERE r.run_id = $1
		`,
		runID,
	).Scan(
		&stored.RunID,
		&stored.ID,
		&schema,
		&payload,
		&hash,
		&stored.CreatedAt,
		&quarantined,
		&receiptID,
		&receiptHash,
		&outcome,
	)
	if err != nil {
		return domain.StoredResult{}, fmt.Errorf("read processing result: %w", err)
	}
	if schema != 1 || stored.ID != receiptID || !bytes.Equal(hash, receiptHash) {
		return domain.StoredResult{}, domain.ErrCorruptResult
	}
	if quarantined {
		return domain.StoredResult{}, domain.ErrResultQuarantined
	}
	result, err := DecodeResult(payload, hash)
	if err != nil || result.Outcome != outcome {
		return domain.StoredResult{}, domain.ErrCorruptResult
	}
	stored.Result = result
	copy(stored.Hash[:], hash)
	return stored, nil
}
