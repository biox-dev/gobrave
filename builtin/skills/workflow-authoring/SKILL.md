---
name: workflow-authoring
description: 创建 / 更新 gobrave 分析工作流的规范入口。工作流由脚本节点组成，本技能逐项说明 dag_definition 的结构（nodes / edges / inputs）、node_id 与 script_id 的正确来源、edges 的句柄契约，并重点说明工作流级 inputs 的声明边界（只有 scatter 散列维度与跨节点共享参数才需要写，脚本 io_schema 已声明的普通输入会自动出表单，不要重复搬运）、Scatter（mode=each：field 指向工作流级输入名，names 为该输入的 columns 且必须对应脚本 io_schema.inputs 句柄）与 Gather（mode=list：field 为下游接收列表的输入句柄）的用法、DatasetSelect 与 request_param 的对应关系、典型 scatter/gather 组合、完整最小示例、常见错误与排查清单。用户要求新建工作流、编排脚本节点、按样本并行（scatter）、合并多样本结果（gather）或修改 DAG 时使用。
disable-render: true
---

## 工作流编排：由脚本节点组成的 DAG

一个工作流（workflow）就是一张 `dag_definition`，由三部分组成：

1. **脚本节点 `nodes[]`**：每个节点引用一个已存在的脚本（`script_id`）；
2. **边 `edges[]`**：把上游脚本的输出句柄连到下游脚本的输入句柄；
3. **工作流级输入 `inputs[]`（可选）**：运行分析时渲染成表单，`name` 就是
   `create_analysis_workflow` 的 `request_param` 键；只为散列维度与跨节点共享参数声明。

> 工作流里没有“输入节点”。表单项来自两处：顶层 `inputs[]`（工作流级参数），
> 以及脚本自身 `io_schema.inputs` 中**未被 `edges` 连接**的输入（后端自动补进表单）。
> 因此普通输入不需要写进 `inputs[]`。可视化接口会在展示时临时补一个输入节点和连线，
> 但那只是视图，不属于 `dag_definition`。

先记住四条硬约束：

- `script_id` 是**脚本目录名 UUID**（`list_project_scripts` / `get_script` 返回的
  `script_id`），不是数据库主键；
- `edges` 的 `sourceHandle` / `targetHandle` 必须能在对应脚本
  `io_schema.json` 的 `outputs` / `inputs` 中找到；
- `node_id` 是任意唯一字符串，建议用 `<script_id>_1`、`<script_id>_2`；
  `edges` 不需要写 `id`；
- **顶层 `inputs[]` 只声明「工作流级」参数**：主要是 `scatter` 需要散列的维度
  （如 `DatasetSelect(reads)`）。脚本 `io_schema.inputs` 里已经声明的普通输入
  （如 `index_prefix`、`annotation_file` 这类 `FileSelect`）会被自动合并进表单，
  **不要再抄到 `inputs[]` 里**，见 1.3 节。

---

## 一、DAG 结构

```json
{
  "nodes": [
    {
      "node_id": "fdab7fc9-5ade-49f2-ab91-62beca52c9e1_1",
      "script_id": "fdab7fc9-5ade-49f2-ab91-62beca52c9e1",
      "position": { "x": -153.41, "y": -196.57 },
      "scatter": {
        "field": "reads",
        "mode": "each",
        "names": ["reads1", "reads2"]
      }
    },
    {
      "node_id": "216eb164-2d34-4770-a9e2-a6c34ee21fc6_1",
      "script_id": "216eb164-2d34-4770-a9e2-a6c34ee21fc6",
      "position": { "x": 265.11, "y": -138.35 }
    }
  ],
  "edges": [
    {
      "source": "fdab7fc9-5ade-49f2-ab91-62beca52c9e1_1",
      "sourceHandle": "clean_r1",
      "target": "216eb164-2d34-4770-a9e2-a6c34ee21fc6_1",
      "targetHandle": "reads1"
    },
    {
      "source": "fdab7fc9-5ade-49f2-ab91-62beca52c9e1_1",
      "sourceHandle": "clean_r2",
      "target": "216eb164-2d34-4770-a9e2-a6c34ee21fc6_1",
      "targetHandle": "reads2"
    }
  ],
  "inputs": [
    {
      "name": "reads",
      "label": "reads",
      "type": "DatasetSelect",
      "input_type": "file",
      "db": true,
      "columns": ["reads1", "reads2"]
    }
  ]
}
```

上面就是 `dag_definition.json`
的结构：一个按样本散列的清洗脚本 + 一个下游比对脚本。

### 1.1 nodes[] 字段

