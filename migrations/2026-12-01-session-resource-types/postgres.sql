-- Session resource types now live on the session itself.
-- Order: stop the old binary -> run this DDL -> start the new binary.

ALTER TABLE pipeline_components
  ADD COLUMN IF NOT EXISTS session_id BIGINT NOT NULL DEFAULT 0;
CREATE INDEX IF NOT EXISTS idx_pipeline_components_session_id ON pipeline_components (session_id);

ALTER TABLE pipeline_components_relation
  ADD COLUMN IF NOT EXISTS session_id BIGINT NOT NULL DEFAULT 0;
CREATE INDEX IF NOT EXISTS idx_pipeline_components_relation_session_id ON pipeline_components_relation (session_id);

ALTER TABLE analysis_nodes
  ADD COLUMN IF NOT EXISTS session_id BIGINT NOT NULL DEFAULT 0;
CREATE INDEX IF NOT EXISTS idx_analysis_nodes_session_id ON analysis_nodes (session_id);

ALTER TABLE nextflow
  ADD COLUMN IF NOT EXISTS session_id BIGINT NOT NULL DEFAULT 0;
CREATE INDEX IF NOT EXISTS idx_nextflow_session_id ON nextflow (session_id);

ALTER TABLE t_project_report
  ADD COLUMN IF NOT EXISTS session_id BIGINT NOT NULL DEFAULT 0;
CREATE INDEX IF NOT EXISTS idx_t_project_report_session_id ON t_project_report (session_id);

ALTER TABLE agent_plans
  ADD COLUMN IF NOT EXISTS session_id BIGINT NOT NULL DEFAULT 0;
CREATE INDEX IF NOT EXISTS idx_agent_plans_session_id ON agent_plans (session_id);

ALTER TABLE agent_sessions
  ADD COLUMN IF NOT EXISTS resources JSONB NOT NULL DEFAULT '[]'::jsonb;

DROP TABLE IF EXISTS agent_session_resources;
