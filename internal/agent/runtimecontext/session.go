package runtimecontext

import "context"

// 本文件定义「更新当前会话」端口，供 builtin 的 update_session 使用。
//
// 更新目标固定为当前执行会话（由 tool.SessionIDFrom 提供），不接受模型填写任意
// session_id：会话属于某个用户 / 项目，放开 ID 会带来越权改名 / 改资源的风险。
// 实现侧仍会按 userID 做一次归属校验，作为纵深防御。
//
// 入参按字段区分「是否更新」：Title / Resources / ContainerTemplateID 为 nil 表示该字段保持不变，
// 因此可以只改标题、只改资源、只改容器模板，或任意组合，不会用零值覆盖其它字段。
//
// Resources 用 []string 而不是 agenttypes.SessionResourceType：agenttypes 依赖本包
// （history 等），在这里引用它会形成 import cycle；具体取值由工具层与实现层校验。

// SessionUpdater 抽象「更新当前会话标题 / 资源类型 / 默认容器模板」的能力。
//
// 与其它写能力一样，它是进程级静态依赖，由 container 装配后经 builtin.Deps 注入；
// 会话 / 用户取自执行事实（tool.SessionIDFrom / tool.UserIDFrom）。
type SessionUpdater interface {
	// UpdateSession 按入参更新当前会话，返回更新后的字段。
	//
	// userID > 0 且与会话归属不一致时返回错误；会话不存在时返回错误。
	// Title / Resources / ContainerTemplateID 为 nil 的字段不会被写入；实现负责在成功后
	// 把对应事件推给该用户的在线前端，使会话列表 / 会话结果面板无需刷新即可更新。
	UpdateSession(ctx context.Context, sessionID, userID int64, params SessionUpdateParams) (SessionUpdateResult, error)
}

// SessionUpdateParams 是一次会话更新的入参（nil 字段表示不更新）。
type SessionUpdateParams struct {
	// Title 非 nil 时更新会话标题。
	Title *string
	// Resources 非 nil 时整体替换会话的资源类型列表（空切片表示清空）。
	Resources *[]string
	// ContainerTemplateID 非 nil 时更新会话默认容器模板（exec 使用该模板启动 / 复用终端容器）。
	ContainerTemplateID *int64
}

// SessionUpdateResult 是一次会话更新的结果。
type SessionUpdateResult struct {
	SessionID int64
	// TitleUpdated 为真时 Title 是更新后的标题。
	TitleUpdated bool
	Title        string
	// ResourcesUpdated 为真时 Resources 是更新后的完整资源类型列表。
	ResourcesUpdated bool
	Resources        []string
	// ContainerTemplateUpdated 为真时 ContainerTemplateID 是更新后的默认容器模板 ID。
	ContainerTemplateUpdated bool
	ContainerTemplateID      int64
}

// SessionReader 抽象「查看当前会话概要」的能力（标题 / 资源类型 / 默认容器模板）。
//
// 与 SessionUpdater 一样是进程级静态依赖，由 container 装配后经 builtin.Deps 注入；
// 会话 / 用户取自执行事实（tool.SessionIDFrom / tool.UserIDFrom）。它是 update_session
// 的只读对应端口：模型用它确认当前会话状态，再决定是否需要 update_session。
type SessionReader interface {
	// GetSession 返回会话概要快照（见 SessionSnapshot）。
	//
	// userID > 0 且与会话归属不一致时返回错误；会话不存在时返回错误。
	// ContainerTemplateName 由实现按 ContainerTemplateID 实时回填；模板已删除或
	// 查询失败时为空串（不阻塞返回）。
	GetSession(ctx context.Context, sessionID, userID int64) (SessionSnapshot, error)
}

// SessionSnapshot 是会话概要的只读快照（get_session 工具返回给模型的字段）。
//
// 字段口径与 SessionUpdateResult 对齐，便于模型在 get → update 之间对照。
type SessionSnapshot struct {
	SessionID int64
	Title     string
	// Resources 是会话结果资源类型列表（与 update_session 的 resources 同一口径）。
	Resources []string
	// ContainerTemplateID 是会话默认容器模板 ID（exec / create_analysis_node_job 固定使用）。
	ContainerTemplateID int64
	// ContainerTemplateName 是该模板的展示名；模板已删除或查询失败时为空串。
	ContainerTemplateName string
}
