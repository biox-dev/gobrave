-- Session resource types now live on the session itself.
-- Order: stop the old binary -> run this DDL -> start the new binary.

ALTER TABLE pipeline_components
  ADD COLUMN session_id BIGINT NOT NULL DEFAULT 0,
  ADD INDEX idx_pipeline_components_session_id (session_id);

ALTER TABLE pipeline_components_relation
  ADD COLUMN session_id BIGINT NOT NULL DEFAULT 0,
  ADD INDEX idx_pipeline_components_relation_session_id (session_id);

ALTER TABLE analysis_nodes
  ADD COLUMN session_id BIGINT NOT NULL DEFAULT 0,
  ADD INDEX idx_analysis_nodes_session_id (session_id);

ALTER TABLE nextflow
  ADD COLUMN session_id BIGINT NOT NULL DEFAULT 0,
  ADD INDEX idx_nextflow_session_id (session_id);

ALTER TABLE t_project_report
  ADD COLUMN session_id BIGINT NOT NULL DEFAULT 0,
  ADD INDEX idx_t_project_report_session_id (session_id);

ALTER TABLE agent_plans
  ADD COLUMN session_id BIGINT NOT NULL DEFAULT 0,
  ADD INDEX idx_agent_plans_session_id (session_id);

ALTER TABLE agent_sessions
  ADD COLUMN resources JSON NULL;

DROP TABLE IF EXISTS agent_session_resources;
