package v1

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/biox-dev/gobrave/internal/exportcodec"
	"github.com/biox-dev/gobrave/internal/types"
	"github.com/biox-dev/gobrave/internal/utils"
)

// scriptInstallParams 是脚本落库公共逻辑（installScriptPayload）的参数。
type scriptInstallParams struct {
	ScriptID   string
	ProjectID  int64
	StoreID    int64
	CreateMode bool
}

// InstallScript 解析 req.Raw（内部调用 DecodeScript）并把导出内容持久化到数据库。
//
// 迁移自 handler.InstallScript 的落库部分，职责边界与 DecodeScript 一致：
// DecodeScript 只解析，本方法负责安装特有的校验（script_id 非空）与 upsert。
// 返回的 payload 只用于取字段，不再回传给调用方做二次解析。
func (c *Codec) InstallScript(ctx context.Context, req exportcodec.ScriptInstallRequest) (*exportcodec.ScriptInstallResult, error) {
	if c.workflowService == nil {
		return nil, fmt.Errorf("exportcodec/v1: workflow service is not configured")
	}

	payload, err := c.DecodeScript(req.Raw)
	if err != nil {
		return nil, fmt.Errorf("invalid %s: %w", exportcodec.ScriptJSONFileName, err)
	}
	if strings.TrimSpace(payload.ScriptID) == "" {
		return nil, exportcodec.ErrScriptIDRequired
	}

	return c.installScriptPayload(ctx, payload, scriptInstallParams{
		ScriptID:   req.ScriptID,
		ProjectID:  req.ProjectID,
		StoreID:    req.StoreID,
		CreateMode: req.CreateMode,
	})
}

// installScriptPayload 是 InstallScript 与 InstallWorkflow 共用的脚本落库逻辑：
// 先按主键 upsert 容器资产（运行配置 → 绑定行，见 installContainerAssets），
// 再按 script_id upsert script 行。
func (c *Codec) installScriptPayload(ctx context.Context, payload *types.ScriptJSONExportResponse, params scriptInstallParams) (*exportcodec.ScriptInstallResult, error) {
	if strings.TrimSpace(params.ScriptID) == "" {
		return nil, exportcodec.ErrScriptIDRequired
	}

	// 先导入容器运行配置与绑定行：脚本通过 container_template_id 引用绑定行，
	// 绑定行的 spec_id 引用运行配置，按主键 upsert 后这些引用在安装到当前 project 后依旧成立
	// （见 installContainerAssets）。
	installedSpecCount, installedDefinitionCount, assetErr := c.installContainerAssets(
		ctx, payload.ContainerTemplateSpecs, payload.ContainerTemplateDefinitions)
	if assetErr != nil {
		return nil, fmt.Errorf("failed to install container templates: %w", assetErr)
	}

	scriptBytes, err := json.Marshal(payload.Script)
	if err != nil {
		return nil, fmt.Errorf("failed to decode script body: %w", err)
	}
	installScript := &types.Script{}
	if err := json.Unmarshal(scriptBytes, installScript); err != nil {
		return nil, fmt.Errorf("failed to parse script body: %w", err)
	}
	// 兼容历史导出文件：旧版 script.json 的名称键是 component_name，新版是 name。
	// 不兜底的话，重装旧产物会把已有脚本的名称写成空串。
	if installScript.Name == "" {
		installScript.Name = scriptNameFromExportMap(payload.Script)
	}

	installScript.ID = 0
	installScript.ScriptID = params.ScriptID
	installScript.ProjectID = params.ProjectID
	installScript.StoreID = params.StoreID
	if installScript.ComponentType == "" {
		installScript.ComponentType = "script"
	}
	installScript.CreatedAt = utils.GetCurrentTime()
	installScript.UpdatedAt = utils.GetCurrentTime()

	if params.CreateMode {
		installScript.Name = fmt.Sprintf("%s_Copy", installScript.Name)
		installScript.StoreID = 0
		if err := c.workflowService.CreateScript(ctx, installScript); err != nil {
			return nil, fmt.Errorf("failed to install script: %w", err)
		}
	} else {
		existingScript, err := c.workflowService.ExistsScriptInProjectByScriptID(ctx, params.ProjectID, params.ScriptID)
		if err != nil {
			return nil, fmt.Errorf("failed to check existing script: %w", err)
		}

		if existingScript != nil {
			installScript.ID = existingScript.ID
			if err := c.workflowService.UpdateScript(ctx, installScript); err != nil {
				return nil, fmt.Errorf("failed to update installed script: %w", err)
			}
		} else {
			if err := c.workflowService.CreateScript(ctx, installScript); err != nil {
				return nil, fmt.Errorf("failed to install script: %w", err)
			}
		}
	}

	return &exportcodec.ScriptInstallResult{
		ScriptID:                         installScript.ScriptID,
		InstalledScriptID:                installScript.ID,
		ContainerTemplateSpecCount:       installedSpecCount,
		ContainerTemplateDefinitionCount: installedDefinitionCount,
	}, nil
}

