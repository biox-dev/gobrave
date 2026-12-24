package builtin

import (
	"context"
	"fmt"
	"strings"

	"github.com/biox-dev/gobrave/internal/agent/runtimecontext"
	"github.com/biox-dev/gobrave/internal/agent/tool"
	agenttypes "github.com/biox-dev/gobrave/internal/agent/types"
	"github.com/biox-dev/gobrave/internal/types"
)

// CreateAnalysisNodeJobToolName 是「创建命令型分析任务（Job）节点」的工具名。
const CreateAnalysisNodeJobToolName = "create_analysis_node_job"

// CreateAnalysisNodeJobInput 是 create_analysis_node_job 工具的入参。
//
// ProjectID 不由模型提供：它取自执行事实（tool.ProjectIDFrom，当前用户激活项目），
// 避免把任务写到别的项目下。容器模板也不由模型提供：固定取当前会话的默认容器模板。
type CreateAnalysisNodeJobInput struct {
	Name string `json:"name"` // 节点名称（也用作容器资源名）
	// Language 是脚本语言：shell（默认）/ R / python，决定脚本文件名与解释器。
	Language string `json:"language"`
	// Code 是脚本正文，写入节点工作目录的 main.sh / main.R / main.py。
	Code string `json:"code"`
}

// CreateAnalysisNodeJobOutput 是 create_analysis_node_job 工具返回给模型的结果。
type CreateAnalysisNodeJobOutput struct {
	AgentAnalysisID int64  `json:"agent_analysis_id,string"`
	Language        string `json:"language,omitempty"`
	Status          string `json:"status"`
	// ScriptPath 是节点脚本文件（main.sh / main.R / main.py），CommandPath 是由它派生的 run.sh。
	ScriptPath   string `json:"script_path,omitempty"`
	CommandPath  string `json:"command_path,omitempty"`
	WorkspaceDir string `json:"workspace_dir,omitempty"`
	Error        string `json:"error,omitempty"`
}

