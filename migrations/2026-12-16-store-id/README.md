# Store 业务 ID（`store.store_id`）与目录简化

`types.Store.StoreID`（string）保存对应组件的 `workflow_id` / `script_id`，
store 目录固定为 `storage.base_dir/store/<store_id>`；
`types.Store.PathName`、`types.Script.StoreID`、`types.Workflow.StoreID` 已删除。

- 新增列 `store.store_id`（AutoMigrate 自动补齐字段与索引）。
- 本迁移删除旧列：`store.path_name`、`pipeline_components.store_id`、
  `pipeline_components_relation.store_id`（AutoMigrate 不会删除列）。

顺序：停旧二进制 -> 执行 DDL -> 启动新二进制。
