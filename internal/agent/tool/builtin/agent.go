package builtin

import (
	"context"
	"fmt"
	"strings"
	"sync"

	"github.com/biox-dev/gobrave/internal/agent/logging"
	"github.com/biox-dev/gobrave/internal/agent/native"
	agentruntime "github.com/biox-dev/gobrave/internal/agent/runtime"
	"github.com/biox-dev/gobrave/internal/agent/tool"
	"github.com/biox-dev/gobrave/internal/agent/tool/coder"
	agenttypes "github.com/biox-dev/gobrave/internal/agent/types"
	agentinterfaces "github.com/biox-dev/gobrave/internal/agent/types/interface"
)

// 本文件是「子 Agent」工具（agent）的完整实现（原 internal/agent/native/agent_tool.go，
// 迁移自 opencode internal/llm/agent/agent-tool.go），并改为与 create_script.go 相同的
// 内置工具模式：进程级依赖经 Deps 构造注入，请求级依赖由 Provider 在执行工具前注入
// 工具 ctx（WithSubAgentOptions / WithToolRuntime / WithToolFacts）。
//
//   - 子 Agent 复用父请求的模型 / 厂商配置（由 SubAgentOptions.NewClient 构建）；
//   - 子 Agent 只拿到只读工具（glob / grep / ls / view / sourcegraph），不能改文件；
//   - 子 Agent 始终拥有自己的会话：父会话存在时建子会话，否则建独立会话；
//     流式事件只写入该会话，不会混入父 Agent 的时间线；
//   - 子 Agent 的最终回答作为本次工具调用的结果返回给父 Agent。

// TaskAgentSystemPrompt 是子 Agent（task agent）的系统提示词。
//
// 迁移自 opencode internal/llm/prompt/task.go。与 opencode 的差异：环境信息与技能
// 元信息由宿主统一维护，子 Agent 只拿到这段聚焦「检索并如实回答」的提示词。
// Provider 的子 Agent 客户端工厂（providers.customAgent.subAgentClientFactory）也用它。
const TaskAgentSystemPrompt = `You are an agent for GoBrave. Given the user's prompt, you should use the tools available to you to answer the user's question.
Notes:
1. IMPORTANT: You should be concise, direct, and to the point. Answer the user's question directly, without elaboration, explanation, or details. Avoid introductions, conclusions, and explanations. You MUST avoid text before/after your response, such as "The answer is <answer>.", "Here is the content of the file..." or "Based on the information provided, the answer is..." or "Here is what I will do next...".
2. When relevant, share file names and code snippets relevant to the query.
3. Any file paths you return in your final response MUST be absolute. DO NOT use relative paths.
4. You can only read files (glob / grep / ls / view); you cannot modify the workspace.`

