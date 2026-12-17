# analysis node script / io_schema md5

`types.AnalysisNode` 的指纹字段调整：

- `command_md5` 重命名为 `script_md5`（只计算脚本主文件 `MainFile` 的 MD5；`run.sh` 由它生成，不再参与摘要）。
- 新增 `io_schema_md5`（只计算 `io_schema.json` 的 MD5）。
- `params_md5` 只计算 `params.json` 的 MD5（不再混入 `io_schema.json`）。

缓存复用比较时 `params_md5` 与 `io_schema_md5` 作为整体判断（任一变化都视为 params 变化）。

顺序：停旧二进制 -> 执行 DDL -> 启动新二进制。
