package builtin

import "context"

// SubAgentOptions 是注册表级 agent 工具（AgentTool）执行期所需的请求级依赖。
//
// agent 工具在注册表里是进程内单例（子会话轮次执行端口等进程级服务经 Deps 注入），
// 但「用哪个模型 / 厂商 / 推理强度」是每次请求才确定的：Provider 在执行工具前用
// WithSubAgentOptions 把它注入工具 ctx，工具执行时再取出来传给子 Agent 的会话轮次
// （见 agent.go 与 service.SubAgentTurnRunner）。
type SubAgentOptions struct {
	// Provider / Model 沿用父请求生效的 Provider 与模型（子 Agent Profile 留空时回退到它们）。
	Provider string
	Model    string
	// ReasoningEffort 沿用父请求生效的推理强度（空表示不指定）。
	ReasoningEffort string
}

// subAgentOptionsKey 是 SubAgentOptionsFrom 的 ctx key。
type subAgentOptionsKey struct{}

// WithSubAgentOptions 把子 Agent 的请求级依赖注入工具执行 ctx。
func WithSubAgentOptions(ctx context.Context, opts SubAgentOptions) context.Context {
	return context.WithValue(ctx, subAgentOptionsKey{}, opts)
}

// SubAgentOptionsFrom 返回 WithSubAgentOptions 注入的选项；未注入时返回零值。
func SubAgentOptionsFrom(ctx context.Context) SubAgentOptions {
	opts, _ := ctx.Value(subAgentOptionsKey{}).(SubAgentOptions)
	return opts
}
