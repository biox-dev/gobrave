package types

import (
	"path/filepath"
	"strings"
	"time"

	"github.com/biox-dev/gobrave/internal/utils"
	"gorm.io/datatypes"
	"gorm.io/gorm"
)

type Script struct {
	// ID                  uint      `json:"id" gorm:"primaryKey;autoIncrement"`
	ID        int64 `json:"id,string" gorm:"primaryKey;type:bigint;autoIncrement:false"`
	ProjectID int64 `json:"project_id,string" gorm:"column:project_id;type:bigint"`
	// SessionID 是创建该脚本的 Agent 会话；手动创建时为 0。
	SessionID     int64  `json:"session_id,string" gorm:"column:session_id;type:bigint;index"`
	ScriptID      string `json:"component_id" gorm:"column:component_id;type:varchar(255)"`
	InstallKey    string `json:"install_key" gorm:"type:varchar(255)"`
	ComponentType string `json:"component_type" gorm:"type:varchar(255)"`
	// Name 是组件名称。Go / JSON 侧统一叫 name（列名暂不改动，仍为 component_name），
	// 因此这里必须显式指定 column，避免 gorm 按字段名推导出 name 列。
	Name                string `json:"name" gorm:"column:component_name;type:varchar(255)"`
	Description         string `json:"description" gorm:"type:longtext"`
	ComponentIDs        string `json:"component_ids" gorm:"type:longtext"`
	Img                 string `json:"img" gorm:"type:varchar(255)"`
	ContainerTemplateID int64  `json:"container_template_id,string" gorm:"column:container_template_id;type:bigint"`
	// IOSchema            string `json:"io_schema" gorm:"column:io_schema;type:longtext"`
	Tags       string `json:"tags" gorm:"type:varchar(255)"`
	FileType   string `json:"file_type" gorm:"type:varchar(255)"`
	ScriptType string `json:"script_type" gorm:"type:varchar(255)"`
	Category   string `json:"category" gorm:"type:varchar(255);default:default"`
	// Content        string `json:"content" gorm:"type:text"`
	OrderIndex int `json:"order_index"`
	// URL                 string `json:"url" gorm:"column:url;type:varchar(255)"`

	// Version   string    `json:"version" gorm:"type:varchar(255)"`
	// Message   string    `json:"message" gorm:"type:longtext"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`

	// baseDir 是存储根目录（storage.base_dir）。它不是数据库列，由 repository
	// 在读取时注入；所有目录都由它 + 本行的自身字段推导（见 Dir），
	// 因此 base_dir 变更只需拷贝目录，无需回写数据库。
	baseDir string
}

// SetBaseDir 注入存储根目录（storage.base_dir）。只由 repository 读取 / 写入后调用。
func (t *Script) SetBaseDir(baseDir string) {
	if t == nil {
		return
	}
	t.baseDir = strings.TrimSpace(baseDir)
}

// BaseDir 返回注入的存储根目录。
func (t *Script) BaseDir() string {
	if t == nil {
		return ""
	}
	return t.baseDir
}

func (Script) TableName() string {
	return "pipeline_components"
}
func (t *Script) BeforeCreate(_ *gorm.DB) error {
	if t.ID == 0 {
		t.ID = utils.GenerateID()
	}
	return nil
}

// Dir 返回脚本目录（<base>/data/<project>/pipeline/script/<scriptID>）。
//
// 与 AnalysisNode.Dir 同构：除注入的 baseDir 外，其余输入全部是自身字段。
// 缺少 baseDir 或任一主键时返回空串，避免产生悬空的相对路径。
func (t *Script) Dir() string {
	if t == nil {
		return ""
	}
	baseDir := strings.TrimSpace(t.baseDir)
	if baseDir == "" || t.ProjectID <= 0 || strings.TrimSpace(t.ScriptID) == "" {
		return ""
	}
	return utils.GetScriptFileDir(baseDir, t.ProjectID, t.ScriptID)
}

// MainFileName 返回脚本主文件名（main.R / main.py / main.sh / main.ipynb / main.qmd），
// 由脚本类型决定。需要绝对路径时用 MainFile。
func (t *Script) MainFileName() string {
	if t == nil {
		return ""
	}
	return utils.ScriptMainFileName(t.ScriptType)
}

