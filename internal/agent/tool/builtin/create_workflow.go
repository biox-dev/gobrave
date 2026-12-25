package builtin

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/biox-dev/gobrave/internal/agent/runtimecontext"
	"github.com/biox-dev/gobrave/internal/agent/tool"
	agenttypes "github.com/biox-dev/gobrave/internal/agent/types"
)

// CreateWorkflowToolName 是「创建工作流」工具名。
const CreateWorkflowToolName = "create_workflow"

// JSONText 是「既接受 JSON 字符串、也接受 JSON 对象 / 数组字面量」的入参类型。
//
// 模型经常把 dag_definition 直接写成对象，也可能写成转义后的字符串；
// 两种写法都归一化成 JSON 文本，交给上层按 utils.RenderDagDefinition
// 的落盘口径校验与格式化。
type JSONText string

// UnmarshalJSON 实现「字符串或内联 JSON 都接受」的解码。
func (t *JSONText) UnmarshalJSON(data []byte) error {
	if t == nil {
		return fmt.Errorf("JSONText: nil receiver")
	}
	trimmed := string(data)
	if len(trimmed) > 0 && trimmed[0] == '"' {
		var s string
		if err := json.Unmarshal(data, &s); err != nil {
			return err
		}
		*t = JSONText(s)
		return nil
	}
	*t = JSONText(trimmed)
	return nil
}

// value 返回 JSON 文本；nil 表示未提供。
func (t *JSONText) value() string {
	if t == nil {
		return ""
	}
	return string(*t)
}

// CreateWorkflowInput 是 create_workflow 工具的入参。
//
// ProjectID 不由模型提供：它取自执行事实（tool.ProjectIDFrom，当前用户激活项目）。
type CreateWorkflowInput struct {
	Name          string   `json:"name"`
	Description   string   `json:"description"`
	Category      string   `json:"category"`
	DagDefinition JSONText `json:"dag_definition"`
	Readme        string   `json:"readme"`
}

// CreateWorkflowOutput 是 create_workflow 工具返回给模型的结果。
//
// 直接内嵌 runtimecontext.WorkflowWriteResult（工作流摘要 + 目录内文件路径 + changed +
// warnings），只额外补 error。
type CreateWorkflowOutput struct {
	runtimecontext.WorkflowWriteResult
	Error string `json:"error,omitempty"`
}

// createWorkflowDescription 是 create_workflow 的工具描述。
//
// 放在函数外，避免大段自然语言与实现逻辑混在一起，也便于与其他工具共用同一份
// DAG / scatter / gather 规范（完整细则见内置技能 workflow-authoring）。
const createWorkflowDescription = `在当前激活项目下创建一个新的分析工作流。

工作流由若干脚本节点组成：nodes[] 的每一项通过 script_id 引用一个已存在的脚本（脚本目录名 UUID，来自 list_project_scripts / get_script 的 script_id，不是数据库主键），edges[] 把上游脚本的输出句柄连到下游脚本的输入句柄。句柄必须能在对应脚本 io_schema.json 的 outputs / inputs 中找到。

入参说明：
- name：工作流名称（必填）。
- description / category：描述与分类（category 留空时落 default）。
- dag_definition：DAG 定义，既可直接写 JSON 对象（推荐）也可写 JSON 字符串，结构为：
  {"nodes": [...], "edges": [...], "inputs": [...]}
  - nodes[]：node_id（任意唯一字符串，建议 <script_id>_<序号>）、script_id、position（可选，画布坐标 {x,y}）；可选的 scatter / gather 见下。
  - edges[]：{"source": 上游 node_id, "sourceHandle": 上游脚本 outputs 句柄名, "target": 下游 node_id, "targetHandle": 下游脚本 inputs 句柄名}。edges 不需要写 id。
  - inputs[]：工作流级表单，name 就是 create_analysis_workflow 时 request_param 的键，条目结构与脚本 io_schema.inputs 相同。
- readme：工作流说明文档正文（写入工作流目录的 README.md），可留空。

Scatter（按样本把一个输入展开成多个节点实例）：
- inputs[] 声明一个 DatasetSelect，例如 {"name":"reads","type":"DatasetSelect","input_type":"file","db":true,"label":"reads","columns":["reads1","reads2"]}；
- 需要按样本展开的脚本节点写 scatter：{"field":"reads","mode":"each","names":["reads1","reads2"]}；
- scatter.field 必须是某个工作流级 inputs[].name；mode=each 表示按该输入的每个样本各展开一个实例；
- scatter.names 是该节点每个实例消费的输入句柄（通常等于该输入的 columns），必须与脚本 io_schema.inputs 的句柄一致；这些句柄不再需要单独出工作流表单。
- 运行分析时 request_param 传 {"reads":{"dataset":"<数据集ID>","reads1":"*_R1.fq.gz","reads2":"*_R2.fq.gz"}}，后端解析成 reads: [{reads1, reads2}, ...]，scatter 节点按样本各运行一次。

Gather（把多个样本实例的输出收成一个列表）：
- 下游节点写 gather：{"field":"<下游输入句柄>","mode":"list"}；
- gather.field 必须与 edges[].targetHandle 一致，用来接收上游所有样本实例在该句柄上的输出列表；
- 常与上游 scatter 配合，用于合并多候选基因 / 多样本的结果。

返回：workflow_id（主键，后续工具都用它）、workflow_key（relation_id，目录名）、workflow_dir、dag_definition_path、readme_file 与 warning（workflow.json 重新生成失败时的提示）。所属项目取自当前会话上下文，无需传入。scatter / gather 的完整写法与最小示例见内置技能 workflow-authoring。`

