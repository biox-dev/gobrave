package agentworkflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/biox-dev/gobrave/internal/agent/runtimecontext"
	agenttool "github.com/biox-dev/gobrave/internal/agent/tool"
	"github.com/biox-dev/gobrave/internal/config"
	"github.com/biox-dev/gobrave/internal/exportcodec"
	"github.com/biox-dev/gobrave/internal/types"
	"github.com/biox-dev/gobrave/internal/types/interfaces"
	"github.com/biox-dev/gobrave/internal/utils"
	"github.com/google/uuid"
	"gorm.io/datatypes"
	"gorm.io/gorm"
)

// workflowManager 实现 runtimecontext.WorkflowWriter：把「创建 / 更新工作流」能力
// 暴露给内置工具 create_workflow / update_workflow。
//
// 与 ScriptWriter 同构：PlanCreate / PlanEdit / PlanUpdate 只读现状并计算「写入计划」
// （Files 里是真实绝对路径与 before / after，不写库、不落盘），Apply 按计划写库并落盘。
// 计划阶段就把 dag_definition 按落盘口径（清洗 + 沿用磁盘 inputs + 格式化）算好，
// 因此授权前展示的 diff 与真正落盘的内容一致。
//
// 工作流目录（<base_dir>/data/<project>/pipeline/workflow/<relation_id>/）内的
// dag_definition.json / README.md 是唯一数据源，库中只保存元数据；因此创建与更新
// 都必须同时落库 + 落盘，二者不可拆开。创建时目录名（relation_id UUID）在计划阶段
// 就分配：预览里因此是真实路径，Apply 沿用同一个 WorkflowKey。
//
// 与创建脚本一致：写完目录后不做 git 提交（发布 / 提交版本仍由用户触发），
// 但会像 SaveWorkflow 一样重新生成 workflow.json，保证导出文件与数据库一致。
type workflowManager struct {
	workflowSvc interfaces.WorkflowService
	projectRepo interfaces.ProjectRepository
	codecs      *exportcodec.Registry
	cfg         *config.Config
}

// NewManager 构建「工作流写能力」执行器并注入内置工具体系。
//
// 返回值同时服务于 create_workflow（PlanCreate + Apply）与 update_workflow
// （PlanEdit / PlanUpdate + Apply）：两者共享同一份工作流业务服务依赖。
func NewManager(
	workflowSvc interfaces.WorkflowService,
	projectRepo interfaces.ProjectRepository,
	codecs *exportcodec.Registry,
	cfg *config.Config,
) runtimecontext.WorkflowWriter {
	return &workflowManager{
		workflowSvc: workflowSvc,
		projectRepo: projectRepo,
		codecs:      codecs,
		cfg:         cfg,
	}
}

