---
name: workflow-authoring
description: 创建 / 更新 gobrave 分析工作流的规范入口。工作流由两类节点组成：输入节点（node_type=input，声明工作流级参数 input 与输出端口 outputs）和脚本节点（node_type=script，引用 script_id），二者由 edges 连接。创建前必须先用 list_project_scripts 盘点当前项目脚本，已有满足需求的脚本直接复用其 script_id（不要重复新建），只有项目里确实没有可用脚本时才按 analysis-script-authoring 新建。本技能说明 dag_definition 的 nodes / edges 结构、node_id 与 script_id 来源、输入节点的 input/outputs 与参数包装规则（FileSelect 按 port_name 包成端口键 map、DatasetSelect 按 columns 展开）、节点参数按 node_id 隔离（request_param.nodes.<node_id>.<name>，不同节点同名输入互不冲突）、edges 的句柄契约、Scatter（脚本节点写 scatter="each"，展开源由入边推导）与 Gather（field + mode=list）的用法、DatasetSelect/FileSelect 与 request_param 的对应关系、典型组合、完整最小示例、README.md 固定模板与 request_param 写法规则（顶层输入节点键 + nodes.<node_id> 节点级参数、可直接复制的完整参数示例、产物登记、运行方式、校验清单）、数据脱敏规范（README / dag_definition / 参数示例只用脱敏占位值，不暴露真实样本名、样本数量、文件与数据集 ID、真实路径、真实项目名，公共软件名与参数默认值保持不变）、常见错误与排查清单。用户要求新建工作流、编排脚本节点、按样本并行（scatter）、合并多样本结果（gather）、修改 DAG 或写工作流 README 时使用。
disable-render: true
---

## 工作流编排：由输入节点与脚本节点组成的 DAG

一个工作流（workflow）就是一张 `dag_definition`，由节点与边组成：

1. **输入节点 `nodes[].node_type = "input"`**：声明工作流级参数（`input`）与输出端口
   （`outputs`），`input.name` 就是运行分析时 `request_param` 的键；
2. **脚本节点 `nodes[].node_type = "script"`**：引用一个已存在的脚本（`script_id`），
   可选 `scatter` / `gather`；
3. **边 `edges[]`**：把「source 节点的输出端口」连到「target 脚本的输入句柄」。
   输入节点也是边的一端：`source` 是输入节点的 `node_id`，`sourceHandle` 是它的
   `outputs` 键。

> 输入节点是 `dag_definition` 的真实结构，不再有顶层 `inputs[]`。表单来自两处：
> 输入节点的 `input` 配置，以及脚本自身 `io_schema.inputs` 中**未被 `edges` 连接**的
> 输入（后端自动补进表单）。

---

## 数据脱敏：README / dag_definition / 参数示例不能暴露真实项目数据

工作流 README.md、`dag_definition.json` 里的 `name` / `label` / 示例值、参数示例、提交说明与
`save_memory` 都是**会长期留存、可能被复制或被发布到 store / 远程仓库**的文本。用真实数据编排流程时
**先脱敏再落笔**：文档里只保留「分析方法 + 数据结构 + 参数类型」，不保留某个具体项目的真实数据信息。

**必须脱敏（写成占位 / 泛化值）**：

| 类别 | 不能写 | 写成 |
| --- | --- | --- |
| 文件 / 数据集 ID | 某次真实文件的 ID（`@file:` 后的长数字）、真实 `dataset` ID | `"<文件ID>"` / `"<数据集ID>"` |
| 样本名 / 真实列名 / 分组名 | 真实样本名（如 `Ctrl_1` / 某项目的缩写样本号）、真实表头里带样本名的列 | `SAMPLE_1` / `SAMPLE_2`、`GROUP_A_1`；列名用通用语义名 |
| 样本数量 / 数据规模 | 「共 N 个样本」「N 个处理组」「N 条记录」这类本次数据的实际数量 | 只写结构要求（「每个样本一对 reads」「每组至少 2 个样本」） |
| 真实路径 | 真实项目 / 输出 / 数据库路径（`/data/.../xxx`） | `<项目目录>` / `<上游输出路径>` / `<参考数据库路径>` |
| 脚本 UUID / 节点命名 | 真实 `script_id` UUID、真实项目 / 分析名 | `<script_id>_1`、泛化分析名（如 `分组差异分析_组A_vs_组B`） |
| 物种 / 菌株 / 参考基因组名 | 真实测序菌株、真实基因组 accession / 参考名 | `<参考基因组>` / `<菌株名>` / `<参考名>` |
| 凭据 / 内网地址 | token、内网 IP / 域名 | `<token>` / `<内网地址>` |

**无需变动（保留）**：公共软件与工具名（`prokka`、`quast`、`checkm2`、`panaroo`、`bwa`、`bowtie2`）、
命令与参数默认值（`min_contig: 500`、`threads: 8`、`kingdom: "Bacteria"`、`gcode: 11`）、
文件格式与通配模式（`*_R1.fq.gz`）、通用列语义、阈值与方法名、公共数据库名称（eggNOG / GTDB / CheckM2）。

补充约定：

- 参数示例的「可直接复制」指**结构完整、键齐全、类型正确**，不是照抄某次真实数据；占位值写成明显
  待替换的形式（`"<文件ID>"`、`SAMPLE_1`），参数表里注明「按当前输入数据的真实列名 / 文件 ID 替换」；