// MainFile 返回脚本主文件的绝对路径。
func (t *Script) MainFile() string {
	dir, name := t.Dir(), t.MainFileName()
	if dir == "" || name == "" {
		return ""
	}
	return filepath.Join(dir, name)
}

// IOSchemaFile 返回脚本目录下 io_schema.json 的绝对路径。
func (t *Script) IOSchemaFile() string {
	dir := t.Dir()
	if dir == "" {
		return ""
	}
	return filepath.Join(dir, utils.IOSchemaFileName)
}

// ReadmeFile 返回脚本目录下 README.md 的绝对路径。
func (t *Script) ReadmeFile() string {
	dir := t.Dir()
	if dir == "" {
		return ""
	}
	return filepath.Join(dir, utils.ReadmeFileName)
}

type Workflow struct {
	// ID                 uint           `json:"id" gorm:"primaryKey;autoIncrement"`
	ID        int64 `json:"id,string" gorm:"primaryKey;type:bigint;autoIncrement:false"`
	ProjectID int64 `json:"project_id,string" gorm:"column:project_id;type:bigint"`
	// SessionID 是创建该工作流的 Agent 会话；手动创建时为 0。
	SessionID int64          `json:"session_id,string" gorm:"column:session_id;type:bigint;index"`
	Name      string         `json:"name" gorm:"type:varchar(255)"`
	Img       string         `json:"img" gorm:"type:varchar(255)"`
	Tags      datatypes.JSON `json:"tags" gorm:"type:json"`
	// URL                string         `json:"url" gorm:"column:url;type:varchar(255)"`
	Category    string `json:"category" gorm:"type:varchar(255);default:default"`
	Description string `json:"description" gorm:"type:longtext"`
	Prompt      string `json:"prompt" gorm:"type:longtext"`
	// DagDefinition      string         `json:"dag_definition" gorm:"column:dag_definition;type:longtext"`
	WorkflowID         string         `json:"workflow_id" gorm:"column:relation_id;type:varchar(255)"`
	RelationType       string         `json:"relation_type" gorm:"type:varchar(255)"`
	InstallKey         string         `json:"install_key" gorm:"type:varchar(255)"`
	ModuleID           string         `json:"component_id" gorm:"column:component_id;type:varchar(255)"`
	ContainerID        string         `json:"container_id" gorm:"type:varchar(255)"`
	ParentComponentID  string         `json:"parent_component_id" gorm:"type:varchar(255)"`
	InputComponentIDs  datatypes.JSON `json:"input_component_ids" gorm:"type:json"`
	OutputComponentIDs datatypes.JSON `json:"output_component_ids" gorm:"type:json"`
	OrderIndex         int            `json:"order_index"`
	// Version            string         `json:"version" gorm:"type:varchar(255)"`
	// Message   string    `json:"message" gorm:"type:longtext"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`

	// baseDir 是存储根目录（storage.base_dir）。它不是数据库列，由 repository
	// 在读取时注入；所有目录都由它 + 本行的自身字段推导（见 Dir），
	// 因此 base_dir 变更只需拷贝目录，无需回写数据库。
	baseDir string
}

// SetBaseDir 注入存储根目录（storage.base_dir）。只由 repository 读取 / 写入后调用。
func (t *Workflow) SetBaseDir(baseDir string) {
	if t == nil {
		return
	}
	t.baseDir = strings.TrimSpace(baseDir)
}

// BaseDir 返回注入的存储根目录。
func (t *Workflow) BaseDir() string {
	if t == nil {
		return ""
	}
	return t.baseDir
}

func (t *Workflow) BeforeCreate(_ *gorm.DB) error {
	if t.ID == 0 {
		t.ID = utils.GenerateID()
	}
	return nil
}
func (Workflow) TableName() string {
	return "pipeline_components_relation"
}

// Dir 返回工作流目录（<base>/data/<project>/pipeline/workflow/<workflowID>）。
//
// 缺少 baseDir 或任一主键时返回空串，避免产生悬空的相对路径。
func (t *Workflow) Dir() string {
	if t == nil {
		return ""
	}
	baseDir := strings.TrimSpace(t.baseDir)
	if baseDir == "" || t.ProjectID <= 0 || strings.TrimSpace(t.WorkflowID) == "" {
		return ""
	}
	return utils.GetWorkflowFileDir(baseDir, t.ProjectID, t.WorkflowID)
}

