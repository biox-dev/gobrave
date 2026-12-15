# analysis node duration seconds

`analysis_nodes`（`types.AnalysisNode`）新增 `duration_seconds` 列，记录节点本次
运行的耗时（秒）。

- 由调度器在节点进入终态时写入：只取容器实例的 `started_at ->
  finished_at`（真实运行时长），没有容器实例或起止时间时记为 `0`。
- 节点重跑 / 重试 / 重置为 pending / ready 时清零。
- 历史数据、未运行过或未结束的节点保持默认值 `0`。