- `node_id` 必须是本工作流 `dag_definition.json` 里的实际值（这项不脱敏，否则 `nodes.<node_id>` 无法映射），
  但**示例模板 / 技能文档里的 `script_id` UUID、项目名、分析名要脱敏**；
- 与用户本人的对话（`ask_user`、运行报告里引用本次结果的真实样本与数字）不受此限；写进 README /
  `dag_definition` 示例 / `save_memory` 的文本一律脱敏；
- 收尾前对 README 与 `dag_definition.json` grep 真实文件 ID、数据集 ID、样本名、项目路径、项目 / 分析名，
  命中就改（校验清单里已有这一条）；
- 脚本侧 README / io_schema 的脱敏规则见 `analysis-script-authoring` 技能开头的「数据脱敏」一节，口径一致。

---

先记住五条硬约束：

- `script_id` 是**脚本目录名 UUID**（`list_project_scripts` / `get_script` 返回的
  `script_id`），不是数据库主键；
- `edges` 的 `sourceHandle` 必须是 **source 节点**（输入节点或脚本）声明的输出端口；
  `targetHandle` 必须来自 target 脚本 `io_schema.inputs`；
- `node_id` 是任意全局唯一字符串（输入节点与脚本节点同一命名空间），建议脚本用
  `<script_id>_1`、输入节点用 `input-<name>`；`edges` 不需要写 `id`；
- **节点参数互相隔离**：脚本节点的表单项按 `owner_id = <node_id>` 作用域隔离，提交与
  解析都落在 `request_param.nodes.<node_id>.<input_name>`；不同脚本节点可以放心使用同名
  输入（如两个脚本都有 `input` / `threads`），**不需要为了避开重名而改脚本输入名**。
  只有 `node_type="input"` 的工作流级输入共享顶层 `request_param.<input_name>`；
- 输入节点必须用 `node_type: "input"` + `input` + `outputs` 声明；FileSelect 的
  `input.port_name` 必须等于 `outputs` 的唯一键；**不存在 `$self` 这种特殊端口**。

---

## 一、DAG 结构

```json
{
  "nodes": [
    {
      "node_id": "input-reads",
      "node_type": "input",
      "name": "reads",
      "position": { "x": -540, "y": -200 },
      "input": {
        "name": "reads",
        "type": "DatasetSelect",
        "input_type": "file",
        "label": "reads",
        "db": true,
        "columns": ["reads1", "reads2"]
      },
      "outputs": {
        "reads1": { "label": "R1", "type": "file", "role": "DEFAULT" },
        "reads2": { "label": "R2", "type": "file", "role": "DEFAULT" }
      }
    },
    {
      "node_id": "<script_id_a>_1",
      "node_type": "script",
      "script_id": "<script_id_a>",
      "position": { "x": -153.41, "y": -196.57 },
      "scatter": "each"
    },
    {
      "node_id": "<script_id_b>_1",
      "node_type": "script",
      "script_id": "<script_id_b>",
      "position": { "x": 265.11, "y": -138.35 }
    }
  ],
  "edges": [
    { "source": "input-reads", "sourceHandle": "reads1", "target": "<script_id_a>_1", "targetHandle": "reads1" },
    { "source": "input-reads", "sourceHandle": "reads2", "target": "<script_id_a>_1", "targetHandle": "reads2" },
    { "source": "<script_id_a>_1", "sourceHandle": "clean_r1", "target": "<script_id_b>_1", "targetHandle": "reads1" },
    { "source": "<script_id_a>_1", "sourceHandle": "clean_r2", "target": "<script_id_b>_1", "targetHandle": "reads2" }
  ]
}
```

上面是一个 DatasetSelect 输入节点 + 按样本展开的清洗脚本 + 下游比对脚本。

### 1.1 nodes[] 字段

| 字段 | 必填 | 说明 |
| --- | --- | --- |
| `node_id` | 是 | 全局唯一节点标识（输入节点与脚本节点同一命名空间）。输入节点建议 `input-<name>`，脚本建议 `<script_id>_<序号>`。 |
| `node_type` | 是 | `"input"` 或 `"script"`。 |
| `script_id` | 脚本节点必填 | 脚本目录名 UUID，不是数据库主键。 |
| `position` | 否 | 画布坐标 `{"x": number, "y": number}`，仅影响 UI 初始布局。 |
| `scatter` | 否 | 脚本节点按样本展开，统一写字符串 `"each"`，见第三节。 |
| `gather` | 否 | 脚本节点收拢上游多样本输出，见第四节。 |
| `input` | 输入节点必填 | 工作流参数表单配置（见 1.3）。 |
| `outputs` | 输入节点必填 | 输入节点的输出端口；`edges.sourceHandle` 必须是其中的键（见 1.3）。 |
| `inputs` / `outputs`（脚本） | 否 | **不要手写**。运行时由服务端用脚本 `io_schema.json` 合并补全；手写会覆盖脚本 schema。 |

### 1.2 edges[] 字段

```json
{"source": "source node_id", "sourceHandle": "source 节点输出端口", "target": "target node_id", "targetHandle": "下游脚本 inputs 句柄"}
```

- 只写这四个字段，**不需要 `id`**（后端落盘时剔除，可视化时再派生）；
- `source` / `target` 用的是 `node_id`，不是 `script_id`；
- `sourceHandle` 必须是 source 节点声明的输出端口：
  - source 是**输入节点** → 取该节点 `outputs` 的键（DatasetSelect 是列名，FileSelect 是 `port_name`）；
  - source 是**脚本节点** → 取脚本 `io_schema.outputs` 的 `name`；
