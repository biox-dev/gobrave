package handler

import (
	"context"
	"encoding/json"
	stderrs "errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/biox-dev/gobrave/internal/errors"
	"github.com/biox-dev/gobrave/internal/exportcodec"

	"github.com/biox-dev/gobrave/internal/types"
	"github.com/biox-dev/gobrave/internal/types/interfaces"
	"github.com/biox-dev/gobrave/internal/utils"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"gorm.io/datatypes"
	"gorm.io/gorm"
)

// exportCodecForWrite 返回写侧使用的 Codec：写侧总是写当前版本（exportcodec.CurrentVersion）。
func (h *WorkflowHandler) exportCodecForWrite() (exportcodec.Codec, error) {
	return h.exportCodec(exportcodec.CurrentVersion)
}

// exportCodecForFile 按导出文件（script.json / workflow.json）顶层的 version 取读侧 Codec。
//
// version 为空表示 v1 之前的历史产物（没有 version 字段），按当前版本读回，
// 这样老 store 的内容不需重新发布也能安装；解析不出 JSON 或版本未注册都返回错误，
// 由调用方决定转 400（未注册 → exportcodec.ErrUnsupportedVersion）还是 500。
func (h *WorkflowHandler) exportCodecForFile(raw []byte) (exportcodec.Codec, error) {
	version, err := exportcodec.PeekVersion(raw)
	if err != nil {
		return nil, err
	}
	if version == "" {
		version = exportcodec.CurrentVersion
	}
	return h.exportCodec(version)
}

// exportCodec 从注入的 Registry 取版本对应的 Codec。
//
// 未注册（含 Registry 未装配、版本号不认识）一律视为「不支持该文件版本」，
// 让调用方统一转 400 而不是把未知版本当成功解析。
func (h *WorkflowHandler) exportCodec(version string) (exportcodec.Codec, error) {
	if h.exportCodecs == nil {
		return nil, fmt.Errorf("export codec registry is not configured")
	}
	codec := h.exportCodecs.Get(version)
	if codec == nil {
		return nil, fmt.Errorf("%w: %s", exportcodec.ErrUnsupportedVersion, version)
	}
	return codec, nil
}

// publishResultMessage 把 PushDirToRepo 的结果映射为给用户的提示文案。
//
// 重复 publish 一个自上次发布后没有新提交的脚本/工作流时，push 会因为目标分支
// 已经是同一个提交而「没有内容可推」（utils.PushDirToRepo 返回 pushed=false）。
// 这种情况属于幂等成功，回复 "already up-to-date" 让前端提示用户，而不是当失败报 500。
func publishResultMessage(pushed bool) string {
	if pushed {
		return "success"
	}
	return "already up-to-date"
}

// upsertPublishStore 按业务 store_id（workflow_id / script_id）创建或更新 store 记录。
func (h *WorkflowHandler) upsertPublishStore(ctx context.Context, store *types.Store) error {
	existing, err := h.storeService.GetStoreByStoreID(ctx, store.StoreID)
	if err != nil && !stderrs.Is(err, gorm.ErrRecordNotFound) {
		return err
	}
	if existing != nil && existing.ID != 0 {
		store.ID = existing.ID
		return h.storeService.UpdateStore(ctx, store)
	}
	return h.storeService.CreateStore(ctx, store)
}

type PublishWorkflowRequest struct {
	WorkflowID int64 `json:"workflow_id,string"`
	// Url        string `json:"url"`
	// Version    string `json:"version"`
	Message string `json:"message"`
}

