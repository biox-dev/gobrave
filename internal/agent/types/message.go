package types

import (
	"errors"
	"time"

	"github.com/biox-dev/gobrave/internal/utils"
	"gorm.io/gorm"
)

// ErrMessageNotFound 表示消息不存在。
var ErrMessageNotFound = errors.New("message: not found")

// 消息角色。
const (
	RoleSystem    = "system"
	RoleUser      = "user"
	RoleAssistant = "assistant"
	RoleTool      = "tool"
)

// 消息类型（会话层可回放的消息种类）。
const (
	KindUser       = "user"
	KindAssistant  = "assistant"
	KindReasoning  = "reasoning"
	KindToolCall   = "tool_call"
	KindToolResult = "tool_result"
	// KindError 是一条可回放的错误消息（任务执行失败时由 ChatService 写入），
	// 前端据此用错误样式稳定展示，而不是只依赖临时流式事件。
	KindError = "error"
)

// MessageKind 常量是 Kind* 的兼容别名（旧 agent 包对外的命名）。
const (
	MessageKindUser       = KindUser
	MessageKindAssistant  = KindAssistant
	MessageKindReasoning  = KindReasoning
	MessageKindToolCall   = KindToolCall
	MessageKindToolResult = KindToolResult
)

// MessageRef 是用户消息里一条引用 chip 的展示元数据（如 `@dataset:123` 对应的数据集名称）。
//
// 它只用于会话历史的 UI 展示：模型与工具仍然只解析 Content 里的 `@<kind>:<id>` 文本，
// Refs 不会进入 Prompt。
type MessageRef struct {
	Kind  string `json:"kind"`            // 引用类型：file / dataset / container / report / analysis_node / …
	ID    string `json:"id"`              // 资源 ID（与 Content 里 `@<kind>:<id>` 的 id 一致）
	Label string `json:"label,omitempty"` // chip 上显示的资源名称
}

// UserMessageData 是 KindUser 消息的附加数据（存入 agent_messages.data）。
type UserMessageData struct {
	Refs []MessageRef `json:"refs,omitempty"`
}

// Message 是一条会话消息，以独立表持久化。
//
// 它既用于落库（ID / SessionID / Seq / CreatedAt），也用于拼装 Agent 请求
// （Role / Content / Kind / TaskID / Data），因此 agent.Request.Messages 直接复用该类型。
type Message struct {
	ID        int64  `json:"id,string" gorm:"column:id;primaryKey;type:bigint;autoIncrement:false"`
	SessionID int64  `json:"session_id,string" gorm:"column:session_id;type:bigint;index;index:idx_agent_messages_session_participant,priority:1;index:idx_agent_messages_session_seq,priority:1"`
	Seq       int    `json:"seq" gorm:"column:seq;index;index:idx_agent_messages_session_seq,priority:2"`
	Role      string `json:"role" gorm:"column:role;type:varchar(32);index:idx_agent_messages_session_participant,priority:2"`
	Kind      string `json:"kind,omitempty" gorm:"column:kind;type:varchar(32);index"`
	TaskID    int64  `json:"task_id,string,omitempty" gorm:"column:task_id;type:bigint;index"`
	// UserID 是消息的归属者（一个会话可被多个用户共同使用）：
	//   - 用户消息（KindUser）写发起人的用户 ID；
	//   - Agent 侧消息（assistant / reasoning / tool_* / error）写实际执行的 Profile ID。
	// 仅作归属标识，不参与 Prompt 拼接。
	UserID int64 `json:"user_id,string,omitempty" gorm:"column:user_id;type:bigint;index;index:idx_agent_messages_session_participant,priority:3"`
	// Username 是用户消息所属用户的显示名。它不是 agent_messages 表的列：会话详情
	// 接口会按 UserID 批量（IN 查询）从 users 表回填，用于前端在用户头像下展示。
	Username string `json:"username,omitempty" gorm:"-"`
	// ProfileName 是 Agent 侧消息执行者的 Profile 展示名。它不是 agent_messages 表的列：
	// 会话详情接口会按 UserID 批量（IN 查询）从 agent_profiles 表回填。
	ProfileName string `json:"profile_name,omitempty" gorm:"-"`
	// TurnID 是产生该消息的模型响应轮次（仅 Agent 侧消息有值）。
	//
	// 同一轮次的 assistant 文本 / tool_call / tool_result 共享 TurnID：任务中断后
	// Agent 循环据此把它们归为一组，算出「这一轮还有哪些工具没执行」并精确续跑。
	// 它是恢复执行的唯一轮次依据，不再单独存检查点。
	TurnID string `json:"turn_id,omitempty" gorm:"column:turn_id;type:varchar(64);index"`
	// ToolCallID 关联一次工具调用与它的结果（仅 KindToolCall / KindToolResult 有值）。
	ToolCallID string `json:"tool_call_id,omitempty" gorm:"column:tool_call_id;type:varchar(128);index"`
	// Content 可能包含完整工具输出 / 长回复，64KB 的 text 会触发 1406，这里用 longtext。
	Content string `json:"content,omitempty" gorm:"column:content;type:longtext"`
	Data    any    `json:"data,omitempty" gorm:"serializer:json"`
	// 以下三个字段只在「拼装模型 prompt」时使用，不是 agent_messages 的列：
	// 工具调用 / 结果的结构化内容存放在 Data 列，prompt 组装时按轮还原到这里，
	// 避免把工具调用压成 assistant 正文的 JSON 摘要发给模型。
	//
	// 它们随 Request 一起持久化（任务恢复后仍能重建结构化历史），但不出现在接口文档里。
	Reasoning   string            `json:"reasoning,omitempty" gorm:"-" swaggerignore:"true"`
	ToolCalls   []ToolCall        `json:"tool_calls,omitempty" gorm:"-" swaggerignore:"true"`
	ToolResults []ToolResultBlock `json:"tool_results,omitempty" gorm:"-" swaggerignore:"true"`
	CreatedAt   time.Time         `json:"created_at" gorm:"column:created_at"`
}

// TableName 返回消息表的表名。
func (Message) TableName() string { return "agent_messages" }

// BeforeCreate 在写入数据库前用雪花 ID 初始化主键。
func (m *Message) BeforeCreate(_ *gorm.DB) error {
	if m.ID == 0 {
		m.ID = utils.GenerateID()
	}
	return nil
}

// MessageCreateParams 是写入一条消息的入参。
//
// UserID 是消息归属者：用户消息为用户 ID，Agent 侧消息为 Profile ID（见 Message.UserID）。
type MessageCreateParams struct {
	SessionID int64
	Role      string
	Kind      string
	TaskID    int64
	UserID    int64
	TurnID    string
	// ToolCallID 关联一次工具调用与它的结果（KindToolCall / KindToolResult）。
	ToolCallID string
	Content    string
	Data       any
}
