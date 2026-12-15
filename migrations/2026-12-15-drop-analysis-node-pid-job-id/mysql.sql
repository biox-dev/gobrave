-- Drop unused pid / job_id columns (MySQL).
ALTER TABLE analysis_nodes
  DROP COLUMN pid,
  DROP COLUMN job_id;

ALTER TABLE nextflow
  DROP COLUMN job_id;