func (h *WorkflowHandler) PublishWorkflow(c *gin.Context) {
	var req PublishWorkflowRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.Error(errors.NewValidationError("invalid request parameters").WithDetails(err.Error()))
		return
	}
	if h.cfg == nil || strings.TrimSpace(h.cfg.Storage.BaseDir) == "" {
		c.Error(errors.NewInternalServerError("storage base dir is not configured"))
		return
	}

	workflow, err := h.workflowService.GetWorkflowByID(c.Request.Context(), req.WorkflowID)
	if err != nil {
		if stderrs.Is(err, gorm.ErrRecordNotFound) {
			c.Error(errors.NewNotFoundError("workflow not found"))
			return
		}
		c.Error(errors.NewInternalServerError("failed to get workflow").WithDetails(err.Error()))
		return
	}
	project, err := h.projectService.GetProjectByID(c.Request.Context(), workflow.ProjectID)
	if err != nil {
		c.Error(errors.NewInternalServerError("failed to get project").WithDetails(err.Error()))
		return
	}

	storeKey := strings.TrimSpace(workflow.WorkflowID)
	if storeKey == "" {
		c.Error(errors.NewValidationError("workflow_id is empty"))
		return
	}
	storePath := utils.GetWorkflowOrScriptStoreDir(h.cfg.Storage.BaseDir, storeKey)

	store := &types.Store{
		StoreID:   storeKey,
		StoreType: "workflow",
		Name:      workflow.Name,
		Origin:    "local",
		Category:  workflow.Category,
		Tags:      workflow.Tags,
		Img:       workflow.Img,
	}

	if err := os.MkdirAll(storePath, 0o755); err != nil {
		c.Error(errors.NewInternalServerError("failed to create store path").WithDetails(err.Error()))
		return
	}
	if err := h.upsertPublishStore(c.Request.Context(), store); err != nil {
		c.Error(errors.NewInternalServerError("failed to save store").WithDetails(err.Error()))
		return
	}

	// workflow 目录是发布的数据源：workflow.json、脚本目录快照及各脚本的 script.json
	// 由 Codec.WriteCommitWorkflowFiles 统一生成、落盘并提交，再 push 到 store 裸仓库。
	workflowSourceDir := utils.GetWorkflowFileDir(h.cfg.Storage.BaseDir, project.ID, workflow.WorkflowID)
	codec, err := h.exportCodecForWrite()
	if err != nil {
		c.Error(errors.NewInternalServerError("failed to resolve export codec").WithDetails(err.Error()))
		return
	}
	if req.Message == "" {
		req.Message = fmt.Sprintf("publish workflow %s", workflow.WorkflowID)
	}
	if _, err := codec.WriteCommitWorkflowFiles(c.Request.Context(), exportcodec.WorkflowWriteRequest{
		WorkflowPK:    workflow.ID,
		ProjectID:     project.ID,
		BaseDir:       h.storageBaseDir(),
		WorkflowDir:   workflowSourceDir,
		CommitMessage: req.Message,
	}); err != nil {
		if stderrs.Is(err, interfaces.ErrInvalidDagDefinitionJSON) {
			c.Error(errors.NewValidationError("dag_definition is not valid JSON format"))
			return
		}
		c.Error(errors.NewInternalServerError("failed to prepare workflow files for publish").WithDetails(err.Error()))
		return
	}

	// store 目录是一个本地裸仓库，workflow 目录作为 origin remote push 到它。
	if _, repoErr := utils.EnsureBareGitRepo(storePath); repoErr != nil {
		c.Error(errors.NewInternalServerError("failed to prepare store git repository").WithDetails(repoErr.Error()))
		return
	}
	pushed, pushErr := utils.PushDirToRepo(c.Request.Context(), workflowSourceDir, storePath)
	if pushErr != nil {
		c.Error(errors.NewInternalServerError("failed to push workflow to store").WithDetails(pushErr.Error()))
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"message":    publishResultMessage(pushed),
		"pushed":     pushed,
		"store":      store,
		"workflow":   workflow,
		"store_path": storePath,
	})

}

type PublishScriptRequest struct {
	ScriptID int64 `json:"script_id,string"`
	// Url      string `json:"url"`
	// Version  string `json:"version"`
	Message string `json:"message"`
}

