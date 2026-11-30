# Drop `agent_plan_items.source` / `agent_plan_items.source_id`

计划节点不再引用会话资源：`types.PlanItem` 移除了 `Source` / `SourceID` 字段，
`PlanSource` 类型及其校验逻辑一并删除。计划现在只保存步骤结构（标题 / 摘要 / 父子 /
排序）与执行状态，不再保存「来源类型 + 资源 ID」。

前端计划详情面板也不再生效来源标签；`create_plan` / `update_plan` /
`get_plan` 的工具入参与返回值不再包含 `source` / `source_id`。

GORM `AutoMigrate` never drops columns, so remove them explicitly:

- `mysql.sql`
- `postgres.sql`
- `sqlite.sql`

Order: stop the old binary -> run the DDL -> start the new binary.

Both columns are nullable / defaulted, so binaries that still write them and binaries
that ignore them can coexist during a rolling restart; the only visible effect is that
new rows no longer carry a resource reference.
