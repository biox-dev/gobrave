-- Drop unused pid / job_id columns (PostgreSQL).
ALTER TABLE analysis_nodes
  DROP COLUMN IF EXISTS pid,
  DROP COLUMN IF EXISTS job_id;

ALTER TABLE nextflow
  DROP COLUMN IF EXISTS job_id;
