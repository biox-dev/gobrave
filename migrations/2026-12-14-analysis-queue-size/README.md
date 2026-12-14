# analysis queue size

`nextflow`（`types.AnalysisWorkflow`）新增 `queue_size` 列，表示单个分析流程
同时处于 `submitted/running/stopping` 的节点上限（流程级队列），不影响容器层的
全局并发额度 `create_queue_max_concurrency`。

- 默认值 `10`：字段为空/0 时由 `AnalysisWorkflow.EffectiveQueueSize()` 回落到 10。
- 历史分析行回填为默认值 10。
