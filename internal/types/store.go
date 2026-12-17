package types

import (
	"strings"
	"time"

	"github.com/biox-dev/gobrave/internal/utils"
	"gorm.io/datatypes"
	"gorm.io/gorm"
)

type Store struct {
	ID int64 `json:"id,string" gorm:"primaryKey;autoIncrement"`

	// StoreID 是 store 的业务标识：workflow store 取 workflow_id，script store 取 script_id。
	StoreID string `json:"store_id" gorm:"column:store_id;type:varchar(255);index"`
	// workflow script
	StoreType string `json:"store_type" gorm:"type:varchar(255);index"`
	Name      string `json:"name" gorm:"type:varchar(255)"`
	// URL 字段已删除：store 不再保存「远程仓库地址」。
	// 约定每个 store 只有一个远程源：origin。下载源与发布目标共用该 remote，
	// 地址保存在 store 裸仓库的 git 配置里；需要展示时读 RemoteURL（由磁盘实时推导）。
	// Status    string `json:"status" gorm:"type:varchar(255);index"`
	// StorePath 是 StoreID 按当前 storage.base_dir 解析出的绝对目录（<base_dir>/store/<store_id>），
	// 只在响应里返回、不落库（gorm:"-"），避免 base_dir 迁移后库内路径失效。
	StorePath string `json:"store_path,omitempty" gorm:"-"`
	// RemoteURL 是 store 裸仓库唯一远程源（origin）的地址，
	// 与 StorePath 一样只在响应里返回、不落库（gorm:"-"），读取侧通过 utils.ReadStoreRemoteURL 实时推导。
	RemoteURL string `json:"remote_url,omitempty" gorm:"-"`
	// Description 是 store 仓库 HEAD 提交里 workflow.json / script.json 记录的 description，
	// 与 StorePath / RemoteURL 一样只在响应里返回、不落库（gorm:"-"）：
	// store 表没有该列，读取侧由 handler.fillStoreDescription 从仓库内容实时推导，
	// 重新发布后自动跟着变，避免数据库与仓库两份状态漂移。
	Description string         `json:"description" gorm:"-"`
	Category    string         `json:"category" gorm:"type:varchar(255);index"`
	Tags        datatypes.JSON `json:"tags" gorm:"type:json"`
	Img         string         `json:"img" gorm:"type:varchar(255)"`
	// PublishURLs datatypes.JSON `json:"publish_urls" gorm:"column:publish_urls;type:json"`
	Log string `json:"log" gorm:"type:longtext"`

	// Version string `json:"version" gorm:"type:varchar(255)"`
	// Message string `json:"message" gorm:"type:longtext"`

	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`

	// baseDir 是存储根目录（storage.base_dir）。它不是数据库列，由 repository
	// 在读取时注入；目录由它 + 本行的自身字段推导（见 Dir），
	// 因此 base_dir 变更只需拷贝目录，无需回写数据库。
	baseDir string
}

// SetBaseDir 注入存储根目录（storage.base_dir）。只由 repository 读取 / 写入后调用。
func (t *Store) SetBaseDir(baseDir string) {
	if t == nil {
		return
	}
	t.baseDir = strings.TrimSpace(baseDir)
}

// BaseDir 返回注入的存储根目录。
func (t *Store) BaseDir() string {
	if t == nil {
		return ""
	}
	return t.baseDir
}

func (t *Store) BeforeCreate(_ *gorm.DB) error {
	if t.ID == 0 {
		t.ID = utils.GenerateID()
	}
	return nil
}

// Dir 返回 store 裸仓库目录（<baseDir>/store/<store_id>）。
func (t *Store) Dir() string {
	if t == nil {
		return ""
	}
	baseDir := strings.TrimSpace(t.baseDir)
	storeID := strings.TrimSpace(t.StoreID)
	if baseDir == "" || storeID == "" {
		return ""
	}
	return utils.GetWorkflowOrScriptStoreDir(baseDir, storeID)
}

type StoreDTO struct {
	Store
	Installed   bool   `json:"installed"`
	InstalledID string `json:"installed_id,omitempty"`
}

// StoreDownloadInput 是从远程 git 仓库下载 store 的入参。
// 只需要 URL：store_type 与名称/分类/封面等元数据都从 clone 后的仓库内容自动识别。
type StoreDownloadInput struct {
	URL string
}

// StoreDownloadResult 是下载 store 的结果。
type StoreDownloadResult struct {
	// ID 是 store 表主键。
	ID int64
	// StoreID 是 store 业务标识（workflow_id / script_id）。
	StoreID string
	Path    string
}

// StoreReDownloadResult 是更新 store 的结果。
type StoreReDownloadResult struct {
	StoreID  int64
	UpToDate bool
}

// StorePublishRemoteInput 是把 store 发布到远程 git 仓库的入参。
//
// ID 与 StoreID 二选一：ID > 0 时按主键查 store，否则按 StoreID（workflow_id / script_id）查。
// URL 会被写成 store 裸仓库唯一远程源 origin 的地址，不落库。
type StorePublishRemoteInput struct {
	ID      int64
	StoreID string
	URL     string
}

// StorePublishRemoteResult 是把 store 推送到唯一远程源 origin 的结果。
type StorePublishRemoteResult struct {
	// ID 是 store 表主键，StoreID 是 store 业务标识（workflow_id / script_id）。
	ID      int64
	StoreID string
	URL     string
	Branch  string
	// Published 固定为 true；Pushed 表示本次真的推了新提交，UpToDate 表示远端已与本地一致。
	Published bool
	Pushed    bool
	UpToDate  bool
	Message   string
}

func (Store) TableName() string {
	return "store"
}