- `targetHandle` 必须来自 target 脚本 `io_schema.inputs` 的 `name`。

### 1.3 输入节点（node_type = "input"）

输入节点把「工作流级参数」与「它输出的端口」分开声明：

```json
{
  "node_id": "input-genome_list",
  "node_type": "input",
  "name": "Genome FASTA list",
  "position": { "x": -540, "y": 200 },
  "input": {
    "name": "genome_list",
    "type": "FileSelect",
    "input_type": "file",
    "label": "Genome FASTA list",
    "multiple": true,
    "required": true,
    "db": true,
    "port_name": "genome"
  },
  "outputs": {
    "genome": { "label": "genome file", "type": "file", "role": "DEFAULT" }
  }
}
```

| 字段 | 说明 |
| --- | --- |
| `input.name` | 表单键，也是运行分析时 `request_param` 的键。 |
| `input.type` | 控件类型：`DatasetSelect`、`FileSelect`、`BaseInput`、`BaseInputNumber`、`BaseSelect`、`BaseSwitch` 等。 |
| `input.multiple` | `FileSelect` 是否多选。 |
| `input.port_name` | **FileSelect 必填**：解析后每条记录包装到这个端口名下。 |
| `input.columns` | `DatasetSelect` 的列声明（保序）。 |
| `outputs` | 输入节点的端口；`edges.sourceHandle` 必须命中其中一个键。 |
| `name` | 画布显示名（可选）。 |

参数渲染规则（后端 `BuildParseAnalysisResult`）：

| 输入类型 | `request_param` 解析后的 `params[input.name]` |
| --- | --- |
| `FileSelect` + `multiple=true` + `port_name` | `[ { "<port_name>": record }, ... ]` |
| `FileSelect` + `multiple=false` + `port_name` | `{ "<port_name>": record }` |
| `DatasetSelect` + `columns` | `[ { "<列名>": value, ... }, ... ]` |

约束：

- FileSelect 的 `input.port_name` 必须等于 `outputs` 的唯一键；
- DatasetSelect 的 `outputs` 键应与 `input.columns` 一致（列顺序以 `input.columns`
  为准；缺失时按 `outputs` 键排序兜底）；
- **不存在 `$self` 特殊端口**：整条记录也用 `port_name` / `outputs` 键显式命名；
- 编译器对任何输入都只做 `row[sourceHandle]`，不再区分 list item。

### 1.4 节点参数隔离（不同节点同名输入不冲突）

脚本节点自己的输入（`io_schema.inputs` 中未被边连接的部分）在生成表单时会带上节点
作用域 `scope: "node"` + `owner_id: <node_id>`，提交值与解析结果都按节点分组：

| 阶段 | 节点级参数路径 | 工作流级参数路径 |
| --- | --- | --- |
| `request_param`（表单提交 / `EditParamsV2` 返回） | `request_param.nodes.<node_id>.<input_name>` | `request_param.<input_name>` |
| 解析后的 `params`（`params.json`） | `params.nodes.<node_id>.<input_name>` | `params.<input_name>` |

- 不同脚本节点（不同 `node_id`）的参数命名空间互相隔离：即使两个脚本都声明了
  `input`、`r1`、`threads` 等同名输入，也各自读写自己那份值，互不覆盖；
- 设计 DAG 时**无需为了避免参数重名而改脚本输入名**，只要 `node_id` 全局唯一即可；
- `edges` 的 `targetHandle` 只在本节点脚本的 `io_schema.inputs` 内匹配，不同节点用
  相同句柄名（如都用 `r1`）同样互不影响；
- 只有 `node_type = "input"` 的输入节点声明工作流级参数，不带节点作用域、全流程共享
  顶层 `request_param.<input_name>`，不要写进 `nodes` 分组；
- **`params.analysis_name` 由系统自动注入**：生成节点 `params.json` 时，系统会把本次流程的名称
  （`AnalysisWorkflow.Name`）写入每个脚本节点的 `analysis_name` 字段（独立运行脚本节点时取节点名
  `AnalysisNode.Name`）。脚本不需要在 `io_schema.inputs` 声明 `analysis_name`，也不要写进
  `request_param` / `nodes.<node_id>`；脚本可用它作产物文件名前缀，**文件名建议把空格替换为 `_`**。

---

## 二、输入节点如何变成 request_param

以 `DatasetSelect` 为例，输入节点 `input.name = "reads"`、
`input.columns = ["reads1","reads2"]`。运行分析时 `request_param` 这样传：

```json
{
  "reads": {
    "dataset": "<数据集ID>",
    "reads1": "*_R1.fq.gz",
    "reads2": "*_R2.fq.gz"
  }
}
```

后端按 `columns` 的通配模式在所选数据集里匹配文件，解析成**每个样本一条**的数组：

```json
{
  "reads": [
    { "node_name": "SAMPLE_1", "reads1": { "path": ".../SAMPLE_1_R1.fq.gz" }, "reads2": { "path": ".../SAMPLE_1_R2.fq.gz" } },
    { "node_name": "SAMPLE_2", "reads1": { "path": ".../SAMPLE_2_R1.fq.gz" }, "reads2": { "path": ".../SAMPLE_2_R2.fq.gz" } }
  ]
}
```

