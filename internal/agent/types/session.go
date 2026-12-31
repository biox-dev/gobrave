package types

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/biox-dev/gobrave/internal/utils"
	"gorm.io/gorm"
)

// ErrSessionNotFound 表示会话不存在。
var ErrSessionNotFound = errors.New("session: not found")

// ErrSessionBusy 表示会话仍有正在执行的一轮任务，暂不允许删除。
var ErrSessionBusy = errors.New("session: turn is running")

// ErrInvalidParentSession 表示创建子会话时父会话 ID 无效。
var ErrInvalidParentSession = errors.New("session: parent session id is required")

// Session 是一次多轮对话的持久化对象。
//
// 它只包含会话自身的字段；历史消息保存在 agent_messages 表，由 message.Service
// 按 SessionID 查询，因此这里不再内嵌 Messages。
type Session struct {
	ID int64 `json:"id,string" gorm:"column:id;primaryKey;type:bigint;autoIncrement:false"`
	// ProjectID 是会话所属项目（创建时取用户当前激活项目），会话列表按项目隔离。
	ProjectID int64 `json:"project_id,string" gorm:"column:project_id;type:bigint;index"`
	// ParentSessionID 指向父会话（如子任务会话 / 标题生成会话），0 表示顶层会话。
	ParentSessionID int64  `json:"parent_session_id,string" gorm:"column:parent_session_id;type:bigint;index"`
	Title           string `json:"title" gorm:"column:title;type:varchar(255)"`
	UserID          int64  `json:"user_id,string" gorm:"column:user_id;type:bigint;index"`
	// Username 是会话所属用户的显示名。它不是 agent_sessions 表的列：会话列表接口
	// 会按 UserID 批量从 users 表回填，用于「项目内所有会话」视图展示发起人。
	Username string `json:"username,omitempty" gorm:"-"`
	Provider string `json:"provider" gorm:"column:provider;type:varchar(64)"`
	Model    string `json:"model" gorm:"column:model;type:varchar(128)"`
	// ContainerTemplateID 是会话默认使用的容器模板 ID：exec 与 create_analysis_node_job
	// 固定使用它。创建会话时取 container.bash_container_template_id
	// （未配置时回退 config.DefaultBashContainerTemplateID），之后可由 update_session 更新。
	ContainerTemplateID int64 `json:"container_template_id,string" gorm:"column:container_template_id;type:bigint"`
	// ContainerTemplateName 是 ContainerTemplateID 对应的容器模板展示名
	// （go_container_template_definition.display_name，即 ContainerTemplateDefinition.Name）。
	// 它不是数据库列：由会话详情（GetSession）按 ContainerTemplateID 实时回填，供前端
	// header 展示；模板已删除或查询失败时为空串（不阻塞详情返回）。
	ContainerTemplateName string `json:"container_template_name,omitempty" gorm:"-"`
	// CurrentTaskID 记录当前活跃轮次（running / waiting_permission）的任务 ID；
	// 轮次正常结束时置空。failed 但仍有检查点（可续跑）的任务会保留该指针，
	// 供前端刷新 / 切换会话时展示「Continue」并从 /agent/task/resume 恢复执行。
	CurrentTaskID int64 `json:"current_task_id,string" gorm:"column:current_task_id;type:bigint"`
	// ActiveTaskStatus 是 CurrentTaskID 指向任务的当前状态（running / waiting_permission /
	// failed / canceled 等），由会话列表接口批量回填（gorm:"-" 不落库）。
	//
	// 不能只看 CurrentTaskID 是否非 0 判断「是否在执行」：用户取消或失败但保留检查点时
	// 该指针会保留（用于 Continue），因此前端需要状态才能区分「运行中」与「可续跑」。
	ActiveTaskStatus TaskStatus `json:"active_task_status,omitempty" gorm:"-"`
	// Resources 是当前会话产出过的资源类型列表（script / workflow / analysis_node /
	// analysis / project_report / plan / agent）。
	//
	// 由 Agent 内置工具在创建对应资源成功后追加；agent 类型对应本会话派生的子 Agent
	// 会话（agent 工具），UI 手动创建的资源不写入。
	// 前端会话结果面板据此决定展示哪些分区（每种类型最多出现一次）。
	Resources []SessionResourceType `json:"resources,omitempty" gorm:"column:resources;type:json;serializer:json"`
	CreatedAt time.Time             `json:"created_at" gorm:"column:created_at"`
	UpdatedAt time.Time             `json:"updated_at" gorm:"column:updated_at"`

	// baseDir 是存储根目录（storage.base_dir）。它不是数据库列，由 repository
	// 在读取时注入；会话工作目录由它 + 本行的自身字段推导（见 WorkingDir），
	// 因此 base_dir 变更只需拷贝目录，无需回写数据库。
	baseDir string
}

// SetBaseDir 注入存储根目录（storage.base_dir）。只由 repository 读取 / 写入后调用。
func (s *Session) SetBaseDir(baseDir string) {
	if s == nil {
		return
	}
	s.baseDir = strings.TrimSpace(baseDir)
}

