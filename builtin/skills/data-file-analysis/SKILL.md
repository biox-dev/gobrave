---
name: data-file-analysis
description: 用户只给出数据文件（@file:<id>）并要求完成某个分析时的入口技能：先 list_project_scripts 盘点项目脚本 + get_file 看文件内容；有可用脚本则用 get_script 读其 README（脚本使用方法、参数说明、示例 request_param）直接组织参数建节点运行（节点名必填，必须是有意义的中文或英文，建议带输入文件名与分析内容，多组比较时再加组名前缀，如 gene_count_A_vs_B_DEG 或 基因计数_组A_vs_组B差异分析），README 为空或不可用时才用 get_script 的 files 参数读 script_file 与 io_schema 正文；再 decide 用 create_analysis_node_script 渲染跑结果。没有可用脚本则 ask_user 让用户在 create_analysis_node_job 与 create_script 之间选。包含工作流（workflow）运行规范与 request_param 生成规范：用 @workflow:<id> 或要求用某流程跑时，先 get_workflow 读 readme_content 组织参数（顶层键仅 node_type=input 输入节点的 input.name、脚本节点未连接输入写 nodes.<node_id>.<input_name>、FileSelect 传文件 ID 不传路径、analysis_name 走单独入参），再 create_analysis_workflow 建运行，然后 run_analysis_workflow 提交运行（默认阻塞；可传 async=true 后用 wait_task），失败用 update_analysis_workflow / run_analysis_workflow 迭代，不要拆成多个节点脚本逐个跑。用户拖入数据文件说「帮我分析这个数据」且未指定脚本，或要求运行 / 重跑某个工作流时使用。
---

# 数据文件驱动的分析入口

**适用场景**：用户消息里只有 `@file:<id>` 引用（可能多个）+ 一句分析需求（如「帮我做差异分析」
「这个数据做个 PCA」「分析一下这个表」），**没有指定用哪个脚本、也没说怎么建节点**。

本技能的唯一下场是让分析真正跑起来：要么复用已有脚本，要么由用户选择创建方式后再推进，
不允许在「只查了一下」「只写了个脚本」的状态下收尾。

目标链路（**四步，尽量两轮工具调用完成**）：

~~~text
list_project_scripts（脚本清单）  +  get_file（文件内容）        ← 首轮并行
        ↓ 找到匹配脚本
get_script（readme_content = 脚本使用方法）
        ↓ README 为空 / 不可用
用 get_script files=[script_file,io_schema] 读正文（兜底才读）
        ↓
create_analysis_node_script(request_param)  →  run_analysis_node  →  出结果
~~~

> 用户消息里带 `@workflow:<id>`、说「用这个流程 / 工作流跑」，或需要跑一条已编排好的多节点
> DAG 时，**不用走上面的脚本链路**，直接看「五、工作流运行规范与参数生成规范」：
> `get_workflow` 读 `readme_content` → 组织 `request_param` → `create_analysis_workflow`。

---

## 零、四条硬规则（违反即返工）

### 1. 首轮只并行两件事，且必须同一轮发出

`list_project_scripts` + `get_file` **必须在同一个 function_calls 块里并行发出**，
禁止「先 list → 等返回 → 再读文件 → 等返回」这种串行试探。

- 首轮**不要**同时 `head` io_schema.json 或 `grep` 脚本主体：`get_script` 的 `readme_content`
  通常已包含参数说明与示例 request_param，直接读 README 比翻脚本更快、更省。
- 只有 README 缺失 / 不可用时，才在后续轮次补 `head io_schema.json` 与
  用 `get_script`（`files=["script_file"]`）读到正文后检查 `params$`（python 用 `params[`）。

### 2. README 优先，脚本体是兜底

`get_script` 一次返回 `script_name` / `description` / `readme_file` / `readme_content` /
`script_file_path` / `io_schema_path` / `container_template_id`。**先看 `readme_content`**：

- **可用**（非空，且能看到参数说明、输入要求或 `request_param` 示例）→ 直接据此组织参数建节点，
  **不要再读 io_schema、也不要 grep 脚本**。
