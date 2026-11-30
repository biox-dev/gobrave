package agentanalysis

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/biox-dev/gobrave/internal/agent/runtimecontext"
	agenttypes "github.com/biox-dev/gobrave/internal/agent/types"
	"github.com/biox-dev/gobrave/internal/dag/prepare"
	"github.com/biox-dev/gobrave/internal/types"
	"gorm.io/gorm"
)

// UpdateAgentAnalysis 更新命令型（Agent 创建、无绑定脚本）分析节点。
//
// 可更新字段：node_name / code / container_template_id；未给出的字段保持原值。
// 脚本正文不落库，而是写入节点脚本文件（main.sh / main.R / main.py），run.sh 由
// Prepare 按语言从脚本文件派生；脚本变更后重新生成 env.sh / params.json / run.sh，
// 并清空节点输出目录（旧脚本的结果已失效），保证下一次运行用新脚本且不复用残留产物。
func (u *analysisNodeUpdater) UpdateAgentAnalysis(ctx context.Context, in runtimecontext.AgentAnalysisUpdateInput) (runtimecontext.AgentAnalysisUpdateResult, error) {
	result := runtimecontext.AgentAnalysisUpdateResult{AnalysisNodeID: in.AnalysisNodeID}

	if in.ProjectID <= 0 {
		return result, fmt.Errorf("update_analysis_node_agent: project_id is required")
	}
	if in.AnalysisNodeID <= 0 {
		return result, fmt.Errorf("update_analysis_node_agent: analysis_node_id is required")
	}
	if u.analysisSvc == nil {
		return result, fmt.Errorf("update_analysis_node_agent: required services are not configured")
	}
	fileEdit := runtimecontext.ResourceFileEdit{File: in.File, Content: in.Content, OldString: in.OldString, NewString: in.NewString}
	if in.NodeName == nil && in.Code == nil && in.ContainerTemplateID == nil && fileEdit.IsZero() {
		return result, fmt.Errorf("update_analysis_node_agent: at least one of node_name / code / container_template_id / script edit must be provided")
	}
	if !fileEdit.IsZero() && fileEdit.File != runtimecontext.ResourceFileScript {
		return result, fmt.Errorf("update_analysis_node_agent: unsupported file %q (expected script_file)", fileEdit.File)
	}

	node, err := u.loadNodeForProject(ctx, in.ProjectID, in.AnalysisNodeID, "update_analysis_node_agent")
	if err != nil {
		return result, err
	}
	if node.NodeType() != types.AnalysisNodeCreationSourceAgent {
		return result, fmt.Errorf("update_analysis_node_agent: analysis node %d is a %s node; only agent (command) nodes can be updated with this tool, use update_analysis_node_script for script / scheduler nodes", node.ID, node.NodeTypeDescription())
	}
	// 脚本路径与 run.sh 路径都由节点自身字段推导（见 node.ScriptFile / node.CommandFile）。
	update := make(map[string]any, 3)
	changed := make([]string, 0, 3)
	reprepare := false
	// codeText 记录需要写入节点脚本的新正文（空串表示本次不改脚本）。
	var codeText string

	if in.NodeName != nil {
		name := strings.TrimSpace(*in.NodeName)
		if name == "" {
			return result, fmt.Errorf("update_analysis_node_agent: node_name must not be empty")
		}
		if name != node.NodeName {
			update["node_name"] = name
			node.NodeName = name
			changed = append(changed, "node_name")
		}
	}

	scriptPath := node.ScriptFile()
	if scriptPath == "" {
		return result, fmt.Errorf("update_analysis_node_agent: analysis node %d has no script file (unsupported language %q)", node.ID, node.Language)
	}
	code := ""
	if in.Code != nil {
		code = strings.TrimSpace(*in.Code)
		if code == "" && fileEdit.IsZero() {
			return result, fmt.Errorf("update_analysis_node_agent: code must not be empty")
		}
	}
	if !fileEdit.IsZero() {
		// 文件编辑以节点脚本当前正文为基准：Content 覆盖，或 old_string → new_string 唯一替换。
		current, readErr := prepare.ReadNodeScript(scriptPath)
		if readErr != nil {
			return result, fmt.Errorf("update_analysis_node_agent: failed to read script of node %d: %w", node.ID, readErr)
		}
		after, applyErr := fileEdit.Apply(current)
		if applyErr != nil {
			return result, fmt.Errorf("update_analysis_node_agent: %w", applyErr)
		}
		code = strings.TrimSpace(after)
	}
	if code != "" {
		current, readErr := prepare.ReadNodeScript(scriptPath)
		if readErr != nil {
			return result, fmt.Errorf("update_analysis_node_agent: failed to read script of node %d: %w", node.ID, readErr)
		}
		codeText = code
		if code != strings.TrimSpace(current) {
			changed = append(changed, "code")
			reprepare = true
		}
	}

	if in.ContainerTemplateID != nil {
		templateID := *in.ContainerTemplateID
		if templateID <= 0 {
			return result, fmt.Errorf("update_analysis_node_agent: container_template_id must be a positive integer")
		}
		if err := u.ensureContainerTemplateExists(ctx, templateID, "update_analysis_node_agent"); err != nil {
			return result, err
		}
		if templateID != node.ContainerTemplateID {
			update["container_template_id"] = templateID
			node.ContainerTemplateID = templateID
			changed = append(changed, "container_template_id")
		}
	}

	if len(update) > 0 {
		if err := u.analysisSvc.UpdateAnalysisNodeByID(ctx, node.ID, update); err != nil {
			return result, fmt.Errorf("update_analysis_node_agent: failed to update node %d: %w", node.ID, err)
		}
	}

	// 脚本变更时先写脚本文件：run.sh 由 Prepare 按语言从脚本文件派生。
	if codeText != "" {
		if err := prepare.WriteNodeScript(scriptPath, codeText); err != nil {
			return result, fmt.Errorf("update_analysis_node_agent: node %d updated but failed to write script: %w", node.ID, err)
		}
	}

	if reprepare {
		if u.preparer == nil {
			return result, fmt.Errorf("update_analysis_node_agent: node runtime preparer is not configured")
		}
		// 不携带 prepare.WithSkipCleanOutput：脚本变更后旧输出已失效，重建运行期文件时
		// 一并清空 output，避免后续把上一轮结果当成新脚本的结果。
		if err := u.preparer.Prepare(ctx, node); err != nil {
			return result, fmt.Errorf("update_analysis_node_agent: node %d updated but failed to regenerate runtime files: %w", node.ID, err)
		}
	}

	// 回传当前脚本正文（读失败时留空，不影响已经完成的更新）。
	currentCode := ""
	if content, readErr := prepare.ReadNodeScript(scriptPath); readErr == nil {
		currentCode = strings.TrimSpace(content)
	}
	// 记录「当前会话修改了该分析节点」：别的会话修改同一节点时会各记一条关联。
	if u.resources != nil {
		_ = u.resources.LinkFromContext(ctx, agenttypes.SessionResourceTypeAnalysisNode, node.ID)
	}
	return runtimecontext.AgentAnalysisUpdateResult{
		AnalysisNodeID:      node.ID,
		NodeName:            node.NodeName,
		Code:                currentCode,
		ContainerTemplateID: node.ContainerTemplateID,
		WorkspaceDir:        node.Dir(),
		ScriptPath:          node.ScriptFile(),
		CommandPath:         node.CommandFile(),
		ParamsPath:          node.ParamsFile(),
		Changed:             changed,
	}, nil
}

