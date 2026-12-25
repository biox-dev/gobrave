---
name: store-publishing
description: 发布脚本 / 工作流到组件仓库（store）并推送到远程 git 仓库（GitHub / Gitee / GitLab）的规范入口。固定流程：先用 get_workflow 或 get_script 查询并确认目标组件，并看返回值里的 remote_url；再用 publish_workflow 或 publish_script 发布到 store 拿到 store_id。远程发布时：若 remote_url 非空直接沿用该地址；若 remote_url 为空则生成多个完整仓库地址并用 ask_user 让用户选择。当用户明确要求根据当前流程 / 脚本更换合适的远程仓库地址（改名称）时，也重新生成多个候选地址让用户选择。无论哪种情况都要提醒用户确认远程仓库已存在（平台不自动创建远程仓库）；发布（publish_store_remote）会自动把地址写入 store 的唯一远程源 origin，重新发布会覆盖原来的地址。用户要求发布脚本 / 工作流到商店、发布到远程、推送到 GitHub / Gitee / GitLab、更换 / 修改远程仓库地址时使用。
---

## 发布脚本 / 工作流到组件仓库与远程仓库

本技能是「把当前项目里的脚本或工作流发布到组件仓库（store），再推送到远程 git 仓库」的唯一规范入口。

涉及工具：`get_workflow` / `get_script`、`publish_workflow` / `publish_script`、`ask_user`、`publish_store_remote`。

固定顺序：

1. 查询并确认目标组件（`get_workflow` / `get_script`），同时记住返回的 `remote_url`；
   **发布前先做数据脱敏检查**：脚本 / 工作流的 README、`io_schema.json`、`dag_definition.json`、脚本正文里
   若残留真实样本名、样本数量、文件 / 数据集 ID、项目路径、真实项目 / 分析名、菌株 / 参考基因组名，
   先用 `update_script` / `update_workflow` 改成占位值（如 `"<文件ID>"`、`SAMPLE_1`）再发布；公共软件名、
   参数默认值、格式与阈值等无关信息不用改（完整清单见 `analysis-script-authoring` 开头「数据脱敏」）；
2. 发布到本地 store（`publish_workflow` / `publish_script`），拿到 `store_id`；
3. 看 `remote_url`：
   - 非空：该组件已绑定远程源，**直接沿用这个地址**，不需要再生成候选或让用户选择；
   - 为空，或用户明确要求根据当前流程 / 脚本重新生成合适的远程仓库名称：以 `https://github.com/biox-dev/` 为前缀生成多个完整仓库地址，用 `ask_user` 让用户选择，并提醒用户确认远程仓库已存在；
4. 用 `publish_store_remote` 把 store 推送到该地址（工具会自动把地址写入 store 的唯一远程源 `origin`；若原已有地址则**覆盖原地址**）；
5. 向用户汇报结果。

---

## 第一步：查询并确认目标组件

- 用户明确给出引用时直接使用冒号后的 ID：`@script:<id>` 传给 `publish_script` 的 `script_id`，
  `@workflow:<id>` 传给 `publish_workflow` 的 `workflow_id`。
- 用户只说了「这个脚本 / 这个工作流」或按名称描述、没有 ID 时，先盘点当前项目：
  - 脚本：`list_project_scripts` 找匹配项；
  - 工作流：`list_project_workflow` 找匹配项。
- **必须先调用 `get_script` 或 `get_workflow` 查询目标组件**，确认它的 `script_id` / `workflow_id`、
  名称、描述与所属项目（必须是当前激活项目的组件），再进入发布步骤。不要跳过查询直接发布。
- 同时记住返回的 `remote_url`：它是该组件 store 裸仓库唯一远程源 `origin` 的地址（即已绑定的远程仓库地址）。
  `remote_url` 为空表示尚未配置远程源，第三步才需要生成候选地址让用户选择。
- 无法确定用户要发布哪个组件时，用 `ask_user` 让用户选择，不要自行猜测。

---

## 第二步：发布到本地组件仓库（store）

按组件类型调用对应工具（两个工具都会写库、重写组件目录并 push 到 store 裸仓库）：

- 工作流：`publish_workflow`，参数 `workflow_id`（必填）、`message`（可选，留空自动生成提交说明）；
- 脚本：`publish_script`，参数 `script_id`（必填）、`message`（可选）。