- **不可用**（空、只有标题一行、或没写清参数）→ 才用 `get_script`（`files=["io_schema","script_file"]`）读两份正文，
  搞清楚必须提供哪些键，然后再建节点。

顺手把「README 不可用」当成待改进项：跑完后建议用户（或直接）给该脚本补 README，
下次同类需求就只需 `get_script` 一轮。

### 3. 先跑后查：建节点前不做数据体检

第一次 `create_analysis_node_script` / `create_analysis_node_job` 之前，**禁止**用 `awk` / `sort | uniq -d` /
`cut | sort -u` 之类命令体检数据（查重名基因、空值、唯一性、分组取值分布……）。
`get_file` 给出的列名 + 前几行足够判断数据能否支撑需求，参数按列名直接给，
让脚本自己去碰数据；**跑不通再查**，且优先看 `log_path` 里的真实报错定位，不要做事前「预防性」扫描。

### 4. 脚本自扛：`make.unique` 类问题由脚本兜住，不靠事前检查

表达矩阵里基因名重复是常态，不要因为「可能有重名」就停下来体检或追问用户：

- 脚本里对基因名走 `make.unique()`（R）等去重即可，不要为此加拦截或直接报错退出；
- 需要稳定标识时**重名回退 `gene_id`**（如 `ifelse(duplicated(gene_name), gene_id, gene_name)`），
  保证行名唯一后继续往下跑；
- 空值 / 缺失同理：脚本里 `drop_na()` / `na.omit()` 兜住，或让下游直接报错，再按 `log` 定向修。

原则：能被脚本一行兜住的问题，不要升级成一次数据体检或一次追问。

### 5. 节点名必填且必须是有意义的中文或英文

`create_analysis_node_script` 的 `name` **必填**，且必须是能说明本次分析的有意义名称（中文或英文），
不允许留空，也不要用 `node1` / `analysis` 这类无意义名称。建议写成
**`<输入文件名去扩展名>_<分析命名>`**（如 `gene_count_A_vs_B`），或直接使用可读的中文
（如 `基因计数_组A_vs_组B差异分析`），让同一脚本在不同数据上的节点在列表里一眼可辨。
若**有可能存在多组比较**（≥3 组、或同一数据要跑多组两两比较），必须在文件名后**加上组名前缀**再接分析命名，
格式为 **`<输入文件名去扩展名>_<组名>_<分析命名>`**（组名用 `A_vs_B` 或 `组A_组B` 形式），
如 `gene_count_A_vs_B_DEG`、`gene_count_A_vs_C_DEG`，避免多组比较的节点名互相撞车、无法分辨。
文件名取 `get_file` 的 `file_name`，多个输入时取主数据文件名。这条对
`create_analysis_node_job` 同样适用（命令型任务节点命名也必须是有意义的中文或英文）。

---

## 一、第一轮：盘点脚本 + 读文件

同一轮并行发出两个调用：

1. `list_project_scripts`（不带参数，项目取自当前会话的激活项目）→ 全部脚本的
   `script_id` / `script_name` / `description` / `script_type` / `script_file_path` / `io_schema_path`。
   **不得跳过这一步直接 `create_script` 或 `create_analysis_node_job`。**
2. `get_file`，`file_id` 取 `@file:<id>` 冒号后的数字（多个文件就逐个读）→
   `file_name` / `file_path`（后续作为节点输入的真实路径）/ `format` / 列名与预览行。

用列名 / 取值确认数据能否支撑用户的需求；**输入文件路径一律用返回的 `file_path`**，
不要用 `find` 扫描工作区猜路径。

若需求涉及分组（实验组 / 对照组、处理 / 未处理等）而分组列或组含义不明确，
先按 `analysis-script-authoring` 技能的「生物分组不明确时必须先 ask_user」提问，
把真实候选列名与取值写进问题里（仅用于向用户提问；写进脚本、README、io_schema 示例时一律脱敏）。

---

## 二、判断有没有可用脚本

看三件事，缺一不可：

