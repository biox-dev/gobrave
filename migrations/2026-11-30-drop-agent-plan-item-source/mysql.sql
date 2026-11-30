-- Drop the deprecated agent_plan_items.source / source_id columns (MySQL).
-- Plan items no longer reference session resources.
ALTER TABLE agent_plan_items
    DROP COLUMN source,
    DROP COLUMN source_id;
