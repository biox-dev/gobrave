# drop container pending status

`go_container_instance.status` 不再保留 `*_pending` 中转态：入队时直接把实例
置为目标进行态（`creating` / `recreating` / `starting` / `stopping` /
`deleting`），worker 消费请求时做同态迁移（只补领域事件，不再改写状态）。

历史数据回填：把仍停留在旧 pending 状态的行映射到对应的进行态，避免升级后
FSM 不认识旧状态导致迁移失败。

- `mysql.sql`
- `postgres.sql`
- `sqlite.sql`
