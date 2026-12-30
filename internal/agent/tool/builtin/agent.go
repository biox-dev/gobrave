package builtin

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"sync"

	"github.com/biox-dev/gobrave/internal/agent/native"
	"github.com/biox-dev/gobrave/internal/agent/tool"
	"github.com/biox-dev/gobrave/internal/agent/tool/coder"
)

// 本文件是「子 Agent」工具（agent）的实现。
//
// 子 Agent 不再在工具内部另起一套 native 循环：它复用 /agent/chat 的同一条会话轮次链路
// （ChatService.CreateTurn + StartTurn），由容器把 ChatService 适配成 SubAgentRunner 注入：
//
//   - 子 Agent 是真实的会话轮次（有独立任务行）：新建会话带 ParentSessionID 指向父会话；
//   - 时间线落库、实时 WS 事件、任务状态机、权限 / 提问链路全部复用既有设计；
//   - 子 Agent 使用内置子 Agent Profile（builtin.BuiltinSubAgentProfileID）：只读工具
//     （glob / grep / ls / view / sourcegraph）与精简回答提示词，不能修改工作区；
//   - 子 Agent 复用父请求的模型 / 厂商配置（Provider 经 WithSubAgentOptions 注入）；
//   - 子 Agent 的最终回答作为本次工具调用的结果返回给父 Agent。
//
// agentToolDescription 描述子 Agent 工具的能力与使用方式（对齐 opencode AgentTool 描述）。
const agentToolDescription = `Launch one or more sub-agents that have access to the following tools: glob, grep, ls, view, sourcegraph, bash. When you are searching for a keyword or file and are not confident that you will find the right match on the first try, use the agent tool to perform the search for you. For example:

- If you are searching for a keyword like "config" or "logger", or for questions like "which file does X?", the agent tool is strongly recommended
- If you want to read a specific file path, use the view or glob tool instead of the agent tool, to find the match more quickly
- If you are searching for a specific class definition like "class Foo", use the glob tool instead, to find the match more quickly

Usage notes:
1. To run several independent searches in parallel, call the agent tool ONCE with a "prompts" array (each item is {"name"?: string, "prompt": string}). All sub-agents run concurrently and their answers are merged, in the requested order, into a single tool result.
2. You may also emit multiple agent tool calls in the same assistant message: agent calls in the same turn are executed concurrently (other tools in that message still run one after another).
3. "max_concurrency" (default 4, max 8) caps how many sub-agents run at the same time in batch mode.
4. Each agent invocation is stateless and returns exactly one final message. The result is not visible to the user; summarize it in your own reply.
5. Your prompt must be a highly detailed, self-contained task description: the sub-agent cannot ask follow-up questions and cannot see this conversation. Specify exactly what information it must return.
6. The agent can only read files (glob / grep / ls / view / sourcegraph); it cannot use bash, edit, write or patch. Use those tools yourself when you need to modify files.
7. The agent's outputs should generally be trusted.`

// AgentParams 是 agent 工具的入参。
//
// 单任务用 prompt；多任务（并发）用 prompts。两者只能给一个。
type AgentParams struct {
	Prompt         string            `json:"prompt,omitempty"`
	Prompts        []AgentTaskParams `json:"prompts,omitempty"`
	MaxConcurrency int               `json:"max_concurrency,omitempty"`
}

// AgentTaskParams 是并发模式下的一个子任务。
type AgentTaskParams struct {
	// Name 是子任务名称，用于在汇总结果里标识来源；为空时自动编号。
	Name string `json:"name,omitempty"`
	// Prompt 是该子 Agent 的任务描述。
	Prompt string `json:"prompt"`
}

const (
	// defaultAgentConcurrency 是批量模式下默认的并发子 Agent 数。
	defaultAgentConcurrency = 4
	// maxAgentConcurrency 是批量模式允许的最大并发子 Agent 数。
	maxAgentConcurrency = 8
)

// SubAgentRunRequest 是一次子 Agent 任务所需的输入（由内置 agent 工具从父执行事实组装）。
type SubAgentRunRequest struct {
	UserID          int64
	ProjectID       int64
	ParentSessionID int64
	WorkingDir      string
	Title           string
	Prompt          string
	Provider        string
	Model           string
	ReasoningEffort string
}

// SubAgentRunResult 是子 Agent 轮次执行完成后的结果。
type SubAgentRunResult struct {
	SessionID int64
	TaskID    int64
	Content   string
}