// DagDefinitionFile 返回工作流目录下 dag_definition.json 的绝对路径。
func (t *Workflow) DagDefinitionFile() string {
	dir := t.Dir()
	if dir == "" {
		return ""
	}
	return filepath.Join(dir, utils.DagDefinitionFileName)
}

// ReadmeFile 返回工作流目录下 README.md 的绝对路径。
func (t *Workflow) ReadmeFile() string {
	dir := t.Dir()
	if dir == "" {
		return ""
	}
	return filepath.Join(dir, utils.ReadmeFileName)
}

// ScriptContainerSnapshot is a read model for analysis node visualization.
// It flattens script -> container template definition/spec via SQL join.
// ContainerID is the go_container_template_definition primary key (the id scripts bind to);
// the full image name lives on the definition itself, so there is no separate image table here.
type ScriptContainerSnapshot struct {
	ScriptID      string `json:"script_id" gorm:"column:script_id"`
	ContainerID   int64  `json:"container_id,string" gorm:"column:container_id"`
	ContainerName string `json:"container_name" gorm:"column:container_name"`
	ImageName     string `json:"image_name" gorm:"column:image_name"`
}

// WorkflowScriptRef 是 workflow 引用的脚本的轻量引用。
//
// 只用于写侧（Codec.WriteWorkflowFiles）定位脚本目录、快照脚本并生成
// script/<scriptID>/script.json，不写入 workflow.json。
type WorkflowScriptRef struct {
	// ID 是 script 表主键（int64），用于生成 script.json。
	ID int64
	// ScriptID 是脚本业务 ID（component_id），用于定位脚本目录与快照目录。
	ScriptID string
}

type WorkflowJSONExportResponse struct {
	// Version 是导出文件格式版本（取值见 internal/exportcodec，如 exportcodec.VersionV1），
	// 写入 workflow.json 顶层；安装侧（InstallWorkflow）据此路由到对应版本的 Codec。
	Version string `json:"version"`
	// WorkflowID 是 workflow 业务 ID（relation_id）。
	WorkflowID string `json:"workflow_id"`
	// Workflow 是 workflow 表记录导出（不含 dag_definition 等运行期文件内容）。
	Workflow map[string]any `json:"workflow"`
	// Scripts 是 workflow 引用的脚本列表，仅写侧导出脚本快照时使用，不写入 workflow.json：
	// scripts / container_template_specs / container_template_definitions / dag_definition
	// 均由脚本目录（script/<scriptID>/script.json）与 workflow 目录文件承载。
	Scripts []WorkflowScriptRef `json:"-"`
}

type WorkflowVersion struct {
	// ID                 int64          `json:"id,string"`
	// ProjectID          int64          `json:"project_id,string"`
	// Name               string         `json:"name"`
	// Img                string         `json:"img"`
	// Tags               datatypes.JSON `json:"tags"`
	// URL                string         `json:"url"`
	// Category           string         `json:"category"`
	// Description        string         `json:"description"`
	// Prompt             string         `json:"prompt"`
	// DagDefinition      string         `json:"dag_definition"`
	// WorkflowID         string         `json:"relation_id"`
	// RelationType       string         `json:"relation_type"`
	// InstallKey         string         `json:"install_key"`
	// ModuleID           string         `json:"component_id"`
	// ContainerID        string         `json:"container_id"`
	// ParentComponentID  string         `json:"parent_component_id"`
	// InputComponentIDs  datatypes.JSON `json:"input_component_ids"`
	// OutputComponentIDs datatypes.JSON `json:"output_component_ids"`
	// OrderIndex         int            `json:"order_index"`
	// Version            string         `json:"version"`
	// UpdateInfo         string         `json:"update_info"`
	// CreatedAt          time.Time      `json:"created_at"`
	// UpdatedAt          time.Time      `json:"updated_at"`
	Workflow
	StorePath string `json:"store_path"`
	// WorkflowPath 是工作流目录（与 Workflow.Dir 同口径），不是某个具体文件。
	WorkflowPath string `json:"workflow_path"`
	// DagDefinition 实时读取自工作流目录的 dag_definition.json（不再是数据库字段）。
	// 用于工作流可视化编辑与 DAG 运行时编译（见 GetWorkflowVisByWorkflowID / SaveWorkflow）。
	// 工作流级 inputs 也声明在其中（dag_definition.inputs），不再有独立的 io_schema.json。
	DagDefinition string `json:"dag_definition"`
	// StoreURL     string `json:"store_url"`
	// StoreMessage string `json:"store_message"`
	// StoreVersion string `json:"store_version"`
	// GitState 由磁盘上的 git 元数据实时推导（不落库）：
	// has_local_changes=true 表示本地有未发布改动，
	// has_store_changes=true 表示 store 有本地未同步的提交。
	GitState *utils.GitSyncState `json:"git_state,omitempty"`
}

