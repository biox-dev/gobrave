-- Drop unused pid / job_id columns (SQLite).
ALTER TABLE analysis_nodes DROP COLUMN pid;
ALTER TABLE analysis_nodes DROP COLUMN job_id;
ALTER TABLE nextflow DROP COLUMN job_id;