// SubAgentRunner 是子 Agent 的执行端口。
//
// 由 application/service 实现（ChatService 的会话轮次链路）：创建带 ParentSessionID 的子会话、
// 写入 user 消息、启动任务并等待终态，最终返回子 Agent 的回答。
type SubAgentRunner interface {
	RunSubAgent(ctx context.Context, req SubAgentRunRequest) (SubAgentRunResult, error)
}

// TaskAgentTools 返回子 Agent 的只读工具集合（对齐 opencode TaskAgentTools）。
//
// 子 Agent Profile 的工具白名单由 TaskAgentToolNames 生成，保持与该集合同源。
func TaskAgentTools() []tool.Tool {
	return []tool.Tool{
		coder.NewGlob(),
		coder.NewGrep(),
		coder.NewLs(),
		coder.NewView(coder.Deps{}),
		coder.NewSourcegraph(),
	}
}

// TaskAgentToolNames 返回子 Agent 只读工具名（升序）。
//
// 供内置子 Agent Profile 显式声明工具白名单，避免名单与 TaskAgentTools 漂移。
func TaskAgentToolNames() []string {
	tools := TaskAgentTools()
	names := make([]string, 0, len(tools))
	for _, t := range tools {
		if name := t.Definition().Name; name != "" {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	return names
}

// AgentTool 返回「子 Agent」工具（agent）：启动一个只读子 Agent 执行 prompt，
// 并返回其最终回答。
//
// 依赖注入分两层：
//   - SubAgentRuns 是进程级依赖（会话轮次执行端口），经 Deps 注入；
//   - Provider / Model / ReasoningEffort（请求级）由 Provider 经 WithSubAgentOptions
//     注入工具 ctx，每次执行时读取；用户 / 会话 / 项目 / 工作目录从工具 ctx 的
//     TaskFacts 读取。每次 Execute 都按当前 ctx 组装执行现场，注册表里只保留这一个无状态实例。
func AgentTool(d Deps) tool.Tool {
	return tool.NewFunc(
		native.AgentToolName,
		agentToolDescription,
		agentToolInputSchema(),
		func(ctx context.Context, in AgentParams) (string, error) {
			return runAgentTool(ctx, d, in)
		},
	)
}

// agentToolInputSchema 返回 agent 工具的入参 JSON Schema（prompt 与 prompts 二选一）。
func agentToolInputSchema() map[string]any {
	return tool.Schema("agent 工具入参（prompt 与 prompts 二选一）", map[string]any{
		"prompt": tool.StringProperty("The task for a single agent to perform"),
		"prompts": map[string]any{
			"type":        "array",
			"description": "Multiple tasks to run concurrently; their answers are merged into one tool result",
			"items": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"name":   tool.StringProperty("Short label for this sub-task (used in the merged result)"),
					"prompt": tool.StringProperty("The task for this agent to perform"),
				},
				"required": []string{"prompt"},
			},
		},
		"max_concurrency": tool.IntegerProperty("Max sub-agents running at the same time in batch mode (default 4, max 8)"),
	})
}

// runAgentTool 执行 agent 工具：单任务直接返回；多任务并发执行并按输入顺序汇总。
func runAgentTool(ctx context.Context, d Deps, params AgentParams) (string, error) {
	// 先归一化入参：参数非法时不得创建任何子 Agent 资源。
	tasks, err := params.tasks()
	if err != nil {
		return "", err
	}
	if d.SubAgentRuns == nil {
		return "", fmt.Errorf("agent tool: sub-agent runner is not configured")
	}
	opts := SubAgentOptionsFrom(ctx)

	// 单任务：保持与 opencode 一致的语义——失败直接作为工具错误返回。
	if len(tasks) == 1 {
		result := runSubAgentTask(ctx, d, opts, tasks[0])
		if result.err != nil {
			return "", result.err
		}
		return result.content, nil
	}
	// 多任务：并发执行；单个子任务失败不阻塞其它子 Agent，结果按输入顺序汇总。
	return runAgentBatch(ctx, d, opts, tasks, params.MaxConcurrency), nil
}