// createAnalysisNodeJobDescription 返回 create_analysis_node_job 的工具描述。
//
// 与 bash 工具（bashDescription）同风格：把语言约定、执行步骤、产物目录约定、
// outputs.json 的登记规则以及「登记与 output_files 的关系」直接写进描述，模型只看
// 工具描述就能写出「脚本 + output/ 产物 + outputs.json 索引」的正确用法。
func createAnalysisNodeJobDescription() string {
	return `创建一个命令型分析任务（Job）节点，适合执行临时长任务：给定节点名称、脚本语言（shell / R / python，默认 shell）与脚本正文，系统把正文写入节点工作目录的 main.sh / main.R / main.py，并据此生成 run.sh。容器模板固定取当前会话的默认容器模板（不从入参传入；需要切换时先用 update_session 更新 container_template_id）。该工具只创建节点并写入脚本，不触发运行；创建完成后调用 run_analysis_node(analysis_node_id=<agent_analysis_id>) 运行；临时长任务需要后台执行时传 async=true，随后用 wait_task / get_task 查询或等待。所属项目取自当前会话上下文，无需传入。

Reference chips（界面插入的引用）：用户消息里可能出现 @container:<id>（选中的容器模板）、@dataset:<id>（选中的数据集）、@file:<id>（文件）、@report:<id>（项目报告）、@analysis_node:<id>（选中的分析节点）。遇到 @container:<id> 时，本工具使用会话默认容器模板；若用户希望用该模板，先调用 update_session(container_template_id=<冒号后的 ID>) 更新会话默认模板再创建节点，不要丢弃或改写 ID；需要确认模板用途时先调用 get_container_template（返回 name 与 description）。遇到 @dataset:<id> 时可用 get_dataset 获取其工作目录绝对路径，并在 code 中直接使用该路径。遇到 @file:<id> 时可用 get_file 读取文件内容并拿到真实路径 file_path，code 中直接使用该路径（传冒号后的裸 ID，不要传 @file: 前缀）。遇到 @report:<id> 时可用 get_report 读取报告标题与正文。遇到 @analysis_node:<id> 时可用 get_analysis_node 查看节点名称 / 类型 / 工作目录 / 脚本路径 / 参数。

Before writing the script, please follow these steps:

1. Language（先选对语言，决定脚本文件名与解释器）:
 - shell（默认）：正文就是容器内执行的 shell 脚本 → main.sh；
 - R：正文写 main.R，系统用 Rscript 执行，位置参数为 <params.json> <output_dir>，
   取法：args <- commandArgs(trailingOnly = TRUE)；
 - python：正文写 main.py，系统用 python 执行，位置参数同上，
   取法：params_path, output_dir = sys.argv[1], sys.argv[2]。
 - 语言要和容器模板里装好的工具链一致（R 脚本需要模板里有 Rscript），否则会执行失败。

2. Directory Verification（目录校验）:
 - 节点的 workspace_dir（工具返回）就是运行目录，脚本在它下面执行；
 - 所有需要保留的结果统一写到 output/（R / python 直接用第二个位置参数 output_dir）；
 - 最终交付产物（结果表、报告等）直接放在 output/ 第一级，即 output/<文件名>；中间文件 / 临时文件
   放到 output/ 的子目录（如 output/tmp/、output/work/），不要写到运行目录根、/tmp 或家目录。

3. Output Processing（文本产物必须登记到 outputs.json）:
 - 文本产物必须登记：需要用户查看、或可给下游分析节点接着用的表格 / 文本结果
   （csv / tsv / xlsx / txt / json / md / html 等），必须写入 output/outputs.json。
 - 图片建议同时写入 outputs.json（key 以 *_png / *_pdf 结尾），便于报告引用。
 - 不要登记日志、中间文件、临时文件，也不要登记 outputs.json 自身。
 - outputs.json 是一个 JSON 对象：key 为语义化、稳定的 snake_case 名称，value 为产物的绝对路径。
 - 在脚本的最后（所有产物都生成之后）写 outputs.json，保证登记的路径真实存在。

 示例（shell）：
 ~~~bash
 OD="$PWD/output"
 mkdir -p "$OD"
 # ... 生成 "$OD/summary.csv" / "$OD/summary_plot.png" 等产物 ...
 cat > "$OD/outputs.json" <<EOF
 {
   "summary_csv": "$OD/summary.csv",
   "summary_statistics_txt": "$OD/summary_statistics.txt",
   "summary_plot_png": "$OD/summary_plot.png"
 }
 EOF
 ~~~

 示例（python）：
 ~~~python
 import json, os, sys
 params_path, output_dir = sys.argv[1], sys.argv[2]
 os.makedirs(output_dir, exist_ok=True)
 # ... 生成产物 ...
 with open(os.path.join(output_dir, "outputs.json"), "w", encoding="utf-8") as f:
     json.dump({
         "summary_csv": os.path.join(output_dir, "summary.csv"),
         "summary_plot_png": os.path.join(output_dir, "summary_plot.png"),
     }, f)
 ~~~

4. File registration（文件登记，决定 get_analysis_node 的 output_files）:
 - 命令型节点没有 output_patterns：系统只登记 output/outputs.json 中列出、且路径真实存在的文件
   （写入文件表 go_file，file_key 为 outputs.json 的 key，role 固定 DEFAULT）。
 - 未写进 outputs.json 的文件不会出现在节点的 output_files 里，也无法被下游节点 / 数据集直接引用。
 - 只有运行成功（输出校验无错）时才登记；失败或路径不存在的条目不登记。
 - 之后要调整产物范围：用 update_analysis_node_job 修改 code（或直接编辑 script_path）后重新运行，
   不要重复新建节点。

5. Return Result（创建与运行）:
 - 本工具只创建节点并写入脚本、准备目录，返回 agent_analysis_id、status 与 workspace_dir /
   script_path / command_path，不执行计算。
 - 需要运行时，调用 run_analysis_node(analysis_node_id=<agent_analysis_id>)；临时长任务需要后台
   执行时传 async=true，再用 wait_task（task_type=analysis_node）等待，或 get_task 查询状态。
 - 不要用 sleep 轮询；运行结果（success / exit_code / log）以 run_analysis_node / wait_task 的
   返回为准。

6. Failure Handling（失败处理）:
 - run_analysis_node 返回 success=false 或带 error 时，先读其 log_path 定位原因，再修复后重新运行，
   不要反复新建节点。
 - 修复方式：调用 update_analysis_node_job 更新 code（或直接编辑 script_path 指向的脚本文件）
   后用 run_analysis_node 重新运行；run.sh 是派生产物，不要直接编辑。

7. Usage notes:
 - name 必填，必须是能说明本次分析的有意义名称（中文或英文），如 spleen_gene_count_SP_vs_SA、
   脾脏基因计数_SP_vs_SA差异分析；不要用 node1 / analysis 这类无意义名称。name 同时用作容器资源名
   （中文等非字母数字字符会被规整为短横线）。
 - 容器模板固定取当前会话的默认容器模板（无需传入）；要换容器先调用 update_session 的
   container_template_id，再创建节点。
 - 本工具适合执行临时长任务：创建后可用 run_analysis_node(async=true) 后台运行。
 - language 可选，默认 shell；取值 shell / R / python。
 - code 是脚本正文（不是 shell 命令片段拼字符串）；路径、样本名、分组等不要硬编码。
 - 该工具会创建分析节点（写库并写出脚本文件），不会触发运行，因此声明 write 授权，
   与其它业务写入类工具共用许可策略。`
}

