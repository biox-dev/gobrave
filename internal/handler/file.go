package handler

import (
	stderrs "errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	agenttypes "github.com/biox-dev/gobrave/internal/agent/types"
	agentinterfaces "github.com/biox-dev/gobrave/internal/agent/types/interface"
	"github.com/biox-dev/gobrave/internal/config"
	appErrors "github.com/biox-dev/gobrave/internal/errors"
	"github.com/biox-dev/gobrave/internal/types"
	"github.com/biox-dev/gobrave/internal/types/interfaces"
	"github.com/biox-dev/gobrave/internal/utils"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

type FileHandler struct {
	cfg            *config.Config
	projectService interfaces.ProjectService
	sessions       agentinterfaces.SessionService
	dataService    interfaces.DataService
	fileService    interfaces.FileContentService
}

func NewFileHandler(
	cfg *config.Config,
	projectService interfaces.ProjectService,
	sessions agentinterfaces.SessionService,
	dataService interfaces.DataService,
	fileService interfaces.FileContentService,
) *FileHandler {
	return &FileHandler{
		cfg:            cfg,
		projectService: projectService,
		sessions:       sessions,
		dataService:    dataService,
		fileService:    fileService,
	}
}

type fileItem struct {
	Name     string `json:"name"`
	IsDir    bool   `json:"is_dir"`
	Size     *int64 `json:"size"`
	Modified int64  `json:"modified"`
	URL      string `json:"url"`
}

type listSessionDirResponse struct {
	Items     []fileItem `json:"items"`
	Dir       string     `json:"dir"`
	UrlPrefix string     `json:"url_prefix"`
	Total     int        `json:"total"`
	Page      int        `json:"page"`
	Limit     int        `json:"limit"`
}

// ListSessionDir 列出某个 Agent 会话工作目录（Session.WorkingDir）下的资源。
//
// 必须传 session_id：后端按会话所属项目做成员校验，并统一从 Session.EnsureWorkingDir
// 推导根目录（<base>/data/<projectID>/sessions/<sessionID>）。
func (h *FileHandler) ListSessionDir(c *gin.Context) {
	userID, ok := getCurrentUserID(c)
	if !ok {
		return
	}

	sessionID := strings.TrimSpace(c.Query("session_id"))
	if sessionID == "" {
		c.Error(appErrors.NewValidationError("session_id is required"))
		return
	}

	resolved, err := h.resolveRootDir(c, userID, "", sessionID)
	if err != nil {
		c.Error(err)
		return
	}
	rootDir := resolved.rootDir
	prefix := resolved.prefix

	relPath, err := sanitizeRelativePath(c.DefaultQuery("path", ""))
	if err != nil {
		c.Error(appErrors.NewValidationError("invalid path").WithDetails(err.Error()))
		return
	}

	targetDir, currentPath, err := resolvePathUnderRoot(rootDir, relPath)
	if err != nil {
		c.Error(appErrors.NewValidationError("invalid path").WithDetails(err.Error()))
		return
	}

	if err := ensureDirExists(targetDir, rootDir); err != nil {
		c.Error(err)
		return
	}

	keyword := strings.ToLower(strings.TrimSpace(c.DefaultQuery("keyword", "")))
	page := parsePositiveInt(c.DefaultQuery("page", "1"), 1)
	limit := parsePositiveInt(c.DefaultQuery("limit", "20"), 20)
	if limit > 200 {
		limit = 200
	}

	entries, err := os.ReadDir(targetDir)
	if err != nil {
		c.Error(appErrors.NewInternalServerError("failed to read directory").WithDetails(err.Error()))
		return
	}

	items := make([]fileItem, 0, len(entries))
	for _, entry := range entries {
		name := entry.Name()
		if keyword != "" && !strings.Contains(strings.ToLower(name), keyword) {
			continue
		}

		info, statErr := entry.Info()
		if statErr != nil {
			continue
		}

		var size *int64
		if !entry.IsDir() {
			s := info.Size()
			size = &s
		}

		itemURL := joinURLPath(prefix, currentPath, name)

		items = append(items, fileItem{
			Name:     name,
			IsDir:    entry.IsDir(),
			Size:     size,
			Modified: info.ModTime().Unix(),
			URL:      itemURL,
		})
	}

	sort.Slice(items, func(i, j int) bool {
		if items[i].IsDir != items[j].IsDir {
			return items[i].IsDir
		}
		return strings.ToLower(items[i].Name) < strings.ToLower(items[j].Name)
	})

	total := len(items)
	start := (page - 1) * limit
	if start > total {
		start = total
	}
	end := start + limit
	if end > total {
		end = total
	}

	c.JSON(http.StatusOK, listSessionDirResponse{
		Items:     items[start:end],
		Dir:       currentPath,
		UrlPrefix: prefix,
		Total:     total,
		Page:      page,
		Limit:     limit,
	})
}

type previewFileByFileIDQuery struct {
	// ID is the go_file primary key (go_file.id).
	ID int64 `form:"id" binding:"required"`
	// Limit caps how many rows (table) / lines (text) are returned so a large
	// file does not have to be rendered in full. <= 0 keeps the service default.
	Limit int `form:"limit"`
}

// previewFileMaxLimit 是预览接口客户端可请求的最大行数：与服务默认值
// （fileContentService 的 filePreviewDefaultRows = 2000）保持一致，避免一次
// 预览返回过多内容。
const previewFileMaxLimit = 2000

// PreviewFileByFileID godoc
// @Summary      根据文件ID读取文件预览
// @Description  根据 go_file 主键 ID 查找文件 path，优先用 go_file.format（为空时回退到 path 后缀）确定格式并返回可直接渲染的预览内容：
// @Description  表格（csv/tsv，xlsx 转 TSV）返回分隔文本由前端解析，fasta/gff 等返回原始文本，
// @Description  gz/rds 等二进制格式返回不能预览的提示；path 为目录时返回目录树（kind=tree，tree 字段）供前端渲染文件树；
// @Description  图片（png/jpg/jpeg/gif/bmp/webp/avif/ico/tif/tiff）与 pdf 返回 kind=image/pdf，原始字节由 /file/preview/raw 提供。
// @Tags         文件
// @Produce      json
// @Param        id       query     integer  true   "文件主键 ID"
// @Param        limit    query     integer  false  "返回的最大行数（表格行 / 文本行），≤ 0 时用服务默认值（2000 行）"
// @Success      200      {object}  interfaces.FilePreviewResult
// @Failure      400      {object}  appErrors.AppError
// @Failure      401      {object}  appErrors.AppError
// @Failure      404      {object}  appErrors.AppError
// @Failure      500      {object}  appErrors.AppError
// @Security     Bearer
// @Router       /file/preview [get]
func (h *FileHandler) PreviewFileByFileID(c *gin.Context) {
	if _, ok := getCurrentUserID(c); !ok {
		return
	}

	var req previewFileByFileIDQuery
	if err := c.ShouldBindQuery(&req); err != nil {
		c.Error(appErrors.NewValidationError("invalid query parameters").WithDetails(err.Error()))
		return
	}

	file, err := h.dataService.GetFileByID(c.Request.Context(), req.ID)
	if err != nil {
		c.Error(appErrors.NewNotFoundError("file not found").WithDetails(err.Error()))
		return
	}

	// limit 只做上限裁剪：未传 / 非正数时保持服务默认行为。
	limit := req.Limit
	if limit < 0 {
		limit = 0
	}
	if limit > previewFileMaxLimit {
		limit = previewFileMaxLimit
	}

	// 文件格式优先取 go_file.format（导入 / 建文件时记录），前端不再传递 format；
	// format 为空时由 FileContentService 回退到路径后缀推断。
	result, err := h.fileService.ReadFileContent(c.Request.Context(), interfaces.FileContentInput{
		FilePath: file.Path,
		Format:   file.Format,
		Limit:    limit,
	})
	if err != nil {
		switch {
		case stderrs.Is(err, os.ErrNotExist):
			c.Error(appErrors.NewNotFoundError("file not found").WithDetails(err.Error()))
		default:
			c.Error(appErrors.NewInternalServerError("failed to read file preview").WithDetails(err.Error()))
		}
		return
	}

	result.File = file

	c.JSON(http.StatusOK, result)
}

type previewFileRawQuery struct {
	// ID is the go_file primary key (go_file.id).
	ID int64 `form:"id" binding:"required"`
}

// PreviewFileRawByFileID godoc
// @Summary      根据文件ID读取原始文件流（图片 / PDF 内联预览）
// @Description  当 go_file.format 为图片（png/jpg/jpeg/gif/bmp/webp/avif/ico/tif/tiff）或 pdf 时，
// @Description  返回带 Content-Type 与 inline Content-Disposition 的原始字节流，供前端 <img> / <iframe> 直接渲染。
// @Description  其它格式一律拒绝，避免把 HTML/脚本等可执行内容以同源方式回传。
// @Tags         文件
// @Produce      application/octet-stream
// @Param        id   query  integer  true  "文件主键 ID"
// @Success      200  {file}  binary  "文件流（图片或 PDF）"
// @Failure      400  {object}  appErrors.AppError
// @Failure      401  {object}  appErrors.AppError
// @Failure      404  {object}  appErrors.AppError
// @Failure      500  {object}  appErrors.AppError
// @Security     Bearer
// @Router       /file/preview/raw [get]
func (h *FileHandler) PreviewFileRawByFileID(c *gin.Context) {
	if _, ok := getCurrentUserID(c); !ok {
		return
	}

	var req previewFileRawQuery
	if err := c.ShouldBindQuery(&req); err != nil {
		c.Error(appErrors.NewValidationError("invalid query parameters").WithDetails(err.Error()))
		return
	}

	file, err := h.dataService.GetFileByID(c.Request.Context(), req.ID)
	if err != nil {
		c.Error(appErrors.NewNotFoundError("file not found").WithDetails(err.Error()))
		return
	}

	// 只有白名单里的图片 / PDF 才能内联返回（浏览器直接渲染），
	// 其它格式走 /file/preview 的 JSON 预览。
	format := strings.TrimSpace(strings.ToLower(strings.TrimPrefix(strings.TrimSpace(file.Format), ".")))
	if format == "" {
		format = strings.ToLower(strings.TrimPrefix(filepath.Ext(file.Path), "."))
	}
	_, contentType, ok := interfaces.FilePreviewMediaForFormat(format)
	if !ok {
		c.Error(appErrors.NewValidationError("file format is not previewable inline").WithDetails(format))
		return
	}

	baseDir := ""
	if h.cfg != nil && h.cfg.Storage != nil {
		baseDir = strings.TrimSpace(h.cfg.Storage.BaseDir)
	}
	if baseDir == "" {
		c.Error(appErrors.NewInternalServerError("storage base dir is not configured"))
		return
	}
	filePath := strings.TrimSpace(file.Path)
	if filePath == "" {
		c.Error(appErrors.NewValidationError("file path is empty"))
		return
	}
	if !filepath.IsAbs(filePath) {
		filePath = filepath.Join(baseDir, filePath)
	}
	resolvedPath, err := utils.SafePathUnderBase(baseDir, filePath)
	if err != nil {
		c.Error(appErrors.NewValidationError("invalid file path").WithDetails(err.Error()))
		return
	}

	info, err := os.Stat(resolvedPath)
	if err != nil {
		if stderrs.Is(err, os.ErrNotExist) {
			c.Error(appErrors.NewNotFoundError("file not found").WithDetails(err.Error()))
			return
		}
		c.Error(appErrors.NewInternalServerError("failed to access file").WithDetails(err.Error()))
		return
	}
	if info.IsDir() {
		c.Error(appErrors.NewValidationError("path is a directory"))
		return
	}

	disposition := mime.FormatMediaType("inline", map[string]string{"filename": filepath.Base(resolvedPath)})
	if disposition == "" {
		disposition = "inline"
	}
	c.Header("Content-Type", contentType)
	c.Header("Content-Disposition", disposition)
	// 只信任白名单 MIME，禁止浏览器嗅探成其它可执行类型。
	c.Header("X-Content-Type-Options", "nosniff")
	// 文件内容可能被覆盖，只做短缓存，避免切标签/刷新时重复读大文件。
	c.Header("Cache-Control", "private, max-age=60")
	c.File(resolvedPath)
}

type createDirRequest struct {
	Path      string `json:"path"`
	Type      string `json:"type"`
	SessionID string `json:"session_id"`
}

func (h *FileHandler) CreateDir(c *gin.Context) {
	userID, ok := getCurrentUserID(c)
	if !ok {
		return
	}

	var req createDirRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.Error(appErrors.NewValidationError("invalid request parameters").WithDetails(err.Error()))
		return
	}

	resolved, err := h.resolveRootDir(c, userID, req.Type, req.SessionID)
	if err != nil {
		c.Error(err)
		return
	}
	rootDir := resolved.rootDir

	relPath, err := sanitizeRelativePath(req.Path)
	if err != nil {
		c.Error(appErrors.NewValidationError("invalid path").WithDetails(err.Error()))
		return
	}

	targetDir, currentPath, err := resolvePathUnderRoot(rootDir, relPath)
	if err != nil {
		c.Error(appErrors.NewValidationError("invalid path").WithDetails(err.Error()))
		return
	}

	if err := os.MkdirAll(targetDir, 0o755); err != nil {
		c.Error(appErrors.NewInternalServerError("failed to create directory").WithDetails(err.Error()))
		return
	}

	c.JSON(http.StatusOK, gin.H{"path": currentPath})
}