func (h *WorkflowHandler) PublishScript(c *gin.Context) {
	var req PublishScriptRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.Error(errors.NewValidationError("invalid request parameters").WithDetails(err.Error()))
		return
	}
	if h.cfg == nil || strings.TrimSpace(h.cfg.Storage.BaseDir) == "" {
		c.Error(errors.NewInternalServerError("storage base dir is not configured"))
		return
	}

	script, err := h.workflowService.GetScriptByID(c.Request.Context(), req.ScriptID)
	if err != nil {
		if stderrs.Is(err, gorm.ErrRecordNotFound) {
			c.Error(errors.NewNotFoundError("script not found"))
			return
		}
		c.Error(errors.NewInternalServerError("failed to get script").WithDetails(err.Error()))
		return
	}

	project, err := h.projectService.GetProjectByID(c.Request.Context(), script.ProjectID)
	if err != nil {
		c.Error(errors.NewInternalServerError("failed to get project").WithDetails(err.Error()))
		return
	}

	// 脚本目录是发布的数据源：script.json 与 git 提交由 Codec.WriteCommitScriptFiles
	// 在 push 前统一生成，这里不再校验文件是否存在。
	sourceScriptDir := utils.GetScriptFileDir(h.cfg.Storage.BaseDir, project.ID, script.ScriptID)

	storeKey := strings.TrimSpace(script.ScriptID)
	if storeKey == "" {
		c.Error(errors.NewValidationError("script_id is empty"))
		return
	}
	storePath := utils.GetWorkflowOrScriptStoreDir(h.cfg.Storage.BaseDir, storeKey)

	store := &types.Store{
		StoreID:   storeKey,
		StoreType: "script",
		Name:      script.Name,
		Origin:    "local",
		Category:  script.Category,
		Tags:      nil,
		Img:       script.Img,
	}

	if script.Tags != "" {
		if json.Valid([]byte(script.Tags)) {
			store.Tags = datatypes.JSON(script.Tags)
		}
	}

	if err := os.MkdirAll(storePath, 0o755); err != nil {
		c.Error(errors.NewInternalServerError("failed to create store path").WithDetails(err.Error()))
		return
	}
	if err := h.upsertPublishStore(c.Request.Context(), store); err != nil {
		c.Error(errors.NewInternalServerError("failed to save store").WithDetails(err.Error()))
		return
	}

	// 每次 push 前重新生成 script.json 并提交脚本目录改动，
	// 确保 sourceScriptDir 仓库存在、工作区内容已提交且包含最新 script.json。
	codec, err := h.exportCodecForWrite()
	if err != nil {
		c.Error(errors.NewInternalServerError("failed to resolve export codec").WithDetails(err.Error()))
		return
	}
	if req.Message == "" {
		req.Message = fmt.Sprintf("publish script %s", script.ScriptID)
	}
	if _, err := codec.WriteCommitScriptFiles(c.Request.Context(), exportcodec.ScriptWriteRequest{
		ScriptPK:      script.ID,
		ScriptDir:     sourceScriptDir,
		CommitMessage: req.Message,
	}); err != nil {
		c.Error(errors.NewInternalServerError("failed to prepare script files for publish").WithDetails(err.Error()))
		return
	}

	// store 目录是一个本地裸仓库，脚本目录作为 origin remote push 到它（等价 git push 到本地仓库）。
	if _, repoErr := utils.EnsureBareGitRepo(storePath); repoErr != nil {
		c.Error(errors.NewInternalServerError("failed to prepare store git repository").WithDetails(repoErr.Error()))
		return
	}
	pushed, pushErr := utils.PushDirToRepo(c.Request.Context(), sourceScriptDir, storePath)
	if pushErr != nil {
		c.Error(errors.NewInternalServerError("failed to push script to store").WithDetails(pushErr.Error()))
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"message":    publishResultMessage(pushed),
		"pushed":     pushed,
		"store":      store,
		"script":     script,
		"store_path": storePath,
	})
}