每行的 `node_name` 是该行各列文件名的公共部分（`S1_R1.fq.gz` / `S1_R2.fq.gz` →
`S1`），scatter 展开时用它生成样本 label / 节点名称。

FileSelect 多选则按 `input.port_name` 包装成端口键的 map：

```json
"genome_list": [
  { "genome": { "path": ".../GCF_1.fna", "file_name": "GCF_1.fna" } },
  { "genome": { "path": ".../GCF_2.fna", "file_name": "GCF_2.fna" } }
]
```

这样编译器对所有输入都只做 `row[sourceHandle]`，不再区分 list item。

其他类型（`BaseInput` / `BaseInputNumber` / `FileSelect` 等）按各自规则进入
`params`，详细规则见 `analysis-io-schema-spec` 技能。脚本 `io_schema.inputs`
已声明且未被边连接的输入，后端会直接渲染成表单字段（属于节点级参数，路径是
`request_param.nodes.<node_id>.<input_name>`；不同节点同名互不影响），不需要额外建输入节点。

---

## 三、Scatter：按样本展开脚本节点

### 3.1 写法

脚本节点上只写字符串：

```json
"scatter": "each"
```

不要再写 `scatter.field` / `scatter.mode` / `scatter.names` / `bind`。

### 3.2 展开源如何确定

- 引擎检查该脚本节点的**入边**，找出 `source` 是输入节点（`node_type="input"`）的边；
- 这些输入节点必须**唯一**（恰好一个）。若连了多个不同输入节点，视为歧义、非法；
- 用该输入节点的 `params[input.name]` 作为展开数据源（数组），每个元素展开成一个实例。

### 3.3 每个实例的取值

- 对每条来自输入节点的入边：`sourceHandle` 是输入节点端口，`targetHandle` 是脚本输入句柄；
- 实例的值 = `row[sourceHandle]`；
- 同一份输入可以被不同脚本用不同 `targetHandle` 消费（如 `genome` / `genome_file`），
  因为 source 端口是输入节点的 `outputs` 键，target 是各脚本自己的输入句柄。

### 3.4 与 io_schema 的关系

被 scatter 的脚本，`io_schema.inputs` 必须包含每条输入边的 `targetHandle`。
DatasetSelect 的 `reads1/reads2` 可以连到脚本的 `reads1/reads2`，也可以连到 `r1/r2`：

```json
{ "source": "input-reads", "sourceHandle": "reads1", "target": "align_1", "targetHandle": "r1" }
```

脚本按 `params["r1"]` / `params["r2"]` 读取解析后的值。

### 3.5 不要重复声明

输入端口已经由输入节点提供，构建表单时不会再要求单独填写；`request_param`
里只需按 `input.name`（如 `reads`）传，不要再传 `reads1` / `reads2` 顶层键。
一个 script 节点最多由一个输入节点驱动；多余的输入节点会让展开源产生歧义。

---

## 四、Gather：把多样本输出收成列表

### 4.1 写法

和 `scatter` 一样，句柄已经由 `edges` 表达，所以**简写即可**：

```json
"gather": "list"
```

聚合句柄由指向该节点的入边 `targetHandle` 推导。需要显式指定时用完整写法：

```json
"gather": {
  "field": "bam_list",
  "mode": "list"
}
```

| 字段 | 说明 |
| --- | --- |
| `field` | **下游脚本的输入句柄名**，必须与指向该句柄的 `edges[].targetHandle` 一致；简写形式可省略，由入边推导。 |
| `mode` | 固定 `list`：把上游所有样本实例在该句柄上的输出收成一个数组。简写 `"list"` 即 mode=`list`。 |

两种写法三处位置都支持，**优先写进脚本的 `io_schema.json`**：

1. 脚本级（推荐）：`io_schema.json` 顶层加 `"gather": "list"`（或完整写法）。
   后端把脚本 io_schema 合并进可视化 DAG 时会自动带给每个脚本节点，画布保存也不会丢；
2. 节点级：在 `dag_definition.json` 的脚本节点上写 `"gather": "list"`，仅对该工作流生效。

编译期会校验 `gather`：模式必须是 `list`、句柄必须命中某条入边的 `targetHandle`
且是脚本声明的输入句柄、不能与 `scatter` 同时声明，否则直接报错并指出 `node_id`。
简写形式下如果入边指向**多个不同句柄**，视为歧义——此时改用完整写法显式写 `field`。
`gather.field` 写错时节点静默退化成“一个空列表”的老行为已不再允许。

> 值形态提示：`gather.field` 是 `FileSelect` 输入（脚本 io_schema 里 `type: "FileSelect"`，
> 包括 `multiple: true`）时，运行期会把多条入边的 `output_file_ids` 折成「表单多选值」
> 再走统一解析，`params.<field>` 与「单独运行该脚本节点、在表单里勾选同样文件」完全一致
> （文件记录数组/对象，脚本按 `item["path"]` 读取），**下游脚本不需要兼容路径字符串数组**。
> 只有非 FileSelect 的 gather 字段才拿到上游 `outputs.json` 的原始值。

### 4.2 运行语义

- 上游是 `scatter` 节点时，每个样本实例各产出一份结果；
- 下游声明 `gather` 的节点只运行一次（聚合节点），`gather.field` 对应句柄拿到
  “所有样本输出组成的列表”，脚本按列表处理（如 merge 多个 BAM / VCF / 表格）；
- 它不是“按样本展开”，所以不要再给 gather 节点写 `scatter`。

