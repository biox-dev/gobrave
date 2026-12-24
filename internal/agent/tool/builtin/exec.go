package builtin

import (
	"context"
	"fmt"
	"strings"

	"github.com/biox-dev/gobrave/internal/agent/runtimecontext"
	"github.com/biox-dev/gobrave/internal/agent/tool"
)

// ExecToolName 是「向用户的容器模板终端写入命令」的工具名。
const ExecToolName = "exec"

// ExecInput 是 exec 工具的入参。
//
// ProjectID / UserID 取自执行事实（tool.ProjectIDFrom / tool.UserIDFrom）；
// 使用的容器模板固定取当前会话的默认容器模板（ContainerTemplateID）。
type ExecInput struct {
	Command        string `json:"command"`         // 要在终端里执行的 shell 命令
	TimeoutSeconds int    `json:"timeout_seconds"` // 等待命令结束的超时（秒），可选，默认 300
	Wait           *bool  `json:"wait"`            // 是否等待结束，默认 true
	NotifyUI       bool   `json:"notify_ui"`       // 是否推送 terminal.exec 事件给前端（自动打开终端标签），默认 false
}

// ExecOutput 是 exec 工具返回给模型的结果。
type ExecOutput struct {
	ContainerTemplateID int64   `json:"container_template_id,string"`
	SessionID           string  `json:"session_id,omitempty"`
	Accepted            bool    `json:"accepted"`
	Running             bool    `json:"running,omitempty"`
	Success             bool    `json:"success"`
	ExitCode            int     `json:"exit_code"`
	TimedOut            bool    `json:"timed_out,omitempty"`
	DurationSeconds     float64 `json:"duration_seconds,omitempty"`
	Output              string  `json:"output,omitempty"`
	OutputTruncated     bool    `json:"output_truncated,omitempty"`
	Error               string  `json:"error,omitempty"`
}

