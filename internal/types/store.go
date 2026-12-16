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
	Origin    string `json:"origin" gorm:"type:varchar(255)"`
	// URL 字段已删除：store 不再保存「远程仓库地址」。
	// 发布到远程（PublishStoreRemote）只把地址写进 store 裸仓库的 git remote 配置，
	// 下载来源地址同样可以从 clone 生成的 origin remote 读回，因此地址不再落库，
	// 避免数据库与仓库真实配置两份状态漂移。
	// 需要展示时读 Remotes（由磁盘实时推导）。
	// Status    string `json:"status" gorm:"type:varchar(255);index"`
	// StorePath 是 StoreID 按当前 storage.base_dir 解析出的绝对目录（<base_dir>/store/<store_id>），
	// 只在响应里返回、不落库（gorm:"-"），避免 base_dir 迁移后库内路径失效。
	StorePath string `json:"store_path,omitempty" gorm:"-"`
	// Remotes 是 store 裸仓库上配置的远程仓库列表（github / gitee / origin ...），
	// 与 StorePath 一样只在响应里返回、不落库（gorm:"-"）：发布到远程时写入的是
	// store 仓库的 git remote 配置，读取侧统一通过 utils.ReadGitRemotes 实时推导。
	Remotes []utils.GitRemote `json:"remotes,omitempty" gorm:"-"`
	// Description 是 store 仓库 HEAD 提交里 workflow.json / script.json 记录的 description，
	// 与 StorePath / Remotes 一样只在响应里返回、不落库（gorm:"-"）：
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
}

func (t *Store) BeforeCreate(_ *gorm.DB) error {
	if t.ID == 0 {
		t.ID = utils.GenerateID()
	}
	return nil
}

// Dir 返回 store 裸仓库目录（<baseDir>/store/<store_id>）。
func (t *Store) Dir(baseDir string) string {
	if t == nil {
		return ""
	}
	baseDir = strings.TrimSpace(baseDir)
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
type StoreDownloadInput struct {
	URL       string
	StoreType string
	Name      string
	Origin    string
	Category  string
	Img       string
	Tags      any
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
	Remote   string
	UpToDate bool
}

func (Store) TableName() string {
	return "store"
}