### 4.3 scatter + gather 组合示意

```json
{
  "nodes": [
    {
      "node_id": "input-reads",
      "node_type": "input",
      "input": {
        "name": "reads",
        "type": "DatasetSelect",
        "input_type": "file",
        "db": true,
        "columns": ["reads1", "reads2"]
      },
      "outputs": {
        "reads1": { "type": "file" },
        "reads2": { "type": "file" }
      }
    },
    {
      "node_id": "clean_1",
      "node_type": "script",
      "script_id": "<clean-script-id>",
      "scatter": "each"
    },
    {
      "node_id": "align_1",
      "node_type": "script",
      "script_id": "<align-script-id>"
    },
    {
      "node_id": "merge_1",
      "node_type": "script",
      "script_id": "<merge-script-id>",
      "gather": "list"
    }
  ],
  "edges": [
    { "source": "input-reads", "sourceHandle": "reads1", "target": "clean_1", "targetHandle": "reads1" },
    { "source": "input-reads", "sourceHandle": "reads2", "target": "clean_1", "targetHandle": "reads2" },
    { "source": "clean_1", "sourceHandle": "clean_r1", "target": "align_1", "targetHandle": "reads1" },
    { "source": "clean_1", "sourceHandle": "clean_r2", "target": "align_1", "targetHandle": "reads2" },
    { "source": "align_1", "sourceHandle": "bam", "target": "merge_1", "targetHandle": "bam_list" }
  ]
}
```

说明：

- `clean_1` 声明 `"scatter": "each"`，展开源由 `input-reads` 入边推导，按每个样本展开；
- `align_1` 没有 scatter/gather，但连接了 sample 节点，会跟随上游样本展开；
- `merge_1` 声明 `gather.list(bam_list)`，只运行一次，`params.bam_list` 是
  `align_1` 所有样本输出的数组。`bam_list` 必须同时是 `merge` 脚本的输入句柄，
  也是边上的 `targetHandle`。

---

## 五、工作流 README.md：request_param 规范

工作流目录下的 `README.md`（`get_workflow` 返回的 `readme_content` / `readme_file`）是
工作流的「使用方法」文档。后续 agent 走 `data-file-analysis` 技能时**优先只读这份 README**
就组织 `request_param` 调 `create_analysis_workflow`，因此它必须能让 agent 读完就直接生成
**完整、可复制运行**的参数。规范与脚本的 README（见 `analysis-script-authoring` 第三节）
保持同一套模板，只是参数分「工作流级」与「节点级」两层。

### 何时必须写 / 更新 README

- `create_workflow` 创建新工作流时 → 必须写（用 `readme` 参数一次给全）；
- 修改工作流时 → 只要发生下列任一变化就必须同步更新 README（用
  `update_workflow(file="readme", content=...)` 或 `old_string` / `new_string`）：
  - 新增 / 删除 / 重命名输入节点（`input.name`、`outputs`、`port_name`、`columns`）；
  - 新增 / 删除脚本节点，或改了 `node_id`（`nodes.<node_id>` 的键会跟着变）；
  - 增删 `edges`（被边的输入从「需填写」变成「上游提供」，参数表要跟着删/加）；
  - 脚本 `io_schema.inputs` 中未被边连接的输入有增删改（名称、默认值、类型）；
  - 产物 `outputs` / gather 汇总产物有变化。

> README 与 `dag_definition.json` 是同一份契约的两个视图：`dag_definition` 给机器编译，
> README 给 agent / 人快速组参数。改完 DAG 不更 README，后续 agent 就会按旧 README 组出
> 缺键或放错层级的 `request_param`。

### 固定模板（按此结构写，标题与顺序保持一致）

~~~markdown
# <工作流名称：一句话说清做什么分析>

<2-4 句摘要：输入什么数据、谁按样本 scatter、谁 gather、产出哪些关键产物。>

## 一、节点与数据流

| 顺序 | node_id | 脚本 | 模式 | 消费的输入句柄（来自哪里） | 主要产物 |
| --- | --- | --- | --- | --- | --- |
| 1 | `quast_1` | QUAST组装质控评估 | `scatter: each` | `genome` ← 输入节点 `genome_list` | `quast_summary` |
| 2 | `checkm2_1` | 基因组统计与CheckM2完整度评估 | `scatter: each` | `genome` ← 输入节点 `genome_list` | `checkm2_quality` |
| 3 | `prokka_1` | Prokka基因组注释-bash | `scatter: each` | `genome_file` ← 输入节点 `genome_list` | `prokka_gff` |
| 4 | `xxx_1` | Panaroo泛基因组分析-bash | `gather: list` | `gff_files` ← 上游 `prokka_1` | `core_gene_alignment_filtered` |

> 说明：上面「消费的输入句柄」这些参数已由边自动传递，**不需要**写进 request_param；
> 只需要填写下表中「未被边连接」的输入。

## 二、输入数据要求

| 输入 | 格式 | 要求 |
| --- | --- | --- |
| `<input.name>`（工作流级 FileSelect，`multiple=true`） | FASTA | 至少 2 个基因组；... |
| `<input.name>`（工作流级 DatasetSelect，`columns=["reads1","reads2"]`） | fastq.gz | 数据集里按通配模式成对匹配，... |

## 三、参数说明

### 工作流级参数（`request_param` 顶层键）

