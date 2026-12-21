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

// CreateAnalysisNodeAgentToolName 是「创建命令型分析节点（可选运行）」的工具名。
const CreateAnalysisNodeAgentToolName = "create_analysis_node_agent"

// CreateAnalysisNodeAgentInput 是 create_analysis_node_agent 工具的入参。
//
// ProjectID 不由模型提供：它取自执行事实（tool.ProjectIDFrom，当前用户激活项目），
// 避免把任务写到别的项目下。
type CreateAnalysisNodeAgentInput struct {
	Name string `json:"name"` // 节点名称（也用作容器资源名）
	// ContainerTemplateID 必填：必须由 Agent 显式传入，不会回退到系统默认容器模板。
	ContainerTemplateID string `json:"container_template_id"` // 容器模板 ID（字符串以保精度）
	// Language 是脚本语言：shell（默认）/ R / python，决定脚本文件名与解释器。
	Language string `json:"language"`
	// Code 是脚本正文，写入节点工作目录的 main.sh / main.R / main.py。
	Code string `json:"code"`
	// Run 可选：是否在创建后立即运行。nil / true 表示运行（默认），false 表示只创建节点。
	Run            *bool `json:"run"`
	TimeoutSeconds int   `json:"timeout_seconds"` // 等待完成的超时（秒），可选
}

// CreateAnalysisNodeAgentOutput 是 create_analysis_node_agent 工具返回给模型的结果。
type CreateAnalysisNodeAgentOutput struct {
	AgentAnalysisID     int64  `json:"agent_analysis_id,string"`
	ContainerInstanceID int64  `json:"container_instance_id,string,omitempty"`
	Language            string `json:"language,omitempty"`
	Status              string `json:"status"`
	Ran                 bool   `json:"ran"` // 本次是否提交了运行（run=false 时为 false）
	Success             bool   `json:"success"`
	ExitCode            int    `json:"exit_code"`
	// Log 是命令日志（超出上限时截断保留末尾，可用 LogPath 读取完整内容）。
	Log string `json:"log,omitempty"`
	// ScriptPath 是节点脚本文件（main.sh / main.R / main.py），CommandPath 是由它派生的 run.sh。
	ScriptPath   string `json:"script_path,omitempty"`
	CommandPath  string `json:"command_path,omitempty"`
	LogPath      string `json:"log_path,omitempty"`
	WorkspaceDir string `json:"workspace_dir,omitempty"`
	Error        string `json:"error,omitempty"`
}