// tasks 把入参归一化为子任务列表（prompt 与 prompts 二选一）。
func (p AgentParams) tasks() ([]AgentTaskParams, error) {
	tasks := make([]AgentTaskParams, 0, len(p.Prompts)+1)
	for i, item := range p.Prompts {
		prompt := strings.TrimSpace(item.Prompt)
		if prompt == "" {
			return nil, fmt.Errorf("prompts[%d].prompt is required", i)
		}
		tasks = append(tasks, AgentTaskParams{Name: strings.TrimSpace(item.Name), Prompt: prompt})
	}
	if prompt := strings.TrimSpace(p.Prompt); prompt != "" {
		if len(tasks) > 0 {
			return nil, fmt.Errorf("provide either prompt or prompts, not both")
		}
		tasks = append(tasks, AgentTaskParams{Prompt: prompt})
	}
	if len(tasks) == 0 {
		return nil, fmt.Errorf("prompt or prompts is required")
	}
	return tasks, nil
}

// agentRunResult 是单个子任务的执行结果。
type agentRunResult struct {
	name    string
	content string
	err     error
}

// runAgentBatch 并发执行多个子任务，并按输入顺序返回汇总文本。
//
// 单个子任务失败只会在汇总里标记 [error]，不会中断其它子 Agent。
func runAgentBatch(ctx context.Context, d Deps, opts SubAgentOptions, tasks []AgentTaskParams, concurrency int) string {
	limit := agentConcurrency(concurrency)
	results := make([]agentRunResult, len(tasks))
	sem := make(chan struct{}, limit)

	var wg sync.WaitGroup
	for i := range tasks {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				results[i] = agentRunResult{name: tasks[i].Name, err: ctx.Err()}
				return
			}
			results[i] = runSubAgentTask(ctx, d, opts, tasks[i])
		}(i)
	}
	wg.Wait()

	return formatAgentBatch(results)
}

// runSubAgentTask 通过会话轮次执行一个子 Agent，返回其最终回答。
//
// 实际执行由 SubAgentRunner（ChatService 适配）完成：创建 ParentSessionID 指向父会话的子会话，
// 以子 Agent Profile 运行一轮任务，并等待终态后读取最终 assistant 回答。
func runSubAgentTask(ctx context.Context, d Deps, opts SubAgentOptions, task AgentTaskParams) agentRunResult {
	result := agentRunResult{name: task.Name}

	facts := tool.TaskFactsFrom(ctx)
	out, err := d.SubAgentRuns.RunSubAgent(ctx, SubAgentRunRequest{
		UserID:          facts.UserID,
		ProjectID:       facts.ProjectID,
		ParentSessionID: facts.SessionID,
		WorkingDir:      facts.WorkingDir,
		Title:           subAgentSessionTitle(task),
		Prompt:          task.Prompt,
		Provider:        opts.Provider,
		Model:           opts.Model,
		ReasoningEffort: opts.ReasoningEffort,
	})
	if err != nil {
		result.err = fmt.Errorf("error generating agent: %w", err)
		return result
	}
	if strings.TrimSpace(out.Content) == "" {
		result.err = fmt.Errorf("no response from agent")
		return result
	}
	result.content = out.Content
	return result
}

// subAgentSessionTitle 生成子会话标题：优先子任务名，否则取 prompt 首行前 60 个字符。
func subAgentSessionTitle(task AgentTaskParams) string {
	if name := strings.TrimSpace(task.Name); name != "" {
		return name
	}
	prompt := strings.TrimSpace(task.Prompt)
	if idx := strings.IndexAny(prompt, "\r\n"); idx >= 0 {
		prompt = strings.TrimSpace(prompt[:idx])
	}
	runes := []rune(prompt)
	if len(runes) > 60 {
		prompt = string(runes[:60]) + "…"
	}
	if prompt == "" {
		return "Sub Agent Session"
	}
	return prompt
}

// agentConcurrency 解析本次批量执行的并发上限：入参 > 默认值，并截断到上限。
func agentConcurrency(override int) int {
	limit := defaultAgentConcurrency
	if override > 0 {
		limit = override
	}
	if limit > maxAgentConcurrency {
		limit = maxAgentConcurrency
	}
	return limit
}

// formatAgentBatch 把并发结果按输入顺序汇总为一段 Markdown 文本。
func formatAgentBatch(results []agentRunResult) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Ran %d sub-agents concurrently. Results in requested order:\n", len(results))
	for i, r := range results {
		name := strings.TrimSpace(r.name)
		if name == "" {
			name = fmt.Sprintf("agent-%d", i+1)
		}
		b.WriteString("\n## ")
		b.WriteString(name)
		b.WriteString("\n")
		if r.err != nil {
			b.WriteString("[error] ")
			b.WriteString(r.err.Error())
		} else {
			b.WriteString(strings.TrimSpace(r.content))
		}
		b.WriteString("\n")
	}
	return b.String()
}
