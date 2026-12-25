---
name: external-data-import
description: 外部数据导入与数据库索引建立规范。当用户要求用表格（CSV / TSV / Excel 清单，如 `seq_meta.csv` 这类型号表）里登记的文件跑 RNA-seq 等流程，或流程 / 脚本的输入组件是 DatasetSelect，或需要把表格中的具体文件登记到数据集时使用：必须先 list_dataset + ask_user 让用户选择目标数据集，再 get_dataset 取数据集工作目录，按表格里的真实文件名创建软链接，最后 import_dataset_dir_files 导入并用 list_file 校验。建立参考数据库 / 基因组索引时同样先询问数据集：list_file roles=[DATABASE] 查不到已有索引时，为每个索引在数据集目录下建一个独立的顶级子目录（不与其它索引共用目录），用户未特别说明时用 create_analysis_node_job 建库而不是在宿主机手工跑命令；建好后 import_dataset_dir_files(role=DATABASE) 导入，再用 list_file 查看，前缀式索引（bwa / bowtie2 / samtools 等）用 update_file 补填 prefix，脚本里优先读 prefix_path（空时回退 path）。
disable-render: true
---

# 外部数据导入与数据库索引建立规范

**适用场景（任一命中即走本技能）**：

- 用户给出一个表格路径（如 `/…/<项目目录>/<数据清单>.csv`），
  要求对表格里登记的数据执行 RNA-seq、WGS、宏基因组等分析；
- 流程 / 脚本的输入组件是 `DatasetSelect`（需要「一个数据集 + 每列一个通配模式」）；
- 用户要求把表格里的具体文件（或某个目录）添加到数据集；
- 需要准备参考数据库 / 基因组索引（BWA、Bowtie2、STAR、samtools faidx、Kraken2 等）。

**核心原则**：数据必须先「落到数据集工作目录并被 `go_file` 登记」，才能被 `DatasetSelect`、
`FileSelect` 和脚本使用。**不允许**让脚本直接引用表格里的原始绝对路径绕开数据集，
也不允许在未询问用户的情况下自行挑一个数据集写入。

> **数据脱敏**：本技能里所有路径 / 文件名 / 数据集 ID 都是占位示例。后续写进 README、io_schema、
> 脚本或 `save_memory` 的文本一律脱敏（不要写真实样本名、样本数量、真实文件 / 数据集 ID、项目路径、
> 真实项目名；公共软件名、通配模式与参数默认值保持不变），口径见 `analysis-script-authoring` 开头「数据脱敏」。

~~~text
表格 / 原始目录
   │  ① 读表格，整理「真实文件路径 + 真实文件名」
   ▼
list_dataset → ask_user 选目标数据集（用户已明确指定可跳过）
   │  ② get_dataset 拿到数据集工作目录 path
   ▼
在数据集目录下创建导入子目录，按真实文件名建立软链接
   │  ③ import_dataset_dir_files(dataset_id) 登记 go_file
   ▼
list_file(dataset_id) 校验文件已出现且名字与模式匹配
   │
   ▼
DatasetSelect / FileSelect / 脚本使用（脚本索引读 prefix_path）
~~~

---

## 零、硬规则（违反即返工）

1. **先问数据集，再写盘**。除非用户在消息里已经明确说「加到数据集 X / `@dataset:<id>`」，
   否则必须先 `list_dataset` 列出当前项目的数据集，再用 `ask_user`（`single_choice`）让用户选；
   选项不够时 `allow_custom: true`。**不要**自己按名字猜一个数据集，也不要默认用第一个。
2. **软链接名必须是表格里的真实文件名**。`DatasetSelect` 用文件路径的 basename 做通配匹配
   （`*_R1.fq.gz` 之类），链接名被改成 `sample1_R1.fq.gz` 之类的展示名会让匹配失效。
   只有不同样本真实 basename 完全相同、确实无法区分时，才加最小必要前缀，并在汇报里说明。
3. **只建软链接，不复制大文件**。原始数据动辄几十 GB，`ln -s` 即可；导入器会跟随软链接，
   但登记的 `path` 始终是数据集目录内的链接路径，不会把外部路径写进项目。
4. **导入后必须校验**。`import_dataset_dir_files` 返回 `imported / skipped / failed` 后，
   必须再 `list_file` 确认文件真的出现在目标数据集里；`failed > 0` 要读 `errors` 并处理。
