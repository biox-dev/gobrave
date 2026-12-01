# Move the dataset-file relation onto `go_file.dataset_id`

`types.DatasetFile` (the `go_dataset_file` join table) was removed. The
Dataset <-> File relation is now **1:N** and lives directly on the file:
`go_file.dataset_id` points at the owning dataset (`0` = not attached to any
dataset, e.g. a DAG node output).

Every code path was updated accordingly:

- `AddFileToDataset` / `UploadFileToDataset` / `CreateDatasetDir` set
  `go_file.dataset_id` instead of inserting a join row.
- The batch directory importer writes `dataset_id` on new rows and claims an
  unbound row with the same path; a row owned by another dataset is not reused.
- `ListDatasetFiles` and the project file list read the files through
  `go_file.dataset_id` (`go_project_dataset -> go_dataset -> go_file`).
- `ExistsFileByPathInDataset` now queries `go_file.dataset_id + go_file.path`.
- The `/data/dataset-file/create`, `/get`, `/delete` and `/list` endpoints were
  removed together with the join-table type. `/data/dataset-file/add-file` and
  `/data/dataset-file/upload` remain (they only create/update `go_file` rows).
- Deleting a dataset un-binds its files (`dataset_id = 0`) but keeps the file
  rows, matching the old behavior of deleting only the join rows.

GORM `AutoMigrate` never drops tables, never copies data and never rewrites an
existing many-to-many table, so run the DDL below once to add the column,
backfill it and drop the obsolete table.

**Data loss caveat:** the old table allowed a file to be bound to many datasets.
The 1:N model can keep only one, so the migration keeps the smallest
`dataset_id` per file and the other bindings are lost when the table is dropped.
Inspect them before migrating:

```sql
SELECT file_id, COUNT(*) AS datasets
FROM go_dataset_file
GROUP BY file_id
HAVING COUNT(*) > 1;
```

Order: stop the old binary -> run the DDL -> start the new binary. Older
binaries still read `go_dataset_file`, so do not roll back the binary after
dropping the table without re-creating and restoring it first.

- `mysql.sql`
- `postgres.sql`
- `sqlite.sql`