type createFileRequest struct {
	Path      string `json:"path"`
	Name      string `json:"name" binding:"required"`
	Content   string `json:"content"`
	Overwrite bool   `json:"overwrite"`
	Type      string `json:"type"`
	SessionID string `json:"session_id"`
}

func (h *FileHandler) CreateFile(c *gin.Context) {
	userID, ok := getCurrentUserID(c)
	if !ok {
		return
	}

	var req createFileRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.Error(appErrors.NewValidationError("invalid request parameters").WithDetails(err.Error()))
		return
	}

	resolved, err := h.resolveRootDir(c, userID, req.Type, req.SessionID)
	if err != nil {
		c.Error(err)
		return
	}
	rootDir := resolved.rootDir

	relPath, err := sanitizeRelativePath(req.Path)
	if err != nil {
		c.Error(appErrors.NewValidationError("invalid path").WithDetails(err.Error()))
		return
	}
	dirPath, _, err := resolvePathUnderRoot(rootDir, relPath)
	if err != nil {
		c.Error(appErrors.NewValidationError("invalid path").WithDetails(err.Error()))
		return
	}

	fileName, err := utils.SafeFileName(req.Name)
	if err != nil {
		c.Error(appErrors.NewValidationError("invalid file name").WithDetails(err.Error()))
		return
	}

	targetPath, err := utils.SafePathUnderBase(rootDir, filepath.Join(dirPath, fileName))
	if err != nil {
		c.Error(appErrors.NewValidationError("invalid target path").WithDetails(err.Error()))
		return
	}

	if _, err := os.Stat(targetPath); err == nil && !req.Overwrite {
		c.Error(appErrors.NewBadRequestError("file already exists"))
		return
	}

	if err := os.MkdirAll(filepath.Dir(targetPath), 0o755); err != nil {
		c.Error(appErrors.NewInternalServerError("failed to create parent directory").WithDetails(err.Error()))
		return
	}

	if err := os.WriteFile(targetPath, []byte(req.Content), 0o644); err != nil {
		c.Error(appErrors.NewInternalServerError("failed to create file").WithDetails(err.Error()))
		return
	}

	c.JSON(http.StatusOK, gin.H{"path": filepath.ToSlash(filepath.Join("/", relPath, fileName))})
}

