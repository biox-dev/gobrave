---
name: workflow-authoring
description: 创建 / 更新 gobrave 分析工作流的规范入口。工作流由两类节点组成：输入节点（node_type=input，声明工作流级参数 input 与输出端口 outputs）和脚本节点（node_type=script，引用 script_id），二者由 edges 连接。本技能说明 dag_definition 的 nodes / edges 结构、node_id 与 script_id 来源、输入节点的 input/outputs 与参数包装规则（FileSelect 按 port_name 包成端口键 map、DatasetSelect 按 columns 展开）、节点参数按 node_id 隔离（request_param.nodes.<node_id>.<name>，不同节点同名输入互不冲突）、edges 的句柄契约、Scatter（脚本节点写 scatter="each"，展开源由入边推导）与 Gather（field + mode=list）的用法、DatasetSelect/FileSelect 与 request_param 的对应关系、典型组合、完整最小示例、常见错误与排查清单。用户要求新建工作流、编排脚本节点、按样本并行（scatter）、合并多样本结果（gather）或修改 DAG 时使用。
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
      "node_id": "fdab7fc9-5ade-49f2-ab91-62beca52c9e1_1",
      "node_type": "script",
      "script_id": "fdab7fc9-5ade-49f2-ab91-62beca52c9e1",
      "position": { "x": -153.41, "y": -196.57 },
      "scatter": "each"
    },
    {
      "node_id": "216eb164-2d34-4770-a9e2-a6c34ee21fc6_1",
      "node_type": "script",
      "script_id": "216eb164-2d34-4770-a9e2-a6c34ee21fc6",
      "position": { "x": 265.11, "y": -138.35 }
    }
  ],
  "edges": [
    { "source": "input-reads", "sourceHandle": "reads1", "target": "fdab7fc9-5ade-49f2-ab91-62beca52c9e1_1", "targetHandle": "reads1" },
    { "source": "input-reads", "sourceHandle": "reads2", "target": "fdab7fc9-5ade-49f2-ab91-62beca52c9e1_1", "targetHandle": "reads2" },
    { "source": "fdab7fc9-5ade-49f2-ab91-62beca52c9e1_1", "sourceHandle": "clean_r1", "target": "216eb164-2d34-4770-a9e2-a6c34ee21fc6_1", "targetHandle": "reads1" },
    { "source": "fdab7fc9-5ade-49f2-ab91-62beca52c9e1_1", "sourceHandle": "clean_r2", "target": "216eb164-2d34-4770-a9e2-a6c34ee21fc6_1", "targetHandle": "reads2" }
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
  顶层 `request_param.<input_name>`，不要写进 `nodes` 分组。

---

## 二、输入节点如何变成 request_param

以 `DatasetSelect` 为例，输入节点 `input.name = "reads"`、
`input.columns = ["reads1","reads2"]`。运行分析时 `request_param` 这样传：

```json
{
  "reads": {
    "dataset": "2105122068277235712",
    "reads1": "*_R1.fq.gz",
    "reads2": "*_R2.fq.gz"
  }
}
```

后端按 `columns` 的通配模式在所选数据集里匹配文件，解析成**每个样本一条**的数组：

```json
{
  "reads": [
    { "node_name": "S1", "reads1": { "path": ".../S1_R1.fq.gz" }, "reads2": { "path": ".../S1_R2.fq.gz" } },
    { "node_name": "S2", "reads1": { "path": ".../S2_R1.fq.gz" }, "reads2": { "path": ".../S2_R2.fq.gz" } }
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

## 五、创建 / 更新工作流的推荐流程

1. **列出并确认脚本**：`list_project_scripts` 找到候选脚本；
   对每个候选调用 `get_script`（`files=["io_schema"]`）确认 inputs / outputs 句柄名。
2. **先画数据流，再写 JSON**：明确
   - 哪些数据是工作流级参数 → 建 `node_type="input"` 输入节点；
   - 哪个脚本按样本散列（`scatter: "each"`）；
   - 哪个脚本消费整个样本（普通边）；
   - 哪个脚本合并多样本（`gather.list`）；
   - 输入节点 `outputs` 的端口名，以及每条边两端的句柄。
3. **创建工作流**：`create_workflow`，`dag_definition` 可直接给 JSON 对象；
   建议同时给 `readme` 说明输入与产物。
4. **核对结果**：`get_workflow` 重新读取 `dag_definition`，确认 nodes / edges
   与预期一致（尤其输入节点的 `outputs`、`scatter: "each"`、边的 `targetHandle`）。
5. **修改工作流**：先 `get_workflow` 拿现有 DAG，在完整结构上改，再用
   `update_workflow` 整体提交。节点与边都在同一份 `nodes` 数组里，不存在单独的
   `inputs` 键需要保留。
6. **提交运行**：`create_analysis_workflow`（可带 `request_param`，默认创建后阻塞运行到结束）
   或 `update_analysis_workflow`（可改参数，默认更新后阻塞运行）；已有分析运行且只想重跑时用
   `run_analysis_workflow`（只接受 `analysis_id` + 可选 `cache_type`，参数取记录上已保存的值）。
   失败时结合返回的 `log` / `log_path` 与节点日志检查散列展开数量和句柄取值。

---

## 六、常见错误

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

---

## 七、提交前检查清单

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
- [ ] `edges` 没有多余的 `id` 字段。
