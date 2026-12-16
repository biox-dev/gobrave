package handler

import (
	"net/http"
	"os"
	"strings"
	"sync"

	"github.com/biox-dev/gobrave/internal/config"
	"github.com/biox-dev/gobrave/internal/errors"
	"github.com/biox-dev/gobrave/internal/exportcodec"
	"github.com/biox-dev/gobrave/internal/types"
	"github.com/biox-dev/gobrave/internal/types/interfaces"
	"github.com/biox-dev/gobrave/internal/utils"
	"github.com/gin-gonic/gin"
)

type StoreHandler struct {
	storeService interfaces.StoreService
	cfg          *config.Config
}

type storeByStoreIDQuery struct {
	StoreID string `form:"store_id" binding:"required"`
}

type storePageRequest struct {
	types.Pagination
	Query types.StorePageQuery `json:"query" binding:"required"`
}

type downloadStoreRequest struct {
	URL       string `json:"url" binding:"required"`
	StoreType string `json:"store_type"`
	Name      string `json:"name"`
	Origin    string `json:"origin"`
	Category  string `json:"category"`
	Img       string `json:"img"`
	Version   string `json:"version"`
	Message   string `json:"message"`
	Tags      any    `json:"tags"`
}

// reDownloadStoreRequest 是「检查更新」（/store/redownload）的入参。
//
// store 裸仓库上可以配置多个 remote（origin / github / gitee ...，见 utils.ReadGitRemotes），
// 因此要拉取哪个上游由 RemoteName 指定；为空时回退 origin（下载 store 时 clone 生成的默认上游），
// 与旧调用方（只传 id）保持兼容。
type reDownloadStoreRequest struct {
	ID         int64  `json:"id,string" binding:"required"`
	RemoteName string `json:"remote_name"`
}

func NewStoreHandler(storeService interfaces.StoreService, cfg *config.Config) *StoreHandler {
	return &StoreHandler{storeService: storeService, cfg: cfg}
}

func (h *StoreHandler) CreateStore(c *gin.Context) {
	if _, ok := getCurrentUserID(c); !ok {
		return
	}

	var req types.Store
	if err := c.ShouldBindJSON(&req); err != nil {
		c.Error(errors.NewValidationError("invalid request parameters").WithDetails(err.Error()))
		return
	}

	if err := h.storeService.CreateStore(c.Request.Context(), &req); err != nil {
		handleDataError(c, err, "failed to create store")
		return
	}

	c.JSON(http.StatusOK, req)
}

func (h *StoreHandler) GetStore(c *gin.Context) {
	if _, ok := getCurrentUserID(c); !ok {
		return
	}

	var req idQuery
	if err := c.ShouldBindQuery(&req); err != nil {
		c.Error(errors.NewValidationError("invalid query parameters").WithDetails(err.Error()))
		return
	}

	item, err := h.storeService.GetStoreByID(c.Request.Context(), req.ID)
	if err != nil {
		handleDataError(c, err, "failed to get store")
		return
	}

	fillStorePath(h.cfg, item)
	fillStoreDescription(h.cfg, item)
	fillStoreRemotes(h.cfg, item)

	c.JSON(http.StatusOK, item)
}

func (h *StoreHandler) GetStoreByStoreID(c *gin.Context) {
	if _, ok := getCurrentUserID(c); !ok {
		return
	}

	var req storeByStoreIDQuery
	if err := c.ShouldBindQuery(&req); err != nil {
		c.Error(errors.NewValidationError("invalid query parameters").WithDetails(err.Error()))
		return
	}

	item, err := h.storeService.GetStoreByStoreID(c.Request.Context(), req.StoreID)
	if err != nil {
		handleDataError(c, err, "failed to get store by store id")
		return
	}

	fillStorePath(h.cfg, item)
	fillStoreDescription(h.cfg, item)
	fillStoreRemotes(h.cfg, item)

	c.JSON(http.StatusOK, item)
}

func (h *StoreHandler) UpdateStore(c *gin.Context) {
	if _, ok := getCurrentUserID(c); !ok {
		return
	}

	var req types.Store
	if err := c.ShouldBindJSON(&req); err != nil {
		c.Error(errors.NewValidationError("invalid request parameters").WithDetails(err.Error()))
		return
	}
	if req.ID == 0 {
		c.Error(errors.NewValidationError("id is required"))
		return
	}

	if err := h.storeService.UpdateStore(c.Request.Context(), &req); err != nil {
		handleDataError(c, err, "failed to update store")
		return
	}

	c.JSON(http.StatusOK, gin.H{"message": "store updated successfully"})
}