| 判断项 | 依据 |
| --- | --- |
| 分析目的 | 脚本 `description` / `script_name` 是否就是要做的分析（差异分析、PCA、富集、多样性…） |
| 数据适配 | 脚本 README / `io_schema_path` 的 inputs 是否能承接该文件类型（表格 / 矩阵 / VCF / 表达矩阵…） |
| 参数可给定 | 用户已提供或可从数据推出的参数是否满足必填项 |

- 有匹配 → 走「三、已有匹配脚本」。
- 没有（含 `total=0`）→ 走「四、没有可用脚本」：**用 `ask_user` 问用户选哪种创建方式**。
- 只有一个大致相关、但明显做不了该分析的脚本（如要做富集却只有 PCA 脚本）→ 视为「没有可用脚本」。
- 多个脚本同时匹配时，取 `description` 与需求最贴合的一个；仍无法区分时用 `ask_user` 让用户选
  （`single_choice`，option 的 `label` 用「脚本名 — 描述」，`value` 用 `script_id`）。
- **不要制造重复脚本**：能复用已有脚本时，不要再建一个功能相同的新脚本。

---

## 三、已有匹配脚本：`get_script` → 组织参数 → 建节点

### 1. `get_script(script_id)` 拿使用方法

一次拿全 `readme_content`（使用方法）/ `io_schema_path` / `script_file_path` / `container_template_id`。

### 2. 按 README 组织 `request_param`

README 里通常会写明：输入数据要求、参数表（键 / 类型 / 说明）、**可直接复制的示例 request_param**、
产物说明。照抄示例、把文件 ID 与样本名换成当前数据的即可。

组织参数时必须遵守：

- 键 = `io_schema` `inputs[].name`，**再叠加 README / 脚本里声明的未声明扁平键**
  （如 `__gene_sig_type` / `__gene_sig_threshold` / `__gene_effect_threshold`）。
  这类复合控件落成的扁平键**不会**由 `gene: {sig_type: ...}` 对象自动展开，漏给会直接报
  `argument is of length zero`。
- `analysis_name` **不是** request_param 键：系统生成节点 `params.json` 时会自动注入
  （独立脚本 = 节点名 `AnalysisNode.Name`，流程脚本 = 流程名 `AnalysisWorkflow.Name`），
  不要写进 request_param；脚本可直接读 `params.analysis_name` 作产物文件名前缀（文件名建议把空格替换为 `_`）。
- `FileSelect` 的 `file` 填 **`@file:<id>` 冒号后的文件 ID 字符串**（不是 path，path 由后端解析进
  `params.<name>.path`），对象形态见 `analysis-io-schema-spec`；
- 数字 / 布尔用原生 JSON 类型，`BaseTextAreaNum` 用逗号分隔字符串；
- 文本控件（如火山图标题 / 分析名称）不硬编码模板默认值，按本次比较内容填写。

### 3. README 不可用时才读脚本内部

用 `get_script`（`files=["io_schema","script_file"]`）直接读 io_schema 的 inputs 与脚本正文，
检查 `params$`（qmd / R）或 `params[`（python）确认 params.json 必须提供哪些键。
不要凭脚本名或经验发明参数名。

### 4. 建节点并运行

```
create_analysis_node_script(
  script_id: "<匹配到的脚本 ID>",
  name: "<有意义的中文或英文节点名，如 基因计数_组A_vs_组B差异分析；多组比较时带组名前缀>",
  request_param: <按上面组织好的参数>
)  →  得到 analysis_node_id
run_analysis_node(analysis_node_id: "<上一步返回的 analysis_node_id>")
```