5. **建索引前先查重**。调用 `list_file(dataset_id, roles=["DATABASE"])` 检查是否已有可用索引
   （比对 `file_name` / `path` / `prefix`）；已有就直接复用，不要重复建库。
6. **每个索引独占数据集目录下的一个顶级子目录**。索引目录直接建在数据集根下：
   `<dataset_dir>/<索引名>/`，如 `<dataset_dir>/<参考名>.bowtie2/`。
   - **不要**把新索引塞进数据集根下已有的公共索引目录（如 `bowtie2_index/`）再嵌套一层；
   - **不要**和别的索引共用同一个 DATABASE 目录 —— 一条 DATABASE 记录只有一个 `prefix`，
     新索引登记到同一目录会覆盖旧索引的前缀，导致旧索引失效。
7. **建库用 `create_analysis_node_job` 跑**。用户没有特别说明时，不要在宿主机 / 终端手工执行
   `bowtie2-build` / `bwa index` / `STAR --runMode genomeGenerate` / `samtools faidx` 等建库命令，
   而是用 `create_analysis_node_job` 建一个 shell 命令型任务节点来跑（工具用容器里现有的 conda 环境，
   如 `mamba run -n rnaseq bowtie2-build ...`），索引产物写到节点 `output/`，再把索引文件拷到
   规则 6 的顶级索引目录。只有用户明确要求手工执行、或已有现成的建库脚本 / 节点时才走手工路径。
8. **导入统一用 `import_dataset_dir_files`**。索引建好后对目标数据集调用
   `import_dataset_dir_files(dataset_id="<id>", role="DATABASE")` 一次性导入目录与文件，
   **不要**用 `add_file_to_dataset` 逐个文件登记（也不要只登记一个文件后手工改 prefix）；
   导入后用 `list_file(dataset_id, roles=["DATABASE"])` 查看目录行、`prefix` 与 `prefix_path`。
9. **前缀式索引必须补 `prefix`**。BWA / bowtie2 / samtools 等工具用的是「前缀路径」而不是目录：
   用 `list_file` 拿到索引目录行的 `file_id`，调用
   `update_file(file_id="<目录行 id>", prefix="<前缀>", role="DATABASE")` 补前缀
   （`prefix` 只写相对 `path` 的文件名前缀，不写绝对路径），并在脚本里优先读
   `prefix_path`（为空时回退 `path`）。
10. **不要静默丢文件**。表格里有路径不存在 / 是目录 / 权限不足时，逐个记录并向用户汇报；
    不能只链接成功的那部分就当作完成。

---

## 一、从表格导入数据到数据集

### 1.1 读表格并整理真实文件清单

- 表格是 `@file:<id>` 时用 `get_file` 读；是本地路径时用 `exec` / `bash`
  `head` / `column -s, -t` / `python -c` 等读，**先看表头再取列**，不要猜列名。
- 找出「样本列 + 文件路径列」，典型形式：
  - 一列一个文件（`fastq` / `bam` / `vcf` 绝对路径）；
  - 两列配对（`R1` / `R2`，或 `fastq_1` / `fastq_2`）；
  - 多列多文件（`bam`、`bai`、`bed` 等）。
- **相对路径**相对表格所在目录解析，不要相对当前工作目录：
  `dirname(<table>) + "/" + <path>`；用 `realpath -e` 或 `test -e` 校验存在性。
- 汇总成「目标链接名 → 源绝对路径」清单。目标链接名优先取源文件的 basename，
  并确认同一批导入内 basename 唯一（重复时按硬规则 2 处理）。
- 只处理用户要求分析的那部分行（例如某个物种 / 某个项目），不要把整表无关样本一起导入。

### 1.2 询问目标数据集（必须）

1. `list_dataset()` 列出当前项目全部数据集（`dataset_id` / `dataset_name` / `description` / `path`）。
2. `ask_user` 单选，把数据集作为选项（`label` 用 `数据集名 — 描述`，`value` 用 `dataset_id`），
   并说明本次要导入的文件数量 / 类型；没有合适数据集时允许用户自定义输入新数据集名。
   - 用户选择已有数据集 → 用该 `dataset_id`。
   - 用户要新建 → `create_dataset` 后重新 `list_dataset` / `get_dataset` 拿 `path`。
3. **一次问清**，不要导入到一半再问第二个数据集。

### 1.3 定位数据集目录并创建导入子目录

`get_dataset(dataset_id)` 返回 `path`（数据集工作目录绝对路径）。在其下建一个**有意义的子目录**，
避免把链接散落在数据集根目录、也避免和已有文件冲突：