type moveFileRequest struct {
	SourcePath string `json:"source_path" binding:"required"`
	TargetPath string `json:"target_path" binding:"required"`
	Overwrite  bool   `json:"overwrite"`
	Type       string `json:"type"`
	SessionID  string `json:"session_id"`
}

func (h *FileHandler) Move(c *gin.Context) {
	userID, ok := getCurrentUserID(c)
	if !ok {
		return
	}

	var req moveFileRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.Error(appErrors.NewValidationError("invalid request parameters").WithDetails(err.Error()))
		return
	}

	resolved, err := h.resolveRootDir(c, userID, req.Type, req.SessionID)
	if err != nil {
		c.Error(err)
		return
	}
	rootDir := resolved.rootDir

	srcRel, err := sanitizeRelativePath(req.SourcePath)
	if err != nil {
		c.Error(appErrors.NewValidationError("invalid source_path").WithDetails(err.Error()))
		return
	}
	dstRel, err := sanitizeRelativePath(req.TargetPath)
	if err != nil {
		c.Error(appErrors.NewValidationError("invalid target_path").WithDetails(err.Error()))
		return
	}

	sourcePath, srcPath, err := resolvePathUnderRoot(rootDir, srcRel)
	if err != nil {
		c.Error(appErrors.NewValidationError("invalid source_path").WithDetails(err.Error()))
		return
	}
	targetPath, dstPath, err := resolvePathUnderRoot(rootDir, dstRel)
	if err != nil {
		c.Error(appErrors.NewValidationError("invalid target_path").WithDetails(err.Error()))
		return
	}

	if srcPath == "/" {
		c.Error(appErrors.NewValidationError("cannot move root directory"))
		return
	}

	if _, err := os.Stat(sourcePath); err != nil {
		if os.IsNotExist(err) {
			c.Error(appErrors.NewNotFoundError("source path not found"))
			return
		}
		c.Error(appErrors.NewInternalServerError("failed to access source path").WithDetails(err.Error()))
		return
	}

	if strings.HasPrefix(targetPath+string(filepath.Separator), sourcePath+string(filepath.Separator)) {
		c.Error(appErrors.NewValidationError("cannot move directory into its own subdirectory"))
		return
	}

	if _, err := os.Stat(targetPath); err == nil {
		if !req.Overwrite {
			c.Error(appErrors.NewBadRequestError("target path already exists"))
			return
		}
		if err := os.RemoveAll(targetPath); err != nil {
			c.Error(appErrors.NewInternalServerError("failed to replace target path").WithDetails(err.Error()))
			return
		}
	}

	if err := os.MkdirAll(filepath.Dir(targetPath), 0o755); err != nil {
		c.Error(appErrors.NewInternalServerError("failed to create target parent directory").WithDetails(err.Error()))
		return
	}

	if err := os.Rename(sourcePath, targetPath); err != nil {
		c.Error(appErrors.NewInternalServerError("failed to move file").WithDetails(err.Error()))
		return
	}

	c.JSON(http.StatusOK, gin.H{"source_path": srcPath, "target_path": dstPath})
}