func (h *StoreHandler) DeleteStore(c *gin.Context) {
	if _, ok := getCurrentUserID(c); !ok {
		return
	}

	var req idBody
	if err := c.ShouldBindJSON(&req); err != nil {
		c.Error(errors.NewValidationError("invalid request parameters").WithDetails(err.Error()))
		return
	}

	storeItem, err := h.storeService.GetStoreByID(c.Request.Context(), req.ID)
	if err != nil {
		handleDataError(c, err, "failed to get store")
		return
	}

	if storeItem != nil {
		storePath := resolveStoreDir(h.cfg, storeItem)
		if storePath != "" {
			storeRoot := utils.GetStoreDir(strings.TrimSpace(h.cfg.Storage.BaseDir))
			safePath, pathErr := utils.SafePathUnderBase(storeRoot, storePath)
			if pathErr != nil {
				c.Error(errors.NewValidationError("invalid store path").WithDetails(pathErr.Error()))
				return
			}

			if _, statErr := os.Stat(safePath); statErr == nil {
				if rmErr := os.RemoveAll(safePath); rmErr != nil {
					c.Error(errors.NewInternalServerError("failed to delete store directory").WithDetails(rmErr.Error()))
					return
				}
			} else if !os.IsNotExist(statErr) {
				c.Error(errors.NewInternalServerError("failed to inspect store directory").WithDetails(statErr.Error()))
				return
			}
		}
	}

	if err := h.storeService.DeleteStore(c.Request.Context(), req.ID); err != nil {
		handleDataError(c, err, "failed to delete store")
		return
	}

	c.JSON(http.StatusOK, gin.H{"message": "store deleted successfully"})
}

func (h *StoreHandler) ListStore(c *gin.Context) {
	if _, ok := getCurrentUserID(c); !ok {
		return
	}

	items, err := h.storeService.ListStore(c.Request.Context())
	if err != nil {
		handleDataError(c, err, "failed to list store")
		return
	}

	for _, item := range items {
		fillStorePath(h.cfg, item)
	}

	c.JSON(http.StatusOK, items)
}

func (h *StoreHandler) PageStore(c *gin.Context) {
	userID, ok := getCurrentUserID(c)
	if !ok {
		return
	}

	var req storePageRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.Error(errors.NewValidationError("invalid request parameters").WithDetails(err.Error()))
		return
	}
	if storeType := req.Query.GetStoreType(); storeType != "workflow" && storeType != "script" {
		c.Error(errors.NewValidationError("query.store_type must be workflow or script"))
		return
	}

	result, err := h.storeService.PageStore(c.Request.Context(), userID, &req.Pagination, &req.Query)
	if err != nil {
		handleDataError(c, err, "failed to page store")
		return
	}

	fillStorePathForPage(h.cfg, result)

	c.JSON(http.StatusOK, gin.H{
		"data":      result.Data,
		"total":     result.Total,
		"page":      result.Page,
		"page_size": result.PageSize,
	})
}

func (h *StoreHandler) DownloadStore(c *gin.Context) {
	if _, ok := getCurrentUserID(c); !ok {
		return
	}

	var req downloadStoreRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.Error(errors.NewValidationError("invalid request parameters").WithDetails(err.Error()))
		return
	}

	result, err := h.storeService.DownloadStore(c.Request.Context(), types.StoreDownloadInput{
		URL:       req.URL,
		StoreType: req.StoreType,
		Name:      req.Name,
		Origin:    req.Origin,
		Category:  req.Category,
		Img:       req.Img,
		Tags:      req.Tags,
	})
	if err != nil {
		c.Error(err)
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"store_id":  result.StoreID,
		"path":      result.Path,
		"path_name": result.PathName,
		"message":   "success",
	})
}

func (h *StoreHandler) ReDownloadStore(c *gin.Context) {
	if _, ok := getCurrentUserID(c); !ok {
		return
	}

	var req reDownloadStoreRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.Error(errors.NewValidationError("invalid request parameters").WithDetails(err.Error()))
		return
	}

	result, err := h.storeService.ReDownloadStore(c.Request.Context(), req.ID, req.RemoteName)
	if err != nil {
		c.Error(err)
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"store_id":   result.StoreID,
		"remote":     result.Remote,
		"up_to_date": result.UpToDate,
		"message":    "success",
	})
}