// PlanCreate 计算「新建工作流」的写入计划：校验入参、分配目录名、算好各文件最终正文。
func (m *workflowManager) PlanCreate(ctx context.Context, in runtimecontext.WorkflowCreateInput) (runtimecontext.WorkflowWritePlan, error) {
	if in.ProjectID <= 0 {
		return runtimecontext.WorkflowWritePlan{}, fmt.Errorf("create_workflow: project_id is required")
	}
	if m.workflowSvc == nil || m.projectRepo == nil {
		return runtimecontext.WorkflowWritePlan{}, fmt.Errorf("create_workflow: required services are not configured")
	}
	name := strings.TrimSpace(in.Name)
	if name == "" {
		return runtimecontext.WorkflowWritePlan{}, fmt.Errorf("create_workflow: name is required")
	}
	baseDir := m.storageBaseDir()
	if baseDir == "" {
		return runtimecontext.WorkflowWritePlan{}, fmt.Errorf("create_workflow: storage.base_dir is empty")
	}
	project, err := m.projectRepo.GetProjectByID(ctx, in.ProjectID)
	if err != nil {
		return runtimecontext.WorkflowWritePlan{}, fmt.Errorf("create_workflow: failed to get project %d: %w", in.ProjectID, err)
	}
	if project == nil || project.ID == 0 {
		return runtimecontext.WorkflowWritePlan{}, fmt.Errorf("create_workflow: project %d not found", in.ProjectID)
	}
	category := strings.TrimSpace(in.Category)
	if category == "" {
		category = "default"
	}

	// 工作流目录名（relation_id）在计划阶段就分配：预览里的路径因此是真实路径，Apply 沿用同一个值。
	workflowKey := uuid.NewString()
	dagPath := utils.WorkflowDagDefinitionPath(baseDir, project.ID, workflowKey)
	readmePath := utils.WorkflowReadmePath(baseDir, project.ID, workflowKey)

	files := make([]runtimecontext.FileWritePlan, 0, 2)
	if dagDefinition := strings.TrimSpace(in.DagDefinition); dagDefinition != "" {
		if err := validateJSONObject("dag_definition", dagDefinition); err != nil {
			return runtimecontext.WorkflowWritePlan{}, fmt.Errorf("create_workflow: %w", err)
		}
		after, err := utils.RenderDagDefinition(dagPath, dagDefinition)
		if err != nil {
			return runtimecontext.WorkflowWritePlan{}, fmt.Errorf("create_workflow: %w", err)
		}
		files = append(files, runtimecontext.FileWritePlan{
			File:     runtimecontext.ResourceFileDagDefinition,
			FilePath: dagPath,
			After:    string(after),
		})
	}
	// README 只在给出正文时落盘（与既有口径一致）。
	if readme := strings.TrimSpace(in.Readme); readme != "" {
		files = append(files, runtimecontext.FileWritePlan{
			File:     runtimecontext.ResourceFileReadme,
			FilePath: readmePath,
			After:    readme,
		})
	}

	return runtimecontext.WorkflowWritePlan{
		ProjectID:   project.ID,
		WorkflowKey: workflowKey,
		Name:        name,
		Description: strings.TrimSpace(in.Description),
		Category:    category,
		Create:      true,
		Files:       files,
	}, nil
}

// Apply 按计划写库并落盘，返回保存后的工作流信息。
func (m *workflowManager) Apply(ctx context.Context, plan runtimecontext.WorkflowWritePlan) (runtimecontext.WorkflowWriteResult, error) {
	if m.workflowSvc == nil || m.projectRepo == nil {
		return runtimecontext.WorkflowWriteResult{}, fmt.Errorf("workflow write: required services are not configured")
	}
	if plan.Create {
		return m.applyCreate(ctx, plan)
	}
	return m.applyUpdate(ctx, plan)
}

// applyCreate 按计划落库元数据并初始化工作流目录。
func (m *workflowManager) applyCreate(ctx context.Context, plan runtimecontext.WorkflowWritePlan) (runtimecontext.WorkflowWriteResult, error) {
	if plan.ProjectID <= 0 {
		return runtimecontext.WorkflowWriteResult{}, fmt.Errorf("create_workflow: project_id is required")
	}
	if plan.Name == "" {
		return runtimecontext.WorkflowWriteResult{}, fmt.Errorf("create_workflow: name is required")
	}
	if plan.WorkflowKey == "" {
		return runtimecontext.WorkflowWriteResult{}, fmt.Errorf("create_workflow: workflow_key is required")
	}
	baseDir := m.storageBaseDir()
	if baseDir == "" {
		return runtimecontext.WorkflowWriteResult{}, fmt.Errorf("create_workflow: storage.base_dir is empty")
	}
	category := plan.Category
	if category == "" {
		category = "default"
	}

	workflow := &types.Workflow{
		ProjectID:          plan.ProjectID,
		SessionID:          agenttool.SessionIDFrom(ctx),
		Name:               plan.Name,
		Description:        plan.Description,
		Category:           category,
		Tags:               datatypes.JSON([]byte("[]")),
		WorkflowID:         plan.WorkflowKey,
		InputComponentIDs:  datatypes.JSON([]byte("[]")),
		OutputComponentIDs: datatypes.JSON([]byte("[]")),
	}
	if err := m.workflowSvc.CreateWorkflow(ctx, workflow); err != nil {
		return runtimecontext.WorkflowWriteResult{}, fmt.Errorf("create_workflow: failed to create workflow: %w", err)
	}
	if err := os.MkdirAll(workflow.Dir(), 0o755); err != nil {
		return runtimecontext.WorkflowWriteResult{}, fmt.Errorf("create_workflow: failed to prepare workflow dir: %w", err)
	}
	if err := writeWorkflowFiles("create_workflow", plan.Files); err != nil {
		return runtimecontext.WorkflowWriteResult{}, err
	}

	return runtimecontext.WorkflowWriteResult{
		WorkflowBrief: m.brief(baseDir, workflow),
		Changed:       plan.Changed,
		Warnings:      m.regenerateWarnings(ctx, workflow, baseDir),
		Created:       true,
	}, nil
}