type deleteFileRequest struct {
	Path      string `json:"path" binding:"required"`
	Type      string `json:"type"`
	SessionID string `json:"session_id"`
}

func (h *FileHandler) Delete(c *gin.Context) {
	userID, ok := getCurrentUserID(c)
	if !ok {
		return
	}

	var req deleteFileRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.Error(appErrors.NewValidationError("invalid request parameters").WithDetails(err.Error()))
		return
	}

	resolved, err := h.resolveRootDir(c, userID, req.Type, req.SessionID)
	if err != nil {
		c.Error(err)
		return
	}
	rootDir := resolved.rootDir

	relPath, err := sanitizeRelativePath(req.Path)
	if err != nil {
		c.Error(appErrors.NewValidationError("invalid path").WithDetails(err.Error()))
		return
	}

	targetPath, currentPath, err := resolvePathUnderRoot(rootDir, relPath)
	if err != nil {
		c.Error(appErrors.NewValidationError("invalid path").WithDetails(err.Error()))
		return
	}
	if currentPath == "/" {
		c.Error(appErrors.NewValidationError("cannot delete root directory"))
		return
	}

	if _, err := os.Stat(targetPath); err != nil {
		if os.IsNotExist(err) {
			c.Error(appErrors.NewNotFoundError("path not found"))
			return
		}
		c.Error(appErrors.NewInternalServerError("failed to access path").WithDetails(err.Error()))
		return
	}

	if err := os.RemoveAll(targetPath); err != nil {
		c.Error(appErrors.NewInternalServerError("failed to delete path").WithDetails(err.Error()))
		return
	}

	c.JSON(http.StatusOK, gin.H{"path": currentPath})
}