**`name` 必填且必须有意义**：用能说明本次分析的中文或英文名称（如 `基因计数_组A_vs_组B差异分析`、
`gene_count_A_vs_B`）。建议以输入文件名前缀开头：取 `get_file` 返回的 `file_name` 去掉扩展名
（如 `gene_count.xls` → `gene_count`），后面接分析命名，用 `_` 连接，
例如 `gene_count_A_vs_B`、`tpm_matrix_PCA`。多个输入文件时用主数据（表达矩阵 /
变异表）的文件名；文件名过长或含空格 / 特殊字符时先规整成下划线形式。
**有可能多组比较时（≥3 组，或同一数据要跑多组两两比较）必须加组名前缀**：
格式为 `<输入文件名>_<组名>_<分析命名>`，组名取比较的两组（`A_vs_B` / `组A_组B`），
每组比较的节点名都带自己的组名，如 `gene_count_A_vs_B_DEG`、`gene_count_A_vs_C_DEG`。
不要留空、不要只用分析名（如 `A_vs_B`）或脚本名当节点名，也不要用 `node1` 这类无意义名称。
> 节点名可以用本次用户数据的真实项目 / 样本信息（那是用户自己的项目）；但写进脚本、README、
> io_schema 的**示例**一律脱敏成泛化名（见 `analysis-script-authoring` 开头「数据脱敏」）。

- `create_analysis_node_script` 只创建节点，不运行；建完调用 `run_analysis_node` 运行并返回 status / success / log。
  大文件可加大 `run_analysis_node` 的 `timeout_seconds`；需要后台执行时传 `async=true` 后用 `wait_task` / `get_task`。
- 同一脚本多次比较：每次建独立节点、各给不同的 `name`（**必须带组名前缀**，如
  `gene_count_A_vs_B_DEG` / `gene_count_A_vs_C_DEG`）；独立脚本的 `analysis_name` 自动等于节点 `name`，
  产物文件名互不覆盖；这些互不依赖的节点可以在同一轮并行发出。

### 5. 失败迭代

`success=false` 或带 `error`：先读 `log_path` 定位原因；
**参数写错用 `build_analysis_node_params` 改参数后重跑**，不要为此新建脚本或新节点；
脚本逻辑错才用 `update_script`（`file=script_file`）改脚本后 `run_analysis_node`。

### 6. 汇报

`success=true` 且产物符合脚本 `outputs` 后，向用户汇报：节点名称 / ID、工作目录、
产物路径（`output/` 下文件）、结果要点（行数、显著条目数、主要结论），必要时提示可继续做的下游分析。

---

## 四、没有可用脚本：先问用户，再按选择推进

用 `ask_user` 提问（一次问清，不要反复打断用户），把两种方式的差异讲明白：

- `questions[0].id` 用 `analysis_mode`，`type` 用 `single_choice`，至少给两个 option：
  - `label`: 「命令型任务节点（create_analysis_node_job）」，
    `value`: `agent_analysis`，
    说明：一次性分析，直接写 shell / R / python 命令并跑出结果，产物落在 `output/`，不沉淀可复用脚本。
  - `label`: 「分析脚本 + 节点（create_script）」，
    `value`: `script`，
    说明：把分析写成可复用脚本（含 io_schema 参数表单与 README 使用方法），之后可在本项目反复用、可配参数。
- 用户可能补充分析细节，同时用 `text` 问题（如 `analysis_goal`）确认目标（比较什么、阈值、输出要什么），
  能一次问清的问题合并到同一次 `ask_user` 调用里。

拿到答复后：

- **`agent_analysis`** → 按 `create_analysis_node_job` 的工具描述写 `code`（`language` 默认 shell，
  也可以是 R / python）：以 `mkdir -p output` 开头，成果写到 `output/` 第一级，中间文件放 `output/tmp/`；
  文本产物必须登记到 `output/outputs.json`，图片建议同时写入（`*_png` / `*_pdf`），便于报告引用
  （日志不要登记）；输入路径直接用
  `get_file` 返回的 `file_path`。创建后用 `run_analysis_node` 运行，失败先读其 `log_path`，
  再用 `update_analysis_node_job`（只更新不运行）或改 `script_path` 后 `run_analysis_node` 修复，不要反复新建节点。
- **`script`** → 按 `analysis-script-authoring` 技能的固定流程推进：
  `create_script`（一次给出真实 inputs / outputs，或直接传 `script_content` / `io_schema` / `readme`）→ 确认 io_schema 契约 →
  用 `update_script`（`file=script_file`）写脚本主体 → **`file=readme` 写 README.md**：
  写清输入数据要求、参数表（键 / 类型 / 说明）、可直接复制的示例 `request_param`、产物说明、
  以及「哪些扁平键必须平铺」这类坑 → `create_analysis_node_script` 建节点并运行 →
  失败迭代（`build_analysis_node_params` / 改脚本）→ 直到 `run_analysis_node` 返回 success。