| 参数（request_param 键） | 类型 | 必填 | 说明 |
| --- | --- | --- | --- |
| `genome_list` | 对象（FileSelect，多选） | 是 | `{"file": ["<文件 ID>", "<文件 ID>"]}`；填文件 ID 不是路径。 |
| `reads` | 对象（DatasetSelect） | 是 | `{"dataset": "<数据集 ID>", "reads1": "*_R1.fq.gz", "reads2": "*_R2.fq.gz"}`。 |

### 节点级参数（`request_param.nodes.<node_id>.<input_name>`）

| 节点 `node_id` | 参数键 | 类型 | 必填 | 说明 |
| --- | --- | --- | --- | --- |
| `quast_1` | `min_contig` | 数字 | 否（默认 500） | QUAST 最小 contig 长度。 |
| `quast_1` | `threads` | 数字 | 否（默认 8） | ... |
| `prokka_1` | `kingdom` | 字符串（BaseSelect 填 value） | 否（默认 `Bacteria`） | ... |
| `prokka_1` | `genus` | 字符串 | 否 | ... |

> 只列各脚本**未被 edges 连接**的输入（`io_schema.inputs` 里未出现在入边 `targetHandle`
> 的项）；没有未连接输入的节点不用出现在 `nodes` 里。`node_id` 必须与 dag_definition.json
> 中的键逐字一致（含 UUID 与 `_1` 后缀）。

### 参数示例（可直接复制，值按当前数据替换）

```json
{
  "genome_list": { "file": ["<样本基因组文件 ID>", "<参考基因组文件 ID>"] },
  "nodes": {
    "quast_1": { "min_contig": 500, "threads": 8 },
    "checkm2_1": { "checkm2_db": { "file": "<CheckM2 库文件 ID>" }, "threads": 8 },
    "prokka_1": { "kingdom": "Bacteria", "genus": "<属名>", "species": "<种名>", "gcode": 11, "locustag": "EX", "cpus": 8 },
    "<script_id>_1": { "frag_len": 3000, "kmer_size": 16, "min_fraction": 0.2, "threads": 4 }
  }
}
```

> 关键提醒：<最容易漏 / 放错层级的点，1-3 条；如：node_id 必须照抄 DAG；FileSelect 填文件 ID；
> 哪些参数有默认值可以省略；`analysis_name` 不在 request_param 里，由
> `create_analysis_workflow` 的 `analysis_name` 传入（系统自动注入各脚本节点
> `params.analysis_name`，脚本无需在 io_schema 声明它）。>

## 四、输出产物

| 节点 | 产物句柄 | 文件 / 内容 |
| --- | --- | --- |
| `quast_1` | `quast_summary` | `quast_summary.tsv` ... |
| `checkm2_1` | `checkm2_summary` | gather 汇总表 + 图 ... |

## 五、运行方式

### 1. 用工作流 ID 直接跑（Agent 调用方式）

```
create_analysis_workflow(
  workflow_id: "<本工作流 ID>",
  analysis_name: "<有意义的中文或英文分析名>",
  request_param: <上面的参数示例>
)  →  得到 analysis_id
run_analysis_workflow(analysis_id: "<上一步返回的 analysis_id>")
```

- 首次运行：`create_analysis_workflow` 只创建分析运行（不运行），再用 `run_analysis_workflow` 提交运行
  （默认阻塞等待终态；可传 `async=true` 后用 `wait_task` / `get_task`）；
- 已有分析运行、要改参数重跑：先 `update_analysis_workflow(analysis_id, request_param=修正后的完整参数)`
  （只更新，不运行），再 `run_analysis_workflow(analysis_id)`；
- 参数不变只想重跑：`run_analysis_workflow(analysis_id, cache_type: 1)`（默认 4 会复用未变节点，
  全量重跑传 1）；
- 失败先读返回的 `log_path`，再用 `get_analysis_workflow` / `get_analysis_node` 看节点详情与产物。

### 2. 在页面里按表单跑

在项目里打开本工作流，按表单填写工作流级输入与各节点的未连接参数，然后提交运行。

## 六、注意事项

- <数据前提：至少 2 个基因组；CheckM2 只对细菌 / 古菌有意义。>
- <容器依赖：需要哪些 conda 环境 / 软件，缺了会报什么。>
- <常见报错与排查：缺 node 参数会怎样、路径写成 ID 会怎样。>
~~~

### README 中 request_param 的书写规则

参数示例是 README 里最重要的一段，必须能直接复制运行：

1. **顶层只放输入节点参数**：`request_param` 顶层键只能是 `node_type="input"` 节点的
   `input.name`（以及后端原样透传的 `__` 前缀隐藏键）。不要写脚本节点的输入名，否则会被
   `NodeParams` 当成所有节点的共享底值，污染同名参数。
2. **脚本节点参数一律放 `nodes.<node_id>.<input_name>`**：`node_id` 必须与
   `dag_definition.json` 中的键逐字一致（含 UUID 与 `_1` 后缀），不能简写成脚本名 /
   `script_id`。同名输入出现在多个节点时，各节点在自己的 `nodes.<node_id>` 下各写一份，
   互不冲突。
3. **只写未被边连接的输入**：`io_schema.inputs` 中出现在某条入边 `targetHandle` 的输入
   （含 gather 句柄）由上游自动提供，**不要**写进参数表或示例；没有未连接输入的节点
   整体省略 `nodes.<node_id>` 即可。