// PlanEdit 计算「文本替换」模式的更新计划：old_string 必须在目标文件中唯一出现。
func (m *workflowManager) PlanEdit(ctx context.Context, in runtimecontext.WorkflowUpdateInput) (runtimecontext.WorkflowWritePlan, error) {
	if strings.TrimSpace(in.OldString) == "" {
		return runtimecontext.WorkflowWritePlan{}, fmt.Errorf("update_workflow: old_string is required in edit mode")
	}
	if in.Content != nil {
		return runtimecontext.WorkflowWritePlan{}, fmt.Errorf("update_workflow: content cannot be combined with old_string; choose one style")
	}
	if in.DagDefinition != nil {
		return runtimecontext.WorkflowWritePlan{}, fmt.Errorf("update_workflow: dag_definition cannot be combined with old_string; use update mode")
	}
	return m.planUpdate(ctx, in)
}

// PlanUpdate 计算「字段覆盖」模式的更新计划：元数据 + dag_definition / file+content 整体覆盖。
func (m *workflowManager) PlanUpdate(ctx context.Context, in runtimecontext.WorkflowUpdateInput) (runtimecontext.WorkflowWritePlan, error) {
	if strings.TrimSpace(in.OldString) != "" || strings.TrimSpace(in.NewString) != "" {
		return runtimecontext.WorkflowWritePlan{}, fmt.Errorf("update_workflow: old_string / new_string are only supported in edit mode")
	}
	return m.planUpdate(ctx, in)
}