func (h *FileHandler) Upload(c *gin.Context) {
	userID, ok := getCurrentUserID(c)
	if !ok {
		return
	}

	scope := c.DefaultPostForm("type", "data")
	resolved, err := h.resolveRootDir(c, userID, scope, c.DefaultPostForm("session_id", ""))
	if err != nil {
		c.Error(err)
		return
	}
	rootDir := resolved.rootDir

	relPath, err := sanitizeRelativePath(c.DefaultPostForm("path", ""))
	if err != nil {
		c.Error(appErrors.NewValidationError("invalid path").WithDetails(err.Error()))
		return
	}

	targetDir, currentPath, err := resolvePathUnderRoot(rootDir, relPath)
	if err != nil {
		c.Error(appErrors.NewValidationError("invalid path").WithDetails(err.Error()))
		return
	}
	if err := os.MkdirAll(targetDir, 0o755); err != nil {
		c.Error(appErrors.NewInternalServerError("failed to create directory").WithDetails(err.Error()))
		return
	}

	fileHeader, err := c.FormFile("file")
	if err != nil {
		c.Error(appErrors.NewValidationError("missing upload file").WithDetails(err.Error()))
		return
	}

	fileName, err := utils.SafeFileName(fileHeader.Filename)
	if err != nil {
		c.Error(appErrors.NewValidationError("invalid file name").WithDetails(err.Error()))
		return
	}

	targetPath, err := utils.SafePathUnderBase(rootDir, filepath.Join(targetDir, fileName))
	if err != nil {
		c.Error(appErrors.NewValidationError("invalid target path").WithDetails(err.Error()))
		return
	}

	if _, err := os.Stat(targetPath); err == nil {
		c.Error(appErrors.NewBadRequestError("file already exists"))
		return
	}

	src, err := fileHeader.Open()
	if err != nil {
		c.Error(appErrors.NewInternalServerError("failed to open upload file").WithDetails(err.Error()))
		return
	}
	defer src.Close()

	dst, err := os.Create(targetPath)
	if err != nil {
		c.Error(appErrors.NewInternalServerError("failed to create target file").WithDetails(err.Error()))
		return
	}
	defer dst.Close()

	if _, err := io.Copy(dst, src); err != nil {
		c.Error(appErrors.NewInternalServerError("failed to write file").WithDetails(err.Error()))
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"path": filepath.ToSlash(filepath.Join(currentPath, fileName)),
		"name": fileName,
		"size": fileHeader.Size,
	})
}

