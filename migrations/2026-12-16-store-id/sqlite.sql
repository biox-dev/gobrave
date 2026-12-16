-- Drop legacy store path_name and component store_id columns (SQLite).
ALTER TABLE store DROP COLUMN path_name;

ALTER TABLE pipeline_components DROP COLUMN store_id;
ALTER TABLE pipeline_components_relation DROP COLUMN store_id;
