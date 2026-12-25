package agentscript

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/biox-dev/gobrave/internal/agent/runtimecontext"
	"github.com/biox-dev/gobrave/internal/types"
	"github.com/biox-dev/gobrave/internal/utils"
	"gorm.io/gorm"
)

// 本文件是 scriptWriter 的「更新脚本」能力（PlanEdit / PlanUpdate + Apply 的更新分支）。
//
// 两种写法分开：
//   - PlanEdit：old_string → new_string 的唯一文本替换；
//   - PlanUpdate：结构化字段覆盖（元数据 + file/content 整体覆盖）。
//
// 二者都只读现状并计算「写入计划」（不写库、不落盘），供工具在授权前展示每个目标文件
// 的 before → after diff；Apply 只在授权通过后写库并落盘计划里的文件。
//
// 写入以库中完整记录为基准，只覆盖计划里的字段，再整体回写
// （workflowRepository.UpdateScript 是整体替换语义）；脚本类型变更时主文件名随之迁移
// （main.R → main.py），迁移同样体现在计划里（删除旧文件 + 写入新路径）。
//
// 更新不做 git 提交：脚本目录中的版本提交仍由用户通过发布入口触发。

// PlanEdit 计算「文本替换」模式的更新计划：old_string 必须在目标文件中唯一出现。
func (w *scriptWriter) PlanEdit(ctx context.Context, in runtimecontext.ScriptUpdateInput) (runtimecontext.ScriptWritePlan, error) {
	if strings.TrimSpace(in.OldString) == "" {
		return runtimecontext.ScriptWritePlan{}, fmt.Errorf("update_script: old_string is required in edit mode")
	}
	if in.Content != nil {
		return runtimecontext.ScriptWritePlan{}, fmt.Errorf("update_script: content cannot be combined with old_string; choose one style")
	}
	return w.planUpdate(ctx, in)
}

// PlanUpdate 计算「字段覆盖」模式的更新计划：元数据 + file/content 整体覆盖。
func (w *scriptWriter) PlanUpdate(ctx context.Context, in runtimecontext.ScriptUpdateInput) (runtimecontext.ScriptWritePlan, error) {
	if strings.TrimSpace(in.OldString) != "" || strings.TrimSpace(in.NewString) != "" {
		return runtimecontext.ScriptWritePlan{}, fmt.Errorf("update_script: old_string / new_string are only supported in edit mode")
	}
	return w.planUpdate(ctx, in)
}

