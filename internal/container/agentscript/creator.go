package agentscript

import (
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/biox-dev/gobrave/internal/agent/runtimecontext"
	agenttool "github.com/biox-dev/gobrave/internal/agent/tool"
	"github.com/biox-dev/gobrave/internal/agent/tool/builtin"
	"github.com/biox-dev/gobrave/internal/config"
	"github.com/biox-dev/gobrave/internal/types"
	"github.com/biox-dev/gobrave/internal/types/interfaces"
	"github.com/biox-dev/gobrave/internal/utils"
	"github.com/google/uuid"
)

// scriptWriter 实现 runtimecontext.ScriptWriter：把「创建 / 更新脚本」能力暴露给
// 内置工具 create_script / update_script。
//
// 与 ProjectReportWriter 同构：PlanCreate / PlanEdit / PlanUpdate 只读现状并计算
// 「写入计划」（Files 里是真实绝对路径与 before / after，不写库、不落盘），
// Apply 按计划写库并落盘。
//
// 脚本目录是 <base_dir>/data/<project>/pipeline/script/<scriptID>/
// （由 types.Script.Files 推导）。创建时目录名（component_id UUID）在计划阶段就分配：
// 预览里因此是真实路径，Apply 沿用同一个 ScriptKey 落库与落盘。
//
// 创建与更新都不做 git 提交：脚本目录写完即处于 dirty 状态，与「保存组件」语义一致，
// 提交仍由用户通过发布 / 提交版本入口触发。
type scriptWriter struct {
	/* 依赖注入的服务能力 */
	workflowSvc interfaces.WorkflowService
	projectRepo interfaces.ProjectRepository
	// containerRepo 用于解析脚本绑定容器模板的展示名。
	containerRepo interfaces.ContainerRepository
	cfg           *config.Config
}

// NewWriter 构建「脚本写能力」执行器并注入内置工具体系。
//
// 返回值同时服务于 create_script（PlanCreate + Apply）与 update_script
// （PlanEdit / PlanUpdate + Apply）：创建与更新共享同一份脚本业务服务依赖。
func NewWriter(
	workflowSvc interfaces.WorkflowService,
	projectRepo interfaces.ProjectRepository,
	containerRepo interfaces.ContainerRepository,
	cfg *config.Config,
) runtimecontext.ScriptWriter {
	return &scriptWriter{
		workflowSvc:   workflowSvc,
		projectRepo:   projectRepo,
		containerRepo: containerRepo,
		cfg:           cfg,
	}
}