func (h *FileHandler) Download(c *gin.Context) {
	userID, ok := getCurrentUserID(c)
	if !ok {
		return
	}

	scope := strings.ToLower(strings.TrimSpace(c.DefaultQuery("type", "data")))
	resolved, err := h.resolveRootDir(c, userID, scope, c.Query("session_id"))
	if err != nil {
		c.Error(err)
		return
	}
	rootDir := resolved.rootDir

	relPath, err := sanitizeRelativePath(c.Query("path"))
	if err != nil {
		c.Error(appErrors.NewValidationError("invalid path").WithDetails(err.Error()))
		return
	}
	if relPath == "" {
		c.Error(appErrors.NewValidationError("path is required"))
		return
	}

	filePath, _, err := resolvePathUnderRoot(rootDir, relPath)
	if err != nil {
		c.Error(appErrors.NewValidationError("invalid path").WithDetails(err.Error()))
		return
	}

	info, err := os.Stat(filePath)
	if err != nil {
		if os.IsNotExist(err) {
			c.Error(appErrors.NewNotFoundError("file not found"))
			return
		}
		c.Error(appErrors.NewInternalServerError("failed to access file").WithDetails(err.Error()))
		return
	}
	if info.IsDir() {
		c.Error(appErrors.NewValidationError("path is a directory"))
		return
	}

	c.FileAttachment(filePath, filepath.Base(filePath))
}

type searchFileItem struct {
	Path     string `json:"path"`
	Name     string `json:"name"`
	IsDir    bool   `json:"is_dir"`
	Size     *int64 `json:"size"`
	Modified int64  `json:"modified"`
}