4. **示例必须是完整的一份**：所有必填项给**类型正确、完整可替换的脱敏值**（如 `"<文件ID>"`、`<script_id>_1`），
   不要漏键，也不要留看不出类型的空壳；「可直接复制」指结构可直接照抄、值按当前数据替换；
   有 `initialValue` 默认可用的可选输入可在表里写明默认值、示例里省略。可选输入写明
   「不提供则如何」。
5. **类型与控件一致**：
   - `FileSelect`：`{"file": "<文件 ID>"}`；`multiple=true`：`{"file": ["<id1>", "<id2>"]}`
     （文件 ID 是 `@file:<id>` 冒号后的数字字符串，不是路径）；
   - `DatasetSelect`：`{"dataset": "<数据集 ID>", "<列1>": "*_R1.fq.gz", "<列2>": "*_R2.fq.gz"}`；
   - `BaseInputNumber`：JSON 数字（`0.2`，不是 `"0.2"`）；`BaseSwitch`：布尔；
     `BaseSelect`：填 `value` 不是 `label`；`BaseTextAreaNum`：逗号分隔字符串。
6. **`__` 前缀隐藏键单独说明**：若某脚本还读取 io_schema 未声明的 `__xxx` 扁平键，它
   必须留在 `request_param` 顶层（后端原样透传），在参数表里单独列出并注明「顶层键，
   不要放进 nodes」。
7. **analysis_name 不写进 request_param**：工作流运行的分析名由
   `create_analysis_workflow` 的 `analysis_name` 参数传入；系统生成节点 `params.json` 时会自动把它
   注入每个脚本节点的 `params.analysis_name`（脚本无需在 io_schema 声明该输入，也不要写进
   `request_param` / `nodes.<node_id>`）。脚本可用它作产物文件名前缀，文件名建议把空格替换为 `_`。
8. **参数表按「工作流级 / 节点级」两张表分开列**：节点级表要写清 `node_id` 与完整键路径
   （`nodes.<node_id>.<input_name>`），方便 agent 直接映射，不靠猜。
9. **示例里不出现真实数据信息**：真实文件 / 数据集 ID、真实样本名与列名、样本数量、真实路径、
   真实项目 / 分析名、物种 / 菌株名一律脱敏成占位值（如 `"<文件ID>"`、`SAMPLE_1`、`GROUP_A_1`），
   参数表必须说明这些值按当前数据替换；分组 / 样本名要写「必须是输入里的真实列名 / 文件名」。
   公共软件名、参数默认值与格式通配保持原样（详见开头「数据脱敏」）。
10. **产物清单与节点对应**：写清哪个 `node_id` 产出哪些 `outputs` 句柄与文件名（含 gather
    汇总节点），便于运行后汇报与下游引用。

### 校验：README 与契约一致

写完逐条对一遍，任何一条不一致都要改 README：

- 顶层键集合 ⊆ { 输入节点 `input.name` } ∪ { `__` 前缀隐藏键 }；
- `nodes` 的每个键都是 `dag_definition.json` 中真实存在的脚本节点 `node_id`；
- 每个 `nodes.<node_id>.<name>` 都在该节点脚本 `io_schema.inputs` 里，且**不在**该节点的
  入边 `targetHandle` 里（未被边连接）；
- 示例里的必填项齐全，能被 `create_analysis_workflow` 接受（无 missing input / 解析错误）；
- 产物契约名与脚本 `io_schema.outputs`、`outputs.json` 键名一致；
- README / `dag_definition.json` grep 不到真实文件 ID、数据集 ID、真实样本名、项目真实路径、项目 / 分析名
  （脱敏检查，见开头「数据脱敏」）。

---

## 六、创建 / 更新工作流的推荐流程

1. **先盘点当前项目脚本，能复用就直接复用**：`list_project_scripts` 列出当前项目已有脚本；
   若其中已有满足需求的脚本（功能匹配、输入输出句柄能接上 DAG），**直接复用它的
   `script_id`**（引用现有脚本目录，不要复制 / 新建同名脚本）；
   对每个候选调用 `get_script`（`files=["io_schema"]`，需要看说明时读 `readme_content`）
   确认 inputs / outputs 句柄名。只有项目里确实没有可用脚本时，才按
   `analysis-script-authoring` 新建脚本，拿到新的 `script_id` 后再继续编排。
2. **先画数据流，再写 JSON**：明确
   - 哪些数据是工作流级参数 → 建 `node_type="input"` 输入节点；
   - 哪个脚本按样本散列（`scatter: "each"`）；
   - 哪个脚本消费整个样本（普通边）；
   - 哪个脚本合并多样本（`gather.list`）；
   - 输入节点 `outputs` 的端口名，以及每条边两端的句柄。
3. **先写 README，再建工作流**：按第五节模板写好 README（节点表、工作流级 / 节点级参数表、
   完整可复制的 `request_param` 示例、产物、运行方式），
   `create_workflow` 时通过 `readme` 参数一并提交；`dag_definition` 可直接给 JSON 对象。
   README 必须先于或同时于 DAG 落地，不能留到最后补。
4. **核对结果**：`get_workflow` 重新读取 `dag_definition` 与 `readme_content`，确认 nodes / edges
   与预期一致（尤其输入节点的 `outputs`、`scatter: "each"`、边的 `targetHandle`），并逐条
   对照第五节的「校验」清单核对 README。
5. **修改工作流**：先 `get_workflow` 拿现有 DAG，在完整结构上改，再用
   `update_workflow` 整体提交；DAG 有变化时**同步**用 `update_workflow(file="readme", content=...)`
   更新 README。节点与边都在同一份 `nodes` 数组里，不存在单独的 `inputs` 键需要保留。