// createAnalysisNodeAgentDescription 返回 create_analysis_node_agent 的工具描述。
//
// 与 bash 工具（bashDescription）同风格：把语言约定、执行步骤、产物目录约定、
// outputs.json 的登记规则以及「登记与 output_files 的关系」直接写进描述，模型只看
// 工具描述就能写出「脚本 + output/ 产物 + outputs.json 索引」的正确用法。
func createAnalysisNodeAgentDescription() string {
	return `创建一个命令型分析节点：给定节点名称、容器模板 ID、脚本语言（shell / R / python，默认 shell）与脚本正文，系统把正文写入节点工作目录的 main.sh / main.R / main.py，并据此生成 run.sh（container_template_id 必填，由你显式传入，不会回退到系统默认容器模板）。run 可选，默认 true：为 true 时立即提交容器执行并等待结束，返回状态、退出码与命令日志；为 false 时只创建节点不运行，之后可用 run_analysis_node 再运行。所属项目取自当前会话上下文，无需传入。

Reference chips（界面插入的引用）：用户消息里可能出现 @container:<id>（选中的容器模板）、@dataset:<id>（选中的数据集）、@file:<id>（文件）、@report:<id>（项目报告）、@analysis_node:<id>（选中的分析节点）。遇到 @container:<id> 时，直接把冒号后的 ID 作为 container_template_id 传入，不要丢弃或改写；需要确认模板用途时先调用 get_container_template（返回 name 与 description）。遇到 @dataset:<id> 时可用 get_dataset 获取其工作目录绝对路径，并在 code 中直接使用该路径。遇到 @file:<id> 时可用 get_file 读取文件内容并拿到真实路径 file_path，code 中直接使用该路径（传冒号后的裸 ID，不要传 @file: 前缀）。遇到 @report:<id> 时可用 get_report 读取报告标题与正文。遇到 @analysis_node:<id> 时可用 get_analysis_node 查看节点名称 / 类型 / 工作目录 / 脚本路径 / 参数。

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
 - 之后要调整产物范围：用 update_analysis_node_agent 修改 code（或直接编辑 script_path）后重新运行，
   不要重复新建节点。

5. Return Result（运行与返回）:
 - run=true（默认）时立即执行脚本，返回 status、success、exit_code 与命令日志 log。
 - log 超出长度上限时会截断（保留末尾），完整日志用 log_path 读取；日志只用于排错，不要写进
   outputs.json。
 - 同时返回 workspace_dir / script_path / command_path / log_path，便于复核脚本、run.sh 与产物。
 - run=false 时只创建节点并写入脚本，不运行；之后用 run_analysis_node 运行。

6. Failure Handling（失败处理）:
 - 返回 success=false 或带 error 时，先读 log_path 定位原因，再修复后重新运行，不要反复新建节点。
 - 修复方式：调用 update_analysis_node_agent 更新 code（或直接编辑 script_path 指向的脚本文件）
   后重新运行；run.sh 是派生产物，不要直接编辑。

7. Usage notes:
 - name 必填，必须是能说明本次分析的有意义名称（中文或英文），如 spleen_gene_count_SP_vs_SA、
   脾脏基因计数_SP_vs_SA差异分析；不要用 node1 / analysis 这类无意义名称。name 同时用作容器资源名
   （中文等非字母数字字符会被规整为短横线）。
 - container_template_id 必填：必须显式传入已存在的容器模板 ID，不会回退到系统默认模板；用户消息里
   有 @container:<id> 时直接用该 ID，没有时先用 list_container_templates 查看，再用 ask_user 让
   用户选择，不要猜测、不要省略。
 - language 可选，默认 shell；取值 shell / R / python。
 - timeout_seconds 可选：等待节点完成的超时（秒）；留空时使用服务端默认超时。
 - code 是脚本正文（不是 shell 命令片段拼字符串）；路径、样本名、分组等不要硬编码。
 - 该工具会创建分析节点（写库并写出脚本文件），默认还会触发一次运行，因此声明 write 授权，
   与其它业务写入类工具共用许可策略。`
}

