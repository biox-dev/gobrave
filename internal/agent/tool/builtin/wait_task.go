package builtin

import (
	"context"
	"fmt"
	"strings"

	"github.com/biox-dev/gobrave/internal/agent/runtimecontext"
	"github.com/biox-dev/gobrave/internal/agent/tool"
)

// WaitTaskToolName 是「等待异步任务完成」工具名。
const WaitTaskToolName = "wait_task"

const (
	// defaultWaitTaskTimeoutSeconds 是 wait_task 未显式指定超时时的默认等待时长。
	defaultWaitTaskTimeoutSeconds = 600
	// maxWaitTaskTimeoutSeconds 是 wait_task 允许的最大等待时长。
	maxWaitTaskTimeoutSeconds = 3600
)

// WaitTaskInput 是 wait_task 工具的入参。
type WaitTaskInput struct {
	TaskType       string `json:"task_type"`
	TaskID         string `json:"task_id"`
	TimeoutSeconds int    `json:"timeout_seconds"`
}

// WaitTaskOutput 是 wait_task 工具返回给模型的结果。
type WaitTaskOutput struct {
	runtimecontext.AnalysisTaskStatus
	// TimedOut 为 true 表示等待超时（任务仍在运行）。
	TimedOut bool   `json:"timed_out,omitempty"`
	Error    string `json:"error,omitempty"`
}

func waitTaskDescription() string {
	return `## 用途

按 task_type + task_id 阻塞等待异步任务进入终态（或超时），然后返回最终状态快照。用于 run_analysis_node / run_analysis_workflow 以 async=true 提交之后，**替代 sleep 轮询**。

## task_type 与 task_id

- **analysis_node**：task_id 为分析节点主键（run_analysis_node 返回的 analysis_node_id）。
- **analysis_workflow**：task_id 为分析运行主键（run_analysis_workflow 返回的 analysis_id）。

## 等待语义

- 等待由事件驱动（节点完成事件 / 调度器终态通知），不是高频轮询；任务已处于终态时立即返回。
- 默认超时 600 秒，最大 3600 秒；超时返回 timed_out=true 与当前状态（任务继续在后台运行）。
- 任务失败时返回终态状态与 error（同时 terminal=true、success=false）。

## 返回字段

与 get_task 相同：task_type / task_id / name / status / terminal / success / exit_code / error_message / script_id / analysis_run_id / analysis_key / scheduler / node_count / node_status_counts / container_instance_id / container_status / containers / workspace_dir / output_dir / params_path / log_path / log。

## 注意

- 任务必须属于当前激活项目。
- 不要把本工具和 sleep 混用：提交后直接 wait_task 即可；需要非阻塞查看进度时用 get_task。`
}

// WaitTask 返回一个「等待异步任务完成」工具。
//
// 只读，等待期间不修改任务状态；声明 read 授权。
func WaitTask(tasks runtimecontext.TaskService) tool.Tool {
	return tool.NewFunc(
		WaitTaskToolName,
		waitTaskDescription(),
		tool.Schema("等待异步任务完成的入参", map[string]any{
			"task_type":       tool.StringProperty("任务类型：analysis_node（分析节点）或 analysis_workflow（分析运行）。"),
			"task_id":         tool.StringProperty("任务主键（analysis_node_id 或 analysis_id，整数，字符串以保精度）。"),
			"timeout_seconds": tool.IntegerProperty("等待超时（秒），可选，默认 600，最大 3600；超时返回 timed_out=true 与当前状态。"),
		}, "task_type", "task_id"),
		func(ctx context.Context, in WaitTaskInput) (WaitTaskOutput, error) {
			projectID, err := requireProjectID(ctx, WaitTaskToolName)
			if err != nil {
				return WaitTaskOutput{}, err
			}
			taskType, taskID, err := parseTaskRef(in.TaskType, in.TaskID)
			if err != nil {
				return WaitTaskOutput{}, wrapToolNameError(WaitTaskToolName, err)
			}
			if tasks == nil {
				return WaitTaskOutput{}, fmt.Errorf("%s: task service is not available in this runtime", WaitTaskToolName)
			}

			timeout := in.TimeoutSeconds
			if timeout <= 0 {
				timeout = defaultWaitTaskTimeoutSeconds
			}
			if timeout > maxWaitTaskTimeoutSeconds {
				timeout = maxWaitTaskTimeoutSeconds
			}

			status, waitErr := tasks.WaitTask(ctx, projectID, taskType, taskID, timeout)
			out := WaitTaskOutput{
				AnalysisTaskStatus: status,
				TimedOut:           strings.EqualFold(strings.TrimSpace(status.Status), "timeout"),
			}
			if waitErr != nil {
				out.Error = waitErr.Error()
			}
			return out, nil
		},
	).WithPermission("read", "", "等待异步任务完成（事件驱动，带超时）")
}
