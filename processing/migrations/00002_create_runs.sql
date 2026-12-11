-- +goose Up

CREATE TABLE processing.runs (
    run_id UUID PRIMARY KEY,
    item_id UUID NOT NULL,
    generation BIGINT NOT NULL,
    operation TEXT NOT NULL,
    state TEXT NOT NULL,
    extract_job_id BIGINT,
    delivery_job_id BIGINT,
    attempt_no BIGINT NOT NULL DEFAULT 0,
    attempt_token UUID,
    attempt_phase TEXT,
    execution_job_id BIGINT,
    execution_attempt SMALLINT,
    execution_attempted_at TIMESTAMPTZ,
    operation_started BOOLEAN NOT NULL DEFAULT FALSE,
    fetch_attempts INTEGER NOT NULL DEFAULT 0,
    delivery_attempts BIGINT NOT NULL DEFAULT 0,
    result_id UUID,
    result_hash BYTEA,
    result_outcome TEXT,
    created_at TIMESTAMPTZ NOT NULL,
    updated_at TIMESTAMPTZ NOT NULL,
    completed_at TIMESTAMPTZ,
    CONSTRAINT runs_target_uq UNIQUE (item_id,generation,operation),
    CONSTRAINT runs_identity_chk CHECK (
        run_id <> '00000000-0000-0000-0000-000000000000'::UUID
        AND item_id <> '00000000-0000-0000-0000-000000000000'::UUID
    ),
    CONSTRAINT runs_generation_chk CHECK (generation > 0),
    CONSTRAINT runs_operation_chk CHECK (operation = 'extract_web'),
    CONSTRAINT runs_state_chk CHECK (state IN ('pending','result_pending','completed','cancelled')),
    CONSTRAINT runs_job_id_chk CHECK (
        (extract_job_id IS NULL OR extract_job_id > 0)
        AND (delivery_job_id IS NULL OR delivery_job_id > 0)
    ),
    CONSTRAINT runs_attempt_shape_chk CHECK (
        (attempt_no >= 0 AND attempt_token IS NULL AND attempt_phase IS NULL
         AND execution_job_id IS NULL AND execution_attempt IS NULL AND execution_attempted_at IS NULL)
        OR (attempt_no > 0 AND attempt_token IS NOT NULL
            AND attempt_token <> '00000000-0000-0000-0000-000000000000'::UUID
            AND attempt_phase IS NOT NULL AND attempt_phase IN ('extract','deliver')
            AND execution_job_id IS NOT NULL AND execution_job_id > 0
            AND execution_attempt IS NOT NULL AND execution_attempt > 0
            AND execution_attempted_at IS NOT NULL
            AND ((attempt_phase = 'extract' AND extract_job_id IS NOT NULL AND execution_job_id = extract_job_id)
              OR (attempt_phase = 'deliver' AND delivery_job_id IS NOT NULL AND execution_job_id = delivery_job_id)))
    ),
    CONSTRAINT runs_counters_chk CHECK (
        fetch_attempts BETWEEN 0 AND 3 AND delivery_attempts >= 0
        AND (NOT operation_started OR (attempt_no > 0 AND attempt_token IS NOT NULL AND attempt_phase IS NOT NULL AND
             ((attempt_phase = 'extract' AND fetch_attempts > 0)
               OR (attempt_phase = 'deliver' AND delivery_attempts > 0))))
    ),
    CONSTRAINT runs_result_shape_chk CHECK (
        (result_id IS NULL AND result_hash IS NULL AND result_outcome IS NULL AND state <> 'result_pending')
        OR (result_id IS NOT NULL AND result_id <> '00000000-0000-0000-0000-000000000000'::UUID
            AND result_hash IS NOT NULL AND octet_length(result_hash) = 32
            AND result_outcome IS NOT NULL AND result_outcome IN ('ready','failed') AND state <> 'pending')
    ),
    CONSTRAINT runs_delivery_shape_chk CHECK (
        (delivery_job_id IS NULL OR result_id IS NOT NULL)
        AND (attempt_phase IS DISTINCT FROM 'deliver' OR result_id IS NOT NULL)
    ),
    CONSTRAINT runs_time_shape_chk CHECK (
        updated_at >= created_at
        AND ((state IN ('completed','cancelled')) = (completed_at IS NOT NULL))
        AND (completed_at IS NULL OR completed_at >= created_at)
    )
);

CREATE INDEX runs_unfinished_idx ON processing.runs (created_at,run_id)
    WHERE state NOT IN ('completed','cancelled');
CREATE INDEX runs_retention_idx ON processing.runs (completed_at,run_id)
    WHERE state IN ('completed','cancelled');

-- +goose Down
DROP TABLE processing.runs;