// PlanCreate 计算「新建脚本」的写入计划：校验入参、分配脚本目录名、算好各文件最终正文。
func (w *scriptWriter) PlanCreate(ctx context.Context, in runtimecontext.ScriptCreateInput) (runtimecontext.ScriptWritePlan, error) {
	if in.ProjectID <= 0 {
		return runtimecontext.ScriptWritePlan{}, fmt.Errorf("create_script: project_id is required")
	}
	if w.workflowSvc == nil || w.projectRepo == nil {
		return runtimecontext.ScriptWritePlan{}, fmt.Errorf("create_script: required services are not configured")
	}
	name := strings.TrimSpace(in.Name)
	if name == "" {
		return runtimecontext.ScriptWritePlan{}, fmt.Errorf("create_script: name is required")
	}
	containerTemplateID := in.ContainerTemplateID
	if containerTemplateID <= 0 {
		return runtimecontext.ScriptWritePlan{}, fmt.Errorf("create_script: container_template_id is required")
	}
	scriptType := normalizeScriptType(in.ScriptType, builtin.DefaultScriptType)
	baseDir := w.storageBaseDir()
	if baseDir == "" {
		return runtimecontext.ScriptWritePlan{}, fmt.Errorf("create_script: storage.base_dir is empty")
	}

	project, err := w.projectRepo.GetProjectByID(ctx, in.ProjectID)
	if err != nil {
		return runtimecontext.ScriptWritePlan{}, fmt.Errorf("create_script: failed to get project %d: %w", in.ProjectID, err)
	}
	if project == nil || project.ID == 0 {
		return runtimecontext.ScriptWritePlan{}, fmt.Errorf("create_script: project %d not found", in.ProjectID)
	}

	// 脚本目录名（component_id）在计划阶段就分配：预览里的路径因此是真实路径，Apply 沿用同一个值。
	scriptKey := uuid.NewString()

	scriptContent := in.ScriptContent
	if strings.TrimSpace(scriptContent) == "" {
		scriptContent = defaultScriptInitContent(scriptType)
	}
	ioSchemaContent := in.IOSchema
	if strings.TrimSpace(ioSchemaContent) == "" {
		generated, err := buildIOSchemaJSON(in.Inputs, in.Outputs)
		if err != nil {
			return runtimecontext.ScriptWritePlan{}, err
		}
		ioSchemaContent = generated
	}
	// io_schema 按落盘口径格式化（utils.writeIOSchemaFile 同口径），预览因此与落盘一致。
	formattedIOSchema, err := utils.FormatJSONIndent([]byte(ioSchemaContent))
	if err != nil {
		return runtimecontext.ScriptWritePlan{}, fmt.Errorf("create_script: invalid io_schema json: %w", err)
	}

	files := []runtimecontext.FileWritePlan{
		{
			File:     runtimecontext.ResourceFileScript,
			FilePath: utils.ScriptMainFilePath(baseDir, project.ID, scriptType, scriptKey),
			After:    scriptContent,
		},
		{
			File:     runtimecontext.ResourceFileIOSchema,
			FilePath: utils.ScriptIOSchemaPath(baseDir, project.ID, scriptKey),
			After:    string(formattedIOSchema),
		},
	}
	// README 只在给出正文时落盘（与既有口径一致）。
	if strings.TrimSpace(in.Readme) != "" {
		files = append(files, runtimecontext.FileWritePlan{
			File:     runtimecontext.ResourceFileReadme,
			FilePath: utils.ScriptReadmePath(baseDir, project.ID, scriptKey),
			After:    in.Readme,
		})
	}

	return runtimecontext.ScriptWritePlan{
		ProjectID:             in.ProjectID,
		ScriptKey:             scriptKey,
		Name:                  name,
		Description:           strings.TrimSpace(in.Description),
		ScriptType:            scriptType,
		ContainerTemplateID:   containerTemplateID,
		ContainerTemplateName: w.containerTemplateName(ctx, containerTemplateID),
		Create:                true,
		Files:                 files,
	}, nil
}

// Apply 按计划写库并落盘，返回保存后的脚本信息。
func (w *scriptWriter) Apply(ctx context.Context, plan runtimecontext.ScriptWritePlan) (runtimecontext.ScriptWriteResult, error) {
	if w.workflowSvc == nil || w.projectRepo == nil {
		return runtimecontext.ScriptWriteResult{}, fmt.Errorf("script write: required services are not configured")
	}
	if plan.Create {
		return w.applyCreate(ctx, plan)
	}
	return w.applyUpdate(ctx, plan)
}

