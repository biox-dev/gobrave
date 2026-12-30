package types

import (
	"fmt"
	"strings"
)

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
	// SessionResourceTypeFile 对应会话工作目录（Session.WorkingDir）下的文件。
	SessionResourceTypeFile SessionResourceType = "file"
	// SessionResourceTypeAgent 对应本会话派生出的子 Agent 会话（agent 工具创建）。
	//
	// 与脚本 / 工作流不同，子 Agent 是会话内部的执行单元（agent_sessions 表里
	// parent_session_id 指向本会话的子会话）；把它记进 Resources 是为了让会话
	// 结果面板展示「子 Agent」分区，列表由 /agent/session/children 按需返回。
	SessionResourceTypeAgent SessionResourceType = "agent"
)

// Valid 报告资源类型是否是受支持的取值。
func (t SessionResourceType) Valid() bool {
	switch t {
	case SessionResourceTypeScript, SessionResourceTypeWorkflow,
		SessionResourceTypeAnalysisNode, SessionResourceTypeAnalysis,
		SessionResourceTypeProjectReport, SessionResourceTypePlan,
		SessionResourceTypeFile, SessionResourceTypeAgent:
		return true
	default:
		return false
	}
}

// NormalizeSessionResources 清洗并去重资源类型列表（保持首次出现顺序）。
//
// 空列表返回非 nil 的空切片，便于调用方区分「清空」与「不更新」；未知类型返回错误，
// 避免把拼接错误写进会话，导致前端结果面板出现无法渲染的分区。
func NormalizeSessionResources(in []SessionResourceType) ([]SessionResourceType, error) {
	out := make([]SessionResourceType, 0, len(in))
	seen := make(map[SessionResourceType]struct{}, len(in))
	for _, raw := range in {
		resourceType := SessionResourceType(strings.TrimSpace(string(raw)))
		if !resourceType.Valid() {
			return nil, fmt.Errorf("invalid session resource type %q", raw)
		}
		if _, ok := seen[resourceType]; ok {
			continue
		}
		seen[resourceType] = struct{}{}
		out = append(out, resourceType)
	}
	return out, nil
}

// 会话结果直接记录在 Session.Resources（资源类型字符串列表），不再使用独立关联表。