func (h *FileHandler) Search(c *gin.Context) {
	userID, ok := getCurrentUserID(c)
	if !ok {
		return
	}

	keyword := strings.ToLower(strings.TrimSpace(c.Query("keyword")))
	if keyword == "" {
		c.Error(appErrors.NewValidationError("keyword is required"))
		return
	}

	scope := strings.ToLower(strings.TrimSpace(c.DefaultQuery("type", "data")))
	resolved, err := h.resolveRootDir(c, userID, scope, c.Query("session_id"))
	if err != nil {
		c.Error(err)
		return
	}
	rootDir := resolved.rootDir

	relPath, err := sanitizeRelativePath(c.DefaultQuery("path", ""))
	if err != nil {
		c.Error(appErrors.NewValidationError("invalid path").WithDetails(err.Error()))
		return
	}
	startDir, _, err := resolvePathUnderRoot(rootDir, relPath)
	if err != nil {
		c.Error(appErrors.NewValidationError("invalid path").WithDetails(err.Error()))
		return
	}

	if err := ensureDirExists(startDir, rootDir); err != nil {
		c.Error(err)
		return
	}

	page := parsePositiveInt(c.DefaultQuery("page", "1"), 1)
	limit := parsePositiveInt(c.DefaultQuery("limit", "20"), 20)
	if limit > 200 {
		limit = 200
	}

	results := make([]searchFileItem, 0)
	walkErr := filepath.WalkDir(startDir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if path == startDir {
			return nil
		}
		if !strings.Contains(strings.ToLower(d.Name()), keyword) {
			return nil
		}

		info, infoErr := d.Info()
		if infoErr != nil {
			return nil
		}

		rel, relErr := filepath.Rel(rootDir, path)
		if relErr != nil {
			return nil
		}
		rel = filepath.ToSlash(rel)
		rel = strings.TrimPrefix(rel, "./")

		var size *int64
		if !d.IsDir() {
			s := info.Size()
			size = &s
		}

		results = append(results, searchFileItem{
			Path:     "/" + strings.TrimPrefix(rel, "/"),
			Name:     d.Name(),
			IsDir:    d.IsDir(),
			Size:     size,
			Modified: info.ModTime().Unix(),
		})
		return nil
	})
	if walkErr != nil {
		c.Error(appErrors.NewInternalServerError("failed to search files").WithDetails(walkErr.Error()))
		return
	}

	sort.Slice(results, func(i, j int) bool {
		return results[i].Modified > results[j].Modified
	})

	total := len(results)
	start := (page - 1) * limit
	if start > total {
		start = total
	}
	end := start + limit
	if end > total {
		end = total
	}

	c.JSON(http.StatusOK, gin.H{
		"items": results[start:end],
		"total": total,
		"page":  page,
		"limit": limit,
	})
}

// fileRootScope 是文件操作解析出的根目录及其对外 URL 前缀。
//
// 传了 session_id 时根目录是会话工作目录（<base>/data/<projectID>/sessions/<sessionID>），
// 否则回退到当前用户激活项目的数据目录（<base>/data/<projectID>）。
type fileRootScope struct {
	rootDir string
	prefix  string
}

// resolveRootDir 按 session_id 是否存在决定文件操作根目录。
func (h *FileHandler) resolveRootDir(c *gin.Context, userID int64, scope, rawSessionID string) (*fileRootScope, error) {
	sessionID := strings.TrimSpace(rawSessionID)
	if sessionID != "" && sessionID != "0" {
		return h.resolveSessionRootDir(c, userID, sessionID)
	}
	project, rootDir, err := h.resolveUserRootDir(c, userID, scope)
	if err != nil {
		return nil, err
	}
	return &fileRootScope{
		rootDir: rootDir,
		prefix:  fmt.Sprintf("/data-project/%d", project.ID),
	}, nil
}

// resolveSessionRootDir 解析会话工作目录并校验当前用户对会话所属项目的访问权限。
func (h *FileHandler) resolveSessionRootDir(c *gin.Context, userID int64, rawSessionID string) (*fileRootScope, error) {
	sessionID, err := strconv.ParseInt(strings.TrimSpace(rawSessionID), 10, 64)
	if err != nil || sessionID <= 0 {
		return nil, appErrors.NewValidationError("invalid session id")
	}
	if h.sessions == nil {
		return nil, appErrors.NewInternalServerError("session service is not configured")
	}
	sess, err := h.sessions.Get(c.Request.Context(), sessionID)
	if err != nil {
		if stderrs.Is(err, agenttypes.ErrSessionNotFound) {
			return nil, appErrors.NewNotFoundError("session not found")
		}
		return nil, appErrors.NewInternalServerError("failed to get session").WithDetails(err.Error())
	}
	if err := ensureProjectAccessible(c.Request.Context(), h.projectService, sess.ProjectID, userID); err != nil {
		return nil, err
	}
	if _, err := h.storageBaseDir(); err != nil {
		return nil, err
	}
	rootDir, err := sess.EnsureWorkingDir()
	if err != nil {
		return nil, appErrors.NewInternalServerError("failed to resolve session working dir").WithDetails(err.Error())
	}
	return &fileRootScope{
		rootDir: rootDir,
		prefix:  fmt.Sprintf("/data-project/%d/sessions/%d", sess.ProjectID, sess.ID),
	}, nil
}

