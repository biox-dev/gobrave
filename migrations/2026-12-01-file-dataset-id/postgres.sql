-- Move the Dataset <-> File relation from the go_dataset_file join table onto
-- go_file.dataset_id. Dataset -> File is now 1:N: a file belongs to at most one
-- dataset (0 = not attached to any dataset).
--
-- Order: stop the old binary -> run this DDL -> start the new binary.

-- 1) Add the new column and its index.
ALTER TABLE go_file ADD COLUMN dataset_id BIGINT NOT NULL DEFAULT 0;
CREATE INDEX idx_go_file_dataset_id ON go_file (dataset_id);

-- 2) Backfill from the old join table. A file that was bound to more than one
-- dataset keeps the smallest dataset_id; the new 1:N model cannot represent the
-- other bindings and they are dropped together with the table in step 3.
UPDATE go_file f
SET dataset_id = bound.dataset_id
FROM (
  SELECT file_id, MIN(dataset_id) AS dataset_id
  FROM go_dataset_file
  GROUP BY file_id
) bound
WHERE bound.file_id = f.id
  AND f.dataset_id = 0;

-- 3) Drop the obsolete join table.
DROP TABLE go_dataset_file;