| 字段 | 必填 | 说明 |
| --- | --- | --- |
| `node_id` | 是 | 节点唯一标识，任意字符串；同一 DAG 内不能重复。建议 `<script_id>_<序号>`。 |
| `script_id` | 是 | 脚本目录名 UUID，不是数据库主键。 |
| `position` | 否 | 画布坐标 `{"x": number, "y": number}`，仅影响 UI 初始布局，可省略。 |
| `scatter` | 否 | 按样本展开节点实例，见第三节。 |
| `gather` | 否 | 收拢上游多样本输出，见第四节。 |
| `inputs` / `outputs` | 否 | **不要手写**。运行时由服务端用脚本 `io_schema.json` 合并补全；手写会覆盖脚本 schema，导致句柄契约与脚本不一致。 |

### 1.2 edges[] 字段

```json
{"source": "上游 node_id", "sourceHandle": "上游 outputs 句柄", "target": "下游 node_id", "targetHandle": "下游 inputs 句柄"}
```

- 只写这四个字段，**不需要 `id`**（后端落盘时会剔除，可视化时再派生）；
- `source` / `target` 用的是 `node_id`，不是 `script_id`；
- `sourceHandle` 必须来自上游脚本 `io_schema.outputs` 的 `name`；
- `targetHandle` 必须来自下游脚本 `io_schema.inputs` 的 `name`。

### 1.3 inputs[] 字段

`inputs[]` 是**工作流级表单**，条目结构与脚本 `io_schema.inputs` 相同：

- `name`：表单键，也是运行分析时 `request_param` 的键；
- `type`：控件类型，常用 `DatasetSelect`、`FileSelect`、`BaseInput`、
  `BaseInputNumber`、`BaseSelect`、`BaseSwitch` 等；
- `label`：展示名；
- `columns`：`DatasetSelect` 用来声明“一个输入展开成多列”；
- `input_type` / `db`：文件类输入使用，通常 `"input_type": "file"`、`"db": true`。

`inputs[]` 是**可选项**，不是“把所有脚本输入都搬上来”的清单。表单的实际来源是：

1. **顶层 `dag_definition.inputs`**（工作流级参数）—— 全部并进表单；
2. **脚本自身 `io_schema.inputs`** 中既没有被 `edges` 连接、也没有被第 1 项接管的名字
   —— 由后端自动补进表单，用户照样能填，`request_param` 里按名字传即可。

因此只有下面两种情况需要写 `inputs[]`：

- **散列维度**：`node.scatter.field` 引用的那个输入（如 `DatasetSelect(reads)`）。
  散列必须由工作流级提供，脚本自己的 `columns` 无法表达“按样本展开成数组”。
- **真正的工作流级共享参数**：同一个参数要给多个节点共用、只填一次；
  或需要用工作流级声明覆盖某个脚本 `io_schema` 里的同名输入。

**普通输入不要写进 `inputs[]`**。前提是该脚本的 `io_schema.inputs` 已经声明了它
（如 `index_prefix`、`annotation_file`），此时 DAG 里只需要散列维度：

✅ 正确 —— 只声明散列维度，其余输入由脚本 `io_schema` 自动出表单：

```json
[
  { "name": "reads", "type": "DatasetSelect", "columns": ["reads1", "reads2"] }
]
```

❌ 冗余 —— 把脚本已声明的普通输入抄到工作流级：

```json
[
  { "name": "reads", "type": "DatasetSelect", "columns": ["reads1", "reads2"] },
  { "name": "index_prefix",    "type": "FileSelect" },
  { "name": "annotation_file", "type": "FileSelect" }
]
```

后两项会被后端按名字去重（同名脚本输入不再重复出表单），功能上“不至于报错”，
但 DAG 变长、易与脚本 `io_schema` 漂移，还把这几个参数错误地提升成了
「全工作流共享」—— 一旦有多个脚本各自声明了同名参数、语义却不同，就会互相串值。

同时**不要为同一个数据重复声明多个输入**：`DatasetSelect(name=reads, columns=[reads1, reads2])`
已经覆盖了 reads1 / reads2 两列，**不要再额外声明 `reads1`、`reads2` 两个 FileSelect**。

---

## 二、工作流级输入如何变成 request_param

以 `DatasetSelect` 为例：

```json
{
  "name": "reads",
  "type": "DatasetSelect",
  "input_type": "file",
  "db": true,
  "columns": ["reads1", "reads2"]
}
```

运行分析时 `create_analysis_workflow` 的 `request_param` 这样传：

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
`S1`），scatter 展开时用它生成样本 label / 节点名称；脚本也可以按
`params.reads[i].node_name` 或 `params$reads$node_name` 读取。

这个数组就是 `scatter.field = "reads"` 时被展开的数据源，也正是 `inputs[]` 必须声明它的原因。