```bash
DATASET_DIR="<get_dataset 返回的 path>"
IMPORT_DIR="$DATASET_DIR/imported/<表格名去扩展名>"
mkdir -p "$IMPORT_DIR"
```

- 子目录名用表格名或数据主题（如 `imported/seq_meta`、`rnaseq_2024`），
  不要用 `tmp` / `新建文件夹` 这类无意义名称。
- 如果该子目录已存在，先 `ls -la` 看清内容；只补缺失链接，不要覆盖用户已有的真实文件。

### 1.4 按真实文件名建立软链接

逐条建立链接，目标名就是表格里的真实 basename：

```bash
SRC="/absolute/path/from/table/SAMPLE1_R1.fastq.gz"
DST="$IMPORT_DIR/SAMPLE1_R1.fastq.gz"
# 已存在同名真实文件（非链接）时不要覆盖，改用另一个导入子目录并汇报
[ -e "$DST" ] && [ ! -L "$DST" ] && echo "CONFLICT: $DST"
ln -s "$SRC" "$DST"
```

批量场景建议写成脚本（从表格解析 → 校验存在 → `ln -s` → 输出清单），一次执行，
最后统一校验：

```bash
# 校验链接可解析（不要只看名字）
find "$IMPORT_DIR" -maxdepth 1 -type l ! -exec test -e {} \; -print   # 坏链
ls -l "$IMPORT_DIR" | head
```

注意：

- 链接目标用**绝对路径**；相对链接会因工作目录变化失效。
- 源文件不存在 / 是目录 / 无读取权限的条目单独记下来，最后一并汇报。
- 同名冲突：优先换导入子目录；仍冲突才在链接名前加最短的样本标识，
  同时确认 `DatasetSelect` 的通配模式仍能唯一匹配。

### 1.5 导入并校验

1. `import_dataset_dir_files(dataset_id="<id>", role="DEFAULT")`：
   递归扫描数据集目录，把目录和文件登记为 `go_file`（按 `path + dataset_id` 判重，可重复执行）。
2. `list_file(dataset_id="<id>", roles=["DEFAULT"], limit=500)`（文件多时用 `dataset_id` 收窄范围）：
   - 确认本次链接的文件都出现，数量与清单一致；
   - 确认 `path` 指向数据集目录内的链接路径；
   - 若 `has_more=true` 且需要看全，按 `limit` 上限分页 / 用更小的 `dataset_id` 范围确认。
3. `skipped` 是已存在的条目（正常），`failed > 0` 必须读 `errors` 修复后重跑导入。
4. 如果给已有行补角色（例如先按 DEFAULT 导入、后来要标成 DATABASE），
   `import_dataset_dir_files` **不会**改已存在行的 role，需用 `update_file` 单独更新。

### 1.6 输入组件是 `DatasetSelect` 时

`DatasetSelect` 的值形如：

```json
{
  "dataset": "<dataset_id>",
  "reads1": "*_R1.fastq.gz",
  "reads2": "*_R2.fastq.gz"
}
```

- 先按 1.1–1.5 把文件导入用户选定的数据集，**再**创建 / 运行脚本或工作流节点；
- 通配模式必须依据**导入后的真实文件名**来写（`*` 任意长度、`?` 单字符），
  并让每一列都能唯一匹配到同一批样本；
- 建节点 / 工作流前用 `list_file` 复核文件名，避免出现「模式写了但文件没导入」；
- 只导入 R1 没有 R2、或命名不成对时，先向用户确认，不要生成半成品样本行。

---

## 二、参考数据库 / 基因组索引

### 2.1 先查已有索引

```
list_file(roles=["DATABASE"])                 # 当前项目所有数据集
list_file(dataset_id="<id>", roles=["DATABASE"])  # 指定数据集
```

- 有匹配的索引 → 直接复用，在汇报里给出 `file_id` / `path` / `prefix_path`。
- 没有 → 继续 2.2。
- `list_file` 返回的 `prefix` / `prefix_path` 可用于确认索引是否带前缀、前缀是否正确。

### 2.2 询问索引放在哪个数据集

与 1.2 相同：`list_dataset` + `ask_user` 单选，让用户选择目标数据集（或新建）。
索引通常集中放在一个「参考数据」数据集里，但仍然**必须由用户确认**。

### 2.3 建索引目录：数据集目录下的顶级子目录

