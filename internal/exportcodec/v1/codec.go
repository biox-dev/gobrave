// Package v1 实现导出文件格式 v1（exportcodec.VersionV1）的 Codec 策略。
//
// v1 的格式约定：
//
//   - script.json = version + script_id + script + container_template_specs
//   - container_template_definitions；
//     （两个容器资产列表均按主键去重：绑定行通过 spec_id 引用运行配置，
//     镜像名与拉取策略直接存在绑定行上，绑定行主键就是脚本 container_template_id 引用的值）
//   - workflow.json = version + workflow_id + workflow；
//     不包含 scripts / container_template_specs / container_template_definitions /
//     dag_definition：workflow 的 DAG 定义由 workflow 目录的 dag_definition.json 承载，
//     脚本与容器资产由 <workflowDir>/script/<scriptID>/script.json 承载。
//   - workflow 目录同时把引用的脚本目录快照到 <workflowDir>/script/<scriptID>，
//     并在每个快照目录内生成该脚本的 script.json；快照排除脚本目录自身的 .git
//     （否则会把脚本仓库塞进 workflow 仓库）。
//     安装时遍历 <workflowDir>/script/*/script.json，按 InstallScript 的落库逻辑
//     逐个安装脚本并把快照目录还原到本地脚本目录。
//
// 本包同时负责落盘后的 git 提交：WriteCommitXxxFiles 写完文件（以及 workflow 的脚本快照）后
// 调 utils.CommitDirChanges 把目录改动提交为一个 commit，提交身份由装配时注入；
// WriteXxxFiles 只落盘（不提交），供 SaveScript / SaveWorkflow 保持导出文件与数据库一致。
// Codec 自身无状态（只持有无状态的 service 依赖与不变的提交身份），可并发使用。
package v1

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/biox-dev/gobrave/internal/exportcodec"
	"github.com/biox-dev/gobrave/internal/types"
	"github.com/biox-dev/gobrave/internal/types/interfaces"
	"github.com/biox-dev/gobrave/internal/utils"
)

// ScriptSnapshotDirName 是 v1 布局下 workflow 目录内快照脚本的子目录名：
// <workflowDir>/script/<scriptID>。安装侧（InstallWorkflow）从同一位置还原脚本目录，
// 因此两边必须用本常量而不是各自写字面量。
const ScriptSnapshotDirName = "script"

// Codec 是 v1 格式的策略实现。
//
// 直接持有 WorkflowService：写侧用它按主键生成导出 payload，安装侧用它 upsert
// workflow / script 行（读侧的 DecodeXxx 不会用到）。
// containerService 只在安装侧使用：按主键 upsert 容器镜像 / 运行配置 / 绑定行。
// gitIdentity 是落盘后提交使用的身份，装配时由 config.ResolveGitIdentity 解析后注入。
type Codec struct {
	workflowService  interfaces.WorkflowService
	containerService interfaces.ContainerService
	gitIdentity      utils.GitIdentity
}

var _ exportcodec.Codec = (*Codec)(nil)

// NewCodec 构造 v1 Codec。gitIdentity 用于 WriteCommitXxxFiles 落盘后的 git 提交；
// containerService 用于 InstallXxx 落库容器资产（不需要时可为 nil）。
func NewCodec(workflowService interfaces.WorkflowService, containerService interfaces.ContainerService, gitIdentity utils.GitIdentity) *Codec {
	return &Codec{workflowService: workflowService, containerService: containerService, gitIdentity: gitIdentity}
}

// Version 返回 v1 的格式版本号。
func (c *Codec) Version() string { return exportcodec.VersionV1 }

// ScriptSnapshotDir 返回 v1 布局下 workflow 目录内承载某个脚本快照的目录。
func ScriptSnapshotDir(workflowDir, scriptID string) string {
	return filepath.Join(workflowDir, ScriptSnapshotDirName, scriptID)
}

// ScriptSnapshotDir 让 v1 的目录布局可以通过 Codec 接口访问
// （安装侧从 Registry 取到 Codec 后据此还原脚本目录）。
func (c *Codec) ScriptSnapshotDir(workflowDir, scriptID string) string {
	return ScriptSnapshotDir(workflowDir, scriptID)
}

// WriteScriptFiles 生成 v1 格式的 script.json 落盘到 req.ScriptDir（只落盘、不提交 git）。
func (c *Codec) WriteScriptFiles(ctx context.Context, req exportcodec.ScriptWriteRequest) (*types.ScriptJSONExportResponse, error) {
	if c.workflowService == nil {
		return nil, fmt.Errorf("exportcodec/v1: workflow service is not configured")
	}

	payload, err := c.workflowService.GenerateScriptJSONByScriptID(ctx, req.ScriptPK)
	if err != nil {
		return nil, fmt.Errorf("failed to generate script json: %w", err)
	}
	payload.Version = c.Version()

	if err := utils.WriteJSONFile(filepath.Join(req.ScriptDir, exportcodec.ScriptJSONFileName), payload); err != nil {
		return nil, fmt.Errorf("failed to write script json: %w", err)
	}
	return payload, nil
}

