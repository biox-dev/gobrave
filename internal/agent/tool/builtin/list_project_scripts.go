package builtin

import (
	"context"
	"fmt"
	"strings"

	"github.com/biox-dev/gobrave/internal/agent/runtimecontext"
	"github.com/biox-dev/gobrave/internal/agent/tool"
)

// ListProjectScriptsToolName 是「列出当前项目全部脚本」工具名。
const ListProjectScriptsToolName = "list_project_scripts"

// ListProjectScriptsInput 是 list_project_scripts 工具的入参。
//
// ProjectID 不由模型提供：它取自执行事实（tool.ProjectIDFrom，当前用户激活项目），
// 避免模型去查别的项目的脚本。
// WorkflowID 可选：给出时只列出该工作流 dag_definition.json 中引用的脚本。
type ListProjectScriptsInput struct {
	WorkflowID string `json:"workflow_id,omitempty"` // 可选：工作流主键 ID（支持 "@workflow:<id>" 形式）
}

// ProjectScriptItem 是单个脚本的摘要（工具回传给模型的字段）。
//
// 直接复用 runtimecontext.ScriptBrief：路径字段由 types.Script.Files 统一推导，
// 工具层不再重复声明一份同构字段。
type ProjectScriptItem = runtimecontext.ScriptBrief

// ListProjectScriptsOutput 是 list_project_scripts 工具返回给模型的结果。
type ListProjectScriptsOutput struct {
	ProjectID  int64               `json:"project_id,string"`
	WorkflowID int64               `json:"workflow_id,string,omitempty"`
	Total      int                 `json:"total"`
	Scripts    []ProjectScriptItem `json:"scripts"`
	Message    string              `json:"message,omitempty"`
	Error      string              `json:"error,omitempty"`
}

// ListProjectScripts 返回一个「列出当前项目全部脚本」工具。
//
// 行为：
//   - 从 RuntimeContext 取当前项目 ID（缺失时直接报错）；
//   - 通过构造注入的 ScriptBrowser 列出该项目下的全部脚本；
//   - 传入 workflow_id 时，改为按该工作流 dag_definition.json 中引用的节点脚本列表返回；
//   - 每个脚本回传名称、描述、主文件路径、io_schema.json 路径与 README.md 路径。
//
// 该工具是只读的，因此声明 read 授权：上层在执行前会先走权限门禁。
func ListProjectScripts(browser runtimecontext.ScriptBrowser) tool.Tool {
	return tool.NewFunc(
		ListProjectScriptsToolName,
		"列出当前激活项目下的全部分析脚本；也可传入 workflow_id 只列出该工作流 dag_definition.json 中引用的脚本。返回每个脚本的 script_id（字符串形式，避免大整数精度丢失，可直接传给 get_script）、name（脚本名称）、description（描述）、script_file_path（脚本主文件路径，可直接读写）、io_schema_path（脚本输入输出契约 io_schema.json 的路径）与 readme_file（脚本说明文档 README.md 的路径）。需要查看某个脚本的细节时，再用 get_script 按 script_id 查询。所属项目取自当前会话上下文，无需传入。",
		tool.Schema("列出当前项目脚本的入参（全部可选）", map[string]any{
			"workflow_id": tool.StringProperty("可选：工作流主键 ID（字符串以保精度，支持 @workflow:<id> 引用形式）。给出时只返回该工作流 dag_definition.json 中引用的脚本（按 nodes[].script_id 去重）；留空时返回当前项目全部脚本。"),
		}),
		func(ctx context.Context, in ListProjectScriptsInput) (ListProjectScriptsOutput, error) {
			projectID, err := requireProjectID(ctx, ListProjectScriptsToolName)
			if err != nil {
				return ListProjectScriptsOutput{}, err
			}

			if browser == nil {
				return ListProjectScriptsOutput{}, fmt.Errorf("%s: project resource browser is not available in this runtime", ListProjectScriptsToolName)
			}

			var (
				workflowID int64
				scripts    []runtimecontext.ScriptBrief
				listErr    error
			)
			if strings.TrimSpace(in.WorkflowID) != "" {
				workflowID, err = parseWorkflowID(in.WorkflowID)
				if err != nil {
					return ListProjectScriptsOutput{}, wrapToolNameError(ListProjectScriptsToolName, err)
				}
				scripts, listErr = browser.ListScriptsByWorkflow(ctx, projectID, workflowID)
			} else {
				scripts, listErr = browser.ListScriptsByProject(ctx, projectID)
			}
			if listErr != nil {
				return ListProjectScriptsOutput{
					ProjectID:  projectID,
					WorkflowID: workflowID,
					Scripts:    []ProjectScriptItem{},
					Error:      listErr.Error(),
				}, nil
			}

			out := ListProjectScriptsOutput{
				ProjectID:  projectID,
				WorkflowID: workflowID,
				Total:      len(scripts),
				Scripts:    make([]ProjectScriptItem, 0, len(scripts)),
			}
			for _, s := range scripts {
				out.Scripts = append(out.Scripts, s)
			}
			if out.Total == 0 {
				if workflowID > 0 {
					out.Message = "该工作流的 DAG 中还没有引用脚本。"
				} else {
					out.Message = "当前项目下还没有脚本。"
				}
			}
			return out, nil
		},
	).WithPermission("read", "", "列出当前项目下的全部脚本")
}

// requireProjectID 从执行事实取当前激活项目 ID；缺失时返回带工具名的错误。
func requireProjectID(ctx context.Context, toolName string) (int64, error) {
	projectID := tool.ProjectIDFrom(ctx)
	if projectID <= 0 {
		return 0, fmt.Errorf("%s: project_id is required (no active project in this conversation)", toolName)
	}
	return projectID, nil
}
