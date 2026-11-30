-- Drop the deprecated agent_plan_items.source / source_id columns (SQLite >= 3.35).
-- Plan items no longer reference session resources.
ALTER TABLE agent_plan_items DROP COLUMN source;
ALTER TABLE agent_plan_items DROP COLUMN source_id;