// CreateAnalysisNodeAgent 返回一个「创建命令型分析节点（可选运行）」工具。
//
// 行为：
//   - 从 RuntimeContext 取当前项目 ID；
//   - 创建一个命令型 AnalysisNode（Language + ContainerTemplateID），脚本正文写入
//     main.sh / main.R / main.py，run.sh 由语言派生；ContainerTemplateID 必填；
//   - run 为 true（默认）时复用通用节点链路提交运行并等待终态；
//     run 为 false 时只创建节点并写入脚本，不提交运行；
//   - 返回节点状态、是否运行、退出码、命令日志与脚本 / run.sh 路径。
//
// 该工具会创建分析节点（写库并写出脚本文件），默认还会触发一次运行，因此声明 write 授权，
// 与其它业务写入类工具共用许可策略。
func CreateAnalysisNodeAgent(runner runtimecontext.AgentAnalysisRunner, recorders ...sessionResourceTypeRecorder) tool.Tool {
	recorder := firstRecorder(recorders)
	return tool.NewFunc(
		CreateAnalysisNodeAgentToolName,
		createAnalysisNodeAgentDescription(),
		tool.Schema("创建命令型分析节点的入参", map[string]any{
			"name":                  tool.StringProperty("节点名称（必填），必须是能说明本次分析的有意义名称（中文或英文），如 spleen_gene_count_SP_vs_SA 或 脾脏基因计数_SP_vs_SA差异分析；同时用作容器资源名。"),
			"container_template_id": tool.StringProperty("容器模板 ID（整数，字符串以保精度），必填，必须是已存在的容器模板；可直接使用用户消息里的 @container:<id>（冒号后的 ID）。未指定时先 list_container_templates 再用 ask_user 让用户选择，不要留空（不会回退到系统默认模板）。"),
			"language":              tool.StringProperty("脚本语言，可选，默认 shell；取值 shell / R / python。决定脚本文件名（main.sh / main.R / main.py）与解释器，需与容器模板里的工具链一致。"),
			"code":                  tool.StringProperty("脚本正文（不是 shell 命令片段拼字符串）。shell 直接执行；R / python 的位置参数依次为 params.json 路径与 output 目录。"),
			"run":                   tool.BooleanProperty("是否在创建后立即运行，可选，默认 true。传 false 时只创建节点并写入脚本，不提交运行。"),
			"timeout_seconds":       tool.IntegerProperty("等待节点完成的超时（秒），可选，默认 1800；run=false 时忽略。"),
		}, "name", "container_template_id", "code"),
		func(ctx context.Context, in CreateAnalysisNodeAgentInput) (CreateAnalysisNodeAgentOutput, error) {
			projectID := tool.ProjectIDFrom(ctx)
			if projectID <= 0 {
				return CreateAnalysisNodeAgentOutput{}, fmt.Errorf("create_analysis_node_agent: project_id is required (no active project in this conversation)")
			}

			name := strings.TrimSpace(in.Name)
			if name == "" {
				return CreateAnalysisNodeAgentOutput{}, fmt.Errorf("create_analysis_node_agent: name is required")
			}
			// container_template_id 必填：模型必须显式指定容器模板，不回退到系统默认模板。
			if strings.TrimSpace(in.ContainerTemplateID) == "" {
				return CreateAnalysisNodeAgentOutput{}, fmt.Errorf("create_analysis_node_agent: container_template_id is required (no default container template fallback); use list_container_templates and ask_user to choose one")
			}
			containerTemplateID, err := parseContainerTemplateID(in.ContainerTemplateID)
			if err != nil {
				return CreateAnalysisNodeAgentOutput{}, fmt.Errorf("create_analysis_node_agent: %w", err)
			}
			if containerTemplateID <= 0 {
				return CreateAnalysisNodeAgentOutput{}, fmt.Errorf("create_analysis_node_agent: container_template_id must be a positive integer")
			}
			language := types.NormalizeScriptLanguage(in.Language)
			if language == "" {
				if strings.TrimSpace(in.Language) != "" {
					return CreateAnalysisNodeAgentOutput{}, fmt.Errorf("create_analysis_node_agent: unsupported language %q (supported: shell / R / python)", in.Language)
				}
				language = types.ScriptLanguageShell
			}
			code := strings.TrimSpace(in.Code)
			if code == "" {
				return CreateAnalysisNodeAgentOutput{}, fmt.Errorf("create_analysis_node_agent: code is required")
			}

			if runner == nil {
				return CreateAnalysisNodeAgentOutput{}, fmt.Errorf("create_analysis_node_agent: agent analysis runner is not available in this runtime")
			}

			if err := authorizeResourceWrite(ctx, CreateAnalysisNodeAgentToolName, fmt.Sprintf("Create analysis node %s", name), previewCreateAnalysisNodeAgent(ctx, in)); err != nil {
				return CreateAnalysisNodeAgentOutput{}, err
			}
			recordSessionResourceType(ctx, recorder, agenttypes.SessionResourceTypeAnalysisNode)

			// run 可选且默认为 true：nil 视为未传，按默认运行处理。
			run := true
			if in.Run != nil {
				run = *in.Run
			}

			result, runErr := runner.CreateAgentAnalysis(ctx, runtimecontext.AgentAnalysisInput{
				ProjectID:           projectID,
				Name:                name,
				ContainerTemplateID: containerTemplateID,
				Language:            string(language),
				Code:                code,
				Run:                 &run,
				TimeoutSeconds:      in.TimeoutSeconds,
			})

			out := CreateAnalysisNodeAgentOutput{
				AgentAnalysisID:     result.AgentAnalysisID,
				ContainerInstanceID: result.ContainerInstanceID,
				Language:            string(language),
				Status:              result.Status,
				Ran:                 result.Ran,
				Success:             result.Success,
				ExitCode:            result.ExitCode,
				Log:                 result.Log,
				LogPath:             result.LogPath,
				WorkspaceDir:        result.WorkspaceDir,
				ScriptPath:          result.ScriptPath,
				CommandPath:         result.CommandPath,
			}
			if runErr != nil {
				out.Error = runErr.Error()
			}
			return out, nil
		},
	)
}

// previewCreateAnalysisNodeAgent 生成批准前预览：新节点脚本文件（main.sh / main.R / main.py）的内容。
func previewCreateAnalysisNodeAgent(_ context.Context, in CreateAnalysisNodeAgentInput) tool.PermissionPreview {
	code := strings.TrimSpace(in.Code)
	if code == "" {
		return tool.PermissionPreview{}
	}
	return textDiffPreview(nodeScriptPath("", "", in.Language), "", nodeScriptContent(code))
}