// planUpdate 是 PlanEdit / PlanUpdate 共用的计划计算：校验入参 → 定位工作流 → 算元数据与文件计划。
func (m *workflowManager) planUpdate(ctx context.Context, in runtimecontext.WorkflowUpdateInput) (runtimecontext.WorkflowWritePlan, error) {
	if in.ProjectID <= 0 {
		return runtimecontext.WorkflowWritePlan{}, fmt.Errorf("update_workflow: project_id is required")
	}
	if m.workflowSvc == nil {
		return runtimecontext.WorkflowWritePlan{}, fmt.Errorf("update_workflow: required services are not configured")
	}
	if in.Name == nil && in.Description == nil && in.Category == nil && in.DagDefinition == nil && in.File == "" && in.Content == nil {
		return runtimecontext.WorkflowWritePlan{}, fmt.Errorf("update_workflow: at least one of name / description / category / dag_definition / file edit is required")
	}
	if in.File != "" && in.DagDefinition != nil {
		return runtimecontext.WorkflowWritePlan{}, fmt.Errorf("update_workflow: file edit cannot be combined with dag_definition; choose one style")
	}
	if in.Name != nil && strings.TrimSpace(*in.Name) == "" {
		return runtimecontext.WorkflowWritePlan{}, fmt.Errorf("update_workflow: name must not be empty")
	}
	edit := runtimecontext.ResourceFileEdit{File: in.File, Content: in.Content, OldString: in.OldString, NewString: in.NewString}
	if !edit.IsZero() {
		switch edit.File {
		case runtimecontext.ResourceFileDagDefinition, runtimecontext.ResourceFileReadme:
		default:
			return runtimecontext.WorkflowWritePlan{}, fmt.Errorf("update_workflow: unsupported file %q (expected dag_definition / readme)", edit.File)
		}
	}

	baseDir := m.storageBaseDir()
	if baseDir == "" {
		return runtimecontext.WorkflowWritePlan{}, fmt.Errorf("update_workflow: storage.base_dir is empty")
	}

	workflow, err := m.locateWorkflow(ctx, in.ProjectID, in.WorkflowID)
	if err != nil {
		return runtimecontext.WorkflowWritePlan{}, err
	}

	// 1) 计算写入后的元数据字段。
	changed := make([]string, 0, 5)
	name := workflow.Name
	if in.Name != nil {
		name = strings.TrimSpace(*in.Name)
		if name != workflow.Name {
			changed = append(changed, "name")
		}
	}
	description := workflow.Description
	if in.Description != nil {
		description = strings.TrimSpace(*in.Description)
		if description != workflow.Description {
			changed = append(changed, "description")
		}
	}
	category := workflow.Category
	if in.Category != nil {
		category = strings.TrimSpace(*in.Category)
		if category != workflow.Category {
			changed = append(changed, "category")
		}
	}

	// 2) 汇总本次要写入的文件正文（dag_definition 来自字段或文件编辑；readme 只来自文件编辑）。
	dagContent := ""
	readmeContent := ""
	editBefore := ""
	if in.DagDefinition != nil {
		dagContent = strings.TrimSpace(*in.DagDefinition)
		if err := validateJSONObject("dag_definition", dagContent); err != nil {
			return runtimecontext.WorkflowWritePlan{}, fmt.Errorf("update_workflow: %w", err)
		}
		changed = append(changed, "dag_definition")
	}
	if !edit.IsZero() {
		before, err := m.readWorkflowFile(baseDir, workflow, edit.File)
		if err != nil {
			return runtimecontext.WorkflowWritePlan{}, fmt.Errorf("update_workflow: %w", err)
		}
		after, err := edit.Apply(before)
		if err != nil {
			return runtimecontext.WorkflowWritePlan{}, fmt.Errorf("update_workflow: %w", err)
		}
		editBefore = before
		switch edit.File {
		case runtimecontext.ResourceFileDagDefinition:
			if err := validateJSONObject("dag_definition", after); err != nil {
				return runtimecontext.WorkflowWritePlan{}, fmt.Errorf("update_workflow: %w", err)
			}
			dagContent = after
			changed = append(changed, "dag_definition")
		case runtimecontext.ResourceFileReadme:
			readmeContent = after
			changed = append(changed, "readme")
		}
	}

	// 3) 计算文件写入计划（真实绝对路径 + before / after）。
	dagPath := utils.WorkflowDagDefinitionPath(baseDir, workflow.ProjectID, workflow.WorkflowID)
	readmePath := utils.WorkflowReadmePath(baseDir, workflow.ProjectID, workflow.WorkflowID)
	files := make([]runtimecontext.FileWritePlan, 0, 2)

	// dag_definition.json：按落盘口径（清洗 + 沿用磁盘 inputs + 格式化）算最终正文；空内容不落盘。
	if strings.TrimSpace(dagContent) != "" {
		dagBefore := editBefore
		if edit.File != runtimecontext.ResourceFileDagDefinition {
			data, err := utils.ReadWorkflowDagDefinitionFile(baseDir, workflow.ProjectID, workflow.WorkflowID)
			if err != nil {
				return runtimecontext.WorkflowWritePlan{}, fmt.Errorf("update_workflow: failed to read dag_definition.json: %w", err)
			}
			dagBefore = string(data)
		}
		after, err := utils.RenderDagDefinition(dagPath, dagContent)
		if err != nil {
			return runtimecontext.WorkflowWritePlan{}, fmt.Errorf("update_workflow: %w", err)
		}
		if len(after) > 0 {
			files = append(files, runtimecontext.FileWritePlan{
				File:     runtimecontext.ResourceFileDagDefinition,
				FilePath: dagPath,
				Before:   dagBefore,
				After:    string(after),
			})
		}
	}
	if readmeContent != "" {
		readmeBefore := editBefore
		if edit.File != runtimecontext.ResourceFileReadme {
			data, err := utils.ReadWorkflowReadme(baseDir, workflow.ProjectID, workflow.WorkflowID)
			if err != nil {
				return runtimecontext.WorkflowWritePlan{}, fmt.Errorf("update_workflow: failed to read README.md: %w", err)
			}
			readmeBefore = string(data)
		}
		files = append(files, runtimecontext.FileWritePlan{
			File:     runtimecontext.ResourceFileReadme,
			FilePath: readmePath,
			Before:   readmeBefore,
			After:    readmeContent,
		})
	}

	return runtimecontext.WorkflowWritePlan{
		ProjectID:   workflow.ProjectID,
		WorkflowID:  workflow.ID,
		WorkflowKey: workflow.WorkflowID,
		Name:        name,
		Description: description,
		Category:    category,
		Changed:     changed,
		Files:       files,
	}, nil
}

