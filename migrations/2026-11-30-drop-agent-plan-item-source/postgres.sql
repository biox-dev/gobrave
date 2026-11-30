-- Drop the deprecated agent_plan_items.source / source_id columns (PostgreSQL).
-- Plan items no longer reference session resources.
ALTER TABLE agent_plan_items
    DROP COLUMN IF EXISTS source,
    DROP COLUMN IF EXISTS source_id;
