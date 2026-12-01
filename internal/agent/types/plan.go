package types

import (
	"errors"
	"time"

	"github.com/biox-dev/gobrave/internal/utils"
	"gorm.io/gorm"
)

// ErrPlanNotFound 表示计划不存在。
var ErrPlanNotFound = errors.New("plan: not found")

// ErrPlanItemNotFound 表示节点不存在（或不属于该计划）。
var ErrPlanItemNotFound = errors.New("plan: item not found")

// AgentPlan 是 agent 的计划：一组按树组织的步骤。
//
// 计划本身不生成报告，也不保存任何资源详情：它只描述「要做哪些步骤」，
// 因此 agent 可以跨会话查询它。
// 报告撰写只是计划的一种消费方式：报告不保存计划 ID，撰写时由 agent 按用户消息
// 指定的计划（可多份）自行查询并取素材。
//
// 计划是**项目级**产物，归属由 ProjectID 决定；SessionID 只记录「创建它的 Agent 会话」，
// 手动创建时为 0。「哪些会话参与过这份计划」记录在各会话的 Session.Resources 里。
//
// 节点（PlanItem）是独立的一行（agent_plan_items）：节点 ID 因此可以作为
// 「执行结果 → 计划节点」关联的外键目标。
//
// AgentPlan 只存计划头（标题 / 目标），节点树由 PlanStore 从 agent_plan_items
// 读出后填入 Items——这个字段是**只读投影**，不落 agent_plans 表。
type AgentPlan struct {
	ID        int64 `json:"id,string" gorm:"column:id;primaryKey;type:bigint;autoIncrement:false"`
	ProjectID int64 `json:"project_id,string" gorm:"column:project_id;type:bigint;not null;index"`
	// SessionID 是创建该计划的 Agent 会话；手动创建时为 0。
	SessionID int64  `json:"session_id,string" gorm:"column:session_id;type:bigint;index"`
	Title     string `json:"title" gorm:"column:title;type:varchar(255)"`
	Goal      string `json:"goal" gorm:"column:goal;type:text"`
	// Items 是节点树投影（数据源为 agent_plan_items），不落本表。
	Items     []PlanItem `json:"items" gorm:"-"`
	CreatedAt time.Time  `json:"created_at" gorm:"column:created_at"`
	UpdatedAt time.Time  `json:"updated_at" gorm:"column:updated_at"`
}

// TableName 返回计划表的表名。
func (AgentPlan) TableName() string { return "agent_plans" }

// BeforeCreate 在写入数据库前用雪花 ID 初始化主键。
func (p *AgentPlan) BeforeCreate(_ *gorm.DB) error {
	if p.ID == 0 {
		p.ID = utils.GenerateID()
	}
	return nil
}