func (h *WorkflowHandler) InstallWorkflow(c *gin.Context) {
	userID, ok := getCurrentUserID(c)
	if !ok {
		return
	}
	project, err := h.projectService.GetActiveProjectByUserID(c.Request.Context(), userID)
	if err != nil {
		if stderrs.Is(err, gorm.ErrRecordNotFound) {
			c.Error(errors.NewNotFoundError("active project not found"))
			return
		}
		c.Error(errors.NewInternalServerError("failed to get active project").WithDetails(err.Error()))
		return
	}
	if h.cfg == nil || strings.TrimSpace(h.cfg.Storage.BaseDir) == "" {
		c.Error(errors.NewInternalServerError("storage base dir is not configured"))
		return
	}
	storeID := strings.TrimSpace(c.Param("storeId"))
	if storeID == "" {
		c.Error(errors.NewValidationError("storeId is required"))
		return
	}

	store, err := h.storeService.GetStoreByStoreID(c.Request.Context(), storeID)
	if err != nil {
		if stderrs.Is(err, gorm.ErrRecordNotFound) {
			c.Error(errors.NewNotFoundError("store not found"))
			return
		}
		c.Error(errors.NewInternalServerError("failed to get store").WithDetails(err.Error()))
		return
	}
	storeDir := resolveStoreDir(h.cfg, store)
	if storeDir == "" {
		c.Error(errors.NewValidationError("store path is empty"))
		return
	}

	workflowID := strings.TrimSpace(store.StoreID)
	if workflowID == "" {
		c.Error(errors.NewValidationError("workflow_id is required in store"))
		return
	}

	targetWorkflowDir := utils.GetWorkflowFileDir(h.cfg.Storage.BaseDir, project.ID, workflowID)

	// store 是裸仓库：目标 workflow 目录已有仓库则 pull（fetch + reset --hard）覆盖本地，否则 clone 出工作区。
	if syncErr := utils.SyncWorktreeFromRepo(c.Request.Context(), targetWorkflowDir, storeDir); syncErr != nil {
		c.Error(errors.NewInternalServerError("failed to sync workflow files from store").WithDetails(syncErr.Error()))
		return
	}

	// 从同步后的 workflow 目录读取 workflow.json 原始内容，按文件顶层 version 取读侧 Codec。
	// workflow 落库、script/*/script.json 的逐个脚本安装与脚本快照还原都在
	// Codec.InstallWorkflow 内完成（它内部调用 DecodeWorkflow），这样安装逻辑与格式版本绑定在一起。
	codec, raw, readErr := h.readWorkflowRawFromDir(targetWorkflowDir)
	if readErr != nil {
		if os.IsNotExist(readErr) {
			c.Error(errors.NewNotFoundError("workflow.json not found in store"))
			return
		}
		if stderrs.Is(readErr, exportcodec.ErrUnsupportedVersion) {
			c.Error(errors.NewValidationError("unsupported workflow.json version").WithDetails(readErr.Error()))
			return
		}
		c.Error(errors.NewInternalServerError("failed to read workflow json").WithDetails(readErr.Error()))
		return
	}

	result, installErr := codec.InstallWorkflow(c.Request.Context(), exportcodec.WorkflowInstallRequest{
		Raw:         raw,
		ProjectID:   project.ID,
		BaseDir:     h.storageBaseDir(),
		WorkflowDir: targetWorkflowDir,
	})
	if installErr != nil {
		if stderrs.Is(installErr, exportcodec.ErrWorkflowIDRequired) {
			c.Error(errors.NewValidationError("workflow_id is required in workflow.json"))
			return
		}
		if stderrs.Is(installErr, exportcodec.ErrScriptIDRequired) {
			c.Error(errors.NewValidationError("script_id is required in script.json"))
			return
		}
		c.Error(errors.NewInternalServerError("failed to install workflow").WithDetails(installErr.Error()))
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"message":                "success",
		"workflow_id":            result.WorkflowID,
		"installed_workflow_id":  result.InstalledWorkflowID,
		"installed_script_count": result.InstalledScriptCount,
		"installed_container_template_spec_count":       result.ContainerTemplateSpecCount,
		"installed_container_template_definition_count": result.ContainerTemplateDefinitionCount,
	})
}