// InstallWorkflow 解析 req.Raw（内部调用 DecodeWorkflow）并把导出内容持久化到数据库与文件系统。
//
// v1 的 workflow.json 只包含 workflow 自身元数据：
//  1. upsert workflow 行（dag_definition.json 已随 workflow 目录从 store 同步，不在 workflow.json 内）；
//  2. 遍历 <workflowDir>/script/*/script.json，逐个按 InstallScript 的落库逻辑安装脚本；
//  3. 把每个脚本快照目录还原到本地脚本目录。
//
// workflow_id 缺失（导出文件损坏）返回 ErrWorkflowIDRequired，脚本 script_id 缺失返回
// ErrScriptIDRequired，由调用方转 400。
func (c *Codec) InstallWorkflow(ctx context.Context, req exportcodec.WorkflowInstallRequest) (*exportcodec.WorkflowInstallResult, error) {
	if c.workflowService == nil {
		return nil, fmt.Errorf("exportcodec/v1: workflow service is not configured")
	}

	payload, err := c.DecodeWorkflow(req.Raw)
	if err != nil {
		return nil, fmt.Errorf("invalid %s: %w", exportcodec.WorkflowJSONFileName, err)
	}
	if strings.TrimSpace(payload.WorkflowID) == "" {
		return nil, exportcodec.ErrWorkflowIDRequired
	}

	wfBytes, err := json.Marshal(payload.Workflow)
	if err != nil {
		return nil, fmt.Errorf("failed to decode workflow body: %w", err)
	}
	installWorkflow := &types.Workflow{}
	if err := json.Unmarshal(wfBytes, installWorkflow); err != nil {
		return nil, fmt.Errorf("failed to parse workflow body: %w", err)
	}

	installWorkflow.ID = 0
	installWorkflow.WorkflowID = payload.WorkflowID
	installWorkflow.ProjectID = req.ProjectID
	installWorkflow.StoreID = req.StoreID
	// 修改创建时间为当前时间，避免覆盖原有的创建时间
	installWorkflow.CreatedAt = utils.GetCurrentTime()
	installWorkflow.UpdatedAt = utils.GetCurrentTime()

	existingWorkflow, err := c.workflowService.ExistsWorkflowInProjectByWorkflowID(ctx, req.ProjectID, payload.WorkflowID)
	if err != nil {
		return nil, fmt.Errorf("failed to check existing workflow: %w", err)
	}
	if existingWorkflow != nil {
		installWorkflow.ID = existingWorkflow.ID
		if err := c.workflowService.UpdateWorkflow(ctx, installWorkflow); err != nil {
			return nil, fmt.Errorf("failed to update installed workflow: %w", err)
		}
	} else {
		if err := c.workflowService.CreateWorkflow(ctx, installWorkflow); err != nil {
			return nil, fmt.Errorf("failed to install workflow: %w", err)
		}
	}

	scriptJSONFiles, err := scriptSnapshotJSONFiles(req.WorkflowDir)
	if err != nil {
		return nil, fmt.Errorf("failed to list script snapshots: %w", err)
	}

	installedScriptCount := 0
	installedSpecCount := 0
	installedDefinitionCount := 0
	for _, scriptJSONPath := range scriptJSONFiles {
		raw, readErr := os.ReadFile(scriptJSONPath)
		if readErr != nil {
			return nil, fmt.Errorf("failed to read %s: %w", scriptJSONPath, readErr)
		}
		scriptPayload, decodeErr := c.DecodeScript(raw)
		if decodeErr != nil {
			return nil, fmt.Errorf("invalid %s: %w", scriptJSONPath, decodeErr)
		}
		scriptID := strings.TrimSpace(scriptPayload.ScriptID)
		if scriptID == "" {
			return nil, exportcodec.ErrScriptIDRequired
		}

		scriptResult, installErr := c.installScriptPayload(ctx, scriptPayload, scriptInstallParams{
			ScriptID:  scriptID,
			ProjectID: req.ProjectID,
			StoreID:   req.StoreID,
		})
		if installErr != nil {
			return nil, fmt.Errorf("failed to install script %s: %w", scriptID, installErr)
		}
		installedSpecCount += scriptResult.ContainerTemplateSpecCount
		installedDefinitionCount += scriptResult.ContainerTemplateDefinitionCount

		// 脚本文件随 workflow 目录一起从 store 同步到该版本约定的快照目录
		// （v1 为 <workflowDir>/script/<scriptID>），这里再原样还原到脚本目录。
		sourceScriptDir := filepath.Dir(scriptJSONPath)
		targetScriptDir := utils.GetScriptFileDir(req.BaseDir, req.ProjectID, scriptID)
		if copyErr := utils.CopyDirReplace(sourceScriptDir, targetScriptDir); copyErr != nil {
			return nil, fmt.Errorf("failed to install script files: %w", copyErr)
		}
		installedScriptCount++
	}

	return &exportcodec.WorkflowInstallResult{
		WorkflowID:                       payload.WorkflowID,
		InstalledWorkflowID:              installWorkflow.ID,
		InstalledScriptCount:             installedScriptCount,
		ContainerTemplateSpecCount:       installedSpecCount,
		ContainerTemplateDefinitionCount: installedDefinitionCount,
	}, nil
}

