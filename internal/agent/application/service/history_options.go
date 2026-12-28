package service

// HistoryOptions 控制「会话历史 → 发给模型的消息」的裁剪。
//
// 只影响 Prompt 拼装：agent_messages 原文、前端时间线与恢复执行都不受影响。
// 零值即默认行为（保留工具往返、不回放思考内容）。
type HistoryOptions struct {
	// SkipToolCalls 为 true 时历史中不回放工具往返（assistant(tool_calls) + tool 结果），
	// 只保留 assistant 正文。来源：config.agent.history.include_tool_calls=false。
	SkipToolCalls bool
	// IncludeReasoning 为 true 时历史中回放思考内容；思考只随带 tool_calls 的
	// assistant 消息回传。来源：config.agent.history.include_reasoning=true。
	IncludeReasoning bool
	// ToolResultMaxRunes 是历史中单条工具结果的截断长度（保留首尾、省略中间）；
	// <=0 表示不截断。来源：config.agent.history.tool_result_max_runes，
	// 未显式配置时由配置层默认取 2000。
	ToolResultMaxRunes int
}