- 用户选不到、答复含糊或直接反问时，按 `ask_user` 再澄清一次；**不得自行假定一种方式继续**。

---

## 五、工作流运行规范与参数生成规范

### 1. 何时走这条链路

- 用户消息里出现 `@workflow:<id>`，或说「用这个流程 / 工作流跑」「跑一下 XX 流程」；
- 用户的需求是一条已编排好的多步骤流程（如基因组质控 → 注释 → 泛基因组 → 建树 → 可视化），
  项目里已有对应的 workflow。

工作流 = 一张多节点 DAG。跑它是 `create_analysis_workflow`（按 `workflow_id` 建一次分析运行），
**不是**把每个节点拆出来用 `create_analysis_node_script` 逐个跑；也不要在已有匹配工作流时另建新 DAG。

### 2. 固定链路（两轮工具调用完成）

~~~text
get_workflow(workflow_id)  +  get_file（用户给的数据文件）       ← 首轮并行
        ↓ 直接读 readme_content（工作流使用方法 + 参数示例）
按 README 组织 request_param
        ↓ README 为空 / 不可用才兜底：读 dag_definition + scripts 的 io_schema
create_analysis_workflow(workflow_id, analysis_name, request_param)  →  run_analysis_workflow(analysis_id)  →  出结果
~~~

- `workflow_id` 取 `@workflow:<id>` 冒号后的数字；用户只给了名称或不确定 ID 时，先
  `list_project_workflow`（返回全部工作流的 `workflow_id` / `name` / `description` /
  `node_count`），按 `name` / `description` 选匹配项；多个匹配或无法判断时用 `ask_user`
  （`single_choice`，`label` 写「工作流名 — 描述」，`value` 用 `workflow_id`）。
- **README 优先**：`get_workflow` 一次返回 `readme_content` / `dag_definition` / `scripts` /
  `workflow_dir`。README 里已有参数表与可复制的 `request_param` 示例时，据此直接生成参数，
  **不要**再逐个 `get_script` 读 io_schema 或读脚本体。
- **README 不可用时兜底**：按 `dag_definition` 的 `nodes` / `edges` 与各脚本 `io_schema`
  （`get_script(files=["io_schema"])`）推导参数：
  - 顶层键 = `node_type="input"` 节点的 `input.name`；
  - 节点级键 = 每个脚本节点 `io_schema.inputs` 中**未被入边 `targetHandle` 连接**的输入，
    写到 `request_param.nodes.<node_id>.<input_name>`；
  - 跑完后建议按 `workflow-authoring` 第五节的规范补写工作流 README
    （`update_workflow(file="readme")`）。

### 3. 参数生成规范（request_param）

`request_param` 由两层组成，层级不能混：

**（1）顶层键：只有 `node_type="input"` 输入节点的 `input.name`（工作流级输入）**

| 输入类型 | 写法 |
| --- | --- |
| `FileSelect`，`multiple: false` | `{"file": "<文件 ID>"}` |
| `FileSelect`，`multiple: true` | `{"file": ["<文件 ID 1>", "<文件 ID 2>"]}`（也接受 `{"files": [...]}`） |
| `DatasetSelect`，`columns: ["reads1","reads2"]` | `{"dataset": "<数据集 ID>", "reads1": "*_R1.fq.gz", "reads2": "*_R2.fq.gz"}`（列名以 `input.columns` 为准，通配模式按数据集真实文件名写） |
| `BaseInput` / `BaseInputNumber` / `BaseSelect` / `BaseSwitch` | 原生类型值：字符串 / 数字 / `value` / 布尔 |

**（2）节点级键：`request_param.nodes.<node_id>.<input_name>`**

- `node_id` 必须照抄 `dag_definition.json` 里脚本节点的 `node_id`（含 UUID 前缀与 `_1` 后缀），
  **不是** `script_id`、也不是脚本名；