从返回值拿到 `store_id`（后续远程发布必须用它）。

- 返回 `error` 时：把错误原因告诉用户并停止后续步骤，不要继续调用 `publish_store_remote`；
- `up_to_date=true` 表示自上次发布后没有新内容，属于幂等成功，仍然可以继续远程发布；
- 发布后记住返回值里的组件名（`store_name`）与 `component_id`（工作流 `workflow_id` / 脚本 `script_id`），
  下一步生成仓库候选地址时使用。

---

## 第三步：确定远程仓库地址

> **硬性约束**：平台**不支持自动在远程创建仓库**。用户必须自行确保目标远程仓库已经存在；
> 仓库不存在、无权限或凭据不可用时推送会失败。不要把「已自动创建仓库」告诉用户。
> 选定的地址会在调用 `publish_store_remote` 时**自动写入** store 的唯一远程源 `origin`，
> 后续再查询该组件时 `get_workflow` / `get_script` 返回的 `remote_url` 就是它，可直接复用。

### 3.0 先看 `remote_url` 与用户意图

- **`remote_url` 非空且用户没有要求更换地址**：说明该组件之前已绑定远程仓库。直接把它作为
  `publish_store_remote` 的 `url`，**不需要**重新生成候选地址、也不需要 `ask_user` 让用户再选；
  可直接进入第四步。
- **`remote_url` 为空**：按下面 3.1 / 3.2 生成 3–5 个完整仓库地址，用 `ask_user` 让用户选择，
  用户确认后再进入第四步。用户明确指定了完整仓库地址时，直接使用该地址（仍提醒确认仓库已存在）。
- **用户明确要求根据当前流程 / 脚本修改合适的远程地址名称**（如「换一个合适的远程仓库名」
  「根据当前流程重新生成仓库地址」「把远程地址改成 xxx」）：即使 `remote_url` 非空，也可以按
  3.1 / 3.2 重新基于当前流程 / 脚本内容生成多个完整仓库地址，用 `ask_user` 让用户选择，
  并提醒用户确认新仓库已经存在（新仓库需要用户自行在 GitHub 等平台创建）；
  用户选定后调用 `publish_store_remote` 会把 store 的唯一远程源 `origin` **覆盖为新地址**并推送，
  即「重新发布会覆盖原来的地址」。不要声称已自动创建新仓库。

### 3.1 默认前缀

- 默认直接使用前缀 `https://github.com/biox-dev/`，**不需要**先询问用户远程仓库位置，
  直接按 3.2 生成几个完整仓库地址让用户选择即可。
- 例外：如果用户明确指定了**完整仓库地址**（已经是 `<owner>/<repo>` 形态，如
  `https://github.com/biox-dev/my-workflow.git` 或 `git@github.com:biox-dev/my-workflow.git`），
  或指定了其它前缀 / 组织（如 `https://gitee.com/xxx/`），则按用户指定的地址处理；
  此时仍需向用户确认该仓库已存在、且同意发布到该地址后再推送。

### 3.2 根据脚本或流程内容生成几个完整的 git 仓库路径

基于目标组件的内容生成仓库名（slug），优先从脚本内容 / 工作流定义中提取有意义的英文标识：

- 优先参考组件名称（工作流名 / 脚本名）与描述、内容中的关键词（如工具名、分析步骤、文件类型），
  转小写；空白、下划线及非 `[a-z0-9-]` 字符替换为 `-`，合并连续 `-` 并去掉首尾 `-`；
- 若组件名是中文或无法得到有意义的英文 slug，结合组件内容中的英文关键词生成；
  仍无法得到时用组件的目录标识兜底（工作流用 `workflow_key`，脚本用 `script_id`）；
- 默认拼接前缀 `https://github.com/biox-dev/`；若用户指定了其它前缀，按用户写法补全结尾
  `/`（https 形态）或 `:`（ssh 形态）后再拼接候选仓库名。

至少生成 3–5 个完整仓库地址供用户选择，例如：

- `<前缀><slug>.git`
- `<前缀><slug>-<组件类型>.git`（`workflow` 或 `script`）
- `<前缀><slug>-<短ID>.git`（工作流取 `workflow_key` 前 8 位 / 脚本取 `script_id` 前 8 位）
- `<前缀><slug>-biox.git`