// repoPathFromGitURL 从 git 地址（ssh 或 http(s)）里取出 "<owner>/<repo>"。
//
// 下载 store 时用于派生单层目录标识（<owner>_<repo>）与默认展示名。
func repoPathFromGitURL(rawURL string) (string, error) {
	return utils.RepoPathFromGitURL(rawURL)
}

// resolveStoreDir 推导 store 的绝对目录：storage.base_dir/store/<path_name>。
//
// store 表不再保存绝对路径（Path 字段已删除），所有需要目录的位置都必须
// 经由这里从 PathName 解析，这样 base_dir 变更只需拷贝目录。
func resolveStoreDir(cfg *config.Config, item *types.Store) string {
	if item == nil || cfg == nil || cfg.Storage == nil {
		return ""
	}
	baseDir := strings.TrimSpace(cfg.Storage.BaseDir)
	pathName := strings.TrimSpace(item.PathName)
	if baseDir == "" || pathName == "" {
		return ""
	}
	return utils.GetWorkflowOrScriptStoreDir(baseDir, pathName)
}

// fillStorePath 把 store 的绝对目录写进响应用字段 store_path。
//
// 目录由 PathName 经 GetWorkflowOrScriptStoreDir 解析，不落库，
// 因此 base_dir 变更后返回结果自动跟着变。
func fillStorePath(cfg *config.Config, item *types.Store) {
	if item == nil {
		return
	}
	item.StorePath = resolveStoreDir(cfg, item)
}

// storePageFillConcurrency 是分页回填响应字段时的并发度。
//
// store_path 只做字符串拼接，description 则要为每条 store 打开一次 git 仓库读 HEAD 里的
// 导出文件（workflow.json / script.json）。页大小较大时顺序读会把 git IO 延迟叠加起来，
// 因此按固定并发度并行；上限取小值，避免一页几百条时把磁盘打满。
const storePageFillConcurrency = 8

// fillStorePathForPage 为分页结果里的每条 store 记录回填响应专属字段：
// store_path（由 PathName 推导）与 description（从 store 仓库 HEAD 的导出文件读取）。
//
// 两者都不落库，以磁盘上的 store 仓库为准；description 读取失败只让该条为空，
// 不影响整页响应（见 fillStoreDescription）。
func fillStorePathForPage(cfg *config.Config, result *types.PageResult) {
	if result == nil {
		return
	}
	dtos, ok := result.Data.([]*types.StoreDTO)
	if !ok {
		return
	}

	sem := make(chan struct{}, storePageFillConcurrency)
	var wg sync.WaitGroup
	for _, dto := range dtos {
		if dto == nil {
			continue
		}
		wg.Add(1)
		sem <- struct{}{}
		go func(item *types.Store) {
			defer wg.Done()
			defer func() { <-sem }()
			fillStorePath(cfg, item)
			fillStoreDescription(cfg, item)
		}(&dto.Store)
	}
	wg.Wait()
}

// fillStoreDescription 用 store 仓库 HEAD 提交里的导出文件回填 description（响应专属字段）。
//
// store 表没有 description 列：本地发布与远程下载的 store 都是裸仓库，组件元数据随
// workflow.json / script.json 一起提交在仓库里，因此这里直接读仓库内容，与 store_path
// 一样以磁盘为准，重新发布后自动跟着变。读取口径与 page_store 工具共用
// exportcodec.StoreDescription；目录缺失、文件不存在、JSON 损坏等情况一律为空，
// 不影响接口本身。
func fillStoreDescription(cfg *config.Config, item *types.Store) {
	if item == nil {
		return
	}
	item.Description = exportcodec.StoreDescription(resolveStoreDir(cfg, item), item.StoreType)
}

// fillStoreRemotes 把 store 裸仓库上配置的 git remote 列表写进响应的 remotes 字段。
//
// 与 store_path 一样是响应专属字段（gorm:"-"，不落库）：发布到远程只写仓库的 remote
// 配置，所以这里每次从磁盘实时读取，保证前端看到的 remote 与仓库真实状态一致。
func fillStoreRemotes(cfg *config.Config, item *types.Store) {
	if item == nil {
		return
	}
	item.Remotes = utils.ReadGitRemotes(resolveStoreDir(cfg, item))
}