func (h *FileHandler) storageBaseDir() (string, error) {
	if h.cfg == nil || h.cfg.Storage == nil {
		return "", appErrors.NewInternalServerError("storage config is not available")
	}
	baseDir := strings.TrimSpace(h.cfg.Storage.BaseDir)
	if baseDir == "" {
		return "", appErrors.NewInternalServerError("storage.base_dir is empty")
	}
	return baseDir, nil
}

func (h *FileHandler) resolveUserRootDir(c *gin.Context, userID int64, scope string) (*types.Project, string, error) {
	baseDir, err := h.storageBaseDir()
	if err != nil {
		return nil, "", err
	}
	project, dir, err := h.projectService.GetActiveProjectDirByUserID(c.Request.Context(), userID, baseDir)
	if err != nil {
		return nil, "", mapProjectErr(err)
	}
	return project, dir, nil
}

func mapProjectErr(err error) error {
	if err == nil {
		return nil
	}
	if stderrs.Is(err, gorm.ErrRecordNotFound) {
		return appErrors.NewNotFoundError("active project not found")
	}
	return appErrors.NewInternalServerError("failed to resolve active project").WithDetails(err.Error())
}

func sanitizeRelativePath(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" || raw == "/" {
		return "", nil
	}

	raw = filepath.ToSlash(raw)
	raw = strings.TrimPrefix(raw, "/")
	parts := strings.Split(raw, "/")
	safe := make([]string, 0, len(parts))
	for _, part := range parts {
		switch part {
		case "", ".":
			continue
		case "..":
			return "", appErrors.NewValidationError("path traversal is not allowed")
		default:
			safe = append(safe, part)
		}
	}

	if len(safe) == 0 {
		return "", nil
	}

	return filepath.Join(safe...), nil
}

func resolvePathUnderRoot(rootDir, relativePath string) (string, string, error) {
	target := rootDir
	normalized := "/"
	if relativePath != "" {
		target = filepath.Join(rootDir, relativePath)
		normalized = "/" + filepath.ToSlash(relativePath)
	}

	safePath, err := utils.SafePathUnderBase(rootDir, target)
	if err != nil {
		return "", "", err
	}
	return safePath, normalized, nil
}

func ensureDirExists(targetDir, rootDir string) error {
	info, err := os.Stat(targetDir)
	if err == nil {
		if !info.IsDir() {
			return appErrors.NewValidationError("path is not a directory")
		}
		return nil
	}
	if !os.IsNotExist(err) {
		return appErrors.NewInternalServerError("failed to access directory").WithDetails(err.Error())
	}

	safeRoot, safeErr := utils.SafePathUnderBase(rootDir, rootDir)
	if safeErr != nil {
		return appErrors.NewValidationError("invalid root path").WithDetails(safeErr.Error())
	}
	if targetDir == safeRoot {
		if mkErr := os.MkdirAll(targetDir, 0o755); mkErr != nil {
			return appErrors.NewInternalServerError("failed to create root directory").WithDetails(mkErr.Error())
		}
		return nil
	}

	return appErrors.NewValidationError("invalid path")
}

func parsePositiveInt(raw string, fallback int) int {
	v, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil || v <= 0 {
		return fallback
	}
	return v
}

func joinURLPath(parts ...string) string {
	cleanParts := make([]string, 0, len(parts))
	for _, part := range parts {
		p := strings.TrimSpace(part)
		if p == "" || p == "/" {
			continue
		}
		cleanParts = append(cleanParts, strings.Trim(p, "/"))
	}

	if len(cleanParts) == 0 {
		return "/"
	}

	return "/" + strings.Join(cleanParts, "/")
}