示例（默认前缀 `https://github.com/biox-dev/`，组件名为 `RNA QC`）：

- `https://github.com/biox-dev/rna-qc.git`
- `https://github.com/biox-dev/rna-qc-workflow.git`
- `https://github.com/biox-dev/rna-qc-60371da3.git`
- `https://github.com/biox-dev/rna-qc-biox.git`

然后**必须调用 `ask_user`**（建议 `single_choice`，并允许用户自定义输入）：

- `label` 和 `value` 都写完整仓库地址；
- 问题 / 说明中明确提醒：**请确认所选远程仓库已经存在**（请先在 GitHub 等平台手动创建仓库，
  平台不会自动创建仓库），**确认选择后将把 store 推送到该仓库**；
- 不要预设推荐项让模型自己替用户决定；必须拿到用户明确选择（或用户输入的自定义完整地址）。

---

## 第四步：推送到远程仓库

拿到完整仓库地址后（`remote_url` 非空且用户未要求更换时直接沿用；`remote_url` 为空或用户要求
重新生成地址时，必须等用户用 `ask_user` 确认选择后），调用 `publish_store_remote`：

- `store_id`：第二步 `publish_workflow` / `publish_script` 返回的 `store_id`；
- `url`：第一步返回的 `remote_url`，或用户在第三步选定的完整仓库地址（必须是 `<owner>/<repo>` 形态）。

工具行为：每个 store 只有一个远程源，名称为 `origin`。工具把 `url` 自动写成 `origin` 的地址
（若原已有地址会被**覆盖**，并清理遗留的其他 remote），并把 store 当前分支 force push 到 `origin`。
同一个 `url` 再次发布仍会继续 push（适合「改了组件再发布一次」）；
传入新地址则会把 `origin` 覆盖为新地址并推送到新仓库（适合用户要求更换远程地址名称）。

返回字段：`store_id`、`url`、`branch`、`published`、`pushed`、`up_to_date`、`message`。

错误处理：

- `store git repository not found` 或 `has no commit`：说明还没有发布过组件或 store 目录未创建，
  回到第二步重新执行 `publish_script` / `publish_workflow`，再调用 `publish_store_remote`；
- `invalid git url`：地址不是 `<owner>/<repo>` 形态，把错误告诉用户并让其重新提供完整仓库地址；
- 推送 / 认证失败（仓库不存在、无权限、ssh key / token 等）：把错误信息反馈给用户，提醒用户确认
  远程仓库已创建且有推送权限，不要反复重试同一地址；
- 其它错误：原样汇报，不要自行改用其它远程地址。

---

## 第五步：向用户汇报

发布成功后向用户简要汇报：

- 发布到 store 的组件类型与 `store_id`；
- 唯一远程源 `origin` 的地址 `url`、分支 `branch`；
- `pushed=true`（推了新提交）还是 `up_to_date=true`（远端已最新，幂等成功）。

---

## 约束清单

- 必须先 `get_workflow` / `get_script` 查询确认组件（并拿到 `remote_url`），再 `publish_*` 发布到 store；
- 发布前必须完成数据脱敏：README / io_schema / dag_definition / 脚本正文里不得残留真实样本名、样本数量、
  真实文件或数据集 ID、项目路径、真实项目 / 分析名；有残留先改再发布（公共软件名与参数默认值不用改）；
- 必须先 `publish_*` 拿到 `store_id`，才能 `publish_store_remote`；
- `remote_url` 非空且用户未要求更换地址时直接沿用该地址调用 `publish_store_remote`，不要重复让用户选择；
- `remote_url` 为空，或用户明确要求根据当前流程 / 脚本重新生成合适的远程仓库名称时，以
  `https://github.com/biox-dev/` 为前缀重新生成几个完整 git 仓库路径，用 `ask_user` 让用户选择，
  并提醒确认远程仓库已存在（新仓库需用户自行创建），不得自行替用户选定；
- 重新发布到新地址会覆盖 store 原来的 `origin` 地址，需提醒用户确认新远程仓库已创建；
- 不要声称能自动创建远程仓库；仓库必须由用户事先在远程平台创建好；
- 组件修改后重新发布：再次 `publish_*`（沿用同一个 store），再 `publish_store_remote`（沿用同一远程
  地址，即 `remote_url`）即可覆盖更新。
