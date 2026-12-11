package postgres

import (
	"context"
	"errors"
)

func (r *Repository) CheckHandoff(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, r.operationTimeout)
	defer cancel()
	var ready bool
	err := r.pool.QueryRow(ctx, `SELECT NOT current_setting('transaction_read_only')::boolean
		AND has_schema_privilege(current_user, 'processing', 'USAGE')
		AND has_sequence_privilege(current_user, 'processing.river_job_id_seq', 'USAGE')
		AND (SELECT bool_and(has_table_privilege(current_user, relation, privilege))
		     FROM (VALUES ('processing.inbox'), ('processing.runs'),
		                  ('processing.cancellations'), ('processing.results'),
		                  ('processing.river_job')) AS relations(relation)
		     CROSS JOIN (VALUES ('SELECT'), ('INSERT'), ('UPDATE'), ('DELETE')) AS privileges(privilege))`).Scan(&ready)
	if err != nil {
		return err
	}
	if !ready {
		return errors.New("durable handoff unavailable")
	}
	return nil
}