`get_dataset(dataset_id)` 取 `path`，为**这一个索引**在数据集根下新建独立子目录：

```bash
DATASET_DIR="<get_dataset 返回的 path>"
INDEX_DIR="$DATASET_DIR/<参考名>.bowtie2"    # <基因组/参考名>.<工具>
mkdir -p "$INDEX_DIR"
```

- **必须建在数据集目录的顶级**，命名 `<参考名>.<工具>`（如 `<参考名>.bowtie2`、
  `GRCh38.bwa`、`GRCh38_gencode44.star`），一个索引一个目录；
- 不要嵌套成 `bowtie2_index/<参考名>/` 这种二级结构，也不要复用数据集里已有的公共索引目录
  （例如数据集里已有 `bowtie2_index/<旧参考名>.*`，新基因组就另建
  `<参考名>.bowtie2/`，否则两者共用一个目录会让 DATABASE 记录的 `prefix` 互相覆盖）；
- 索引体积大、耗时长：不要在一次 `exec` 里硬等，也不要在超时后重复启动建库。

### 2.4 用 `create_analysis_node_job` 建库（默认方式）

用户没有特别说明时，**不要**在宿主机 / 终端手工跑 `bowtie2-build` / `bwa index` /
`STAR --runMode genomeGenerate` / `hisat2-build` / `samtools faidx` 等建库命令，
而是建一个命令型分析节点来跑：

1. `create_analysis_node_job`：`language=shell`；容器模板取会话默认模板（先用 `update_session` 把 `container_template_id` 设为含对应工具链的模板）
   （生信工具统一走现有 conda 环境，如 `mamba run -n rnaseq bowtie2-build ...`，
   不写死安装路径、不在脚本里 `conda install`）；
2. 节点脚本把索引写进自己的 `output/`，并在末尾写 `output/outputs.json` 登记索引文件；
3. 节点成功后，用 `bash` 把 `output/` 下的索引文件拷到 2.3 建的顶级索引目录
   （`cp -f <节点 output>/*.bt2 "$INDEX_DIR"/`），再用 `ls` 确认文件齐全
   （bowtie2 是 `.1.bt2/.2.bt2/.rev.1.bt2/.rev.2.bt2` 等，BWA 是 `.amb/.ann/.bwt/.pac/.sa`）；
4. 用户明确要求手工执行，或已有现成建库脚本 / 节点时，才直接用 `exec` / `bash` 建库。

### 2.5 导入为 DATABASE 并用 `list_file` 校验

1. `import_dataset_dir_files(dataset_id="<id>", role="DATABASE")` —— 一次导入整个数据集目录，
   新索引目录（目录行 + 内部文件）都会被登记；**不要**用 `add_file_to_dataset` 逐个文件登记。
2. `list_file(dataset_id="<id>", roles=["DATABASE"], limit=500)` 查看结果：
   - 确认新索引的目录行存在、`path` 指向 2.3 的顶级索引目录；
   - 确认 `prefix` / `prefix_path` 是否正确（见 2.6），以及**旧索引记录的 `prefix` 没有被改动**；
   - 若索引根目录早前按 DEFAULT 导入过，导入会跳过它，此时用
     `update_file(file_id="<目录行 id>", role="DATABASE")` 修正角色。
3. 一个索引只对应一条 DATABASE 记录（目录行），不要把内部每个索引文件都标成 DATABASE。

### 2.6 前缀式索引：用 `update_file` 补 `prefix`

BWA / samtools / bowtie2 等使用「前缀」而不是单个文件，例如
`<参考名>.1.bt2`、`<参考名>.rev.1.bt2`… 或 `genome.bwt`。

- 让 `go_file.path` 指向**索引所在目录**，`prefix` 指向该目录内的**文件名前缀**
  （不带目录），二者由系统拼接为 `prefix_path = path/prefix`。
- 导入后用 `list_file` 找到该索引目录行的 `file_id`，再补前缀（`prefix` 归 `go_file`，
  用 `update_file`；数据集的名称 / 描述等元数据才用 `update_dataset`）：

```
update_file(
  file_id: "<list_file 返回的索引目录行 file_id>",
  prefix: "<前缀，如 <参考名> 或 GRCh38.fa>",
  role: "DATABASE"
)
```

- 补完再用 `list_file(dataset_id="<id>", roles=["DATABASE"])` 复核 `prefix` / `prefix_path`；
  `prefix_path` 才是脚本 / 工具真正要用的路径。