// agentToolDescription 描述子 Agent 工具的能力与使用方式（对齐 opencode AgentTool 描述）。
const agentToolDescription = `Launch one or more sub-agents that have access to the following tools: glob, grep, ls, view, sourcegraph. When you are searching for a keyword or file and are not confident that you will find the right match on the first try, use the agent tool to perform the search for you. For example:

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

// SubAgentSessionInfo 是创建子会话所需的信息。
type SubAgentSessionInfo struct {
	// ProjectID 是会话所属项目（与父请求保持一致，可为 0）。
	ProjectID int64
	// ParentSessionID 是父会话 ID（写入 agent_sessions.parent_session_id）；
	// 为 0 表示创建独立会话。
	ParentSessionID int64
	// Title 是子会话标题（优先使用子任务名，否则截取 prompt 首行）。
	Title string
	// UserID 是会话归属用户（从父请求的 RuntimeContext 读取）。
	UserID int64
	// Provider / Model 记录本次子 Agent 使用的 Provider 与模型。
	Provider string
	Model    string
}

// SubAgentSessionStore 是子 Agent 的会话 / 消息持久化端口。
//
// 由 application/service 用 agentinterfaces.SessionService + agentinterfaces.MessageService
// 实现（见 service.subAgentSessionStore）；工具只按语义调用，不直接依赖 session / message
// 的具体类型。
type SubAgentSessionStore interface {
	// CreateChildSession 创建 ParentSessionID = info.ParentSessionID 的子会话并返回会话 ID。
	CreateChildSession(ctx context.Context, info SubAgentSessionInfo) (int64, error)
	// CreateSession 创建一个独立会话（无父会话时使用）并返回会话 ID。
	CreateSession(ctx context.Context, info SubAgentSessionInfo) (int64, error)
	// AppendUserMessage 追加子任务的 user 消息；ownerID 为发起用户 ID。
	AppendUserMessage(ctx context.Context, sessionID, ownerID int64, content string) error
	// AppendEvent 把一条流式事件投影为子会话消息（投影规则由实现方决定，通常复用
	// service.ProjectTimelineEvent；不产生消息的事件直接忽略）。
	// ownerID 为子 Agent 使用的 Profile ID。
	AppendEvent(ctx context.Context, sessionID, ownerID int64, event agenttypes.StreamEvent) error
	// AppendFinalMessage 追加子 Agent 的最终回答（或错误信息）；ownerID 为子 Agent 使用的 Profile ID。
	AppendFinalMessage(ctx context.Context, sessionID, ownerID int64, content string) error
}

// TaskAgentTools 返回子 Agent 的只读工具集合（对齐 opencode TaskAgentTools）。
//
// 子 Agent 不注入文件历史 / LSP 客户端（这些依赖只服务于父 Agent 的写入与诊断链路），
// 因此 coder 工具以空依赖构造：view 仍可正常读文件，只是不附带 LSP 诊断。
func TaskAgentTools() []tool.Tool {
	return []tool.Tool{
		coder.NewGlob(),
		coder.NewGrep(),
		coder.NewLs(),
		coder.NewView(coder.Deps{}),
		coder.NewSourcegraph(),
	}
}

// AgentTool 返回「子 Agent」工具（agent）：启动一个只读子 Agent 执行 prompt，
// 并返回其最终回答。
//
// 与 create_script 一致的模式：
//   - SubAgentSessions 是进程级依赖（会话 / 消息落库端口），经 Deps 注入；
//   - NewClient / Provider / Model（请求级）由 Provider 经 WithSubAgentOptions
//     注入工具 ctx，每次执行时读取；
//   - 父 Runtime 与执行事实（用户 / 会话 / 项目 / 工作目录 / Profile）从工具 ctx 读取
//     （WithToolRuntime / TaskFactsFrom）。每次 Execute 都按当前 ctx 组装执行现场，
//     注册表里只保留这一个无状态实例。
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
	opts := SubAgentOptionsFrom(ctx)
	if opts.NewClient == nil {
		return "", fmt.Errorf("agent tool: llm client factory is required in tool context")
	}
	if agentruntime.ToolRuntimeFrom(ctx) == nil {
		return "", fmt.Errorf("agent tool: runtime is required in tool context")
	}
	if d.SubAgentSessions == nil {
		return "", fmt.Errorf("agent tool: session store is not configured")
	}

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

// runSubAgentTask 构建并运行一个子 Agent，返回其最终回答（同时写入子会话）。
func runSubAgentTask(ctx context.Context, d Deps, opts SubAgentOptions, task AgentTaskParams) agentRunResult {
	result := agentRunResult{name: task.Name}

	client, err := opts.NewClient(ctx)
	if err != nil {
		result.err = fmt.Errorf("error creating agent: %s", err)
		return result
	}

	sub := &native.Config{
		Client: client,
		Tools:  subAgentTools(d),
	}

	// 子 Agent 始终拥有自己的会话 + 记录型 Runtime。
	sessionID, ownerID, rt, err := subAgentSessionRuntime(ctx, d, opts, task)
	if err != nil {
		result.err = fmt.Errorf("error preparing agent session: %s", err)
		return result
	}

	answer, err := sub.Run(ctx, agenttypes.Request{
		Messages:     []agenttypes.Message{{Role: agenttypes.RoleUser, Content: task.Prompt}},
		SystemPrompt: TaskAgentSystemPrompt,
	}, rt)
	if err != nil {
		result.err = fmt.Errorf("error generating agent: %s", err)
		appendSubAgentFinal(ctx, d.SubAgentSessions, sessionID, ownerID, "error: "+result.err.Error())
		return result
	}
	if answer == nil || strings.TrimSpace(answer.Content) == "" {
		result.err = fmt.Errorf("no response from agent")
		appendSubAgentFinal(ctx, d.SubAgentSessions, sessionID, ownerID, "error: "+result.err.Error())
		return result
	}
	result.content = answer.Content
	appendSubAgentFinal(ctx, d.SubAgentSessions, sessionID, ownerID, answer.Content)
	return result
}

// subAgentSessionRuntime 为一次子 Agent 执行准备会话与 Runtime。
//
// 子 Agent 与父 Agent 一样始终拥有完整会话：
//   - 父请求有会话 ID：创建 ParentSessionID = 父会话的子会话；
//   - 否则（如 AI 摘要等无会话任务）：创建一个独立会话。
//
// 会话创建失败视为该子任务失败，不再降级为无会话执行。返回的 recordingRuntime 把
// reasoning / tool_call / tool_result 写入子会话（owner 为子 Agent 的 Profile ID），
// 权限 / 提问委托给父 Runtime。
//
// 返回的 ownerID 同时用于子 Agent 最终消息落库。
func subAgentSessionRuntime(ctx context.Context, d Deps, opts SubAgentOptions, task AgentTaskParams) (sessionID, ownerID int64, rt agentinterfaces.Runtime, err error) {
	store := d.SubAgentSessions

	// 子 Agent 沿用父执行的执行事实（用户 / 项目 / 工作目录 / Profile）。
	facts := tool.TaskFactsFrom(ctx)

	info := SubAgentSessionInfo{
		ProjectID:       facts.ProjectID,
		ParentSessionID: facts.SessionID,
		Title:           subAgentSessionTitle(task),
		UserID:          facts.UserID,
		Provider:        opts.Provider,
		Model:           opts.Model,
	}

	if info.ParentSessionID > 0 {
		sessionID, err = store.CreateChildSession(ctx, info)
	} else {
		sessionID, err = store.CreateSession(ctx, info)
	}
	if err != nil {
		return 0, 0, nil, fmt.Errorf("create session: %w", err)
	}
	if sessionID <= 0 {
		return 0, 0, nil, fmt.Errorf("create session: empty session id")
	}

	// 子会话的用户消息归属发起人；Agent 侧消息归属实际执行的 Profile。
	if err := store.AppendUserMessage(ctx, sessionID, facts.UserID, task.Prompt); err != nil {
		logging.Warn("sub-agent: append user message failed", "sessionID", sessionID, "err", err)
	}
	ownerID = facts.ProfileID
	return sessionID, ownerID, &recordingRuntime{store: store, sessionID: sessionID, ownerID: ownerID, parent: agentruntime.ToolRuntimeFrom(ctx)}, nil
}

// appendSubAgentFinal 把子 Agent 的最终回答（或错误）写入子会话；未落库时直接跳过。
func appendSubAgentFinal(ctx context.Context, store SubAgentSessionStore, sessionID, ownerID int64, content string) {
	if sessionID <= 0 || store == nil {
		return
	}
	if err := store.AppendFinalMessage(ctx, sessionID, ownerID, content); err != nil {
		logging.Warn("sub-agent: append final message failed", "sessionID", sessionID, "err", err)
	}
}

// recordingRuntime 把子 Agent 的流式事件交给 SubAgentSessionStore 投影落库。
//
// 投影规则由实现方复用 agentservice.ProjectTimelineEvent（reasoning / tool_call / tool_result
// 产生消息，增量与生命周期事件忽略）；最终回答由 appendSubAgentFinal 统一写入。
// 权限与提问委托给父 Runtime（与父 Agent 共用同一套策略 / 人工确认链路）；
// 父 Runtime 缺失时按拒绝 / 无法提问处理。
type recordingRuntime struct {
	store     SubAgentSessionStore
	sessionID int64
	// ownerID 是子 Agent 消息的归属者（子 Agent 使用的 Profile ID）。
	ownerID int64
	parent  agentinterfaces.Runtime
}

func (r *recordingRuntime) Emit(ctx context.Context, event agenttypes.StreamEvent) error {
	err := r.store.AppendEvent(ctx, r.sessionID, r.ownerID, event)
	if err != nil {
		logging.Warn("sub-agent: persist message failed", "sessionID", r.sessionID, "event", event.Type, "err", err)
	}
	return err
}

// Facts 实现 TaskAware：子 Agent 沿用父执行的执行事实（用户 / 项目 / 工作目录）。
func (r *recordingRuntime) Facts() agenttypes.TaskFacts {
	return agentruntime.FactsOf(r.parent)
}

func (r *recordingRuntime) RequestPermission(ctx context.Context, op agenttypes.Operation) (agenttypes.PermissionDecision, error) {
	if r.parent == nil {
		return agenttypes.DecisionDeny, agentruntime.ErrNoPermissionResolver
	}
	return r.parent.RequestPermission(ctx, op)
}

func (r *recordingRuntime) WaitPermission(ctx context.Context, permissionID int64) (agenttypes.PermissionDecision, error) {
	if r.parent == nil {
		return agenttypes.DecisionDeny, agentruntime.ErrNoPermissionResolver
	}
	return r.parent.WaitPermission(ctx, permissionID)
}

func (r *recordingRuntime) AskUser(ctx context.Context, input agenttypes.AskUserInput) (agenttypes.AskUserAnswer, error) {
	if r.parent == nil {
		return agenttypes.AskUserAnswer{}, agenttypes.ErrNoUserInputResolver
	}
	return r.parent.AskUser(ctx, input)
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

// subAgentTools 返回子 Agent 的工具注册表；Deps 未注入时使用只读默认集合。
func subAgentTools(d Deps) *tool.Registry {
	if d.SubAgentTools != nil {
		return d.SubAgentTools
	}
	return tool.NewRegistryWith(TaskAgentTools()...)
}
