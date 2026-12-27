UPDATE processing.results AS s
SET rejection_count = 0, quarantined_at = NULL
FROM processing.runs AS r
WHERE s.result_id = :'result_id'::uuid
  AND s.quarantined_at IS NOT NULL
  AND r.run_id = s.run_id AND r.result_id = s.result_id
  AND r.state = 'result_pending'
RETURNING s.run_id, s.result_id;