// WriteCommitScriptFiles 在 WriteScriptFiles 的基础上，把脚本目录改动提交为一个 commit。
func (c *Codec) WriteCommitScriptFiles(ctx context.Context, req exportcodec.ScriptWriteRequest) (*types.ScriptJSONExportResponse, error) {
	payload, err := c.WriteScriptFiles(ctx, req)
	if err != nil {
		return nil, err
	}
	if err := utils.CommitDirChanges(req.ScriptDir, req.CommitMessage, c.gitIdentity); err != nil {
		return nil, fmt.Errorf("failed to commit script files: %w", err)
	}
	return payload, nil
}

// WriteWorkflowFiles 生成 v1 格式的 workflow.json 落盘到 req.WorkflowDir，
// 把 workflow 引用的脚本目录快照到 <workflowDir>/script/<scriptID>（排除脚本自身的 .git），
// 并在每个快照目录内生成该脚本的 script.json。只落盘、不提交 git。
func (c *Codec) WriteWorkflowFiles(ctx context.Context, req exportcodec.WorkflowWriteRequest) (*types.WorkflowJSONExportResponse, error) {
	if c.workflowService == nil {
		return nil, fmt.Errorf("exportcodec/v1: workflow service is not configured")
	}
	if strings.TrimSpace(req.BaseDir) == "" {
		return nil, fmt.Errorf("exportcodec/v1: storage base dir is empty")
	}

	payload, err := c.workflowService.GenerateWorkflowJSONByWorkflowID(ctx, req.WorkflowPK, req.BaseDir)
	if err != nil {
		return nil, fmt.Errorf("failed to generate workflow json: %w", err)
	}
	payload.Version = c.Version()

	if err := utils.WriteJSONFile(filepath.Join(req.WorkflowDir, exportcodec.WorkflowJSONFileName), payload); err != nil {
		return nil, fmt.Errorf("failed to write workflow json: %w", err)
	}

	// workflow.json 只描述 workflow 自身；脚本文件与 script.json 按脚本逐个快照到 script/<scriptID>，
	// 这样 store 仓库同时携带 workflow 与它引用的脚本，安装时可直接还原与逐个安装。
	for _, scriptRef := range payload.Scripts {
		scriptID := strings.TrimSpace(scriptRef.ScriptID)
		if scriptID == "" {
			continue
		}
		sourceScriptDir := utils.GetScriptFileDir(req.BaseDir, req.ProjectID, scriptID)
		targetScriptDir := ScriptSnapshotDir(req.WorkflowDir, scriptID)
		if err := utils.CopyDirReplace(sourceScriptDir, targetScriptDir, ".git"); err != nil {
			return nil, fmt.Errorf("failed to snapshot script %s: %w", scriptID, err)
		}
		// 快照目录内重新生成 script.json，保证脚本元数据与容器资产随 workflow 一并导出。
		if _, err := c.WriteScriptFiles(ctx, exportcodec.ScriptWriteRequest{
			ScriptPK:  scriptRef.ID,
			ScriptDir: targetScriptDir,
		}); err != nil {
			return nil, fmt.Errorf("failed to export script %s: %w", scriptID, err)
		}
	}

	return payload, nil
}

// WriteCommitWorkflowFiles 在 WriteWorkflowFiles 的基础上，把 workflow 目录改动提交为一个 commit。
func (c *Codec) WriteCommitWorkflowFiles(ctx context.Context, req exportcodec.WorkflowWriteRequest) (*types.WorkflowJSONExportResponse, error) {
	payload, err := c.WriteWorkflowFiles(ctx, req)
	if err != nil {
		return nil, err
	}
	if err := utils.CommitDirChanges(req.WorkflowDir, req.CommitMessage, c.gitIdentity); err != nil {
		return nil, fmt.Errorf("failed to commit workflow files: %w", err)
	}
	return payload, nil
}

// DecodeScript 解析 v1 格式的 script.json。
func (c *Codec) DecodeScript(raw []byte) (*types.ScriptJSONExportResponse, error) {
	payload := &types.ScriptJSONExportResponse{}
	if err := json.Unmarshal(raw, payload); err != nil {
		return nil, err
	}
	return payload, nil
}

// DecodeWorkflow 解析 v1 格式的 workflow.json。
//
// v1 的 workflow.json 只包含 version + workflow_id + workflow，解析后直接落库即可；
// dag_definition 由工作流目录的 dag_definition.json 承载，不在 workflow.json 内。
func (c *Codec) DecodeWorkflow(raw []byte) (*types.WorkflowJSONExportResponse, error) {
	payload := &types.WorkflowJSONExportResponse{}
	if err := json.Unmarshal(raw, payload); err != nil {
		return nil, err
	}
	return payload, nil
}