- **不要**把整个绝对路径写进 `prefix`；`prefix` 只写相对 `path` 的前缀。`path` 需要修正时
  同时传 `path`。
- 前缀取法要与脚本 / 工具调用一致：`bowtie2 -x` / `bwa mem` 都吃这个前缀，参考基因组
  `.fa` 路径则由使用方式决定，拿不准时向用户确认工具用法，或按已有同类索引的 `prefix` 对齐。

### 2.6 脚本里读 `prefix_path`

`FileSelect` / `DatasetSelect` 解析后的 `params.json` 中，只有设置了 `prefix` 才会带
`prefix` 与 `prefix_path`；否则只有 `path`。脚本必须兼容两种形态，**优先用 `prefix_path`**：

R / qmd：

```r
params <- jsonlite::read_json("params.json", simplifyVector = TRUE)

index_prefix <- params$genome$prefix_path
if (is.null(index_prefix) || !nzchar(index_prefix)) {
  index_prefix <- params$genome$path
}
# 例：bwa mem 的索引前缀、samtools 的参考路径都从这里取
```

Python：

```python
import json, os, sys

params = json.load(open(sys.argv[1]))
ref = params["genome"]
index_prefix = ref.get("prefix_path") or ref["path"]
```

Bash（读 params.json）：

```bash
INDEX_PREFIX=$(jq -r '.genome.prefix_path // .genome.path' params.json)
```

规则：

- 任何用到参考索引前缀的地方都用 `prefix_path`，不要再手工 `dirname` / 拼字符串；
- `prefix_path` 为空（老数据 / 无前缀索引）时回退 `path`，保证两种索引都能跑；
- 汇报时把实际使用的 `prefix_path` 写出来，便于用户核对。

---

## 三、完成后的汇报

必须包含：

1. 目标数据集：`dataset_name` / `dataset_id`；
2. 导入了什么：来源表格 / 目录、链接数、`imported / skipped / failed`；
3. 数据集内位置：导入子目录绝对路径、关键文件样例；
4. 校验结果：`list_file` 中看到的文件数与角色（`DEFAULT` / `DATABASE`）；
5. 索引信息（如涉及）：`file_id`、`path`、`prefix`、`prefix_path`；
6. 未处理项：缺失源文件、坏链、同名冲突、失败条目及原因。

---

## 四、常见错误清单

| 错误 | 后果 | 正确做法 |
| --- | --- | --- |
| 不询问用户就选数据集 / 默认第一个 | 数据落到错误的数据集 | `list_dataset` + `ask_user` 单选 |
| 用展示名做链接名 | `DatasetSelect` 通配匹配不到文件 | 用表格里的真实 basename |
| 直接登记表格原始绝对路径 | 数据不在数据集目录，后续脚本 / 表单找不到 | 先建软链接再 `import_dataset_dir_files` |
| 复制大文件 | 磁盘 / 时间浪费 | `ln -s` 软链接 |
| 相对链接 | 工作目录变化后失效 | 链接目标用绝对路径 |
| 导入后不校验 | 以为成功，运行节点才报文件不存在 | `list_file` 核对数量与名字 |
| 已有索引未查重就重建 | 重复占空间、路径混乱 | 先 `list_file roles=["DATABASE"]` |
| 新索引塞进已有公共索引目录（如 `bowtie2_index/`）或嵌套二级目录 | 一条 DATABASE 记录只能有一个 `prefix`，新索引会覆盖旧索引前缀，旧索引直接失效 | 每个索引在数据集根下建独立顶级目录 `<参考名>.<工具>` |
| 用 `add_file_to_dataset` 逐个登记索引文件 | 产生一堆 DATABASE 行，`prefix` 无处安放 | `import_dataset_dir_files(role="DATABASE")` 一次导入 |
| 在宿主机 / 终端手工跑 `bowtie2-build` / `bwa index` | 环境不可复现、索引落在数据集外 | 默认用 `create_analysis_node_job` 建库，产物再拷到顶级索引目录 |
| 前缀式索引未填 `prefix` | 脚本拿到的是目录而不是前缀路径 | `update_file(prefix=..., role="DATABASE")` |
| 脚本直接读 `path` 当索引前缀 | 无前缀索引可用、有前缀索引报错 | 优先 `prefix_path`，空时回退 `path` |
| 只改 `prefix` 不传 `role` | 非 DATABASE 行不会被表单当索引 | 同一次 `update_file` 带上 `role="DATABASE"` |
