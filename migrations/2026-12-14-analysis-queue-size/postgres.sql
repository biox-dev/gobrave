ALTER TABLE nextflow
  ADD COLUMN IF NOT EXISTS queue_size INTEGER NOT NULL DEFAULT 10;

UPDATE nextflow SET queue_size = 10 WHERE queue_size IS NULL OR queue_size <= 0;