// planUpdate 是 PlanEdit / PlanUpdate 共用的计划计算：校验入参 → 定位脚本 → 算元数据与文件计划。
func (w *scriptWriter) planUpdate(ctx context.Context, in runtimecontext.ScriptUpdateInput) (runtimecontext.ScriptWritePlan, error) {
	if in.ProjectID <= 0 {
		return runtimecontext.ScriptWritePlan{}, fmt.Errorf("update_script: project_id is required")
	}
	if w.workflowSvc == nil || w.projectRepo == nil {
		return runtimecontext.ScriptWritePlan{}, fmt.Errorf("update_script: required services are not configured")
	}
	edit := in.ResourceFileEdit()
	if in.Name == nil && in.Description == nil && in.ContainerTemplateID == nil && in.ScriptType == nil && edit.IsZero() {
		return runtimecontext.ScriptWritePlan{}, fmt.Errorf("update_script: at least one of name / description / container_template_id / script_type / file edit is required")
	}
	if in.Name != nil && strings.TrimSpace(*in.Name) == "" {
		return runtimecontext.ScriptWritePlan{}, fmt.Errorf("update_script: name must not be empty")
	}
	if in.ContainerTemplateID != nil && *in.ContainerTemplateID <= 0 {
		return runtimecontext.ScriptWritePlan{}, fmt.Errorf("update_script: container_template_id must be a positive integer")
	}
	var scriptType *string
	if in.ScriptType != nil {
		normalized, err := normalizeUpdateScriptType(*in.ScriptType)
		if err != nil {
			return runtimecontext.ScriptWritePlan{}, err
		}
		scriptType = &normalized
	}
	baseDir := w.storageBaseDir()
	if baseDir == "" {
		return runtimecontext.ScriptWritePlan{}, fmt.Errorf("update_script: storage.base_dir is empty")
	}
	if !edit.IsZero() {
		switch edit.File {
		case runtimecontext.ResourceFileScript, runtimecontext.ResourceFileIOSchema, runtimecontext.ResourceFileReadme:
		default:
			return runtimecontext.ScriptWritePlan{}, fmt.Errorf("update_script: unsupported file %q (expected script_file / io_schema / readme)", edit.File)
		}
	}

	// 1) 定位脚本：按主键定位，并与当前激活项目校验。
	script, err := w.locateScript(ctx, in.ProjectID, in.ScriptID)
	if err != nil {
		return runtimecontext.ScriptWritePlan{}, err
	}

	// 2) 计算写入后的元数据字段。
	changed := make([]string, 0, 4)
	name := script.Name
	if in.Name != nil {
		name = strings.TrimSpace(*in.Name)
		if name != script.Name {
			changed = append(changed, "name")
		}
	}
	description := script.Description
	if in.Description != nil {
		description = strings.TrimSpace(*in.Description)
		if description != script.Description {
			changed = append(changed, "description")
		}
	}
	containerTemplateID := script.ContainerTemplateID
	containerTemplateName := ""
	if in.ContainerTemplateID != nil {
		if err := w.ensureContainerTemplateExists(ctx, *in.ContainerTemplateID); err != nil {
			return runtimecontext.ScriptWritePlan{}, err
		}
		containerTemplateID = *in.ContainerTemplateID
		if containerTemplateID != script.ContainerTemplateID {
			changed = append(changed, "container_template_id")
		}
		containerTemplateName = w.containerTemplateName(ctx, containerTemplateID)
	}
	newType := script.ScriptType
	if scriptType != nil {
		newType = *scriptType
		if newType != script.ScriptType {
			changed = append(changed, "script_type")
		}
	}

	// 3) 计算文件写入计划（真实绝对路径 + before / after）。
	oldMainPath := utils.ScriptMainFilePath(baseDir, script.ProjectID, script.ScriptType, script.ScriptID)
	newMainPath := utils.ScriptMainFilePath(baseDir, script.ProjectID, newType, script.ScriptID)

	files := make([]runtimecontext.FileWritePlan, 0, 3)
	if !edit.IsZero() {
		filePlan, err := w.planFileEdit(baseDir, script, edit, newMainPath)
		if err != nil {
			return runtimecontext.ScriptWritePlan{}, err
		}
		if filePlan != nil {
			files = append(files, *filePlan)
		}
		changed = append(changed, "file:"+string(edit.File))
	}
	// 脚本类型变更：主文件名随后缀变化（main.R → main.py）。
	// 本次已编辑主文件时正文由编辑结果直接写到新路径，这里只补删除旧文件的计划。
	if newType != script.ScriptType {
		movePlans, err := w.planMainFileMove(baseDir, script, oldMainPath, newMainPath, hasScriptFilePlan(files, runtimecontext.ResourceFileScript))
		if err != nil {
			return runtimecontext.ScriptWritePlan{}, err
		}
		files = append(files, movePlans...)
	}

	return runtimecontext.ScriptWritePlan{
		ProjectID:             script.ProjectID,
		ScriptID:              script.ID,
		ScriptKey:             script.ScriptID,
		Name:                  name,
		Description:           description,
		ScriptType:            newType,
		ContainerTemplateID:   containerTemplateID,
		ContainerTemplateName: containerTemplateName,
		Changed:               changed,
		Files:                 files,
	}, nil
}