// applyUpdate 按计划写库并落盘工作流目录内文件。
func (m *workflowManager) applyUpdate(ctx context.Context, plan runtimecontext.WorkflowWritePlan) (runtimecontext.WorkflowWriteResult, error) {
	if plan.ProjectID <= 0 {
		return runtimecontext.WorkflowWriteResult{}, fmt.Errorf("update_workflow: project_id is required")
	}
	if m.workflowSvc == nil {
		return runtimecontext.WorkflowWriteResult{}, fmt.Errorf("update_workflow: required services are not configured")
	}
	baseDir := m.storageBaseDir()
	if baseDir == "" {
		return runtimecontext.WorkflowWriteResult{}, fmt.Errorf("update_workflow: storage.base_dir is empty")
	}

	workflow, err := m.locateWorkflow(ctx, plan.ProjectID, plan.WorkflowID)
	if err != nil {
		return runtimecontext.WorkflowWriteResult{}, err
	}
	// 以库中完整记录为基准，只覆盖计划里的字段（整体替换语义）。
	workflow.Name = plan.Name
	workflow.Description = plan.Description
	workflow.Category = plan.Category

	if err := m.workflowSvc.UpdateWorkflow(ctx, workflow); err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return runtimecontext.WorkflowWriteResult{}, fmt.Errorf("update_workflow: workflow %d not found", workflow.ID)
		}
		return runtimecontext.WorkflowWriteResult{}, fmt.Errorf("update_workflow: failed to update workflow: %w", err)
	}
	if err := writeWorkflowFiles("update_workflow", plan.Files); err != nil {
		return runtimecontext.WorkflowWriteResult{}, err
	}

	return runtimecontext.WorkflowWriteResult{
		WorkflowBrief: m.brief(baseDir, workflow),
		Changed:       plan.Changed,
		Warnings:      m.regenerateWarnings(ctx, workflow, baseDir),
	}, nil
}

// writeWorkflowFiles 按写入计划落盘工作流目录内的文件。
func writeWorkflowFiles(prefix string, files []runtimecontext.FileWritePlan) error {
	for _, f := range files {
		if f.FilePath == "" || f.Delete {
			continue
		}
		if err := utils.WriteFileEnsureDir(f.FilePath, []byte(f.After)); err != nil {
			return fmt.Errorf("%s: failed to write %s: %w", prefix, f.FilePath, err)
		}
	}
	return nil
}

// locateWorkflow 按主键定位工作流，并校验其属于当前激活项目。
func (m *workflowManager) locateWorkflow(ctx context.Context, projectID, workflowID int64) (*types.Workflow, error) {
	if workflowID <= 0 {
		return nil, fmt.Errorf("update_workflow: workflow_id is required")
	}
	workflow, err := m.workflowSvc.GetWorkflowByID(ctx, workflowID)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, fmt.Errorf("update_workflow: workflow not found in the active project")
		}
		return nil, fmt.Errorf("update_workflow: failed to load workflow: %w", err)
	}
	if workflow == nil || workflow.ID == 0 {
		return nil, fmt.Errorf("update_workflow: workflow not found in the active project")
	}
	if workflow.ProjectID != projectID {
		return nil, fmt.Errorf("update_workflow: workflow %d does not belong to the active project %d", workflow.ID, projectID)
	}
	return workflow, nil
}