其他类型（`BaseInput` / `BaseInputNumber` / `FileSelect` 等）按各自规则进入
`params`，详细规则见 `analysis-io-schema-spec` 技能。这类输入**通常不需要**
写进 `inputs[]`：脚本 `io_schema.inputs` 已声明且未被边连接时，后端会直接把它
渲染成表单字段，运行时按同名键传 `request_param` 即可。

---

## 三、Scatter：按样本展开脚本节点

### 3.1 写法

```json
"scatter": {
  "field": "reads",
  "mode": "each",
  "names": ["reads1", "reads2"]
}
```

| 字段 | 说明 |
| --- | --- |
| `field` | **必须是顶层 `inputs[].name`**，且该输入解析后是数组。示例中为 `reads`。 |
| `mode` | 推荐且最稳妥的取值是 `each`：数组里每个元素展开成一个节点实例。`list` 只在部分调度路径支持，跨调度器不安全，除非明确知道运行环境，否则不要用。 |
| `names` | 每个实例消费的输入句柄列表，必须与脚本 `io_schema.inputs` 的 `name` 一致。 |

### 3.2 运行语义

- 假设 `reads` 解析出 N 个样本，则声明 `scatter` 的这个节点会展开成 N 个实例，
  每个实例拿到数组里的一个元素；
- 每个实例的 `names` 句柄（`reads1`、`reads2`）直接取该元素里的同名字段，
  脚本仍然读 `params$reads1` / `params$reads2`（Python 为 `params["reads1"]`）；
- 因为是“一个输入列 = 一个句柄”，`names` 通常就等于该输入的 `columns`；
- 这些句柄已经由工作流级输入提供，构建表单时不会再要求用户单独填写，
  `request_param` 里也**不需要**再出现 `reads1` / `reads2` 顶层键。

### 3.3 与 io_schema 的关系

被 scatter 的那个脚本，其 `io_schema.json` 必须有 `reads1` / `reads2` 两个输入句柄，
`scatter.names` 才能对上；如果脚本只声明了一个 `reads` 输入句柄，则有两种选择：

1. **推荐**：把脚本 io_schema 的 inputs 改成 `reads1` / `reads2` 两列，与
   `DatasetSelect.columns` 对齐；
2. 兼容写法：`scatter` 写成 `{"field": "reads", "mode": "each"}`，脚本只声明
   `reads` 一个输入句柄，脚本里按 `params$reads$reads1` 读取整个样本对象。
   只有既有脚本确实这样写时才使用，新脚本优先用第 1 种。

### 3.4 散列节点不要重复声明输入

`names` 里的句柄来自工作流级输入，不应再出现在工作流级 `inputs[]` 中，
否则用户在表单里会被要求重复填写同一批文件。

---

## 四、Gather：把多样本输出收成列表

### 4.1 写法

```json
"gather": {
  "field": "bam_list",
  "mode": "list"
}
```