// planFileEdit 读取目标文件当前正文、应用编辑，并算出写入后的路径与正文。
//
// 不产生写入时返回 nil（例如 io_schema 被清空：空内容不落盘，与 utils.WriteScriptIOSchema
// 同口径）。脚本主文件的「写入路径」取 newMainPath：脚本类型切换时新正文直接写到新后缀，
// 旧后缀文件由 planMainFileMove 负责删除。
func (w *scriptWriter) planFileEdit(baseDir string, script *types.Script, edit runtimecontext.ResourceFileEdit, newMainPath string) (*runtimecontext.FileWritePlan, error) {
	var (
		before   []byte
		err      error
		filePath string
	)
	switch edit.File {
	case runtimecontext.ResourceFileScript:
		before, err = utils.ReadScriptFileContent(baseDir, script.ProjectID, script.ScriptType, script.ScriptID)
		filePath = newMainPath
	case runtimecontext.ResourceFileIOSchema:
		before, err = utils.ReadScriptIOSchemaFile(baseDir, script.ProjectID, script.ScriptID)
		filePath = utils.ScriptIOSchemaPath(baseDir, script.ProjectID, script.ScriptID)
	case runtimecontext.ResourceFileReadme:
		before, err = utils.ReadScriptReadme(baseDir, script.ProjectID, script.ScriptID)
		filePath = utils.ScriptReadmePath(baseDir, script.ProjectID, script.ScriptID)
	}
	if err != nil {
		return nil, fmt.Errorf("update_script: failed to read %s: %w", edit.File, err)
	}

	after, err := edit.Apply(string(before))
	if err != nil {
		return nil, fmt.Errorf("update_script: %w", err)
	}
	// io_schema 按落盘口径格式化；空内容不落盘。
	if edit.File == runtimecontext.ResourceFileIOSchema {
		if strings.TrimSpace(after) == "" {
			return nil, nil
		}
		formatted, err := utils.FormatJSONIndent([]byte(after))
		if err != nil {
			return nil, fmt.Errorf("update_script: invalid io_schema json: %w", err)
		}
		after = string(formatted)
	}
	return &runtimecontext.FileWritePlan{
		File:     edit.File,
		FilePath: filePath,
		Before:   string(before),
		After:    after,
	}, nil
}

// planMainFileMove 计算脚本类型变更时的主文件迁移计划。
//
// 与既有口径一致：旧主文件不存在时跳过；目标主文件已存在时保留新文件、不覆盖。
// 迁移表示为「删除旧文件 + 写入新路径」，这样授权前能同时看到旧后缀文件的删除与新文件的写入。
// mainFileEdited 为 true 表示本次编辑已把新正文写到新路径，只需删除旧文件。
func (w *scriptWriter) planMainFileMove(baseDir string, script *types.Script, oldMainPath, newMainPath string, mainFileEdited bool) ([]runtimecontext.FileWritePlan, error) {
	if oldMainPath == newMainPath {
		return nil, nil
	}
	if _, err := os.Stat(oldMainPath); err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("update_script: failed to inspect script file: %w", err)
	}
	if _, err := os.Stat(newMainPath); err == nil {
		// 目标主文件已存在：保留新文件，不覆盖。
		return nil, nil
	} else if !os.IsNotExist(err) {
		return nil, fmt.Errorf("update_script: failed to inspect target script file: %w", err)
	}

	oldContent, err := utils.ReadScriptFileContent(baseDir, script.ProjectID, script.ScriptType, script.ScriptID)
	if err != nil {
		return nil, fmt.Errorf("update_script: failed to read script file: %w", err)
	}
	plans := make([]runtimecontext.FileWritePlan, 0, 2)
	if !mainFileEdited {
		plans = append(plans, runtimecontext.FileWritePlan{
			File:     runtimecontext.ResourceFileScript,
			FilePath: newMainPath,
			Before:   string(oldContent),
			After:    string(oldContent),
		})
	}
	plans = append(plans, runtimecontext.FileWritePlan{
		File:     runtimecontext.ResourceFileScript,
		FilePath: oldMainPath,
		Before:   string(oldContent),
		Delete:   true,
	})
	return plans, nil
}

// hasScriptFilePlan 判断文件计划里是否已包含某个文件类型的写入条目。
func hasScriptFilePlan(files []runtimecontext.FileWritePlan, file runtimecontext.ResourceFile) bool {
	for _, f := range files {
		if f.File == file && !f.Delete {
			return true
		}
	}
	return false
}