// CreateWorkflow 返回一个「创建工作流」工具。
//
// 行为（PlanCreate → 授权 → Apply）：在当前激活项目下新建一行工作流
// （pipeline_components_relation）并生成 relation_id，同时把 dag_definition / README
// 写入工作流目录，重新生成 workflow.json。
// 计划阶段（PlanCreate）就分配目录名并按落盘口径算好 dag_definition.json 正文，
// 因此授权前展示的 diff 与真正落盘的内容一致。
// 只落盘、不提交 git：「提交版本」仍由用户在 UI 侧触发。
//
// 该工具会写入业务数据，因此声明 write 授权：上层在执行前会先走权限门禁。
func CreateWorkflow(writer runtimecontext.WorkflowWriter, recorders ...sessionResourceTypeRecorder) tool.Tool {
	recorder := firstRecorder(recorders)
	return tool.NewFunc(
		CreateWorkflowToolName,
		createWorkflowDescription,
		tool.Schema("创建工作流的入参", map[string]any{
			"name":        tool.StringProperty("工作流名称（必填）。"),
			"description": tool.StringProperty("工作流描述，可选。"),
			"category":    tool.StringProperty("工作流分类，可选；留空时落 default。"),
			"dag_definition": map[string]any{
				"type":        "object",
				"description": "DAG 定义对象（也接受 JSON 字符串）：{\"nodes\": [...], \"edges\": [...], \"inputs\": [...]}。nodes[] 含 node_id / script_id / position，可选 scatter / gather；edges[] 含 source / sourceHandle / target / targetHandle（不需要 id）；inputs[] 是工作流级表单项。可留空，之后再用 update_workflow 补。scatter / gather 写法见工具描述与技能 workflow-authoring。",
			},
			"readme": tool.StringProperty("工作流说明文档 README.md 的正文，可选。"),
		}, "name"),
		func(ctx context.Context, in CreateWorkflowInput) (CreateWorkflowOutput, error) {
			projectID, err := requireProjectID(ctx, CreateWorkflowToolName)
			if err != nil {
				return CreateWorkflowOutput{}, err
			}
			if writer == nil {
				return CreateWorkflowOutput{}, fmt.Errorf("%s: workflow writer is not available in this runtime", CreateWorkflowToolName)
			}

			// 先算计划：校验入参、分配目录名、算好 dag_definition.json / README.md 的最终正文。
			plan, err := writer.PlanCreate(ctx, runtimecontext.WorkflowCreateInput{
				ProjectID:     projectID,
				Name:          in.Name,
				Description:   in.Description,
				Category:      in.Category,
				DagDefinition: in.DagDefinition.value(),
				Readme:        in.Readme,
			})
			if err != nil {
				return CreateWorkflowOutput{Error: err.Error()}, nil
			}

			if err := authorizeResourceWrite(ctx, CreateWorkflowToolName, fmt.Sprintf("Create workflow %s", plan.Name), previewFilePlans(plan.Files)); err != nil {
				return CreateWorkflowOutput{}, err
			}
			recordSessionResourceType(ctx, recorder, agenttypes.SessionResourceTypeWorkflow)

			result, err := writer.Apply(ctx, plan)
			if err != nil {
				return CreateWorkflowOutput{Error: err.Error()}, nil
			}
			return CreateWorkflowOutput{WorkflowWriteResult: result}, nil
		},
	)
}