// Exec 返回「在用户容器模板终端里执行命令」的工具。
//
// exec 写入用户的终端容器，命令输出会实时显示在前端 xterm 中。
//
// 使用的容器模板固定取当前会话的默认容器模板（ContainerTemplateID）：要在另一个容器里执行，
// 先调用 update_session 更新 container_template_id，再调用 exec。
//
// 容器生命周期与一次 Agent 请求绑定（对齐 container 模式 bash）：同一次 Agent 执行内，
// 同一容器模板的多次调用复用同一个容器与 PTY；Agent 结束时由 Provider
// 统一调用 CloseAgentTerminals 关闭本次创建的全部容器。
//
// 该工具会向容器内写入命令，因此声明 execute 授权：与直接执行 shell 命令共用许可策略。
func Exec(runner runtimecontext.ContainerTerminalRunner, templates ...sessionContainerTemplateProvider) tool.Tool {
	var templateProvider sessionContainerTemplateProvider
	if len(templates) > 0 {
		templateProvider = templates[0]
	}
	return tool.NewFunc(
		ExecToolName,
		"向当前用户的容器模板终端写入命令并返回输出。用于在用户的终端容器里执行命令：命令会实时显示在前端终端中，用户能看到你执行了什么。默认会等待命令结束并返回退出码与输出尾部；设置 wait=false 只投递命令（适合长时间运行的任务，之后可用 wait=true 的空闲命令或再次调用查看结果）。若终端尚未打开，会自动创建终端。\n\n容器模板固定使用当前会话的默认容器模板；要切换容器，先调用 update_session 更新 container_template_id，再调用 exec。\n\n容器生命周期与 Agent 请求绑定（与 container 模式 bash 一致）：同一次 Agent 执行内，同一容器模板的多次调用会复用同一个容器与 PTY（cd / export / 已安装的包等状态保留），Agent 结束时统一关闭本次创建的全部容器。所属项目与用户取自当前会话上下文，无需传入。命令会在当前会话的工作目录下执行（与 bash 工具一致），无需自行 cd。",
		tool.Schema("在容器模板终端中执行命令的入参", map[string]any{
			"command":         tool.StringProperty("要在终端里执行的 shell 命令（可多行）。会以交互式 bash 的方式执行，保留 cd / export 等会话状态。"),
			"timeout_seconds": tool.IntegerProperty("等待命令结束的超时（秒），可选，默认 300。超时返回 timed_out=true 与已产生的输出，命令仍在终端中继续运行。"),
			"wait":            tool.BooleanProperty("是否等待命令结束，默认 true。false 时只投递命令并立即返回 accepted=true / running=true。"),
			"notify_ui":       tool.BooleanProperty("是否在命令开始 / 结束时推送 terminal.exec 事件给前端（自动打开终端标签），可选，默认 false。"),
		}, "command"),
		func(ctx context.Context, in ExecInput) (ExecOutput, error) {
			userID := tool.UserIDFrom(ctx)
			projectID := tool.ProjectIDFrom(ctx)
			agentSessionID := tool.SessionIDFrom(ctx)
			facts := tool.TaskFactsFrom(ctx)
			// 命令的工作目录与 bash / 文件工具一致：取自执行事实（会话工作目录）。
			// 传宿主路径，由终端实现按容器语义换算，模型无需感知容器路径。
			workingDir := strings.TrimSpace(facts.WorkingDir)
			if projectID <= 0 {
				return ExecOutput{}, fmt.Errorf("exec: project_id is required (no active project in this conversation)")
			}
			if agentSessionID <= 0 {
				return ExecOutput{}, fmt.Errorf("exec: agent session id is required (terminal session is scoped by agent session)")
			}

			// 容器模板固定取会话默认模板：需要切换容器时由模型先调用 update_session
			// 更新 container_template_id，本次调用会实时读取到新值。
			if templateProvider == nil {
				return ExecOutput{}, fmt.Errorf("exec: container_template_id is required (no default container template in this session)")
			}
			containerTemplateID, resolveErr := templateProvider.SessionContainerTemplateID(ctx, agentSessionID)
			if resolveErr != nil {
				return ExecOutput{}, fmt.Errorf("exec: resolve session default container template: %w", resolveErr)
			}
			if containerTemplateID <= 0 {
				return ExecOutput{}, fmt.Errorf("exec: container_template_id is required (no default container template in this session)")
			}
			command := strings.TrimSpace(in.Command)
			if command == "" {
				return ExecOutput{}, fmt.Errorf("exec: command is required")
			}
			if runner == nil {
				return ExecOutput{}, fmt.Errorf("exec: container terminal is not available in this runtime")
			}

			wait := boolValue(in.Wait, true)

			result, execErr := runner.RunInTerminal(ctx, runtimecontext.ContainerTerminalExecInput{
				UserID:              userID,
				ProjectID:           projectID,
				AgentSessionID:      agentSessionID,
				ContainerTemplateID: containerTemplateID,
				Command:             command,
				WorkingDir:          workingDir,
				TimeoutSeconds:      in.TimeoutSeconds,
				Wait:                wait,
				// 终端不存在时总是自动创建（不再由模型指定）。
				CreateIfMissing: true,
				// 容器生命周期绑定一次 Agent 请求：请求内跨调用复用，结束时统一关闭。
				// 是否推送 terminal.exec 事件给前端，由模型入参显式控制，默认 false。
				NotifyUI:   in.NotifyUI,
				Persistent: true,
			})

			out := ExecOutput{
				ContainerTemplateID: containerTemplateID,
				SessionID:           result.SessionID,
				Accepted:            result.Accepted,
				Running:             result.Running,
				ExitCode:            result.ExitCode,
				TimedOut:            result.TimedOut,
				DurationSeconds:     result.DurationSeconds,
				Output:              result.Output,
				OutputTruncated:     result.OutputTruncated,
			}
			if execErr != nil {
				out.Error = execErr.Error()
				return out, nil
			}
			out.Success = !result.TimedOut && result.ExitCode == 0
			if result.TimedOut {
				out.Error = "command timed out; it may still be running in the terminal"
			} else if result.ExitCode != 0 {
				out.Error = fmt.Sprintf("command exited with code %d", result.ExitCode)
			}
			return out, nil
		},
	).WithPermission("execute", "", "在用户的容器终端中执行命令并读取输出")
}

func boolValue(value *bool, fallback bool) bool {
	if value == nil {
		return fallback
	}
	return *value
}