// applyCreate 按计划落库 Script 并写出脚本目录内文件。
func (w *scriptWriter) applyCreate(ctx context.Context, plan runtimecontext.ScriptWritePlan) (runtimecontext.ScriptWriteResult, error) {
	if plan.ProjectID <= 0 {
		return runtimecontext.ScriptWriteResult{}, fmt.Errorf("create_script: project_id is required")
	}
	if plan.Name == "" {
		return runtimecontext.ScriptWriteResult{}, fmt.Errorf("create_script: name is required")
	}
	if plan.ContainerTemplateID <= 0 {
		return runtimecontext.ScriptWriteResult{}, fmt.Errorf("create_script: container_template_id is required")
	}
	if plan.ScriptKey == "" {
		return runtimecontext.ScriptWriteResult{}, fmt.Errorf("create_script: script_key is required")
	}

	project, err := w.projectRepo.GetProjectByID(ctx, plan.ProjectID)
	if err != nil {
		return runtimecontext.ScriptWriteResult{}, fmt.Errorf("create_script: failed to get project %d: %w", plan.ProjectID, err)
	}
	if project == nil || project.ID == 0 {
		return runtimecontext.ScriptWriteResult{}, fmt.Errorf("create_script: project %d not found", plan.ProjectID)
	}

	// 1) 落库 Script：ScriptID 是脚本目录名，沿用计划阶段分配的值。
	script := &types.Script{
		ScriptID:            plan.ScriptKey,
		ProjectID:           project.ID,
		SessionID:           agenttool.SessionIDFrom(ctx),
		ComponentType:       "script",
		Name:                plan.Name,
		Description:         plan.Description,
		ContainerTemplateID: plan.ContainerTemplateID,
		ScriptType:          plan.ScriptType,
		Category:            "default",
	}
	if err := w.workflowSvc.CreateScript(ctx, script); err != nil {
		return runtimecontext.ScriptWriteResult{}, fmt.Errorf("create_script: failed to create script: %w", err)
	}

	// 2) 按计划落盘脚本目录内文件（主文件 + io_schema.json + 可选 README.md）。
	if err := writeScriptFiles("create_script", plan.Files); err != nil {
		return runtimecontext.ScriptWriteResult{}, err
	}

	return runtimecontext.ScriptWriteResult{
		ScriptID:              script.ID,
		ScriptKey:             script.ScriptID,
		ScriptName:            script.Name,
		Description:           script.Description,
		ScriptType:            script.ScriptType,
		ScriptFilePath:        script.MainFile(),
		IOSchemaPath:          script.IOSchemaFile(),
		ContainerTemplateID:   plan.ContainerTemplateID,
		ContainerTemplateName: plan.ContainerTemplateName,
		Changed:               plan.Changed,
		Created:               true,
	}, nil
}

// writeScriptFiles 按写入计划落盘脚本目录内的文件。
//
// prefix 用于错误文案（create_script / update_script）。Delete 为 true 的条目删除文件；
// 其余条目按 After 原样写入（哪些文件真正要写已在计划阶段决定）。
func writeScriptFiles(prefix string, files []runtimecontext.FileWritePlan) error {
	for _, f := range files {
		if f.FilePath == "" {
			continue
		}
		if f.Delete {
			if err := os.Remove(f.FilePath); err != nil && !os.IsNotExist(err) {
				return fmt.Errorf("%s: failed to remove %s: %w", prefix, f.FilePath, err)
			}
			continue
		}
		if err := utils.WriteFileEnsureDir(f.FilePath, []byte(f.After)); err != nil {
			return fmt.Errorf("%s: failed to write %s: %w", prefix, f.FilePath, err)
		}
	}
	return nil
}

// normalizeScriptType 规范化脚本类型；空值回落 fallback。
func normalizeScriptType(raw, fallback string) string {
	scriptType := strings.ToLower(strings.TrimSpace(raw))
	if scriptType == "" {
		return fallback
	}
	return scriptType
}

// containerTemplateName 解析容器模板展示名。
//
// 查不到 / 未注入 containerRepo 时返回空串：展示名只用于回传，不影响写入本身。
func (w *scriptWriter) containerTemplateName(ctx context.Context, templateID int64) string {
	if w.containerRepo == nil || templateID <= 0 {
		return ""
	}
	tpl, err := w.containerRepo.GetContainerTemplateByID(ctx, templateID)
	if err != nil || tpl == nil {
		return ""
	}
	return containerTemplateDisplayName(tpl)
}

// containerTemplateDisplayName 返回容器模板的人类可读名：直接取绑定行展示名（Name）。
func containerTemplateDisplayName(tpl *types.ContainerTemplate) string {
	if tpl == nil {
		return ""
	}
	return strings.TrimSpace(tpl.Name)
}

// storageBaseDir 返回存储根目录（容忍 cfg/Storage 为空）。
func (w *scriptWriter) storageBaseDir() string {
	if w == nil || w.cfg == nil || w.cfg.Storage == nil {
		return ""
	}
	return strings.TrimSpace(w.cfg.Storage.BaseDir)
}