// readWorkflowFile 读取工作流目录下指定文件的当前正文（文件不存在时为空串）。
func (m *workflowManager) readWorkflowFile(baseDir string, workflow *types.Workflow, file runtimecontext.ResourceFile) (string, error) {
	switch file {
	case runtimecontext.ResourceFileDagDefinition:
		data, err := utils.ReadWorkflowDagDefinitionFile(baseDir, workflow.ProjectID, workflow.WorkflowID)
		return string(data), err
	case runtimecontext.ResourceFileReadme:
		data, err := utils.ReadWorkflowReadme(baseDir, workflow.ProjectID, workflow.WorkflowID)
		return string(data), err
	default:
		return "", fmt.Errorf("unsupported file %q (expected dag_definition / readme)", file)
	}
}

// regenerateWarnings 重新生成 workflow.json，并把失败（非致命）转成 warning 文案。
//
// 组件内容本身已经落盘 / 落库，workflow.json 生成失败不影响后续运行。
func (m *workflowManager) regenerateWarnings(ctx context.Context, workflow *types.Workflow, baseDir string) []string {
	warnings := make([]string, 0, 1)
	if warn := m.regenerateWorkflowJSON(ctx, workflow, baseDir); warn != "" {
		warnings = append(warnings, warn)
	}
	return warnings
}

// regenerateWorkflowJSON 重新生成 workflow.json（含脚本快照），保持导出文件与库一致。
//
// 失败不阻塞主流程：返回一条 warning 让模型知道需要用户在 UI 侧重新保存一次；
// 组件内容本身已经落盘 / 落库，不影响后续运行。
func (m *workflowManager) regenerateWorkflowJSON(ctx context.Context, workflow *types.Workflow, baseDir string) string {
	if m.codecs == nil {
		return "workflow.json 未重新生成：导出 codec 未装配，请在 UI 侧保存一次工作流"
	}
	codec := m.codecs.Get(exportcodec.CurrentVersion)
	if codec == nil {
		return "workflow.json 未重新生成：导出 codec 版本未注册，请在 UI 侧保存一次工作流"
	}
	request := exportcodec.WorkflowWriteRequest{
		WorkflowPK:  workflow.ID,
		ProjectID:   workflow.ProjectID,
		BaseDir:     baseDir,
		WorkflowDir: workflow.Dir(),
	}
	if _, err := codec.WriteWorkflowFiles(ctx, request); err != nil {
		return fmt.Sprintf("workflow.json 重新生成失败（组件已保存，可在 UI 侧再保存一次）：%v", err)
	}
	return ""
}

// brief 构造工作流的只读摘要（含 DAG 节点 / 连线数）。
func (m *workflowManager) brief(baseDir string, workflow *types.Workflow) runtimecontext.WorkflowBrief {
	brief := runtimecontext.WorkflowBrief{
		WorkflowID:        workflow.ID,
		WorkflowKey:       workflow.WorkflowID,
		Name:              workflow.Name,
		Description:       workflow.Description,
		Category:          workflow.Category,
		ProjectID:         workflow.ProjectID,
		WorkflowDir:       workflow.Dir(),
		DagDefinitionPath: workflow.DagDefinitionFile(),
		ReadmeFile:        workflow.ReadmeFile(),
	}
	if dagDefinition, err := utils.ReadWorkflowDagDefinition(baseDir, workflow.ProjectID, workflow.WorkflowID); err == nil {
		nodes, _ := dagDefinition["nodes"].([]any)
		edges, _ := dagDefinition["edges"].([]any)
		brief.NodeCount = len(nodes)
		brief.EdgeCount = len(edges)
	}
	return brief
}

// storageBaseDir 返回存储根目录（与其它 agent 能力的口径一致）。
func (m *workflowManager) storageBaseDir() string {
	if m.cfg == nil || m.cfg.Storage == nil {
		return ""
	}
	return strings.TrimSpace(m.cfg.Storage.BaseDir)
}

// validateJSONObject 校验非空内容必须是合法 JSON（空串表示「不提供」）。
func validateJSONObject(field, content string) error {
	if content == "" {
		return nil
	}
	if !json.Valid([]byte(content)) {
		return fmt.Errorf("%s is not valid JSON", field)
	}
	return nil
}
