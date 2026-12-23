package builtin

import (
	"context"
	"fmt"
	"strings"

	"github.com/biox-dev/gobrave/internal/agent/runtimecontext"
	"github.com/biox-dev/gobrave/internal/agent/tool"
)

// GetTaskToolName 是「查询异步任务状态」工具名。
const GetTaskToolName = "get_task"

// GetTaskInput 是 get_task 工具的入参。
type GetTaskInput struct {
	// TaskType 是任务类型：analysis_node / analysis_workflow。
	TaskType string `json:"task_type"`
	// TaskID 是任务主键（analysis_node_id 或 analysis_id，字符串以保精度）。
	TaskID string `json:"task_id"`
}

// GetTaskOutput 是 get_task 工具返回给模型的结果。
type GetTaskOutput struct {
	runtimecontext.AnalysisTaskStatus
	Error string `json:"error,omitempty"`
}

func getTaskDescription() string {
	return `## 用途

按 task_type + task_id 读取异步任务当前状态快照（不等待），用于 run_analysis_node / run_analysis_workflow 以 async=true 提交后查询进度。

## task_type 与 task_id

- **analysis_node**：task_id 为分析节点主键（run_analysis_node 返回的 analysis_node_id）。
- **analysis_workflow**：task_id 为分析运行主键（run_analysis_workflow 返回的 analysis_id）。

## 返回字段

- **task_type / task_id / name**：任务类型、主键与名称；
- **status / terminal / success**：当前状态、是否终态、是否成功；
- **exit_code / error_message**：节点退出码与错误信息（如有）；
- **script_id / analysis_run_id**：分析节点专属；
- **analysis_key / scheduler / node_count / node_status_counts**：分析运行专属；
- **container_instance_id / container_status / containers**：附属运行容器句柄（可能为空：容器尚未创建，或节点缓存命中 / 跳过）；
- **workspace_dir / output_dir / params_path / log_path**：磁盘上的关键路径。

## 注意

- 本工具**不阻塞**；需要等待任务完成请用 wait_task（不要用 sleep 或反复调用本工具轮询）。
- 任务必须属于当前激活项目；跨项目 / 不存在的任务会返回错误。`
}

// GetTask 返回一个「查询异步任务状态」工具。
//
// 只读，不阻塞；声明 read 授权。
func GetTask(tasks runtimecontext.TaskService) tool.Tool {
	return tool.NewFunc(
		GetTaskToolName,
		getTaskDescription(),
		tool.Schema("查询异步任务状态的入参", map[string]any{
			"task_type": tool.StringProperty("任务类型：analysis_node（分析节点）或 analysis_workflow（分析运行）。"),
			"task_id":   tool.StringProperty("任务主键（analysis_node_id 或 analysis_id，整数，字符串以保精度）。"),
		}, "task_type", "task_id"),
		func(ctx context.Context, in GetTaskInput) (GetTaskOutput, error) {
			projectID, err := requireProjectID(ctx, GetTaskToolName)
			if err != nil {
				return GetTaskOutput{}, err
			}
			taskType, taskID, err := parseTaskRef(in.TaskType, in.TaskID)
			if err != nil {
				return GetTaskOutput{}, wrapToolNameError(GetTaskToolName, err)
			}
			if tasks == nil {
				return GetTaskOutput{}, fmt.Errorf("%s: task service is not available in this runtime", GetTaskToolName)
			}

			status, getErr := tasks.GetTask(ctx, projectID, taskType, taskID)
			out := GetTaskOutput{AnalysisTaskStatus: status}
			if getErr != nil {
				out.Error = getErr.Error()
			}
			return out, nil
		},
	).WithPermission("read", "", "查询异步任务状态（不阻塞）")
}

// parseTaskRef 解析并归一出 (task_type, task_id)。
func parseTaskRef(rawType, rawID string) (string, int64, error) {
	taskType := runtimecontext.NormalizeTaskType(rawType)
	if taskType == "" {
		return "", 0, fmt.Errorf("task_type is required (supported: %s, %s)", runtimecontext.TaskTypeAnalysisNode, runtimecontext.TaskTypeAnalysisWorkflow)
	}
	idStr := strings.TrimSpace(rawID)
	if idStr == "" {
		return "", 0, fmt.Errorf("task_id is required")
	}
	switch taskType {
	case runtimecontext.TaskTypeAnalysisNode:
		id, err := parseAnalysisNodeID(idStr)
		if err != nil {
			return "", 0, err
		}
		return taskType, id, nil
	case runtimecontext.TaskTypeAnalysisWorkflow:
		id, err := parseAnalysisID(idStr)
		if err != nil {
			return "", 0, err
		}
		return taskType, id, nil
	default:
		return "", 0, fmt.Errorf("unsupported task_type %q", rawType)
	}
}
