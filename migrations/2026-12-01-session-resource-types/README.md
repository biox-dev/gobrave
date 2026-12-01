# Session resource types live on the session

`agent_session_resources` (the session ↔ resource association table) was removed.
The session now stores the **resource types** it produced directly on
`agent_sessions.resources` (JSON array of strings, e.g.
`["plan","analysis_node","project_report"]`). The frontend uses this list to
decide which result panels to show; it does not need per-resource link rows.

Each resource also records the Agent session that created it, so panels can show
only the current session's resources (`session_id = 0` means "created manually
in the UI" and is never shown in a session panel):

- `pipeline_components.session_id` (scripts)
- `pipeline_components_relation.session_id` (workflows)
- `analysis_nodes.session_id`
- `nextflow.session_id` (analysis runs)
- `t_project_report.session_id`
- `agent_plans.session_id`

Resource types are **not** removed automatically when a resource is deleted;
manual add/remove of resource types will be implemented later.

GORM `AutoMigrate` adds the columns but never drops tables, so run the DDL below
once. Order: stop the old binary -> run the DDL -> start the new binary.

- `mysql.sql`
- `postgres.sql`
- `sqlite.sql`