// loadNodeForProject 读取节点并校验归属项目（避免跨项目写入）。
func (u *analysisNodeUpdater) loadNodeForProject(ctx context.Context, projectID, nodeID int64, toolName string) (*types.AnalysisNode, error) {
	node, err := u.analysisSvc.GetAnalysisNodeByID(ctx, nodeID)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, fmt.Errorf("%s: analysis node %d not found", toolName, nodeID)
		}
		return nil, fmt.Errorf("%s: failed to get analysis node %d: %w", toolName, nodeID, err)
	}
	if node == nil || node.ID == 0 {
		return nil, fmt.Errorf("%s: analysis node %d not found", toolName, nodeID)
	}
	if node.ProjectID > 0 && node.ProjectID != projectID {
		return nil, fmt.Errorf("%s: analysis node %d belongs to project %d, not the active project %d", toolName, node.ID, node.ProjectID, projectID)
	}
	return node, nil
}

// ensureContainerTemplateExists 校验容器模板存在；未注入 containerRepo 时跳过校验。
func (u *analysisNodeUpdater) ensureContainerTemplateExists(ctx context.Context, templateID int64, toolName string) error {
	if u.containerRepo == nil {
		return nil
	}
	tpl, err := u.containerRepo.GetContainerTemplateByID(ctx, templateID)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return fmt.Errorf("%s: container template %d not found", toolName, templateID)
		}
		return fmt.Errorf("%s: failed to get container template %d: %w", toolName, templateID, err)
	}
	if tpl == nil || tpl.ID == 0 {
		return fmt.Errorf("%s: container template %d not found", toolName, templateID)
	}
	return nil
}