// BaseDir 返回注入的存储根目录。
func (s *Session) BaseDir() string {
	if s == nil {
		return ""
	}
	return s.baseDir
}

// TableName 返回会话表的表名。
func (Session) TableName() string { return "agent_sessions" }

// WorkingDir 返回会话的工作目录：<baseDir>/data/<projectID>/sessions/<sessionID>。
//
// baseDir 是注入的存储根目录（config.Storage.BaseDir），会话目录与项目默认工作目录
// （<baseDir>/data/<projectID>）同源，便于按项目统一管理。缺少 baseDir 或任一主键时
// 返回空串，避免产生悬空的相对路径。
func (s Session) WorkingDir() string {
	baseDir := strings.TrimSpace(s.baseDir)
	if baseDir == "" || s.ProjectID <= 0 || s.ID <= 0 {
		return ""
	}
	return utils.GetAgentSessionDir(utils.GetProjectDir(baseDir, s.ProjectID), s.ID)
}

// EnsureWorkingDir 返回会话工作目录，不存在时创建。
//
// 会话必须已有主键并归属项目；baseDir 为空时返回错误，避免在目录缺失的情况下
// 继续执行 Agent（工具会读写错误的位置）。
func (s Session) EnsureWorkingDir() (string, error) {
	if s.ID <= 0 {
		return "", fmt.Errorf("session id is required to resolve working directory")
	}
	if s.ProjectID <= 0 {
		return "", fmt.Errorf("session project id is required to resolve working directory")
	}
	baseDir := strings.TrimSpace(s.baseDir)
	if baseDir == "" {
		return "", fmt.Errorf("storage base dir is empty")
	}
	return utils.EnsureAgentSessionDir(utils.GetProjectDir(baseDir, s.ProjectID), s.ID)
}

// BeforeCreate 在写入数据库前用雪花 ID 初始化主键。
func (s *Session) BeforeCreate(_ *gorm.DB) error {
	if s.ID == 0 {
		s.ID = utils.GenerateID()
	}
	return nil
}

// TitleSessionTitle 是标题生成子会话的固定标题（与 opencode 保持一致）。
const TitleSessionTitle = "Generate a title"

// SessionUser 是「使用过某会话的用户」（会话详情返回的去重参与者）。
//
// 数据来源是 agent_messages 中 RoleUser 的消息（source of truth），因此无需额外
// 维护 session ↔ user 关系表：用户在会话里发过言就会被统计到，消息被删除后自然消失。
// Username 在读取时从 users 表回填，避免用户改名后展示陈旧名称。
type SessionUser struct {
	ID       int64  `json:"id,string"`
	Username string `json:"username,omitempty"`
}

// SessionCreateParams 是创建会话的入参。
type SessionCreateParams struct {
	// ID 可选：指定会话主键（如 CreateTaskSession 以 toolCallID 作为会话 ID）；
	// 为 0 时由 BeforeCreate 分配雪花 ID。
	ID int64
	// ProjectID 是会话所属项目；0 表示未归属项目。
	ProjectID       int64
	ParentSessionID int64
	Title           string
	UserID          int64
	Provider        string
	Model           string
}

// SessionChildParams 是创建子会话的入参（父会话必填，主键由雪花 ID 生成）。
type SessionChildParams struct {
	// ProjectID 是会话所属项目；通常与父会话保持一致。
	ProjectID int64
	// ParentSessionID 是父会话 ID，必须 > 0。
	ParentSessionID int64
	Title           string
	UserID          int64
	Provider        string
	Model           string
}

// SessionListParams 是会话分页查询的入参。
type SessionListParams struct {
	UserID int64 // 0 表示全部用户
	// ProjectID 限定只返回该项目的会话；0 表示不按项目过滤。
	ProjectID int64
	// ParentSessionID 非 0 时只返回该会话派生的子会话（子 Agent）；
	// 0 表示只返回顶层会话（子会话不进入会话列表）。
	ParentSessionID int64
	// Keyword 按会话标题 / 发起人用户名模糊搜索（空表示不过滤）。
	Keyword string
	Offset  int
	Limit   int
}

// SessionForkParams 是 fork 会话（复制历史到新会话）的入参。
type SessionForkParams struct {
	// SourceSessionID 是被 fork 的源会话。
	SourceSessionID int64
	// UserID 是发起者，用于归属校验：只允许 fork 自己的会话。
	UserID int64
	// Title 是新会话标题；为空时沿用原标题并追加 " (fork)"。
	Title string
	// UpToSeq 是复制的截止消息序号（含该条）：只复制 seq <= UpToSeq 的历史，
	// 用于「从某条消息处分叉」。为 nil 时不设上限（复制到会话末尾）；
	// 用指针是为了区分「未指定」和「指定为 0（只复制第一条）」。
	UpToSeq *int
	// CopyFiles 为真时把源会话每个文件的最新版本作为初始版本写入新会话。
	CopyFiles bool
	// CopyResources 为真时复制源会话的 resources 类型列表（只复制类型，
	// 不复制脚本 / 工作流 / 计划等资源本身），使分叉出来的会话保留会话结果面板。
	CopyResources bool
}
