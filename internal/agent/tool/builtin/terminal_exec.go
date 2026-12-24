package builtin

import (
	"context"
	"fmt"
	"strings"

	"github.com/biox-dev/gobrave/internal/agent/runtimecontext"
	"github.com/biox-dev/gobrave/internal/agent/tool"
)

// TerminalExecToolName 是「向用户的容器模板终端写入命令」的工具名。
const TerminalExecToolName = "terminal_exec"

// TerminalExecInput 是 terminal_exec 工具的入参。
//
// ProjectID / UserID 取自执行事实（tool.ProjectIDFrom / tool.UserIDFrom）；
// 未指定 container_template_id 时回退到会话的默认容器模板。
type TerminalExecInput struct {
	ContainerTemplateID string `json:"container_template_id"` // 容器模板 ID（可选，支持 "@container:<id>"；缺省用会话默认模板）
	Command             string `json:"command"`               // 要在终端里执行的 shell 命令
	TimeoutSeconds      int    `json:"timeout_seconds"`       // 等待命令结束的超时（秒），可选，默认 300
	Wait                *bool  `json:"wait"`                  // 是否等待结束，默认 true
	CreateIfMissing     *bool  `json:"create_if_missing"`     // 终端未打开时是否自动创建，默认 true
}

// TerminalExecOutput 是 terminal_exec 工具返回给模型的结果。
type TerminalExecOutput struct {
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

// TerminalExec 返回「在用户容器模板终端里执行命令」的工具。
//
// terminal_exec 写入用户的终端容器，命令输出会实时显示在前端 xterm 中。
//
// 容器生命周期与一次 Agent 请求绑定（对齐 container 模式 bash）：同一次 Agent 执行内，
// 同一 container_template_id 的多次调用复用同一个容器与 PTY；Agent 结束时由 Provider
// 统一调用 CloseAgentTerminals 关闭本次创建的全部容器（一次执行内可能指定多个模板）。
//
// container_template_id 可选：不传时使用会话默认的容器模板（创建会话时取
// container.bash_container_template_id）。
//
// 该工具会向容器内写入命令，因此声明 execute 授权：与直接执行 shell 命令共用许可策略。
func TerminalExec(runner runtimecontext.ContainerTerminalRunner, templates ...sessionContainerTemplateProvider) tool.Tool {
	var templateProvider sessionContainerTemplateProvider
	if len(templates) > 0 {
		templateProvider = templates[0]
	}
	return tool.NewFunc(
		TerminalExecToolName,
		"向当前用户的容器模板终端写入命令并返回输出。用于在用户的终端容器里执行命令：命令会实时显示在前端终端中，用户能看到你执行了什么。默认会等待命令结束并返回退出码与输出尾部；设置 wait=false 只投递命令（适合长时间运行的任务，之后可用 wait=true 的空闲命令或再次调用查看结果）。若终端尚未打开，默认会自动创建（create_if_missing=false 可关闭）。\n\n容器生命周期与 Agent 请求绑定（与 container 模式 bash 一致）：同一次 Agent 执行内，同一 container_template_id 的多次调用会复用同一个容器与 PTY（cd / export / 已安装的包等状态保留），Agent 结束时统一关闭本次创建的全部容器。若一次执行内使用不同的 container_template_id，会各自创建独立容器，结束时一并关闭。\n\ncontainer_template_id 可选：不传时使用当前会话默认的容器模板（会话创建时取 container.bash_container_template_id）；也可直接传入用户消息里的 @container:<id>。所属项目与用户取自当前会话上下文，无需传入。命令会在当前会话的工作目录下执行（与 bash 工具一致），无需自行 cd。",
		tool.Schema("在容器模板终端中执行命令的入参", map[string]any{
			"container_template_id": tool.StringProperty("容器模板 ID（可选，字符串以保精度，必须是已存在的模板）；省略时使用当前会话默认的容器模板。可直接使用用户消息里的 @container:<id>（冒号后的 ID）。"),
			"command":               tool.StringProperty("要在终端里执行的 shell 命令（可多行）。会以交互式 bash 的方式执行，保留 cd / export 等会话状态。"),
			"timeout_seconds":       tool.IntegerProperty("等待命令结束的超时（秒），可选，默认 300。超时返回 timed_out=true 与已产生的输出，命令仍在终端中继续运行。"),
			"wait":                  tool.BooleanProperty("是否等待命令结束，默认 true。false 时只投递命令并立即返回 accepted=true / running=true。"),
			"create_if_missing":     tool.BooleanProperty("终端会话不存在时是否自动创建（会创建容器），默认 true。"),
		}, "command"),
		func(ctx context.Context, in TerminalExecInput) (TerminalExecOutput, error) {
			userID := tool.UserIDFrom(ctx)
			projectID := tool.ProjectIDFrom(ctx)
			agentSessionID := tool.SessionIDFrom(ctx)
			facts := tool.TaskFactsFrom(ctx)
			// 命令的工作目录与 bash / 文件工具一致：取自执行事实（会话工作目录）。
			// 传宿主路径，由终端实现按容器语义换算，模型无需感知容器路径。
			workingDir := strings.TrimSpace(facts.WorkingDir)
			if projectID <= 0 {
				return TerminalExecOutput{}, fmt.Errorf("terminal_exec: project_id is required (no active project in this conversation)")
			}
			if agentSessionID <= 0 {
				return TerminalExecOutput{}, fmt.Errorf("terminal_exec: agent session id is required (terminal session is scoped by agent session)")
			}

			containerTemplateID, err := parseContainerTemplateID(in.ContainerTemplateID)
			if err != nil {
				return TerminalExecOutput{}, fmt.Errorf("terminal_exec: %w", err)
			}
			if containerTemplateID <= 0 {
				// 模型未指定模板时，回退到会话创建时写入的默认容器模板。
				if templateProvider == nil {
					return TerminalExecOutput{}, fmt.Errorf("terminal_exec: container_template_id is required (no default container template in this session)")
				}
				resolved, resolveErr := templateProvider.SessionContainerTemplateID(ctx, agentSessionID)
				if resolveErr != nil {
					return TerminalExecOutput{}, fmt.Errorf("terminal_exec: resolve session default container template: %w", resolveErr)
				}
				containerTemplateID = resolved
			}
			if containerTemplateID <= 0 {
				return TerminalExecOutput{}, fmt.Errorf("terminal_exec: container_template_id is required (no default container template in this session)")
			}
			command := strings.TrimSpace(in.Command)
			if command == "" {
				return TerminalExecOutput{}, fmt.Errorf("terminal_exec: command is required")
			}
			if runner == nil {
				return TerminalExecOutput{}, fmt.Errorf("terminal_exec: container terminal is not available in this runtime")
			}

			wait := boolValue(in.Wait, true)
			createIfMissing := boolValue(in.CreateIfMissing, true)

			result, execErr := runner.RunInTerminal(ctx, runtimecontext.ContainerTerminalExecInput{
				UserID:              userID,
				ProjectID:           projectID,
				AgentSessionID:      agentSessionID,
				ContainerTemplateID: containerTemplateID,
				Command:             command,
				WorkingDir:          workingDir,
				TimeoutSeconds:      in.TimeoutSeconds,
				Wait:                wait,
				CreateIfMissing:     createIfMissing,
				// 容器生命周期绑定一次 Agent 请求：请求内跨调用复用，结束时统一关闭。
				Persistent: true,
			})

			out := TerminalExecOutput{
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