- 只写该节点脚本 `io_schema.inputs` 中**未被边连接**的输入（`edges[].targetHandle` 已连接的
  由上游提供，写了也无效；gather 句柄同理）；
- 节点没有未连接输入时，不需要 `nodes.<node_id>`；同名输入在多个节点各写各的，互不冲突，
  不要合并成一个；
- 若 README 的示例把脚本节点参数写成了顶层扁平键（旧写法，顶层键会被所有节点共享），
  **以 `dag_definition` 为准改写成 `nodes.<node_id>` 再提交**。

**（3）通用约束**

- 文件一律传**文件 ID 字符串**（`@file:<id>` 冒号后的数字），来自 `get_file` / `list_file`；
  **不要传 `file_path`**。参考库（DATABASE）用 `list_file(dataset_id, roles=["DATABASE"])` 查文件 ID。
- 类型按控件给：`BaseInputNumber` 用 JSON 数字（`0.2` 不是 `"0.2"`）、`BaseSwitch` 用布尔、
  `BaseSelect` 填 `value`、`BaseTextAreaNum` 用逗号分隔字符串；必填项不得为 `null` / 空串。
- `__` 前缀的隐藏扁平键（脚本声明但不在 io_schema 里）留在 `request_param` **顶层**透传，
  不要放进 `nodes`。
- `analysis_name` **不是** `request_param` 的键：传给 `create_analysis_workflow` 的
  `analysis_name`；系统会自动把流程名称注入各脚本节点的 `params.analysis_name`
  （脚本无需在 io_schema 声明它，可用作产物文件名前缀，文件名建议把空格替换为 `_`）。
- 有 `initialValue` 且默认即可用的参数可省略，必填项与用户要改的阈值必须给；不确定取值时先按
  README 的默认值或 `ask_user` 确认，不要瞎猜。

### 4. 运行规范

首次运行：

```
create_analysis_workflow(
  workflow_id: "<工作流 ID>",
  analysis_name: "<有意义的中文或英文分析名，如 基因组质控_泛基因组_系统发育；多组数据比较带组名/样本名>",
  request_param: <按上面规范组织好的完整参数>
)  →  得到 analysis_id
run_analysis_workflow(analysis_id: "<上一步返回的 analysis_id>")
```

- `create_analysis_workflow` 只创建分析运行（job_status=created），不运行；随后调用 `run_analysis_workflow`
  提交并默认**阻塞等待终态**，返回 `analysis_id` / `job_status` / `status` / `success` / `log` / `log_path` /
  `workspace_dir` / `params_path` / `node_status_counts`；`timeout_seconds` 可加大（默认 3600）。
  需要后台执行时 `run_analysis_workflow` 传 `async=true`，再用 `wait_task`（task_type=analysis_workflow）等待或 `get_task` 查询。
- `analysis_name` 必须有意义（同节点命名规范：`<输入文件名去扩展名>_<分析命名>`），不要留空。

已有分析运行（不要每次新建，避免重复记录）：

| 场景 | 用什么 |
| --- | --- |
| 改参数重跑 | 先 `update_analysis_workflow(analysis_id, request_param=修正后的完整参数)`（只更新，也支持 `file="params"` 直接改 params.json），再 `run_analysis_workflow(analysis_id)` |
| 参数不变、重跑 | `run_analysis_workflow(analysis_id, cache_type=1)` |
| 看这次运行的参数 / 状态 | `get_analysis_workflow(analysis_id)`（含 `params.json`） |
| 看历史运行 | `list_project_analysis_workflow(workflow_id=...)` |
| 看单节点详情与产物 | `list_project_analysis_node` → `get_analysis_node`（`output_files`） |

- `cache_type`：`1` 全量重跑、`2` 复用已有节点、`3` 脚本未变则复用、`4` 脚本与参数都未变才复用
  （默认 4）。改了参数或脚本后要强制全量重跑时传 `1`。
- `job_status=running / stopping` 时拒绝修改 / 重复提交，需要先停止。

### 5. 失败迭代