func (h *WorkflowHandler) InstallScript(c *gin.Context) {
	userID, ok := getCurrentUserID(c)
	if !ok {
		return
	}
	createMode := strings.EqualFold(strings.TrimSpace(c.Query("create")), "true")
	project, err := h.projectService.GetActiveProjectByUserID(c.Request.Context(), userID)
	if err != nil {
		if stderrs.Is(err, gorm.ErrRecordNotFound) {
			c.Error(errors.NewNotFoundError("active project not found"))
			return
		}
		c.Error(errors.NewInternalServerError("failed to get active project").WithDetails(err.Error()))
		return
	}
	if h.cfg == nil || strings.TrimSpace(h.cfg.Storage.BaseDir) == "" {
		c.Error(errors.NewInternalServerError("storage base dir is not configured"))
		return
	}
	storeID := strings.TrimSpace(c.Param("storeId"))
	if storeID == "" {
		c.Error(errors.NewValidationError("storeId is required"))
		return
	}

	store, err := h.storeService.GetStoreByStoreID(c.Request.Context(), storeID)
	if err != nil {
		if stderrs.Is(err, gorm.ErrRecordNotFound) {
			c.Error(errors.NewNotFoundError("store not found"))
			return
		}
		c.Error(errors.NewInternalServerError("failed to get store").WithDetails(err.Error()))
		return
	}
	storeDir := resolveStoreDir(h.cfg, store)
	if storeDir == "" {
		c.Error(errors.NewValidationError("store path is empty"))
		return
	}

	scriptID := ""
	if createMode {
		scriptID = uuid.NewString()
	} else {
		scriptID = strings.TrimSpace(store.StoreID)
	}
	if scriptID == "" {
		c.Error(errors.NewValidationError("script_id is required in store"))
		return
	}

	targetScriptDir := utils.GetScriptFileDir(h.cfg.Storage.BaseDir, project.ID, scriptID)

	// store 是裸仓库：目标脚本目录已有仓库则 pull（fetch + reset --hard）覆盖本地，否则 clone 出工作区。
	if syncErr := utils.SyncWorktreeFromRepo(c.Request.Context(), targetScriptDir, storeDir); syncErr != nil {
		c.Error(errors.NewInternalServerError("failed to sync script files from store").WithDetails(syncErr.Error()))
		return
	}

	// 从同步后的脚本目录读取 script.json 原始内容，按文件顶层 version 取读侧 Codec。
	// 解析与落库（容器资产 + script 行）都在 Codec.InstallScript 内完成（它内部调用 DecodeScript）。
	codec, raw, readErr := h.readScriptRawFromDir(targetScriptDir)
	if readErr != nil {
		if os.IsNotExist(readErr) {
			c.Error(errors.NewNotFoundError("script.json not found in store"))
			return
		}
		if stderrs.Is(readErr, exportcodec.ErrUnsupportedVersion) {
			c.Error(errors.NewValidationError("unsupported script.json version").WithDetails(readErr.Error()))
			return
		}
		c.Error(errors.NewInternalServerError("failed to read script json").WithDetails(readErr.Error()))
		return
	}

	result, installErr := codec.InstallScript(c.Request.Context(), exportcodec.ScriptInstallRequest{
		Raw:        raw,
		ProjectID:  project.ID,
		ScriptID:   scriptID,
		CreateMode: createMode,
	})
	if installErr != nil {
		if stderrs.Is(installErr, exportcodec.ErrScriptIDRequired) {
			c.Error(errors.NewValidationError("script_id is required in script.json"))
			return
		}
		c.Error(errors.NewInternalServerError("failed to install script").WithDetails(installErr.Error()))
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"message":             "success",
		"script_id":           result.ScriptID,
		"installed_script_id": result.InstalledScriptID,
		"installed_container_template_spec_count":       result.ContainerTemplateSpecCount,
		"installed_container_template_definition_count": result.ContainerTemplateDefinitionCount,
	})
}

// readScriptRawFromDir 读取脚本目录下的 script.json 原始内容，并按文件顶层 version 取读侧 Codec。
//
// 只读取不解析：解析与落库由 Codec.InstallScript 完成（它内部调用 DecodeScript），
// 避免同一次安装把文件解析两遍。
func (h *WorkflowHandler) readScriptRawFromDir(scriptDir string) (exportcodec.Codec, []byte, error) {
	content, err := os.ReadFile(filepath.Join(scriptDir, exportcodec.ScriptJSONFileName))
	if err != nil {
		return nil, nil, err
	}
	codec, err := h.exportCodecForFile(content)
	if err != nil {
		return nil, nil, err
	}
	return codec, content, nil
}

// readWorkflowRawFromDir 读取 workflow 目录下的 workflow.json 原始内容，并按文件顶层 version 取读侧 Codec。
//
// 只读取不解析：解析与落库由 Codec.InstallWorkflow 完成（它内部调用 DecodeWorkflow）。
func (h *WorkflowHandler) readWorkflowRawFromDir(workflowDir string) (exportcodec.Codec, []byte, error) {
	content, err := os.ReadFile(filepath.Join(workflowDir, exportcodec.WorkflowJSONFileName))
	if err != nil {
		return nil, nil, err
	}
	codec, err := h.exportCodecForFile(content)
	if err != nil {
		return nil, nil, err
	}
	return codec, content, nil
}

// readStoreExportJSON 读取 store 仓库 HEAD 提交里的导出文件（workflow.json / script.json）内容。
//
// store 是裸仓库（本地 publish 与远程 clone 都是裸仓库），没有工作区文件，
// 只能从 git 对象里读；具体实现与 container 的 page_store 工具共用
// exportcodec.ReadStoreExportJSON，避免两处口径漂移。
func readStoreExportJSON(storeDir, fileName string) ([]byte, error) {
	return exportcodec.ReadStoreExportJSON(storeDir, fileName)
}