6. **提交运行**：`create_analysis_workflow`（可带 `request_param`，只创建不运行）或
   `update_analysis_workflow`（可改参数，只更新不运行）之后，统一用 `run_analysis_workflow`
   （`analysis_id` + 可选 `cache_type`，参数取记录上已保存的值；默认阻塞，可传 `async=true` 后用 `wait_task`）提交运行。
   失败时结合返回的 `log` / `log_path` 与节点日志检查散列展开数量和句柄取值。

---

## 七、常见错误

| 现象 | 原因 | 修正 |
| --- | --- | --- |
| 节点全部没展开 / DAG 为空 | 脚本节点写了 `scatter: "each"` 但没有来自输入节点的入边 | 建输入节点并连到该脚本节点的输入句柄 |
| 展开源歧义 / 编译报错 | 一个脚本节点连了多个不同输入节点 | scatter 节点只能由一个输入节点驱动 |
| 散列实例的输入是空 | 边的 `sourceHandle` 不是输入节点 `outputs` 的键，或 `targetHandle` 不是脚本句柄 | 对齐输入节点 `outputs` 与脚本 `io_schema.inputs` |
| FileSelect 解析后没有端口键 | 输入节点缺 `input.port_name`，或 `port_name` 与 `outputs` 不一致 | 补 `port_name` 并让 `outputs` 只有一个同名键 |
| 表单里重复要求填写 reads1 / reads2 | 输入节点 `outputs` 已含 reads1/reads2，又重复声明其它输入 | 只保留一个 DatasetSelect 输入节点 |
| 边连不上 / 输入校验失败 | `sourceHandle` / `targetHandle` 不在声明中 | 用 `get_script(files=["io_schema"])` 核对句柄名 |
| 运行时报找不到脚本 | `script_id` 填了数据库主键 | 改用脚本目录名 UUID（`script_id`） |
| 画布节点 id 冲突 | `node_id` 重复 | 保证全局唯一（输入节点与脚本节点同一命名空间） |
| 多个脚本节点用了同名输入（如都叫 `input` / `threads`） | 正常情况，不是错误 | 参数按 `node_id` 隔离（`request_param.nodes.<node_id>.<name>`），无需改名 |
| 节点参数填了却读不到 | 脚本节点的参数不在顶层，而在 `request_param.nodes.<node_id>` 分组里 | 按 `nodes.<node_id>.<input_name>` 提交；只有输入节点的 `input.name` 在顶层 |
| gather 节点拿不到列表 | `gather.field` 与边上的 `targetHandle` 不一致 | 两处改成同一个输入句柄名 |
| 用了旧的 `inputs[]` / `scatter.names` / `$self` | 结构已统一 | 改成 `node_type="input"` 输入节点 + `scatter: "each"` + edges 绑定 |
| 节点参数填在顶层，某节点读不到值 | 脚本节点输入应写在 `request_param.nodes.<node_id>.<name>` | 按 README 参数表把节点级参数移进 `nodes.<node_id>` |
| README 缺参数 / 参数层级写错 | 修改 DAG 后没同步更新 README | 按第五节模板与校验清单更新 `file="readme"` |

---

## 八、提交前检查清单

- [ ] 已用 `list_project_scripts` 盘点当前项目脚本：有可用脚本时已复用其 `script_id`，
      仅在没有可用脚本时才新建；
- [ ] 每个 `script_id` 都能在 `list_project_scripts` / `get_script` 中找到；
- [ ] 每个 `node_id` 全局唯一（输入节点与脚本节点同一命名空间）；
- [ ] 输入节点都有 `node_type: "input"`、`input`、`outputs`；
- [ ] 脚本节点都有 `node_type: "script"`；
- [ ] 每条边的 `source` / `target` 都是 `node_id`；
- [ ] 每条边的 `sourceHandle` 都是 source 节点（输入节点 `outputs` 或脚本 `io_schema.outputs`）声明的端口；
- [ ] 每条边的 `targetHandle` 都存在于 target 脚本 `io_schema.inputs`；
- [ ] FileSelect 输入节点有 `input.port_name`，且等于 `outputs` 的唯一键；
- [ ] DatasetSelect 输入节点的 `outputs` 键与 `input.columns` 一致；
- [ ] `scatter` 只写 `"each"`，且该节点恰好有一个输入节点来源；
- [ ] `gather.field` 与边上 `targetHandle` 一致；
- [ ] 不再出现顶层 `inputs[]`、`scatter.names`、`scatter.field`、`bind`、`$self`；
- [ ] `edges` 没有多余的 `id` 字段；
- [ ] README 按第五节模板写好并已写入工作流：节点表、工作流级 / 节点级参数表、完整可复制的
      `request_param` 示例（顶层键 = 输入节点 `input.name`，节点级在 `nodes.<node_id>`）、
      产物清单、运行方式；
- [ ] README 的 `nodes` 键与 `dag_definition.json` 的 `node_id` 逐字一致，且只包含未被边连接的输入；
- [ ] README / `dag_definition.json` 已完成脱敏：无真实文件 ID、数据集 ID、真实样本名与样本数量、
      项目真实路径、真实项目 / 分析名（公共软件名与参数默认值保持不变）；
- [ ] DAG 有变化时 README 已同步更新（`update_workflow(file="readme")`）。
