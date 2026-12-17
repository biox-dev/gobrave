package interfaces

import (
	"context"
	stderrs "errors"

	"github.com/biox-dev/gobrave/internal/types"
)

var ErrInvalidDagDefinitionJSON = stderrs.New("dag_definition is not valid JSON format")

type WorkflowService interface {
	// GetFormJSONByWorkflowID 按工作流主键（int64）返回表单配置。
	GetFormJSONByWorkflowID(ctx context.Context, workflowID int64) ([]any, error)
	// GetScriptFormJSONByID 返回脚本表单配置（io_schema.inputs）以及脚本目录下 io_schema.json 的
	// 完整内容；需要 outputs / scatter / gather 等的调用方复用第二个返回值，避免重复读盘。
	GetScriptFormJSONByID(ctx context.Context, scriptID int64) ([]any, map[string]any, error)
	// GetScriptFormJSONByScript 与 GetScriptFormJSONByID 同口径，但直接接收已加载的脚本对象，
	// 避免调用方手上已有 *types.Script 时再查一次库。
	GetScriptFormJSONByScript(ctx context.Context, script *types.Script) ([]any, map[string]any, error)
	// 后续废除
	// GetFormJSONByScriptID(ctx context.Context, scriptID string) ([]any, error)
	GetWorkflowByID(ctx context.Context, id int64) (*types.Workflow, error)
	// GetWorkflowDetail 装配工作流详情（记录 + dag_definition / README + store 路径与远程地址 + git 状态），
	// HTTP GetWorkflowById 与 Agent get_workflow 共用。
	GetWorkflowDetail(ctx context.Context, id int64) (*types.WorkflowDetail, error)
	// GetWorkflowVisByID(ctx context.Context, workflowID string) (map[string]any, error)
	GetWorkflowVisByWorkflow(ctx context.Context, workflow *types.Workflow) (map[string]any, error)
	// GetWorkflowVisByWorkflowID 按工作流主键（int64）返回可视化 DAG。
	GetWorkflowVisByWorkflowID(ctx context.Context, workflowID int64) (map[string]any, error)
	// GetWorkflowVisForEditor 返回面向画布编辑器的可视化 DAG：在原始 dag_definition 基础上
	// 补充仅用于展示的工作流输入节点与输入边，并为缺失 id 的 edge 派生 id。
	// 该结果不得写回 dag_definition；运行时编译仍使用 GetWorkflowVisByWorkflow(ID)。
	GetWorkflowVisForEditor(ctx context.Context, workflow *types.Workflow) (map[string]any, error)
	PageWorkflow(ctx context.Context, pagination *types.Pagination, query *types.WorkflowPageQuery) ([]*types.Workflow, int64, error)
	ExistsWorkflowInProjectByWorkflowID(ctx context.Context, projectID int64, workflowID string) (*types.Workflow, error)
	PageScript(ctx context.Context, pagination *types.Pagination, query *types.ScriptPageQuery) ([]*types.Script, int64, error)
	GetScriptByID(ctx context.Context, id int64) (*types.Script, error)
	// GetScriptDetail 装配脚本详情（记录 + io_schema / README + store 路径与远程地址 + git 状态），
	// HTTP GetScriptById 与 Agent get_script 共用。
	GetScriptDetail(ctx context.Context, id int64) (*types.ScriptDetail, error)
	GetScriptByScriptID(ctx context.Context, projectID int64, scriptID string) (*types.Script, error)
	ExistsScriptInProjectByScriptID(ctx context.Context, projectID int64, scriptID string) (*types.Script, error)
	// ScriptToNode 返回可直接添加到工作流 DAG 画布的 script 节点（含唯一 node_id）
	ScriptToNode(ctx context.Context, workflowID int64, scriptID int64) (map[string]any, error)
	// 后续废除
	// GetScriptMainFileByScriptID(ctx context.Context, scriptID string) (string, string, error)
	GetScriptContainerSnapshotByScriptID(ctx context.Context, scriptID int64) (*types.ScriptContainerSnapshot, error)
	GenerateWorkflowJSONByWorkflowID(ctx context.Context, workflowID int64, storageBaseDir string) (*types.WorkflowJSONExportResponse, error)
	GenerateScriptJSONByScriptID(ctx context.Context, scriptID int64) (*types.ScriptJSONExportResponse, error)
	CreateWorkflow(ctx context.Context, workflow *types.Workflow) error
	UpdateWorkflow(ctx context.Context, workflow *types.Workflow) error
	// UpdateWorkflowDagDefinition 仅更新指定 workflow 的 dag_definition，避免整体替换把其他字段写成零值
	UpdateWorkflowDagDefinition(ctx context.Context, workflowID int64, dagDefinition string) error
	DeleteWorkflow(ctx context.Context, id int64) error
	CreateScript(ctx context.Context, script *types.Script) error
	UpdateScript(ctx context.Context, script *types.Script) error
	DeleteScript(ctx context.Context, id int64) error
}

type WorkflowRepository interface {
	GetWorkflowByID(ctx context.Context, id int64) (*types.Workflow, error)
	PageWorkflow(ctx context.Context, pagination *types.Pagination, query *types.WorkflowPageQuery) ([]*types.Workflow, int64, error)
	ExistsWorkflowInProjectByWorkflowID(ctx context.Context, projectID int64, workflowID string) (*types.Workflow, error)
	PageScript(ctx context.Context, pagination *types.Pagination, query *types.ScriptPageQuery) ([]*types.Script, int64, error)
	GetScriptByID(ctx context.Context, id int64) (*types.Script, error)
	GetScriptByScriptID(ctx context.Context, projectID int64, scriptID string) (*types.Script, error)
	ExistsScriptInProjectByScriptID(ctx context.Context, projectID int64, scriptID string) (*types.Script, error)
	FindScriptsByScriptIDs(ctx context.Context, projectID int64, scriptIDs []string) ([]*types.Script, error)
	GetScriptContainerSnapshotByScriptID(ctx context.Context, scriptID int64) (*types.ScriptContainerSnapshot, error)
	CreateWorkflow(ctx context.Context, workflow *types.Workflow) error
	UpdateWorkflow(ctx context.Context, workflow *types.Workflow) error
	DeleteWorkflowByID(ctx context.Context, id int64) error
	CreateScript(ctx context.Context, script *types.Script) error
	UpdateScript(ctx context.Context, script *types.Script) error
	DeleteScriptByID(ctx context.Context, id int64) error
	ListWorkflowsByProjectID(ctx context.Context, projectID int64) ([]*types.Workflow, error)
}
