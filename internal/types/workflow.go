package types

import (
	"time"

	"github.com/biox-dev/gobrave/internal/utils"
	"gorm.io/datatypes"
	"gorm.io/gorm"
)

type Script struct {
	// ID                  uint      `json:"id" gorm:"primaryKey;autoIncrement"`
	ID        int64 `json:"id,string" gorm:"primaryKey;type:bigint;autoIncrement:false"`
	StoreID   int64 `json:"store_id,string" gorm:"column:store_id;type:bigint"`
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
func (t *Script) Dir(baseDir string) string {
	return utils.GetScriptFileDir(baseDir, t.ProjectID, t.ScriptID)
}

// MainFileName 返回脚本主文件名（main.R / main.py / main.sh / main.ipynb / main.qmd），
// 由脚本类型决定。需要绝对路径时用 MainFile。
func (t *Script) MainFileName() string {
	return utils.ScriptMainFileName(t.ScriptType)
}

// MainFile 返回脚本主文件的绝对路径。
func (t *Script) MainFile(baseDir string) string {
	return utils.ScriptMainFilePath(baseDir, t.ProjectID, t.ScriptType, t.ScriptID)
}

// IOSchemaFile 返回脚本目录下 io_schema.json 的绝对路径。
func (t *Script) IOSchemaFile(baseDir string) string {
	return utils.ScriptIOSchemaPath(baseDir, t.ProjectID, t.ScriptID)
}

// ReadmeFile 返回脚本目录下 README.md 的绝对路径。
func (t *Script) ReadmeFile(baseDir string) string {
	return utils.ScriptReadmePath(baseDir, t.ProjectID, t.ScriptID)
}

type Workflow struct {
	// ID                 uint           `json:"id" gorm:"primaryKey;autoIncrement"`
	ID        int64 `json:"id,string" gorm:"primaryKey;type:bigint;autoIncrement:false"`
	ProjectID int64 `json:"project_id,string" gorm:"column:project_id;type:bigint"`
	// SessionID 是创建该工作流的 Agent 会话；手动创建时为 0。
	SessionID int64          `json:"session_id,string" gorm:"column:session_id;type:bigint;index"`
	StoreID   int64          `json:"store_id,string" gorm:"column:store_id;type:bigint"`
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
func (t *Workflow) Dir(baseDir string) string {
	return utils.GetWorkflowFileDir(baseDir, t.ProjectID, t.WorkflowID)
}

// DagDefinitionFile 返回工作流目录下 dag_definition.json 的绝对路径。
func (t *Workflow) DagDefinitionFile(baseDir string) string {
	return utils.WorkflowDagDefinitionPath(baseDir, t.ProjectID, t.WorkflowID)
}

// IOSchemaFile 返回工作流目录下 io_schema.json 的绝对路径。
func (t *Workflow) IOSchemaFile(baseDir string) string {
	return utils.WorkflowIOSchemaPath(baseDir, t.ProjectID, t.WorkflowID)
}

// ReadmeFile 返回工作流目录下 README.md 的绝对路径。
func (t *Workflow) ReadmeFile(baseDir string) string {
	return utils.WorkflowReadmePath(baseDir, t.ProjectID, t.WorkflowID)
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

type WorkflowJSONExportResponse struct {
	// Version 是导出文件格式版本（取值见 internal/exportcodec，如 exportcodec.VersionV1），
	// 写入 workflow.json 顶层；安装侧（InstallWorkflow）据此路由到对应版本的 Codec。
	// 历史产物没有该字段，反序列化后为空字符串。
	Version string `json:"version"`
	// Path               string           `json:"path"`
	WorkflowID string           `json:"workflow_id"`
	Workflow   map[string]any   `json:"workflow"`
	Scripts    []map[string]any `json:"scripts"`
	// 容器资产是两个按主键去重的平铺列表，与 script.json 完全一致。
	// ContainerTemplateSpecs 是运行配置（definition.spec_id 指向它）；
	// ContainerTemplateDefinitions 是绑定行（主键即脚本 container_template_id，
	// 镜像名与拉取策略直接挂在绑定行上）。两者均不含时间字段。
	ContainerTemplateSpecs       []ContainerTemplateSpec       `json:"container_template_specs"`
	ContainerTemplateDefinitions []ContainerTemplateDefinition `json:"container_template_definitions"`
}

type WorkflowVersion struct {
	// ID                 int64          `json:"id,string"`
	// ProjectID          int64          `json:"project_id,string"`
	// StoreID            int64          `json:"store_id,string"`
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
	DagDefinition string `json:"dag_definition"`
	// IOSchema 实时读取自工作流目录的 io_schema.json（不再是数据库字段）。
	// 工作流级 inputs 用于运行工作流时生成 formJson（见 GetFormJSONByWorkflowID）。
	IOSchema string `json:"io_schema"`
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