| 字段 | 说明 |
| --- | --- |
| `field` | **下游节点的输入句柄名**，必须与指向该句柄的 `edges[].targetHandle` 一致。 |
| `mode` | 固定 `list`：把上游所有样本实例在该句柄上的输出收成一个数组。 |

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
      "node_id": "clean_1",
      "script_id": "<clean-script-id>",
      "scatter": { "field": "reads", "mode": "each", "names": ["reads1", "reads2"] }
    },
    {
      "node_id": "align_1",
      "script_id": "<align-script-id>"
    },
    {
      "node_id": "merge_1",
      "script_id": "<merge-script-id>",
      "gather": { "field": "bam_list", "mode": "list" }
    }
  ],
  "edges": [
    { "source": "clean_1", "sourceHandle": "clean_r1", "target": "align_1", "targetHandle": "reads1" },
    { "source": "clean_1", "sourceHandle": "clean_r2", "target": "align_1", "targetHandle": "reads2" },
    { "source": "align_1", "sourceHandle": "bam", "target": "merge_1", "targetHandle": "bam_list" }
  ],
  "inputs": [
    {
      "name": "reads",
      "label": "reads",
      "type": "DatasetSelect",
      "input_type": "file",
      "db": true,
      "columns": ["reads1", "reads2"]
    }
  ]
}
```

说明：

- `clean_1` 按 `reads` 的每个样本展开；
- `align_1` 没有 scatter/gather，但它连接了 sample 节点，会跟随上游样本展开；
- `merge_1` 声明 `gather.list(bam_list)`，只运行一次，`params.bam_list` 是
  `align_1` 所有样本输出的数组。`bam_list` 必须同时是 `merge` 脚本的输入句柄，
  也是边上的 `targetHandle`。

---

## 五、创建 / 更新工作流的推荐流程

1. **列出并确认脚本**：`list_project_scripts` 找到候选脚本；
   对每个候选调用 `get_script`（`files=["io_schema"]`）确认 inputs / outputs 句柄名。
2. **先画数据流，再写 JSON**：明确
   - 哪个脚本按样本散列（`scatter`）；
   - 哪个脚本消费整个样本（普通边）；
   - 哪个脚本合并多样本（`gather`）；
   - 哪些输入**必须**是工作流级 `inputs[]`：默认只有散列维度，加上确实要跨节点
     共用一份的参数；脚本 `io_schema.inputs` 已声明的普通输入不要重复搬运。
3. **创建工作流**：`create_workflow`，`dag_definition` 可直接给 JSON 对象；
   建议同时给 `readme` 说明输入与产物。
4. **核对结果**：`get_workflow` 重新读取 `dag_definition`，确认 nodes / edges /
   inputs 与预期一致（尤其散列维度输入没有被漏掉，也没有被普通输入撑大）。
5. **修改工作流**：先 `get_workflow` 拿现有 DAG，在完整结构上改，再用
   `update_workflow` 整体提交。**不要只提交 nodes / edges**：
   显式带上 `inputs` 最稳妥；确实省略 `inputs` 键时后端会沿用已有值，
   但要清空必须提交 `"inputs": []`。
6. **提交运行**：`create_analysis_workflow`（可带 `request_param`，默认创建后阻塞运行到结束）
   或 `update_analysis_workflow`（可改参数，默认更新后阻塞运行）；已有分析运行且只想重跑时用
   `run_analysis_workflow`（只接受 `analysis_id` + 可选 `cache_type`，参数取记录上已保存的值）。
   失败时结合返回的 `log` / `log_path` 与节点日志检查散列展开数量和句柄取值。

---

## 六、常见错误

| 现象 | 原因 | 修正 |
| --- | --- | --- |
| 节点全部没展开 / DAG 为空 | `scatter.field` 不是工作流级 `inputs[].name` | 改成顶层 `inputs` 里那个输入名（如 `reads`） |
| 散列实例的输入是空 | `scatter.names` 与脚本 `io_schema.inputs` 句柄不一致 | 逐字对齐句柄名；通常 `names` = 该输入的 `columns` |
| 表单里重复要求填写 reads1 / reads2 | 工作流级 `inputs` 同时声明了 `DatasetSelect(reads)` 和 `reads1`/`reads2` | 只保留 `DatasetSelect`，删除重复输入 |
| DAG 里堆了一串 `FileSelect`（`index_prefix`、`annotation_file` 等） | 把脚本 `io_schema.inputs` 已有的普通输入抄进了工作流级 `inputs[]` | 删掉这些条目，交给脚本 `io_schema` 自动出表单；`inputs[]` 只留散列维度与真正的共享参数 |
| 多个脚本同名参数互相串值 | 该参数被提升为工作流级共享输入，只填了一份 | 从 `inputs[]` 移除，让各脚本使用自己的 `io_schema` 输入 |
| 边连不上 / 输入校验失败 | `sourceHandle` / `targetHandle` 不在脚本 io_schema 中 | 用 `get_script(files=["io_schema"])` 核对句柄名 |
| 运行时报找不到脚本 | `script_id` 填了数据库主键 | 改用脚本目录名 UUID（`script_id`） |
| 画布节点 id 冲突 | `node_id` 重复 | 保证唯一，建议 `<script_id>_<序号>` |
| gather 节点拿不到列表 | `gather.field` 与边上的 `targetHandle` 不一致 | 两处改成同一个输入句柄名 |
| 修改 DAG 后 inputs 消失 | 提交的 DAG 没有带 `inputs` | 显式带上原 `inputs`；或省略 `inputs` 键让后端沿用 |

---

## 七、提交前检查清单

- [ ] 每个 `script_id` 都能在 `list_project_scripts` / `get_script` 中找到；
- [ ] 每个 `node_id` 唯一；
- [ ] 每条边的 `source` / `target` 都是 `node_id`；
- [ ] 每条边的 `sourceHandle` / `targetHandle` 都存在于对应脚本 io_schema；
- [ ] `scatter.field` 指向工作流级 `inputs[].name`；
- [ ] `scatter.names` 与脚本输入句柄一致，且未重复声明为顶层输入；
- [ ] `gather.field` 与边上 `targetHandle` 一致；
- [ ] `inputs[]` 只包含散列维度（`scatter.field` 引用的输入）与真正的工作流级共享参数；
- [ ] 脚本 `io_schema.inputs` 已声明的普通输入（如 `index_prefix`、`annotation_file`）
      没有重复出现在 `inputs[]` 中；
- [ ] `inputs[]` 完整（不会误删已有的散列维度 / 共享参数）；
- [ ] `edges` 没有多余的 `id` 字段。
