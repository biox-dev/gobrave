package types

import (
	"errors"
	"slices"
	"time"

	"github.com/biox-dev/gobrave/internal/utils"
	"gorm.io/gorm"
)

// 内置 Profile 使用固定的负数 ID，避免与雪花算法生成的正整数主键冲突。
// Profile 的查询 / 引用一律使用 ID；Name 仅用于展示。
const (
	BuiltinDefaultProfileID int64 = -1 // 内置默认 Profile
	BuiltinSummaryProfileID int64 = -4 // 内置「摘要总结」Profile
	// BuiltinSubAgentProfileID 是子 Agent 工具（agent）内部使用的内置 Profile：
	// 只暴露只读检索工具（glob / grep / ls / view / sourcegraph），系统提示词为精简回答模板。
	// 不出现在 Profile 列表接口中，也不允许被删除。
	BuiltinSubAgentProfileID int64 = -5
)

// RemovedBuiltinProfileIDs 是已删除的历史内置 Profile ID。
//
// 「分析代码编写」(-2) 与「科研文章撰写」(-3) 已统一使用默认 Profile，
// 具体写作 / 编码细节由注入的内置技能提供。启动同步时会删除这些历史记录；
// 存量用户的 agent_config / ai_summaries 仍可能引用它们，Resolve 时回退到默认 Profile。
var RemovedBuiltinProfileIDs = []int64{-2, -3}

// IsRemovedBuiltinProfileID 报告 id 是否为已删除的历史内置 Profile。
func IsRemovedBuiltinProfileID(id int64) bool {
	return slices.Contains(RemovedBuiltinProfileIDs, id)
}

// BuiltinDefaultProfileName 是内置默认 Profile 的展示名。用于无需查询数据库即可获得
// 展示名的场景（如 DefaultUserAgentConfig）。
const BuiltinDefaultProfileName = "通用助手"

// 内置 Profile 的 SystemPrompt 不硬编码在代码里，而是从内置提示词目录
// （utils.BuiltinPromptDir，即 builtin/prompts）读取同名 .md 文件：
// 文件名 = 提示词名（不含 .md 后缀），内容为 pongo2 模板。
const (
	BuiltinPromptDefault  = "default"  // builtin/prompts/default.md
	BuiltinPromptSummary  = "summary"  // builtin/prompts/summary.md
	BuiltinPromptSubAgent = "subagent" // builtin/prompts/subagent.md
)

// Profile.ReasoningEffort 的可选值。
//
// none 关闭思考模式；low / medium / high / max 开启并指定强度。
// 空字符串表示不指定（沿用模型配置 agent.providers.<model>.reasoning_effort）。
const (
	ReasoningEffortNone   = "none"
	ReasoningEffortLow    = "low"
	ReasoningEffortMedium = "medium"
	ReasoningEffortHigh   = "high"
	ReasoningEffortMax    = "max"
)

// ReasoningEfforts 是 ReasoningEffort 的全部可选值（按强度升序）。
var ReasoningEfforts = []string{
	ReasoningEffortNone,
	ReasoningEffortLow,
	ReasoningEffortMedium,
	ReasoningEffortHigh,
	ReasoningEffortMax,
}

// Profile 相关错误。
var (
	// ErrProfileNotFound 表示 Profile 不存在。
	ErrProfileNotFound = errors.New("agent: profile not found")
	// ErrProfileNameRequired 表示 Profile 名称缺失。
	ErrProfileNameRequired = errors.New("agent: profile name is required")
)

// ContextConfig 控制 AgentService 在调用前注入哪些背景。
//
//   - InjectMemory：检索长期记忆并拼进 SystemPrompt。
type ContextConfig struct {
	InjectMemory bool `json:"inject_memory"`
}

// Profile 描述一类任务的 Agent 配置（系统提示词 + 技能 + 工具 + 上下文注入开关）。
//
// 与 Options / Request（每次调用的动态参数）不同，Profile 是「按任务类型选择」的静态
// 配置快照：HTTP 层或前端在发起调用时通过 Request.ProfileID 指定 Profile，AgentService
// 在调用前按 ID 解析并应用（合并系统提示词、过滤技能 / 工具、按开关注入背景）。
//
// Name 仅用于展示；Profile 的查询 / 引用一律使用 ID。
// Profile 不再按用户隔离：所有 Profile 全局可见。
type Profile struct {
	ID int64 `json:"id,string" gorm:"column:id;primaryKey;type:bigint;autoIncrement:false"`
	// Name 仅作为展示名使用，不参与任何查询。
	Name string `json:"name" gorm:"column:name;type:varchar(128)"`
	// Description 是 Profile 的展示说明，仅用于前端列表 / 详情展示，不参与逻辑判断。
	Description  string `json:"description" gorm:"column:description;type:text"`
	IsDefault    bool   `json:"is_default" gorm:"column:is_default"`
	IsBuiltin    bool   `json:"is_builtin" gorm:"column:is_builtin"`
	SystemPrompt string `json:"system_prompt" gorm:"column:system_prompt;type:text"`
	// Model 指定本 Profile 使用的模型名（对应 config.agent.providers 的 key）。
	// 为空时回退到请求级 req.Model（若仍未指定则由 Provider 兜底）。
	Model string `json:"model" gorm:"column:model;type:varchar(128)"`
	// Provider 指定本 Profile 使用的 Agent（Provider）名称（mock | claude_code | codex | copilot | custom）。
	// 为空时回退到请求级 req.Provider（若仍未指定则由 Client 的默认 Provider 兜底）。
	Provider string `json:"provider" gorm:"column:provider;type:varchar(64)"`
	// Skills 是本 Profile 启用的技能名列表；为空时回退到请求级 Skills（即默认全部技能）。
	Skills []string `json:"skills" gorm:"column:skills;serializer:json"`
	// Tools 是本 Profile 启用的工具名白名单（tool.Registry 中的工具名，如 read_file /
	// terminal_exec）；为空表示不限制，注入注册表中的全部工具。
	//
	// 它在运行时由 applyProfileOverrides 写入 Request.Tools，Provider 据此裁剪
	// 本次调用暴露给模型的工具集合（内置 ask_user / agent 工具始终可用）。
	Tools   []string      `json:"tools" gorm:"column:tools;serializer:json"`
	Context ContextConfig `json:"context" gorm:"column:context;serializer:json"`
	// ReasoningEffort 思考模式与推理强度：none 关闭思考，low / high / max 开启并指定强度。
	// 为空表示不指定（DeepSeek 默认开启思考、强度 high）；为空时也会回退到
	// 模型配置 agent.providers.<model>.reasoning_effort。
	ReasoningEffort string `json:"reasoning_effort" gorm:"column:reasoning_effort;type:varchar(32)"`

	CreatedAt time.Time `json:"created_at" gorm:"column:created_at"`
	UpdatedAt time.Time `json:"updated_at" gorm:"column:updated_at"`
}

// TableName 返回 Profile 表的表名。
func (Profile) TableName() string { return "agent_profiles" }

// BeforeCreate 在写入数据库前用雪花 ID 初始化主键（仅 ID 为 0 时）。
func (p *Profile) BeforeCreate(_ *gorm.DB) error {
	if p.ID == 0 {
		p.ID = utils.GenerateID()
	}
	return nil
}

// IsBuiltinProfileID 判断给定 ID 是否为内置 Profile。
// 内置 Profile 使用固定的负数 ID，用户自定义 Profile 使用雪花算法生成的正整数 ID。
func IsBuiltinProfileID(id int64) bool {
	return id < 0
}
