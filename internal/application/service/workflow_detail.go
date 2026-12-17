package service

import (
	"context"
	"strings"

	"github.com/biox-dev/gobrave/internal/types"
	"github.com/biox-dev/gobrave/internal/utils"
	"gorm.io/gorm"
)

// storageBaseDir 返回去空白后的 storage.base_dir；未配置时回退 "."（与 repository 口径一致）。
func (s *workflowService) storageBaseDir() string {
	if s != nil && s.cfg != nil && s.cfg.Storage != nil {
		if base := strings.TrimSpace(s.cfg.Storage.BaseDir); base != "" {
			return base
		}
	}
	return "."
}

// GetWorkflowDetail 装配工作流详情：落库记录 + 目录文件（dag_definition / README）+
// store 路径与远程源地址 + git 同步状态。
//
// HTTP GetWorkflowById 与 Agent get_workflow 共用本方法，保证两处返回的
// store_path / remote_url 与磁盘状态一致。
func (s *workflowService) GetWorkflowDetail(ctx context.Context, id int64) (*types.WorkflowDetail, error) {
	workflow, err := s.workflowRepo.GetWorkflowByID(ctx, id)
	if err != nil {
		return nil, err
	}
	if workflow == nil || workflow.ID == 0 {
		return nil, gorm.ErrRecordNotFound
	}

	baseDir := s.storageBaseDir()
	detail := &types.WorkflowDetail{
		Workflow:     workflow,
		StorePath:    utils.GetWorkflowOrScriptStoreDir(baseDir, workflow.WorkflowID),
		WorkflowPath: workflow.Dir(baseDir),
	}
	if raw, readErr := utils.ReadWorkflowDagDefinitionFile(baseDir, workflow.ProjectID, workflow.WorkflowID); readErr == nil {
		detail.DagDefinition = string(raw)
	}
	if readme, readErr := utils.ReadWorkflowReadme(baseDir, workflow.ProjectID, workflow.WorkflowID); readErr == nil {
		detail.ReadmeContent = string(readme)
	}
	detail.GitState = utils.ReadGitSyncState(detail.WorkflowPath, detail.StorePath)
	detail.StoreRemoteURL = detail.GitState.RemoteURL
	return detail, nil
}

// GetScriptDetail 装配脚本详情：落库记录 + io_schema / README + store 路径与远程源地址 +
// git 同步状态。
//
// HTTP GetScriptById 与 Agent get_script 共用本方法。
func (s *workflowService) GetScriptDetail(ctx context.Context, id int64) (*types.ScriptDetail, error) {
	script, err := s.workflowRepo.GetScriptByID(ctx, id)
	if err != nil {
		return nil, err
	}
	if script == nil || script.ID == 0 {
		return nil, gorm.ErrRecordNotFound
	}

	baseDir := s.storageBaseDir()
	detail := &types.ScriptDetail{
		Script:     script,
		StorePath:  utils.GetWorkflowOrScriptStoreDir(baseDir, script.ScriptID),
		ScriptPath: script.Dir(baseDir),
	}
	if raw, readErr := utils.ReadScriptIOSchemaFile(baseDir, script.ProjectID, script.ScriptID); readErr == nil {
		detail.IOSchema = string(raw)
	}
	if readme, readErr := utils.ReadScriptReadme(baseDir, script.ProjectID, script.ScriptID); readErr == nil {
		detail.ReadmeContent = string(readme)
	}
	detail.GitState = utils.ReadGitSyncState(detail.ScriptPath, detail.StorePath)
	detail.StoreRemoteURL = detail.GitState.RemoteURL
	return detail, nil
}
