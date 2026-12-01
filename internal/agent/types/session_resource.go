package types

// SessionResourceType 是「会话结果」的资源类型。
type SessionResourceType string

const (
	// SessionResourceTypeScript 对应 create_script / update_script 产出或修改的脚本。
	SessionResourceTypeScript SessionResourceType = "script"
	// SessionResourceTypeWorkflow 对应 create_workflow / update_workflow 产出或修改的工作流。
	SessionResourceTypeWorkflow SessionResourceType = "workflow"
	// SessionResourceTypeAnalysisNode 对应 create_analysis_node_* / update_analysis_node_* 产出或修改的分析节点。
	SessionResourceTypeAnalysisNode SessionResourceType = "analysis_node"
	// SessionResourceTypeAnalysis 对应 create_analysis_workflow / update_analysis_workflow /
	// run_analysis_workflow 创建或修改的分析运行（工作流的一次提交）。
	SessionResourceTypeAnalysis SessionResourceType = "analysis"
	// SessionResourceTypeProjectReport 对应 create_report / update_report 创建或修改的项目报告。
	SessionResourceTypeProjectReport SessionResourceType = "project_report"
	// SessionResourceTypePlan 对应 create_plan / update_plan 创建或修改的 agent 计划。
	//
	// 计划本身是项目级产物（AgentPlan.ProjectID），由创建它的 Agent 会话记录在
	// Session.Resources 中；多会话协作时每个会话各自记录一条引用。
	SessionResourceTypePlan SessionResourceType = "plan"
)

// Valid 报告资源类型是否是受支持的取值。
func (t SessionResourceType) Valid() bool {
	switch t {
	case SessionResourceTypeScript, SessionResourceTypeWorkflow,
		SessionResourceTypeAnalysisNode, SessionResourceTypeAnalysis,
		SessionResourceTypeProjectReport, SessionResourceTypePlan:
		return true
	default:
		return false
	}
}

// 会话结果直接记录在 Session.Resources（资源类型字符串列表），不再使用独立关联表。