- `success=false` 或 `error`：先读返回的 `log_path` 全文定位失败节点与原因；
- 参数问题（缺键 / 文件 ID 错 / 层级放错 / 类型不对）：用 `update_analysis_workflow`
  提交**修正后的完整 request_param** 再跑；
- 节点脚本问题（脚本逻辑 / 依赖缺失）：按 `analysis-script-authoring` 用 `update_script`
  改脚本，再 `run_analysis_workflow(analysis_id, cache_type=1)`；
- DAG 结构问题（边 / 句柄 / 输入节点配置）：按 `workflow-authoring` 用 `update_workflow`
  改 DAG 并同步 README，再更新 / 重新运行；
- 不要因为一次失败就反复 `create_analysis_workflow` 新建运行记录。

### 6. 汇报

任务完成的标准是运行进入成功终态（`success=true` / `job_status=finished`）且产物符合脚本
`outputs`。向用户汇报：`analysis_id`、`analysis_name`、`job_status`、工作目录
`workspace_dir`、关键节点产物路径（`get_analysis_node` 的 `output_files`），
以及主要结果要点与可继续做的下游分析。

---

## 六、禁止事项

- 未调用 `list_project_scripts` 就建脚本或命令型节点。
- 存在能做该分析的脚本时，另外新建一个重复脚本。
- 有匹配脚本时不去 `get_script` 看 README，反而先 grep 脚本主体 / 翻 io_schema 拼参数。
- README 已写清参数与示例时，仍逐层读 `io_schema.json`、逐行读脚本主文件。
- 没有可用脚本时，不询问用户就直接选一种创建方式。
- 凭脚本名猜参数名，或把 `@file:<id>` 当作文件路径传给节点（必须先 `get_file` 拿 `file_path`）。
- 用 `find` 全盘扫描工作区找输入文件；路径取自 `get_file`、`params.json`、上游节点产物。
- 首轮只发 `list_project_scripts` 一个调用，把 `get_file` 留到后面几轮串行做。
- 建节点前用 `awk` / `uniq -d` / `sort -u` 做数据体检（重名、空值、唯一性、分组分布），
  或因为「可能有重名基因」就停下来追问用户；这类问题交给脚本 `make.unique()` / 回退 `gene_id` 兜住。
- 只建了脚本或节点就宣布完成：任务完成的标准是节点运行 `success=true` 且产物符合 `outputs`。
- 建节点时 `name` 留空、只用脚本名 / 分析名，或使用 `node1` 这类无意义名称（必须是有意义的中文或英文，
  如 `gene_count_A_vs_B`、`基因计数_组A_vs_组B差异分析`）。
- 多组比较（≥3 组或多组两两比较）时节点名不加组名前缀，导致多个比较的节点名重复、无法区分
  （应为 `<输入文件名>_<组名>_<分析命名>`，如 `gene_count_A_vs_B_DEG`）。
- 把某个项目的真实样本名 / 样本数量 / 文件 ID / 项目路径写进脚本、README 或 io_schema 示例
  （示例一律脱敏成占位值，见 `analysis-script-authoring` 开头「数据脱敏」）。
- 有匹配工作流（含用户给 `@workflow:<id>`）时，把工作流拆成多个 `create_analysis_node_script`
  逐个跑，而不是用 `create_analysis_workflow` 跑整条 DAG。
- 不读 `get_workflow` 的 `readme_content` 就猜 `request_param`；或把脚本节点参数写到
  `request_param` 顶层（必须写 `nodes.<node_id>.<input_name>`），或把 `node_id` 写成
  `script_id` / 脚本名。
- 把被边连接的输入（上游自动提供）也写进 `request_param`；把文件路径当成文件 ID 传给
  `FileSelect` / `DatasetSelect`；把 `analysis_name` 写进 `request_param` 而不是
  `create_analysis_workflow` 的 `analysis_name`（分析名由系统注入各节点 `params.analysis_name`，
  脚本无需在 io_schema 声明该输入）。
- 工作流运行失败后不去 `update_analysis_workflow` / `run_analysis_workflow` 迭代，
  而是反复 `create_analysis_workflow` 新建运行记录；或只创建不等到运行终态就收尾。