// scriptSnapshotJSONFiles 返回 <workflowDir>/script/<scriptID>/script.json 的有序列表。
func scriptSnapshotJSONFiles(workflowDir string) ([]string, error) {
	pattern := filepath.Join(workflowDir, ScriptSnapshotDirName, "*", exportcodec.ScriptJSONFileName)
	files, err := filepath.Glob(pattern)
	if err != nil {
		return nil, err
	}
	sort.Strings(files)
	return files, nil
}

// installContainerAssets 按导出内容创建/更新容器运行配置与绑定行，返回各自处理的数量。
//
// 导出格式把容器资产拆成两个平铺列表（container_template_specs /
// container_template_definitions），两者通过主键互相引用：绑定行 spec_id 指向运行配置，
// 而绑定行主键就是脚本 container_template_id 引用的值；镜像名与拉取策略直接存在绑定行上。
// 具体安装逻辑（upsert 顺序、id 校验、按主键新增/更新）由 exportcodec.InstallContainerAssets
// 统一实现，script.json 与 workflow.json 共用同一份代码。
func (c *Codec) installContainerAssets(ctx context.Context, specs []types.ContainerTemplateSpec, definitions []types.ContainerTemplateDefinition) (int, int, error) {
	result, err := exportcodec.InstallContainerAssets(ctx, c.containerService, specs, definitions)
	if err != nil {
		return 0, 0, err
	}
	return result.SpecCount, result.DefinitionCount, nil
}

// scriptNameFromExportMap 从导出文件的 script map 里取名称。
// 新版导出写 name（types.Script 的 json tag），旧版写 component_name（数据库列名），
// 两个键都尝试，保证重装历史产物时不会把脚本名称清空。
func scriptNameFromExportMap(script map[string]any) string {
	for _, key := range []string{"name", "component_name"} {
		if value, ok := script[key].(string); ok && strings.TrimSpace(value) != "" {
			return value
		}
	}
	return ""
}