// CreateAnalysisNodeJob 返回一个「创建命令型分析任务（Job）节点」工具。
//
// 行为：
//   - 从 RuntimeContext 取当前项目 ID；
//   - 容器模板固定取当前会话的默认容器模板（SessionContainerTemplateID），不由模型传入；
//   - 创建一个命令型 AnalysisNode，脚本正文写入 main.sh / main.R / main.py，run.sh 由语言派生；
//   - 只创建节点并写入脚本，不提交运行；运行统一由 run_analysis_node 负责
//     （临时长任务可传 async=true 后台运行）；
//   - 返回节点 ID / 状态与脚本 / run.sh 路径。
//
// 该工具会创建分析节点（写库并写出脚本文件），不会触发运行，因此声明 write 授权，
// 与其它业务写入类工具共用许可策略。
func CreateAnalysisNodeJob(runner runtimecontext.AgentAnalysisRunner, templateProvider sessionContainerTemplateProvider, recorders ...sessionResourceTypeRecorder) tool.Tool {
	recorder := firstRecorder(recorders)
	return tool.NewFunc(
		CreateAnalysisNodeJobToolName,
		createAnalysisNodeJobDescription(),
		tool.Schema("创建命令型分析任务（Job）节点的入参", map[string]any{
			"name":     tool.StringProperty("节点名称（必填），必须是能说明本次分析的有意义名称（中文或英文），如 spleen_gene_count_SP_vs_SA 或 脾脏基因计数_SP_vs_SA差异分析；同时用作容器资源名。"),
			"language": tool.StringProperty("脚本语言，可选，默认 shell；取值 shell / R / python。决定脚本文件名（main.sh / main.R / main.py）与解释器，需与容器模板里的工具链一致。"),
			"code":     tool.StringProperty("脚本正文（不是 shell 命令片段拼字符串）。shell 直接执行；R / python 的位置参数依次为 params.json 路径与 output 目录。"),
		}, "name", "code"),
		func(ctx context.Context, in CreateAnalysisNodeJobInput) (CreateAnalysisNodeJobOutput, error) {
			projectID := tool.ProjectIDFrom(ctx)
			if projectID <= 0 {
				return CreateAnalysisNodeJobOutput{}, fmt.Errorf("create_analysis_node_job: project_id is required (no active project in this conversation)")
			}
			agentSessionID := tool.SessionIDFrom(ctx)
			if agentSessionID <= 0 {
				return CreateAnalysisNodeJobOutput{}, fmt.Errorf("create_analysis_node_job: session id is required (container template is resolved from the session)")
			}

			name := strings.TrimSpace(in.Name)
			if name == "" {
				return CreateAnalysisNodeJobOutput{}, fmt.Errorf("create_analysis_node_job: name is required")
			}
			// 容器模板固定取会话默认模板：需要切换容器时由模型先调用 update_session
			// 更新 container_template_id，本次调用会实时读取到新值。
			if templateProvider == nil {
				return CreateAnalysisNodeJobOutput{}, fmt.Errorf("create_analysis_node_job: container_template_id is required (no default container template in this session)")
			}
			containerTemplateID, resolveErr := templateProvider.SessionContainerTemplateID(ctx, agentSessionID)
			if resolveErr != nil {
				return CreateAnalysisNodeJobOutput{}, fmt.Errorf("create_analysis_node_job: resolve session default container template: %w", resolveErr)
			}
			if containerTemplateID <= 0 {
				return CreateAnalysisNodeJobOutput{}, fmt.Errorf("create_analysis_node_job: container_template_id is required (no default container template in this session); use update_session to set the session default container template")
			}
			language := types.NormalizeScriptLanguage(in.Language)
			if language == "" {
				if strings.TrimSpace(in.Language) != "" {
					return CreateAnalysisNodeJobOutput{}, fmt.Errorf("create_analysis_node_job: unsupported language %q (supported: shell / R / python)", in.Language)
				}
				language = types.ScriptLanguageShell
			}
			code := strings.TrimSpace(in.Code)
			if code == "" {
				return CreateAnalysisNodeJobOutput{}, fmt.Errorf("create_analysis_node_job: code is required")
			}

			if runner == nil {
				return CreateAnalysisNodeJobOutput{}, fmt.Errorf("create_analysis_node_job: agent analysis runner is not available in this runtime")
			}

			if err := authorizeResourceWrite(ctx, CreateAnalysisNodeJobToolName, fmt.Sprintf("Create analysis node %s", name), previewCreateAnalysisNodeJob(ctx, in)); err != nil {
				return CreateAnalysisNodeJobOutput{}, err
			}
			recordSessionResourceType(ctx, recorder, agenttypes.SessionResourceTypeAnalysisNode)

			result, createErr := runner.CreateAgentAnalysis(ctx, runtimecontext.AgentAnalysisInput{
				ProjectID:           projectID,
				Name:                name,
				ContainerTemplateID: containerTemplateID,
				Language:            string(language),
				Code:                code,
			})

			out := CreateAnalysisNodeJobOutput{
				AgentAnalysisID: result.AgentAnalysisID,
				Language:        string(language),
				Status:          result.Status,
				WorkspaceDir:    result.WorkspaceDir,
				ScriptPath:      result.ScriptPath,
				CommandPath:     result.CommandPath,
			}
			if createErr != nil {
				out.Error = createErr.Error()
			}
			return out, nil
		},
	)
}

// previewCreateAnalysisNodeJob 生成批准前预览：新节点脚本文件（main.sh / main.R / main.py）的内容。
func previewCreateAnalysisNodeJob(_ context.Context, in CreateAnalysisNodeJobInput) tool.PermissionPreview {
	code := strings.TrimSpace(in.Code)
	if code == "" {
		return tool.PermissionPreview{}
	}
	return textDiffPreview(nodeScriptPath("", "", in.Language), "", nodeScriptContent(code))
}