type ScriptVersion struct {
	Script
	// StoreVersion string `json:"store_version"`
	StorePath string `json:"store_path"`
	// ScriptPath 是脚本目录（不是主文件路径），前端用作标题与定位；
	// 主文件 / io_schema.json / README.md 的完整路径见
	// Script.MainFile / Script.IOSchemaFile / Script.ReadmeFile。
	ScriptPath string `json:"script_path"`
	// IOSchema 实时读取自脚本目录的 io_schema.json（不再是数据库字段）。
	IOSchema string `json:"io_schema"`
	// StoreURL string `json:"store_url"`
	// StoreMessage string `json:"store_message"`
	// GitState 由磁盘上的 git 元数据实时推导（不落库）：
	// has_local_changes=true 表示本地有未发布改动，
	// has_store_changes=true 表示 store 有本地未同步的提交。
	GitState *utils.GitSyncState `json:"git_state,omitempty"`
}

// WorkflowDetail 是工作流详情读取结果，由 WorkflowService.GetWorkflowDetail 统一装配。
//
// HTTP GetWorkflowById 与 Agent get_workflow 共用：落库记录、目录文件内容、
// store 路径与远程源地址、git 同步状态都在 service 层一次算好，避免多处重复读盘与推导路径。
type WorkflowDetail struct {
	Workflow *Workflow
	// StorePath 是 store 裸仓库目录（<base_dir>/store/<workflow_id>）。
	StorePath string
	// WorkflowPath 是工作流目录（dag_definition.json / README.md 所在目录）。
	WorkflowPath string
	// DagDefinition 是 dag_definition.json 的原始文本（文件不存在时为空）。
	DagDefinition string
	// ReadmeContent 是 README.md 正文（文件不存在时为空）。
	ReadmeContent string
	// StoreRemoteURL 是 store 裸仓库唯一远程源 origin 的地址（未发布或未配置远程源时为空）。
	StoreRemoteURL string
	// GitState 是本地工作流目录与 store 裸仓库的同步状态（含 remote_url）。
	GitState utils.GitSyncState
}

// ScriptDetail 是脚本详情读取结果，由 WorkflowService.GetScriptDetail 统一装配。
//
// 与 WorkflowDetail 同理：HTTP GetScriptById 与 Agent get_script 共用。
type ScriptDetail struct {
	Script *Script
	// StorePath 是 store 裸仓库目录（<base_dir>/store/<script_id>）。
	StorePath string
	// ScriptPath 是脚本目录（主文件 / io_schema.json / README.md 所在目录）。
	ScriptPath string
	// IOSchema 是 io_schema.json 的原始文本（文件不存在时为空）。
	IOSchema string
	// ReadmeContent 是 README.md 正文（文件不存在时为空）。
	ReadmeContent string
	// StoreRemoteURL 是 store 裸仓库唯一远程源 origin 的地址（未发布或未配置远程源时为空）。
	StoreRemoteURL string
	// GitState 是本地脚本目录与 store 裸仓库的同步状态（含 remote_url）。
	GitState utils.GitSyncState
}

type ScriptJSONExportResponse struct {
	// Version 是导出文件格式版本（取值见 internal/exportcodec，如 exportcodec.VersionV1），
	// 写入 script.json 顶层；安装侧（InstallScript）据此路由到对应版本的 Codec。
	// 历史产物没有该字段，反序列化后为空字符串。
	Version  string         `json:"version"`
	ScriptID string         `json:"script_id"`
	Script   map[string]any `json:"script"`
	// 容器资产与 workflow.json 完全一致：两个按主键去重的平铺列表。
	// 脚本的 container_template_id 引用的是绑定行主键，绑定行通过 spec_id 引用运行配置，
	// 镜像名与拉取策略直接挂在绑定行上。两者均不含时间字段。
	ContainerTemplateSpecs       []ContainerTemplateSpec       `json:"container_template_specs,omitempty"`
	ContainerTemplateDefinitions []ContainerTemplateDefinition `json:"container_template_definitions,omitempty"`
}