// applyUpdate 按计划写库并落盘脚本目录内文件。
func (w *scriptWriter) applyUpdate(ctx context.Context, plan runtimecontext.ScriptWritePlan) (runtimecontext.ScriptWriteResult, error) {
	if plan.ProjectID <= 0 {
		return runtimecontext.ScriptWriteResult{}, fmt.Errorf("update_script: project_id is required")
	}
	if w.workflowSvc == nil {
		return runtimecontext.ScriptWriteResult{}, fmt.Errorf("update_script: required services are not configured")
	}

	script, err := w.locateScript(ctx, plan.ProjectID, plan.ScriptID)
	if err != nil {
		return runtimecontext.ScriptWriteResult{}, err
	}

	// 以库中完整记录为基准，只覆盖计划里的字段（整体替换语义）。
	script.Name = plan.Name
	script.Description = plan.Description
	script.ScriptType = plan.ScriptType
	script.ContainerTemplateID = plan.ContainerTemplateID

	if err := writeScriptFiles("update_script", plan.Files); err != nil {
		return runtimecontext.ScriptWriteResult{}, err
	}
	if err := w.workflowSvc.UpdateScript(ctx, script); err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return runtimecontext.ScriptWriteResult{}, fmt.Errorf("update_script: script %d not found", script.ID)
		}
		return runtimecontext.ScriptWriteResult{}, fmt.Errorf("update_script: failed to update script: %w", err)
	}

	result := runtimecontext.ScriptWriteResult{
		ScriptID:              script.ID,
		ScriptKey:             script.ScriptID,
		ScriptName:            script.Name,
		Description:           script.Description,
		ScriptType:            script.ScriptType,
		ContainerTemplateID:   script.ContainerTemplateID,
		ContainerTemplateName: plan.ContainerTemplateName,
		Changed:               plan.Changed,
	}
	if baseDir := w.storageBaseDir(); baseDir != "" {
		result.ScriptFilePath = script.MainFile()
		result.IOSchemaPath = script.IOSchemaFile()
	}
	return result, nil
}

// normalizeUpdateScriptType 规范化并校验脚本类型（r / python / shell / jupyter / qmd）。
func normalizeUpdateScriptType(raw string) (string, error) {
	scriptType := strings.ToLower(strings.TrimSpace(raw))
	if scriptType == "" {
		return "", fmt.Errorf("update_script: script_type must not be empty")
	}
	switch scriptType {
	case "r", "python", "shell", "jupyter", "qmd":
		return scriptType, nil
	default:
		return "", fmt.Errorf("update_script: unsupported script_type %q (expected r / python / shell / jupyter / qmd)", strings.TrimSpace(raw))
	}
}

// ensureContainerTemplateExists 校验容器模板存在；未注入 containerRepo 时跳过校验。
//
// 与 update_analysis_node_job 同口径：模板 ID 是全局资产，不属于项目，
// 因此只校验存在性，不做项目归属校验。
func (w *scriptWriter) ensureContainerTemplateExists(ctx context.Context, templateID int64) error {
	if w.containerRepo == nil {
		return nil
	}
	tpl, err := w.containerRepo.GetContainerTemplateByID(ctx, templateID)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return fmt.Errorf("update_script: container template %d not found", templateID)
		}
		return fmt.Errorf("update_script: failed to get container template %d: %w", templateID, err)
	}
	if tpl == nil || tpl.ID == 0 {
		return fmt.Errorf("update_script: container template %d not found", templateID)
	}
	return nil
}

// locateScript 按主键定位脚本，并校验其属于当前激活项目。
//
// 项目校验是必须的：ProjectID 代表用户当前激活项目，若脚本属于别的项目，
// 直接报错而不是静默改写，避免模型越权修改其他项目的数据。
func (w *scriptWriter) locateScript(ctx context.Context, projectID, scriptID int64) (*types.Script, error) {
	if scriptID <= 0 {
		return nil, fmt.Errorf("update_script: script_id is required")
	}
	script, err := w.workflowSvc.GetScriptByID(ctx, scriptID)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, fmt.Errorf("update_script: script not found in the active project")
		}
		return nil, fmt.Errorf("update_script: failed to load script: %w", err)
	}
	if script == nil || script.ID == 0 {
		return nil, fmt.Errorf("update_script: script not found in the active project")
	}
	if script.ProjectID != projectID {
		return nil, fmt.Errorf("update_script: script %d does not belong to the active project %d", script.ID, projectID)
	}
	return script, nil
}
