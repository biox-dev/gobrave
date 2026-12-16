-- Drop legacy store path_name and component store_id columns (PostgreSQL).
ALTER TABLE store DROP COLUMN IF EXISTS path_name;

ALTER TABLE pipeline_components DROP COLUMN IF EXISTS store_id;
ALTER TABLE pipeline_components_relation DROP COLUMN IF EXISTS store_id;
