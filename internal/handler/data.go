package handler

import (
	"encoding/csv"
	"encoding/json"
	stderrs "errors"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/biox-dev/gobrave/internal/errors"
	"github.com/biox-dev/gobrave/internal/types"
	"github.com/biox-dev/gobrave/internal/types/interfaces"
	"github.com/biox-dev/gobrave/internal/utils"
	"github.com/gin-gonic/gin"
	"github.com/xuri/excelize/v2"
	"gorm.io/gorm"
)

type DataHandler struct {
	dataService    interfaces.DataService
	projectService interfaces.ProjectService
}

func NewDataHandler(dataService interfaces.DataService, projectService interfaces.ProjectService) *DataHandler {
	return &DataHandler{dataService: dataService, projectService: projectService}
}

type idQuery struct {
	ID int64 `form:"id" binding:"required"`
}

type idBody struct {
	ID int64 `json:"id,string" binding:"required"`
}

// uploadFileToDatasetForm is the multipart form of /data/dataset-file/upload.
// The file itself is read separately via c.FormFile("file").
type uploadFileToDatasetForm struct {
	DatasetID int64 `form:"dataset_id,string" binding:"required"`
	// ParentID is the target folder row (go_file.id with IsDir = true); 0 =
	// dataset root.
	ParentID int64  `form:"parent_id,string"`
	Role     string `form:"role"`
	FileName string `form:"file_name"`
}

// createDatasetDirRequest creates one folder inside the dataset directory tree.
type createDatasetDirRequest struct {
	DatasetID int64  `json:"dataset_id,string" binding:"required"`
	ParentID  int64  `json:"parent_id,string"`
	Name      string `json:"name" binding:"required"`
}

type projectIDQuery struct {
	ProjectID int64 `form:"project_id" binding:"required"`
}

type datasetByProjectPageRequest struct {
	types.Pagination
	types.QueryDataset
}

type projectFileQuery struct {
	ProjectID int64 `form:"project_id" binding:"required"`
	// Roles 支持重复的 role 参数，也支持单个参数内用逗号分隔多个角色。
	Roles []string `form:"role"`
}

type assayByProjectPageRequest struct {
	types.Pagination
	// ProjectID string `json:"project_id" binding:"required"`
}

// assayIDQuery addresses a resource by its owning assay (int64 PK).
type assayIDQuery struct {
	AssayID int64 `form:"assay_id" binding:"required"`
}

// analysisNodeIDQuery addresses a resource by its owning analysis node (int64 PK
// of analysis_nodes, i.e. go_file.analysis_node_id).
type analysisNodeIDQuery struct {
	AnalysisNodeID int64 `form:"analysis_node_id" binding:"required"`
}

// datasetIDQuery addresses a resource by its owning dataset (int64 PK).
type datasetIDQuery struct {
	DatasetID int64 `form:"dataset_id" binding:"required"`
}

// datasetFilesQuery lists the files of one dataset. parent_id is optional:
// "0" lists the dataset root entries, any other value lists the direct children
// of that directory row (go_file.parent_id). Leaving it out returns every file.
type datasetFilesQuery struct {
	DatasetID int64  `form:"dataset_id" binding:"required"`
	ParentID  string `form:"parent_id"`
}

// datasetMatchFilesRequest is the preview payload of a DatasetSelect form item:
// the dataset id plus one wildcard pattern per column (e.g. reads1 / reads2).
// Patterns accept either a single string or an array of candidate strings.
type datasetMatchFilesRequest struct {
	DatasetID int64          `json:"dataset_id,string" binding:"required"`
	Columns   []string       `json:"columns"`
	Patterns  map[string]any `json:"patterns"`
}

// datasetMatchFileItem is the minimal file descriptor returned by the preview.
type datasetMatchFileItem struct {
	ID       string `json:"id"`
	FileName string `json:"file_name"`
	Path     string `json:"path"`
	Format   string `json:"format"`
	Size     int64  `json:"size"`
}

// datasetMatchFilesResponse groups the matched dataset files into one row per
// sample, keyed by the column names that were supplied.
type datasetMatchFilesResponse struct {
	Columns []string                          `json:"columns"`
	Rows    []map[string]datasetMatchFileItem `json:"rows"`
	Total   int                               `json:"total"`
}

// importDatasetDirFilesRequest recursively imports every physical file and
// directory inside the dataset workspace directory into go_file
// (go_file.dataset_id), rebuilding the directory tree (parent_id). role defaults
// to DEFAULT.
type importDatasetDirFilesRequest struct {
	DatasetID int64  `json:"dataset_id,string" binding:"required"`
	Role      string `json:"role"`
}

func handleDataError(c *gin.Context, err error, internalMsg string) {
	if stderrs.Is(err, gorm.ErrRecordNotFound) {
		c.Error(errors.NewNotFoundError("record not found"))
		return
	}
	// 服务层已经明确 HTTP 语义（例如 409 冲突）时直接透传，避免被降级成 500。
	var appErr *errors.AppError
	if stderrs.As(err, &appErr) {
		c.Error(appErr)
		return
	}
	c.Error(errors.NewInternalServerError(internalMsg).WithDetails(err.Error()))
}

// columnItem builds a single column descriptor compatible with the Python
// build_collected_analysis_result output.
func columnItem(column string, fileID int64) map[string]interface{} {
	return map[string]interface{}{
		"id": fileID,
		// "analysis_result_id": fileID,
		// "assay_name":         column,
		"columns_name": column,
	}
}

func buildColumnItems(header []string, fileID int64) []map[string]interface{} {
	columns := make([]map[string]interface{}, 0, len(header))
	for _, col := range header {
		columns = append(columns, columnItem(col, fileID))
	}
	return columns
}

// normalizeColumnFormat derives the file format from the explicit format field,
// falling back to the path extension when it is empty (the frontend does not
// always send a format for dataset / node output files).
func normalizeColumnFormat(format, path string) string {
	normalized := strings.TrimSpace(strings.ToLower(format))
	if normalized == "" {
		normalized = strings.ToLower(strings.TrimPrefix(filepath.Ext(path), "."))
	}
	return normalized
}

// readDelimitedHeader reads only the header row of a delimiter-separated file.
// Unlike readDelimitedWorkbook it never loads the whole file, so previewing a
// huge TSV/CSV stays cheap.
func readDelimitedHeader(path string, delimiter rune, fileID int64) ([]map[string]interface{}, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	r := csv.NewReader(f)
	r.Comma = delimiter
	r.LazyQuotes = true
	r.FieldsPerRecord = -1

	header, err := r.Read()
	if err != nil {
		return nil, err
	}

	// Strip the UTF-8 BOM from the first header cell, mirroring readDelimitedWorkbook.
	if len(header) > 0 {
		header[0] = strings.TrimPrefix(header[0], "\ufeff")
	}

	return buildColumnItems(header, fileID), nil
}

// readExcelSheetColumns reads the header row of every sheet in an Excel workbook
// and returns the columns grouped by sheet name, i.e.
// {"Sheet1": [{id, columns_name, ...}], "Sheet2": [...]}.
//
// It streams rows through excelize (the same technique readExcelWorkbook uses)
// and stops at the first non-empty row of each sheet, so only the header row is
// materialised instead of the whole sheet.
func readExcelSheetColumns(path string, fileID int64) (map[string][]map[string]interface{}, error) {
	f, err := excelize.OpenFile(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	sheets := make(map[string][]map[string]interface{})
	for _, name := range f.GetSheetList() {
		rows, err := f.Rows(name)
		if err != nil {
			return nil, err
		}

		var header []string
		for rows.Next() {
			row, err := rows.Columns()
			if err != nil {
				rows.Close()
				return nil, err
			}
			if !hasNonEmptyCell(row) {
				continue
			}
			// The first non-empty row is treated as the header row.
			header = row
			break
		}
		if err := rows.Error(); err != nil {
			rows.Close()
			return nil, err
		}
		rows.Close()

		sheetColumns := make([]map[string]interface{}, 0, len(header))
		for _, col := range header {
			if strings.TrimSpace(col) == "" {
				continue
			}
			sheetColumns = append(sheetColumns, columnItem(col, fileID))
		}
		sheets[name] = sheetColumns
	}

	return sheets, nil
}

func hasNonEmptyCell(row []string) bool {
	for _, cell := range row {
		if strings.TrimSpace(cell) != "" {
			return true
		}
	}
	return false
}

// readFileColumns reads the column names of a tabular file according to its
// format: tsv/csv expose a flat column list (mirrors Python
// build_collected_analysis_result), while Excel workbooks expose columns grouped
// by sheet name. The second return value reports whether columns could be read.
func readFileColumns(path, format string, fileID int64) (interface{}, bool) {
	switch normalizeColumnFormat(format, path) {
	case "tsv":
		cols, err := readDelimitedHeader(path, '\t', fileID)
		if err != nil {
			return nil, false
		}
		return cols, true
	case "csv":
		cols, err := readDelimitedHeader(path, ',', fileID)
		if err != nil {
			return nil, false
		}
		return cols, true
	case "xlsx", "xlsm", "xls":
		cols, err := readExcelSheetColumns(path, fileID)
		if err != nil {
			return nil, false
		}
		return cols, true
	default:
		return nil, false
	}
}

func buildCompatFileItem(item *types.FileWithDatasetInfo) (map[string]interface{}, error) {
	b, err := json.Marshal(item)
	if err != nil {
		return nil, err
	}

	result := make(map[string]interface{})
	if err := json.Unmarshal(b, &result); err != nil {
		return nil, err
	}

	result["label"] = result["file_name"] // 保持 label 字段兼容
	result["value"] = result["id"]        // 保持 value 字段兼容
	// For EXP/TABLE roles, attach the file's column names so the frontend can
	// offer them as selectable fields. tsv/csv return a flat column list while
	// Excel workbooks return columns grouped by sheet name.
	// if (item.Role == "EXP" || item.Role == "TABLE") && item.Path != "" {
	// 	if cols, ok := readFileColumns(item.Path, item.Format, item.ID); ok {
	// 		result["columns"] = cols
	// 	}
	// 	// silently skip if file is missing or unreadable
	// }

	return result, nil
}

// CreateDataset godoc
// @Summary      创建数据集
// @Description  在当前用户激活的项目下创建 Dataset 记录，并自动建立 ProjectDataset 关联；主键由服务端生成
// @Tags         数据管理
// @Accept       json
// @Produce      json
// @Param        request  body      types.CreateDatasetRequest  true  "请求参数"
// @Success      200      {object}  types.Dataset
// @Failure      400      {object}  errors.AppError
// @Failure      401      {object}  errors.AppError
// @Failure      404      {object}  errors.AppError
// @Failure      500      {object}  errors.AppError
// @Security     Bearer
// @Router       /data/dataset/create [post]
func (h *DataHandler) CreateDataset(c *gin.Context) {
	userID, ok := getCurrentUserID(c)
	if !ok {
		return
	}

	project, err := h.projectService.GetActiveProjectByUserID(c.Request.Context(), userID)
	if err != nil {
		handleDataError(c, err, "failed to get active project")
		return
	}

	var req types.CreateDatasetRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.Error(errors.NewValidationError("invalid request parameters").WithDetails(err.Error()))
		return
	}

	dataset := req.ToDataset()
	if err := h.dataService.CreateDataset(c.Request.Context(), dataset, project.ID); err != nil {
		handleDataError(c, err, "failed to create dataset")
		return
	}

	c.JSON(http.StatusOK, dataset)
}

// EnsureDatasetDir godoc
// @Summary      创建数据集目录
// @Description  校验 Dataset 存在后，基于当前用户激活的项目创建数据集目录（目录已存在则直接返回）
// @Tags         数据管理
// @Accept       json
// @Produce      json
// @Param        request  body      idBody            true  "请求参数"
// @Success      200      {object}  map[string]string
// @Failure      400      {object}  errors.AppError
// @Failure      401      {object}  errors.AppError
// @Failure      404      {object}  errors.AppError
// @Failure      500      {object}  errors.AppError
// @Security     Bearer
// @Router       /data/dataset/ensure-dir [post]
func (h *DataHandler) EnsureDatasetDir(c *gin.Context) {
	userID, ok := getCurrentUserID(c)
	if !ok {
		return
	}

	var req idBody
	if err := c.ShouldBindJSON(&req); err != nil {
		c.Error(errors.NewValidationError("invalid request parameters").WithDetails(err.Error()))
		return
	}

	project, err := h.projectService.GetActiveProjectByUserID(c.Request.Context(), userID)
	if err != nil {
		handleDataError(c, err, "failed to get active project")
		return
	}

	dir, err := h.dataService.EnsureDatasetDir(c.Request.Context(), req.ID, project.ID)
	if err != nil {
		handleDataError(c, err, "failed to ensure dataset dir")
		return
	}

	c.JSON(http.StatusOK, gin.H{"path": dir})
}

// ListDatasetDirFiles godoc
// @Summary      列出数据集目录文件
// @Description  返回数据集工作目录（utils.GetDatasetDir）路径及其下所有文件；added 表示该文件已通过 path + dataset_id 绑定到数据集
// @Tags         数据管理
// @Produce      json
// @Param        dataset_id  query     integer  true  "数据集 ID"
// @Success      200         {object}  types.DatasetDirFilesResponse
// @Failure      400         {object}  errors.AppError
// @Failure      401         {object}  errors.AppError
// @Failure      404         {object}  errors.AppError
// @Failure      500         {object}  errors.AppError
// @Security     Bearer
// @Router       /data/dataset/dir-files [get]
func (h *DataHandler) ListDatasetDirFiles(c *gin.Context) {
	userID, ok := getCurrentUserID(c)
	if !ok {
		return
	}

	var req datasetIDQuery
	if err := c.ShouldBindQuery(&req); err != nil {
		c.Error(errors.NewValidationError("invalid query parameters").WithDetails(err.Error()))
		return
	}

	project, err := h.projectService.GetActiveProjectByUserID(c.Request.Context(), userID)
	if err != nil {
		handleDataError(c, err, "failed to get active project")
		return
	}

	dir, files, err := h.dataService.ListDatasetDirFiles(c.Request.Context(), req.DatasetID, project.ID)
	if err != nil {
		handleDataError(c, err, "failed to list dataset dir files")
		return
	}

	c.JSON(http.StatusOK, types.DatasetDirFilesResponse{Path: dir, Files: files})
}

// ImportDatasetDirFiles godoc
// @Summary      批量导入数据集目录文件// @Description  递归扫描数据集工作目录（utils.GetDatasetDir），把目录与文件按层级注册为 go_file 并绑定到数据集：数据集根目录为 parent_id=0，目录行的 is_dir=true，子项的 parent_id 指向所在目录；按 path + dataset_id 判重，重复执行是幂等的
// @Tags         数据管理
// @Accept       json
// @Produce      json
// @Param        request  body      importDatasetDirFilesRequest  true  "请求参数"
// @Success      200      {object}  types.ImportDatasetDirFilesResult
// @Failure      400      {object}  errors.AppError
// @Failure      401      {object}  errors.AppError
// @Failure      404      {object}  errors.AppError
// @Failure      500      {object}  errors.AppError
// @Security     Bearer
// @Router       /data/dataset/import-dir-files [post]
func (h *DataHandler) ImportDatasetDirFiles(c *gin.Context) {
	userID, ok := getCurrentUserID(c)
	if !ok {
		return
	}

	var req importDatasetDirFilesRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.Error(errors.NewValidationError("invalid request parameters").WithDetails(err.Error()))
		return
	}

	project, err := h.projectService.GetActiveProjectByUserID(c.Request.Context(), userID)
	if err != nil {
		handleDataError(c, err, "failed to get active project")
		return
	}

	result, err := h.dataService.ImportDatasetDirFiles(c.Request.Context(), req.DatasetID, project.ID, types.NormalizeRole(req.Role))
	if err != nil {
		handleDataError(c, err, "failed to import dataset dir files")
		return
	}

	c.JSON(http.StatusOK, result)
}

// ListDatasetFiles godoc
// @Summary      列出数据集文件
// @Description  返回归属于指定数据集的文件（go_file.dataset_id）；parent_id 传 0 只返回根目录条目，传目录行 id 返回该目录的直接子项，不传返回全部
// @Tags         数据管理
// @Produce      json
// @Param        dataset_id  query     integer  true   "数据集 ID"
// @Param        parent_id   query     integer  false  "父目录行 ID（go_file.id），0 表示数据集根目录；不传返回全部"
// @Success      200         {array}   types.FileWithDatasetInfo
// @Failure      400         {object}  errors.AppError
// @Failure      401         {object}  errors.AppError
// @Failure      404         {object}  errors.AppError
// @Failure      500         {object}  errors.AppError
// @Security     Bearer
// @Router       /data/dataset/files [get]
func (h *DataHandler) ListDatasetFiles(c *gin.Context) {
	if _, ok := getCurrentUserID(c); !ok {
		return
	}

	var req datasetFilesQuery
	if err := c.ShouldBindQuery(&req); err != nil {
		c.Error(errors.NewValidationError("invalid query parameters").WithDetails(err.Error()))
		return
	}

	var parentID *int64
	if raw := strings.TrimSpace(req.ParentID); raw != "" {
		id, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || id < 0 {
			c.Error(errors.NewValidationError("invalid parent_id").WithDetails(raw))
			return
		}
		parentID = &id
	}

	items, err := h.dataService.ListDatasetFiles(c.Request.Context(), req.DatasetID, parentID)
	if err != nil {
		handleDataError(c, err, "failed to list dataset files")
		return
	}

	c.JSON(http.StatusOK, items)
}

// MatchDatasetFiles godoc
// @Summary      预览数据集文件匹配
// @Description  按每个列的通配模式（如 reads1=*_R1.fq.gz、reads2=*_R2.fq.gz）在数据集内匹配文件，按样本分组返回，供 DatasetSelect 表单预览
// @Tags         数据管理
// @Accept       json
// @Produce      json
// @Param        request  body      datasetMatchFilesRequest  true  "数据集 ID + 列通配模式"
// @Success      200      {object}  datasetMatchFilesResponse
// @Failure      400      {object}  errors.AppError
// @Failure      401      {object}  errors.AppError
// @Failure      500      {object}  errors.AppError
// @Security     Bearer
// @Router       /data/dataset/match-files [post]
func (h *DataHandler) MatchDatasetFiles(c *gin.Context) {
	if _, ok := getCurrentUserID(c); !ok {
		return
	}

	var req datasetMatchFilesRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.Error(errors.NewValidationError("invalid request parameters").WithDetails(err.Error()))
		return
	}

	files, err := h.dataService.ListDatasetFiles(c.Request.Context(), req.DatasetID, nil)
	if err != nil {
		handleDataError(c, err, "failed to list dataset files")
		return
	}

	names := make([]string, 0, len(files))
	byName := make(map[string]*types.FileWithDatasetInfo, len(files))
	for _, file := range files {
		if file == nil || file.IsDir {
			continue
		}
		name := utils.FileMatchName(file.Path, file.FileName)
		if name == "" {
			continue
		}
		if _, exists := byName[name]; exists {
			continue
		}
		byName[name] = file
		names = append(names, name)
	}

	columns, patterns := normalizeDatasetMatchPatterns(req.Columns, req.Patterns)
	matched := utils.MatchDatasetPatterns(columns, patterns, names)

	rows := make([]map[string]datasetMatchFileItem, 0, len(matched))
	for _, row := range matched {
		entry := make(map[string]datasetMatchFileItem, len(row))
		for _, column := range columns {
			name, ok := row[column]
			if !ok {
				continue
			}
			file := byName[name]
			if file == nil {
				continue
			}
			entry[column] = datasetMatchFileItem{
				ID:       strconv.FormatInt(file.ID, 10),
				FileName: file.FileName,
				Path:     file.Path,
				Format:   file.Format,
				Size:     file.Size,
			}
		}
		if len(entry) > 0 {
			rows = append(rows, entry)
		}
	}

	c.JSON(http.StatusOK, datasetMatchFilesResponse{
		Columns: columns,
		Rows:    rows,
		Total:   len(rows),
	})
}

// normalizeDatasetMatchPatterns keeps the caller's column order (only columns
// that actually carry a pattern), falling back to the sorted pattern keys.
func normalizeDatasetMatchPatterns(rawColumns []string, rawPatterns map[string]any) ([]string, map[string][]string) {
	columns := make([]string, 0, len(rawPatterns))
	seen := make(map[string]struct{}, len(rawPatterns))
	for _, column := range rawColumns {
		column = strings.TrimSpace(column)
		if column == "" {
			continue
		}
		if _, ok := rawPatterns[column]; !ok {
			continue
		}
		if _, exists := seen[column]; exists {
			continue
		}
		seen[column] = struct{}{}
		columns = append(columns, column)
	}
	if len(columns) == 0 {
		for column := range rawPatterns {
			columns = append(columns, column)
		}
		sort.Strings(columns)
	}

	patterns := make(map[string][]string, len(columns))
	for _, column := range columns {
		patterns[column] = datasetMatchPatternList(rawPatterns[column])
	}
	return columns, patterns
}

func datasetMatchPatternList(value any) []string {
	switch v := value.(type) {
	case string:
		if pattern := strings.TrimSpace(v); pattern != "" {
			return []string{pattern}
		}
	case []string:
		patterns := make([]string, 0, len(v))
		for _, item := range v {
			if pattern := strings.TrimSpace(item); pattern != "" {
				patterns = append(patterns, pattern)
			}
		}
		return patterns
	case []any:
		patterns := make([]string, 0, len(v))
		for _, item := range v {
			s, ok := item.(string)
			if !ok {
				continue
			}
			if pattern := strings.TrimSpace(s); pattern != "" {
				patterns = append(patterns, pattern)
			}
		}
		return patterns
	}
	return nil
}

// GetDataset godoc
// @Summary      获取数据集
// @Description  按 ID 查询 Dataset 详情
// @Tags         数据管理
// @Produce      json
// @Param        id       query     integer           true  "主键 ID"
// @Success      200      {object}  types.Dataset
// @Failure      400      {object}  errors.AppError
// @Failure      401      {object}  errors.AppError
// @Failure      404      {object}  errors.AppError
// @Failure      500      {object}  errors.AppError
// @Security     Bearer
// @Router       /data/dataset/get [get]
func (h *DataHandler) GetDataset(c *gin.Context) {
	if _, ok := getCurrentUserID(c); !ok {
		return
	}

	var req idQuery
	if err := c.ShouldBindQuery(&req); err != nil {
		c.Error(errors.NewValidationError("invalid query parameters").WithDetails(err.Error()))
		return
	}

	item, err := h.dataService.GetDatasetByID(c.Request.Context(), req.ID)
	if err != nil {
		handleDataError(c, err, "failed to get dataset")
		return
	}

	c.JSON(http.StatusOK, item)
}

// UpdateDataset godoc
// @Summary      更新数据集
// @Description  按 ID 更新 Dataset 记录，ID 由请求显式指定，其余字段为业务字段
// @Tags         数据管理
// @Accept       json
// @Produce      json
// @Param        request  body      types.UpdateDatasetRequest  true  "请求参数"
// @Success      200      {object}  map[string]string
// @Failure      400      {object}  errors.AppError
// @Failure      401      {object}  errors.AppError
// @Failure      404      {object}  errors.AppError
// @Failure      500      {object}  errors.AppError
// @Security     Bearer
// @Router       /data/dataset/update [post]
func (h *DataHandler) UpdateDataset(c *gin.Context) {
	if _, ok := getCurrentUserID(c); !ok {
		return
	}

	var req types.UpdateDatasetRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.Error(errors.NewValidationError("invalid request parameters").WithDetails(err.Error()))
		return
	}

	if err := h.dataService.UpdateDataset(c.Request.Context(), req.ToDataset()); err != nil {
		handleDataError(c, err, "failed to update dataset")
		return
	}

	c.JSON(http.StatusOK, gin.H{"message": "dataset updated successfully"})
}

// DeleteDataset godoc
// @Summary      删除数据集
// @Description  按 ID 删除 Dataset，并手动清理关联映射关系
// @Tags         数据管理
// @Accept       json
// @Produce      json
// @Param        request  body      idBody            true  "请求参数"
// @Success      200      {object}  map[string]string
// @Failure      400      {object}  errors.AppError
// @Failure      401      {object}  errors.AppError
// @Failure      404      {object}  errors.AppError
// @Failure      500      {object}  errors.AppError
// @Security     Bearer
// @Router       /data/dataset/delete [post]
func (h *DataHandler) DeleteDataset(c *gin.Context) {
	if _, ok := getCurrentUserID(c); !ok {
		return
	}

	var req idBody
	if err := c.ShouldBindJSON(&req); err != nil {
		c.Error(errors.NewValidationError("invalid request parameters").WithDetails(err.Error()))
		return
	}

	if err := h.dataService.DeleteDataset(c.Request.Context(), req.ID); err != nil {
		handleDataError(c, err, "failed to delete dataset")
		return
	}

	c.JSON(http.StatusOK, gin.H{"message": "dataset deleted successfully"})
}

// ListDataset godoc
// @Summary      数据集列表
// @Description  查询 Dataset 列表
// @Tags         数据管理
// @Produce      json
// @Success      200      {array}   types.Dataset
// @Failure      401      {object}  errors.AppError
// @Failure      500      {object}  errors.AppError
// @Security     Bearer
// @Router       /data/dataset/list [get]
func (h *DataHandler) ListDataset(c *gin.Context) {
	if _, ok := getCurrentUserID(c); !ok {
		return
	}

	items, err := h.dataService.ListDataset(c.Request.Context())
	if err != nil {
		handleDataError(c, err, "failed to list dataset")
		return
	}

	c.JSON(http.StatusOK, items)
}

// ListDatasetByProjectID godoc
// @Summary      按项目查询数据集列表
// @Description  根据当前用户激活的项目查询关联的所有 Dataset
// @Tags         数据管理
// @Produce      json
// @Success      200      {array}   types.Dataset
// @Failure      400      {object}  errors.AppError
// @Failure      401      {object}  errors.AppError
// @Failure      500      {object}  errors.AppError
// @Security     Bearer
// @Router       /data/dataset/list-by-project [get]
func (h *DataHandler) ListDatasetByProjectID(c *gin.Context) {
	userID, ok := getCurrentUserID(c)
	if !ok {
		return
	}

	project, err := h.projectService.GetActiveProjectByUserID(c.Request.Context(), userID)
	if err != nil {
		handleDataError(c, err, "failed to get active project")
		return
	}

	items, err := h.dataService.ListDatasetByProjectID(c.Request.Context(), project.ID)
	if err != nil {
		handleDataError(c, err, "failed to list dataset by project id")
		return
	}

	c.JSON(http.StatusOK, items)
}

// PageDatasetByProjectID godoc
// @Summary      按项目分页查询数据集
// @Description  根据当前用户激活的项目分页查询关联的 Dataset 列表（只查项目下的数据集，不做 shared 过滤）
// @Tags         数据管理
// @Accept       json
// @Produce      json
// @Param        request  body      datasetByProjectPageRequest  true  "分页请求参数"
// @Success      200      {object}  map[string]interface{}
// @Failure      400      {object}  errors.AppError
// @Failure      401      {object}  errors.AppError
// @Failure      500      {object}  errors.AppError
// @Security     Bearer
// @Router       /data/dataset/list-by-project-page [post]
func (h *DataHandler) PageDatasetByProjectID(c *gin.Context) {
	userID, ok := getCurrentUserID(c)
	if !ok {
		return
	}

	var req datasetByProjectPageRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.Error(errors.NewValidationError("invalid request parameters").WithDetails(err.Error()))
		return
	}

	project, err := h.projectService.GetActiveProjectByUserID(c.Request.Context(), userID)
	if err != nil {
		handleDataError(c, err, "failed to get active project")
		return
	}

	result, err := h.dataService.PageDatasetByProjectID(c.Request.Context(), &req.Pagination, &req.QueryDataset, project.ID)
	if err != nil {
		handleDataError(c, err, "failed to page dataset by project id")
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"data":      result.Data,
		"total":     result.Total,
		"page":      result.Page,
		"page_size": result.PageSize,
	})
}

// PageSharedDataset godoc
// @Summary      分页查询共享数据集
// @Description  分页查询所有 go_dataset.shared = true 的数据集，并标记当前用户激活项目是否已绑定（bound）
// @Tags         数据管理
// @Accept       json
// @Produce      json
// @Param        request  body      datasetByProjectPageRequest  true  "分页请求参数"
// @Success      200      {object}  map[string]interface{}
// @Failure      400      {object}  errors.AppError
// @Failure      401      {object}  errors.AppError
// @Failure      404      {object}  errors.AppError
// @Failure      500      {object}  errors.AppError
// @Security     Bearer
// @Router       /data/dataset/list-shared-page [post]
func (h *DataHandler) PageSharedDataset(c *gin.Context) {
	userID, ok := getCurrentUserID(c)
	if !ok {
		return
	}

	var req datasetByProjectPageRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.Error(errors.NewValidationError("invalid request parameters").WithDetails(err.Error()))
		return
	}

	project, err := h.projectService.GetActiveProjectByUserID(c.Request.Context(), userID)
	if err != nil {
		handleDataError(c, err, "failed to get active project")
		return
	}

	result, err := h.dataService.PageSharedDataset(c.Request.Context(), &req.Pagination, &req.QueryDataset, project.ID)
	if err != nil {
		handleDataError(c, err, "failed to page shared dataset")
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"data":       result.Data,
		"total":      result.Total,
		"page":       result.Page,
		"page_size":  result.PageSize,
		"project_id": project.ID,
	})
}

// addSharedDatasetRequest binds shared datasets to the active project. IDs are
// JSON strings to match the int64-as-string convention of the data API.
type addSharedDatasetRequest struct {
	DatasetIDs []string `json:"dataset_ids" binding:"required,min=1"`
}

// AddSharedDatasetToProject godoc
// @Summary      添加共享数据集到当前项目
// @Description  把选中的共享数据集（go_dataset.shared = true）绑定到当前用户激活项目（写 go_project_dataset）；已绑定则跳过，接口幂等
// @Tags         数据管理
// @Accept       json
// @Produce      json
// @Param        request  body      addSharedDatasetRequest  true  "请求参数"
// @Success      200      {object}  types.AddSharedDatasetsResult
// @Failure      400      {object}  errors.AppError
// @Failure      401      {object}  errors.AppError
// @Failure      404      {object}  errors.AppError
// @Failure      500      {object}  errors.AppError
// @Security     Bearer
// @Router       /data/dataset/add-shared [post]
func (h *DataHandler) AddSharedDatasetToProject(c *gin.Context) {
	userID, ok := getCurrentUserID(c)
	if !ok {
		return
	}

	var req addSharedDatasetRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.Error(errors.NewValidationError("invalid request parameters").WithDetails(err.Error()))
		return
	}

	datasetIDs := make([]int64, 0, len(req.DatasetIDs))
	for _, raw := range req.DatasetIDs {
		id, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
		if err != nil || id == 0 {
			c.Error(errors.NewValidationError("invalid dataset id").WithDetails(raw))
			return
		}
		datasetIDs = append(datasetIDs, id)
	}

	project, err := h.projectService.GetActiveProjectByUserID(c.Request.Context(), userID)
	if err != nil {
		handleDataError(c, err, "failed to get active project")
		return
	}

	result, err := h.dataService.AddSharedDatasetsToProject(c.Request.Context(), project.ID, datasetIDs)
	if err != nil {
		handleDataError(c, err, "failed to add shared dataset to project")
		return
	}

	c.JSON(http.StatusOK, result)
}

// CreateProjectDataset godoc
// @Summary      创建项目-数据集映射
// @Description  创建 ProjectDataset 记录
// @Tags         数据管理
// @Accept       json
// @Produce      json
// @Param        request  body      types.ProjectDataset  true  "请求参数"
// @Success      200      {object}  types.ProjectDataset
// @Failure      400      {object}  errors.AppError
// @Failure      401      {object}  errors.AppError
// @Failure      404      {object}  errors.AppError
// @Failure      500      {object}  errors.AppError
// @Security     Bearer
// @Router       /data/project-dataset/create [post]
func (h *DataHandler) CreateProjectDataset(c *gin.Context) {
	if _, ok := getCurrentUserID(c); !ok {
		return
	}

	var req types.ProjectDataset
	if err := c.ShouldBindJSON(&req); err != nil {
		c.Error(errors.NewValidationError("invalid request parameters").WithDetails(err.Error()))
		return
	}

	if err := h.dataService.CreateProjectDataset(c.Request.Context(), &req); err != nil {
		handleDataError(c, err, "failed to create project dataset")
		return
	}

	c.JSON(http.StatusOK, req)
}

// GetProjectDataset godoc
// @Summary      获取项目-数据集映射
// @Description  按 ID 查询 ProjectDataset 详情
// @Tags         数据管理
// @Produce      json
// @Param        id       query     integer               true  "主键 ID"
// @Success      200      {object}  types.ProjectDataset
// @Failure      400      {object}  errors.AppError
// @Failure      401      {object}  errors.AppError
// @Failure      404      {object}  errors.AppError
// @Failure      500      {object}  errors.AppError
// @Security     Bearer
// @Router       /data/project-dataset/get [get]
func (h *DataHandler) GetProjectDataset(c *gin.Context) {
	if _, ok := getCurrentUserID(c); !ok {
		return
	}

	var req idQuery
	if err := c.ShouldBindQuery(&req); err != nil {
		c.Error(errors.NewValidationError("invalid query parameters").WithDetails(err.Error()))
		return
	}

	item, err := h.dataService.GetProjectDatasetByID(c.Request.Context(), req.ID)
	if err != nil {
		handleDataError(c, err, "failed to get project dataset")
		return
	}

	c.JSON(http.StatusOK, item)
}

// UpdateProjectDataset godoc
// @Summary      更新项目-数据集映射
// @Description  按 ID 更新 ProjectDataset 记录
// @Tags         数据管理
// @Accept       json
// @Produce      json
// @Param        request  body      types.ProjectDataset  true  "请求参数"
// @Success      200      {object}  map[string]string
// @Failure      400      {object}  errors.AppError
// @Failure      401      {object}  errors.AppError
// @Failure      404      {object}  errors.AppError
// @Failure      500      {object}  errors.AppError
// @Security     Bearer
// @Router       /data/project-dataset/update [post]
func (h *DataHandler) UpdateProjectDataset(c *gin.Context) {
	if _, ok := getCurrentUserID(c); !ok {
		return
	}

	var req types.ProjectDataset
	if err := c.ShouldBindJSON(&req); err != nil {
		c.Error(errors.NewValidationError("invalid request parameters").WithDetails(err.Error()))
		return
	}
	if req.ID == 0 {
		c.Error(errors.NewValidationError("id is required"))
		return
	}

	if err := h.dataService.UpdateProjectDataset(c.Request.Context(), &req); err != nil {
		handleDataError(c, err, "failed to update project dataset")
		return
	}

	c.JSON(http.StatusOK, gin.H{"message": "project dataset updated successfully"})
}

// DeleteProjectDataset godoc
// @Summary      删除项目-数据集映射
// @Description  按 ID 删除 ProjectDataset 记录
// @Tags         数据管理
// @Accept       json
// @Produce      json
// @Param        request  body      idBody                true  "请求参数"
// @Success      200      {object}  map[string]string
// @Failure      400      {object}  errors.AppError
// @Failure      401      {object}  errors.AppError
// @Failure      404      {object}  errors.AppError
// @Failure      500      {object}  errors.AppError
// @Security     Bearer
// @Router       /data/project-dataset/delete [post]
func (h *DataHandler) DeleteProjectDataset(c *gin.Context) {
	if _, ok := getCurrentUserID(c); !ok {
		return
	}

	var req idBody
	if err := c.ShouldBindJSON(&req); err != nil {
		c.Error(errors.NewValidationError("invalid request parameters").WithDetails(err.Error()))
		return
	}

	if err := h.dataService.DeleteProjectDataset(c.Request.Context(), req.ID); err != nil {
		handleDataError(c, err, "failed to delete project dataset")
		return
	}

	c.JSON(http.StatusOK, gin.H{"message": "project dataset deleted successfully"})
}

// ListProjectDataset godoc
// @Summary      项目-数据集映射列表
// @Description  查询 ProjectDataset 列表
// @Tags         数据管理
// @Produce      json
// @Success      200      {array}   types.ProjectDataset
// @Failure      401      {object}  errors.AppError
// @Failure      500      {object}  errors.AppError
// @Security     Bearer
// @Router       /data/project-dataset/list [get]
func (h *DataHandler) ListProjectDataset(c *gin.Context) {
	if _, ok := getCurrentUserID(c); !ok {
		return
	}

	items, err := h.dataService.ListProjectDataset(c.Request.Context())
	if err != nil {
		handleDataError(c, err, "failed to list project dataset")
		return
	}

	c.JSON(http.StatusOK, items)
}

// CreateFile godoc
// @Summary      创建文件
// @Description  创建 File 记录
// @Tags         数据管理
// @Accept       json
// @Produce      json
// @Param        request  body      types.File        true  "请求参数"
// @Success      200      {object}  types.File
// @Failure      400      {object}  errors.AppError
// @Failure      401      {object}  errors.AppError
// @Failure      404      {object}  errors.AppError
// @Failure      500      {object}  errors.AppError
// @Security     Bearer
// @Router       /data/file/create [post]
func (h *DataHandler) CreateFile(c *gin.Context) {
	if _, ok := getCurrentUserID(c); !ok {
		return
	}

	var req types.File
	if err := c.ShouldBindJSON(&req); err != nil {
		c.Error(errors.NewValidationError("invalid request parameters").WithDetails(err.Error()))
		return
	}

	if err := h.dataService.CreateFile(c.Request.Context(), &req); err != nil {
		handleDataError(c, err, "failed to create file")
		return
	}

	c.JSON(http.StatusOK, req)
}

// GetFile godoc
// @Summary      获取文件
// @Description  按 ID 查询 File 详情
// @Tags         数据管理
// @Produce      json
// @Param        id       query     integer           true  "主键 ID"
// @Success      200      {object}  types.File
// @Failure      400      {object}  errors.AppError
// @Failure      401      {object}  errors.AppError
// @Failure      404      {object}  errors.AppError
// @Failure      500      {object}  errors.AppError
// @Security     Bearer
// @Router       /data/file/get [get]
func (h *DataHandler) GetFile(c *gin.Context) {
	if _, ok := getCurrentUserID(c); !ok {
		return
	}

	var req idQuery
	if err := c.ShouldBindQuery(&req); err != nil {
		c.Error(errors.NewValidationError("invalid query parameters").WithDetails(err.Error()))
		return
	}

	item, err := h.dataService.GetFileByID(c.Request.Context(), req.ID)
	if err != nil {
		handleDataError(c, err, "failed to get file")
		return
	}

	c.JSON(http.StatusOK, item)
}

// UpdateFile godoc
// @Summary      更新文件
// @Description  按 ID 更新 File 记录
// @Tags         数据管理
// @Accept       json
// @Produce      json
// @Param        request  body      types.File        true  "请求参数"
// @Success      200      {object}  map[string]string
// @Failure      400      {object}  errors.AppError
// @Failure      401      {object}  errors.AppError
// @Failure      404      {object}  errors.AppError
// @Failure      500      {object}  errors.AppError
// @Security     Bearer
// @Router       /data/file/update [post]
func (h *DataHandler) UpdateFile(c *gin.Context) {
	if _, ok := getCurrentUserID(c); !ok {
		return
	}

	var req types.File
	if err := c.ShouldBindJSON(&req); err != nil {
		c.Error(errors.NewValidationError("invalid request parameters").WithDetails(err.Error()))
		return
	}
	if req.ID == 0 {
		c.Error(errors.NewValidationError("id is required"))
		return
	}

	if err := h.dataService.UpdateFile(c.Request.Context(), &req); err != nil {
		handleDataError(c, err, "failed to update file")
		return
	}

	c.JSON(http.StatusOK, gin.H{"message": "file updated successfully"})
}

// DeleteFile godoc
// @Summary      删除文件
// @Description  按 ID 删除 File，并手动清理关联映射关系
// @Tags         数据管理
// @Accept       json
// @Produce      json
// @Param        request  body      idBody            true  "请求参数"
// @Success      200      {object}  map[string]string
// @Failure      400      {object}  errors.AppError
// @Failure      401      {object}  errors.AppError
// @Failure      404      {object}  errors.AppError
// @Failure      500      {object}  errors.AppError
// @Security     Bearer
// @Router       /data/file/delete [post]
func (h *DataHandler) DeleteFile(c *gin.Context) {
	if _, ok := getCurrentUserID(c); !ok {
		return
	}

	var req idBody
	if err := c.ShouldBindJSON(&req); err != nil {
		c.Error(errors.NewValidationError("invalid request parameters").WithDetails(err.Error()))
		return
	}

	if err := h.dataService.DeleteFile(c.Request.Context(), req.ID); err != nil {
		handleDataError(c, err, "failed to delete file")
		return
	}

	c.JSON(http.StatusOK, gin.H{"message": "file deleted successfully"})
}

// ListFile godoc
// @Summary      文件列表
// @Description  查询 File 列表
// @Tags         数据管理
// @Produce      json
// @Success      200      {array}   types.File
// @Failure      401      {object}  errors.AppError
// @Failure      500      {object}  errors.AppError
// @Security     Bearer
// @Router       /data/file/list [get]
func (h *DataHandler) ListFile(c *gin.Context) {
	if _, ok := getCurrentUserID(c); !ok {
		return
	}

	items, err := h.dataService.ListFile(c.Request.Context())
	if err != nil {
		handleDataError(c, err, "failed to list file")
		return
	}

	c.JSON(http.StatusOK, items)
}

// ListFileByAssayID godoc
// @Summary      按 Assay 查询文件列表
// @Description  返回某个 Assay 所拥有的全部文件（无文件时返回空数组）
// @Tags         数据管理
// @Produce      json
// @Param        assay_id  query     integer           true  "Assay 主键 ID"
// @Success      200       {array}   types.File
// @Failure      400       {object}  errors.AppError
// @Failure      401       {object}  errors.AppError
// @Failure      500       {object}  errors.AppError
// @Security     Bearer
// @Router       /data/file/list-by-assay [get]
func (h *DataHandler) ListFileByAssayID(c *gin.Context) {
	if _, ok := getCurrentUserID(c); !ok {
		return
	}

	var req assayIDQuery
	if err := c.ShouldBindQuery(&req); err != nil {
		c.Error(errors.NewValidationError("invalid query parameters").WithDetails(err.Error()))
		return
	}

	items, err := h.dataService.ListFileByAssayID(c.Request.Context(), req.AssayID)
	if err != nil {
		handleDataError(c, err, "failed to list file by assay id")
		return
	}

	c.JSON(http.StatusOK, items)
}

// ListFileByAnalysisNodeID godoc
// @Summary      按分析节点查询文件列表
// @Description  返回某个分析节点（analysis_nodes）产出的全部文件，通过 go_file.analysis_node_id 关联（无文件时返回空数组）
// @Tags         数据管理
// @Produce      json
// @Param        analysis_node_id  query     integer           true  "分析节点主键 ID"
// @Success      200               {array}   types.File
// @Failure      400               {object}  errors.AppError
// @Failure      401               {object}  errors.AppError
// @Failure      500               {object}  errors.AppError
// @Security     Bearer
// @Router       /data/file/list-by-analysis-node [get]
func (h *DataHandler) ListFileByAnalysisNodeID(c *gin.Context) {
	if _, ok := getCurrentUserID(c); !ok {
		return
	}

	var req analysisNodeIDQuery
	if err := c.ShouldBindQuery(&req); err != nil {
		c.Error(errors.NewValidationError("invalid query parameters").WithDetails(err.Error()))
		return
	}

	items, err := h.dataService.ListFileByAnalysisNodeID(c.Request.Context(), req.AnalysisNodeID)
	if err != nil {
		handleDataError(c, err, "failed to list file by analysis node id")
		return
	}

	c.JSON(http.StatusOK, items)
}

// GetFileColumns godoc
// @Summary      获取文件列名
// @Description  按文件 ID 读取其列名：tsv/csv 返回扁平的列数组，Excel 返回按 sheet 名分组的列
// @Tags         数据管理
// @Produce      json
// @Param        id       query     integer           true  "文件主键 ID"
// @Success      200      {object}  map[string]interface{}
// @Failure      400      {object}  errors.AppError
// @Failure      401      {object}  errors.AppError
// @Failure      404      {object}  errors.AppError
// @Failure      500      {object}  errors.AppError
// @Security     Bearer
// @Router       /data/file/columns [get]
func (h *DataHandler) GetFileColumns(c *gin.Context) {
	if _, ok := getCurrentUserID(c); !ok {
		return
	}

	var req idQuery
	if err := c.ShouldBindQuery(&req); err != nil {
		c.Error(errors.NewValidationError("invalid query parameters").WithDetails(err.Error()))
		return
	}

	item, err := h.dataService.GetFileByID(c.Request.Context(), req.ID)
	if err != nil {
		handleDataError(c, err, "failed to get file")
		return
	}

	columns, ok := readFileColumns(item.Path, item.Format, item.ID)
	if !ok {
		// File is missing or its format is not tabular; columns stay empty.
		columns = nil
	}

	c.JSON(http.StatusOK, gin.H{"file_id": item.ID, "columns": columns})
}

// ListFileRoles godoc
// @Summary      查询文件角色选项
// @Description  返回 go_file.role / go_assay.role 的合法取值（DEFAULT / TABLE / DATABASE），供前端下拉框使用
// @Tags         数据管理
// @Produce      json
// @Success      200  {array}   types.RoleOption
// @Failure      401  {object}  errors.AppError
// @Security     Bearer
// @Router       /data/file/roles [get]
func (h *DataHandler) ListFileRoles(c *gin.Context) {
	if _, ok := getCurrentUserID(c); !ok {
		return
	}

	c.JSON(http.StatusOK, types.Roles())
}

// ListFileByProjectID godoc
// @Summary      按项目查询文件列表
// @Description  根据 project_id 查询关联的所有文件；支持按 go_file.role 过滤
// @Tags         数据管理
// @Produce      json
// @Param        project_id  query     string           true  "项目业务ID"
// @Param        role        query     []string         false "角色过滤，可多选；不传默认查询全部" collectionFormat(multi)
// @Success      200         {array}   types.FileWithDatasetInfo
// @Failure      400         {object}  errors.AppError
// @Failure      401         {object}  errors.AppError
// @Failure      500         {object}  errors.AppError
// @Security     Bearer
// @Router       /data/file/list-by-project [get]
func (h *DataHandler) ListFileByProjectID(c *gin.Context) {
	if _, ok := getCurrentUserID(c); !ok {
		return
	}

	var req projectFileQuery
	if err := c.ShouldBindQuery(&req); err != nil {
		c.Error(errors.NewValidationError("invalid query parameters").WithDetails(err.Error()))
		return
	}

	roles := types.NormalizeRoles(req.Roles)

	items, err := h.dataService.ListFileByProjectID(c.Request.Context(), req.ProjectID, roles)
	if err != nil {
		handleDataError(c, err, "failed to list file by project id")
		return
	}

	result := make([]map[string]interface{}, 0, len(items))
	for _, item := range items {
		compatItem, err := buildCompatFileItem(item)
		if err != nil {
			handleDataError(c, err, "failed to build file response")
			return
		}
		result = append(result, compatItem)
	}

	c.JSON(http.StatusOK, result)
}

// ListFileByProjectIDGroupByRole godoc
// @Summary      按项目查询文件列表并按角色分组
// @Description  根据 project_id 查询关联文件，并按 role 分组
// @Tags         数据管理
// @Produce      json
// @Param        project_id  query     string                      true  "项目业务ID"
// @Success      200         {object}  map[string][]types.FileWithDatasetInfo
// @Failure      400         {object}  errors.AppError
// @Failure      401         {object}  errors.AppError
// @Failure      500         {object}  errors.AppError
// @Security     Bearer
// @Router       /data/file/list-by-project-group [get]
func (h *DataHandler) ListFileByProjectIDGroupByRole(c *gin.Context) {
	if _, ok := getCurrentUserID(c); !ok {
		return
	}

	var req projectIDQuery
	if err := c.ShouldBindQuery(&req); err != nil {
		c.Error(errors.NewValidationError("invalid query parameters").WithDetails(err.Error()))
		return
	}

	items, err := h.dataService.ListFileByProjectIDGroupByRole(c.Request.Context(), req.ProjectID)
	if err != nil {
		handleDataError(c, err, "failed to list grouped file by project id")
		return
	}

	result := make(map[string]interface{}, len(items))
	for _, group := range items {
		groupItems := make([]map[string]interface{}, 0, len(group.Items))
		for _, item := range group.Items {
			compatItem, err := buildCompatFileItem(item)
			if err != nil {
				handleDataError(c, err, "failed to build grouped file response")
				return
			}
			groupItems = append(groupItems, compatItem)
		}
		result[string(group.Role)] = groupItems
	}

	c.JSON(http.StatusOK, result)
}

// AddFileToDataset godoc
// @Summary      按路径添加文件到数据集
// @Description  根据 BaseDir + path 检查文件是否存在，创建 File 记录并关联到 Dataset
// @Tags         数据管理
// @Accept       json
// @Produce      json
// @Param        request  body      types.AddFileToDatasetRequest  true  "请求参数"
// @Success      200      {object}  types.AddFileToDatasetResponse
// @Failure      400      {object}  errors.AppError
// @Failure      401      {object}  errors.AppError
// @Failure      404      {object}  errors.AppError
// @Failure      500      {object}  errors.AppError
// @Security     Bearer
// @Router       /data/dataset-file/add-file [post]
func (h *DataHandler) AddFileToDataset(c *gin.Context) {
	if _, ok := getCurrentUserID(c); !ok {
		return
	}

	userID, _ := getCurrentUserID(c)
	project, err := h.projectService.GetActiveProjectByUserID(c.Request.Context(), userID)
	if err != nil {
		handleDataError(c, err, "failed to get active project")
		return
	}

	var req types.AddFileToDatasetRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.Error(errors.NewValidationError("invalid request parameters").WithDetails(err.Error()))
		return
	}
	req.ProjectID = project.ID

	result, err := h.dataService.AddFileToDataset(c.Request.Context(), &req)
	if err != nil {
		handleDataError(c, err, "failed to add file to dataset")
		return
	}

	c.JSON(http.StatusOK, result)
}

// CreateDatasetDir godoc
// @Summary      在数据集目录中创建文件夹
// @Description  在数据集工作目录（parent_id 为 0 时）或指定目录行下创建物理文件夹，并注册为 is_dir=true 的 go_file 绑定到数据集
// @Tags         数据管理
// @Accept       json
// @Produce      json
// @Param        request  body      createDatasetDirRequest  true  "请求参数"
// @Success      200      {object}  types.File
// @Failure      400      {object}  errors.AppError
// @Failure      401      {object}  errors.AppError
// @Failure      404      {object}  errors.AppError
// @Failure      409      {object}  errors.AppError
// @Failure      500      {object}  errors.AppError
// @Security     Bearer
// @Router       /data/dataset/dir/create [post]
func (h *DataHandler) CreateDatasetDir(c *gin.Context) {
	userID, ok := getCurrentUserID(c)
	if !ok {
		return
	}

	var req createDatasetDirRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.Error(errors.NewValidationError("invalid request parameters").WithDetails(err.Error()))
		return
	}

	project, err := h.projectService.GetActiveProjectByUserID(c.Request.Context(), userID)
	if err != nil {
		handleDataError(c, err, "failed to get active project")
		return
	}

	file, err := h.dataService.CreateDatasetDir(c.Request.Context(), req.DatasetID, project.ID, req.ParentID, req.Name)
	if err != nil {
		handleDataError(c, err, "failed to create dataset dir")
		return
	}

	c.JSON(http.StatusOK, file)
}

// UploadFileToDataset godoc
// @Summary      上传本地文件到数据集
// @Description  接收 multipart 表单（dataset_id / parent_id / role / file），把文件保存到数据集工作目录（或 parent_id 指定的目录）下，创建 File 记录并关联到 Dataset
// @Tags         数据管理
// @Accept       mpfd
// @Produce      json
// @Param        dataset_id  formData  integer  true  "数据集ID"
// @Param        parent_id   formData  integer  false "目标目录行 ID（go_file.id，IsDir=true）；0 表示数据集根目录"
// @Param        role        formData  string   false "文件角色（go_file.role），默认 DEFAULT"
// @Param        file_name   formData  string   false "展示文件名，默认使用上传文件原名"
// @Param        file        formData  file     true  "上传的文件"
// @Success      200         {object}  types.AddFileToDatasetResponse
// @Failure      400         {object}  errors.AppError
// @Failure      401         {object}  errors.AppError
// @Failure      404         {object}  errors.AppError
// @Failure      500         {object}  errors.AppError
// @Security     Bearer
// @Router       /data/dataset-file/upload [post]
func (h *DataHandler) UploadFileToDataset(c *gin.Context) {
	userID, ok := getCurrentUserID(c)
	if !ok {
		return
	}

	var form uploadFileToDatasetForm
	if err := c.ShouldBind(&form); err != nil {
		c.Error(errors.NewValidationError("invalid request parameters").WithDetails(err.Error()))
		return
	}

	fileHeader, err := c.FormFile("file")
	if err != nil {
		c.Error(errors.NewValidationError("missing upload file").WithDetails(err.Error()))
		return
	}
	if fileHeader.Size <= 0 {
		c.Error(errors.NewValidationError("empty upload file"))
		return
	}

	project, err := h.projectService.GetActiveProjectByUserID(c.Request.Context(), userID)
	if err != nil {
		handleDataError(c, err, "failed to get active project")
		return
	}

	src, err := fileHeader.Open()
	if err != nil {
		handleDataError(c, err, "failed to open upload file")
		return
	}
	defer src.Close()

	fileName := strings.TrimSpace(form.FileName)
	if fileName == "" {
		fileName = fileHeader.Filename
	}

	result, err := h.dataService.UploadFileToDataset(
		c.Request.Context(),
		form.DatasetID,
		project.ID,
		form.ParentID,
		types.NormalizeRole(form.Role),
		fileName,
		src,
	)
	if err != nil {
		handleDataError(c, err, "failed to upload file to dataset")
		return
	}

	c.JSON(http.StatusOK, result)
}

// CreateAssay godoc
// @Summary      创建 Assay
// @Description  创建 Assay 记录
// @Tags         数据管理
// @Accept       json
// @Produce      json
// @Param        request  body      types.Assay      true  "请求参数"
// @Success      200      {object}  types.Assay
// @Failure      400      {object}  errors.AppError
// @Failure      401      {object}  errors.AppError
// @Failure      404      {object}  errors.AppError
// @Failure      500      {object}  errors.AppError
// @Security     Bearer
// @Router       /data/assay/create [post]
func (h *DataHandler) CreateAssay(c *gin.Context) {
	if _, ok := getCurrentUserID(c); !ok {
		return
	}

	var req types.Assay
	if err := c.ShouldBindJSON(&req); err != nil {
		c.Error(errors.NewValidationError("invalid request parameters").WithDetails(err.Error()))
		return
	}

	if err := h.dataService.CreateAssay(c.Request.Context(), &req); err != nil {
		handleDataError(c, err, "failed to create assay")
		return
	}

	c.JSON(http.StatusOK, req)
}

// GetAssay godoc
// @Summary      获取 Assay
// @Description  按 ID 查询 Assay 详情
// @Tags         数据管理
// @Produce      json
// @Param        id       query     integer           true  "主键 ID"
// @Success      200      {object}  types.Assay
// @Failure      400      {object}  errors.AppError
// @Failure      401      {object}  errors.AppError
// @Failure      404      {object}  errors.AppError
// @Failure      500      {object}  errors.AppError
// @Security     Bearer
// @Router       /data/assay/get [get]
func (h *DataHandler) GetAssay(c *gin.Context) {
	if _, ok := getCurrentUserID(c); !ok {
		return
	}

	var req idQuery
	if err := c.ShouldBindQuery(&req); err != nil {
		c.Error(errors.NewValidationError("invalid query parameters").WithDetails(err.Error()))
		return
	}

	item, err := h.dataService.GetAssayByID(c.Request.Context(), req.ID)
	if err != nil {
		handleDataError(c, err, "failed to get assay")
		return
	}

	c.JSON(http.StatusOK, item)
}

// UpdateAssay godoc
// @Summary      更新 Assay
// @Description  按 ID 更新 Assay 记录
// @Tags         数据管理
// @Accept       json
// @Produce      json
// @Param        request  body      types.Assay      true  "请求参数"
// @Success      200      {object}  map[string]string
// @Failure      400      {object}  errors.AppError
// @Failure      401      {object}  errors.AppError
// @Failure      404      {object}  errors.AppError
// @Failure      500      {object}  errors.AppError
// @Security     Bearer
// @Router       /data/assay/update [post]
func (h *DataHandler) UpdateAssay(c *gin.Context) {
	if _, ok := getCurrentUserID(c); !ok {
		return
	}

	var req types.Assay
	if err := c.ShouldBindJSON(&req); err != nil {
		c.Error(errors.NewValidationError("invalid request parameters").WithDetails(err.Error()))
		return
	}
	if req.ID == 0 {
		c.Error(errors.NewValidationError("id is required"))
		return
	}

	if err := h.dataService.UpdateAssay(c.Request.Context(), &req); err != nil {
		handleDataError(c, err, "failed to update assay")
		return
	}

	c.JSON(http.StatusOK, gin.H{"message": "assay updated successfully"})
}

// DeleteAssay godoc
// @Summary      删除 Assay
// @Description  按 ID 删除 Assay，并手动清理关联映射关系
// @Tags         数据管理
// @Accept       json
// @Produce      json
// @Param        request  body      idBody            true  "请求参数"
// @Success      200      {object}  map[string]string
// @Failure      400      {object}  errors.AppError
// @Failure      401      {object}  errors.AppError
// @Failure      404      {object}  errors.AppError
// @Failure      500      {object}  errors.AppError
// @Security     Bearer
// @Router       /data/assay/delete [post]
func (h *DataHandler) DeleteAssay(c *gin.Context) {
	if _, ok := getCurrentUserID(c); !ok {
		return
	}

	var req idBody
	if err := c.ShouldBindJSON(&req); err != nil {
		c.Error(errors.NewValidationError("invalid request parameters").WithDetails(err.Error()))
		return
	}

	if err := h.dataService.DeleteAssay(c.Request.Context(), req.ID); err != nil {
		handleDataError(c, err, "failed to delete assay")
		return
	}

	c.JSON(http.StatusOK, gin.H{"message": "assay deleted successfully"})
}

// ListAssay godoc
// @Summary      Assay 列表
// @Description  查询 Assay 列表
// @Tags         数据管理
// @Produce      json
// @Success      200      {array}   types.Assay
// @Failure      401      {object}  errors.AppError
// @Failure      500      {object}  errors.AppError
// @Security     Bearer
// @Router       /data/assay/list [get]
func (h *DataHandler) ListAssay(c *gin.Context) {
	if _, ok := getCurrentUserID(c); !ok {
		return
	}

	items, err := h.dataService.ListAssay(c.Request.Context())
	if err != nil {
		handleDataError(c, err, "failed to list assay")
		return
	}

	c.JSON(http.StatusOK, items)
}

// ListAssayByProjectID godoc
// @Summary      按当前激活项目查询 Assay 列表
// @Description  查询当前用户激活项目下所有样本的 Assay
// @Tags         数据管理
// @Produce      json
// @Success      200         {array}   types.AssayWithDatasetInfo
// @Failure      401         {object}  errors.AppError
// @Failure      404         {object}  errors.AppError
// @Failure      500         {object}  errors.AppError
// @Security     Bearer
// @Router       /data/assay/list-by-project [get]
func (h *DataHandler) ListAssayByProjectID(c *gin.Context) {
	userID, ok := getCurrentUserID(c)
	if !ok {
		return
	}

	project, err := h.projectService.GetActiveProjectByUserID(c.Request.Context(), userID)
	if err != nil {
		handleDataError(c, err, "failed to get active project by user id")
		return
	}

	items, err := h.dataService.ListAssayByProjectID(c.Request.Context(), project.ID, nil)
	if err != nil {
		handleDataError(c, err, "failed to list assay by project id")
		return
	}

	c.JSON(http.StatusOK, items)
}

// PageAssayByProjectID godoc
// @Summary      按项目分页查询 Assay
// @Description  根据 project_id 分页查询其下的 Assay，并返回所属 dataset 等信息
// @Tags         数据管理
// @Accept       json
// @Produce      json
// @Param        request  body      assayByProjectPageRequest  true  "分页请求参数"
// @Success      200      {object}  map[string]interface{}
// @Failure      400      {object}  errors.AppError
// @Failure      401      {object}  errors.AppError
// @Failure      500      {object}  errors.AppError
// @Security     Bearer
// @Router       /data/assay/list-by-project-page [post]
func (h *DataHandler) PageAssayByProjectID(c *gin.Context) {
	userID, ok := getCurrentUserID(c)
	if !ok {
		return
	}

	var req assayByProjectPageRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.Error(errors.NewValidationError("invalid request parameters").WithDetails(err.Error()))
		return
	}
	project, err := h.projectService.GetActiveProjectByUserID(c.Request.Context(), userID)
	if err != nil {
		handleDataError(c, err, "failed to get active project by user id")
		return
	}

	result, err := h.dataService.PageAssayByProjectID(c.Request.Context(), &req.Pagination, project.ID)
	if err != nil {
		handleDataError(c, err, "failed to page assay by project id")
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"data":      result.Data,
		"total":     result.Total,
		"page":      result.Page,
		"page_size": result.PageSize,
	})
}

// CreateDatasetAssay godoc
// @Summary      创建数据集-Assay 映射
// @Description  创建 DatasetAssay 记录（数据集直接与 Assay 关联）
// @Tags         数据管理
// @Accept       json
// @Produce      json
// @Param        request  body      types.DatasetAssay  true  "请求参数"
// @Success      200      {object}  types.DatasetAssay
// @Failure      400      {object}  errors.AppError
// @Failure      401      {object}  errors.AppError
// @Failure      404      {object}  errors.AppError
// @Failure      500      {object}  errors.AppError
// @Security     Bearer
// @Router       /data/dataset-assay/create [post]
func (h *DataHandler) CreateDatasetAssay(c *gin.Context) {
	if _, ok := getCurrentUserID(c); !ok {
		return
	}

	var req types.DatasetAssay
	if err := c.ShouldBindJSON(&req); err != nil {
		c.Error(errors.NewValidationError("invalid request parameters").WithDetails(err.Error()))
		return
	}

	if err := h.dataService.CreateDatasetAssay(c.Request.Context(), &req); err != nil {
		handleDataError(c, err, "failed to create dataset assay")
		return
	}

	c.JSON(http.StatusOK, req)
}

// GetDatasetAssay godoc
// @Summary      获取数据集-Assay 映射
// @Description  按 ID 查询 DatasetAssay 详情
// @Tags         数据管理
// @Produce      json
// @Param        id       query     integer               true  "主键 ID"
// @Success      200      {object}  types.DatasetAssay
// @Failure      400      {object}  errors.AppError
// @Failure      401      {object}  errors.AppError
// @Failure      404      {object}  errors.AppError
// @Failure      500      {object}  errors.AppError
// @Security     Bearer
// @Router       /data/dataset-assay/get [get]
func (h *DataHandler) GetDatasetAssay(c *gin.Context) {
	if _, ok := getCurrentUserID(c); !ok {
		return
	}

	var req idQuery
	if err := c.ShouldBindQuery(&req); err != nil {
		c.Error(errors.NewValidationError("invalid query parameters").WithDetails(err.Error()))
		return
	}

	item, err := h.dataService.GetDatasetAssayByID(c.Request.Context(), req.ID)
	if err != nil {
		handleDataError(c, err, "failed to get dataset assay")
		return
	}

	c.JSON(http.StatusOK, item)
}

// GetDatasetAssayByAssayID godoc
// @Summary      按 Assay 查询数据集映射
// @Description  返回 Assay 绑定的 DatasetAssay；尚未绑定任何数据集时返回 null
// @Tags         数据管理
// @Produce      json
// @Param        assay_id  query     integer               true  "Assay 主键 ID"
// @Success      200       {object}  types.DatasetAssay
// @Failure      400       {object}  errors.AppError
// @Failure      401       {object}  errors.AppError
// @Failure      500       {object}  errors.AppError
// @Security     Bearer
// @Router       /data/dataset-assay/get-by-assay [get]
func (h *DataHandler) GetDatasetAssayByAssayID(c *gin.Context) {
	if _, ok := getCurrentUserID(c); !ok {
		return
	}

	var req assayIDQuery
	if err := c.ShouldBindQuery(&req); err != nil {
		c.Error(errors.NewValidationError("invalid query parameters").WithDetails(err.Error()))
		return
	}

	item, err := h.dataService.GetDatasetAssayByAssayID(c.Request.Context(), req.AssayID)
	if err != nil {
		// An assay that is not bound to a dataset yet is a normal state, not an error.
		if stderrs.Is(err, gorm.ErrRecordNotFound) {
			c.JSON(http.StatusOK, nil)
			return
		}
		handleDataError(c, err, "failed to get dataset assay by assay id")
		return
	}

	c.JSON(http.StatusOK, item)
}

// UpdateDatasetAssay godoc
// @Summary      更新数据集-Assay 映射
// @Description  按 ID 更新 DatasetAssay 记录
// @Tags         数据管理
// @Accept       json
// @Produce      json
// @Param        request  body      types.DatasetAssay   true  "请求参数"
// @Success      200      {object}  map[string]string
// @Failure      400      {object}  errors.AppError
// @Failure      401      {object}  errors.AppError
// @Failure      404      {object}  errors.AppError
// @Failure      500      {object}  errors.AppError
// @Security     Bearer
// @Router       /data/dataset-assay/update [post]
func (h *DataHandler) UpdateDatasetAssay(c *gin.Context) {
	if _, ok := getCurrentUserID(c); !ok {
		return
	}

	var req types.DatasetAssay
	if err := c.ShouldBindJSON(&req); err != nil {
		c.Error(errors.NewValidationError("invalid request parameters").WithDetails(err.Error()))
		return
	}
	if req.ID == 0 {
		c.Error(errors.NewValidationError("id is required"))
		return
	}

	if err := h.dataService.UpdateDatasetAssay(c.Request.Context(), &req); err != nil {
		handleDataError(c, err, "failed to update dataset assay")
		return
	}

	c.JSON(http.StatusOK, gin.H{"message": "dataset assay updated successfully"})
}

// DeleteDatasetAssay godoc
// @Summary      删除数据集-Assay 映射
// @Description  按 ID 删除 DatasetAssay 记录
// @Tags         数据管理
// @Accept       json
// @Produce      json
// @Param        request  body      idBody                true  "请求参数"
// @Success      200      {object}  map[string]string
// @Failure      400      {object}  errors.AppError
// @Failure      401      {object}  errors.AppError
// @Failure      404      {object}  errors.AppError
// @Failure      500      {object}  errors.AppError
// @Security     Bearer
// @Router       /data/dataset-assay/delete [post]
func (h *DataHandler) DeleteDatasetAssay(c *gin.Context) {
	if _, ok := getCurrentUserID(c); !ok {
		return
	}

	var req idBody
	if err := c.ShouldBindJSON(&req); err != nil {
		c.Error(errors.NewValidationError("invalid request parameters").WithDetails(err.Error()))
		return
	}

	if err := h.dataService.DeleteDatasetAssay(c.Request.Context(), req.ID); err != nil {
		handleDataError(c, err, "failed to delete dataset assay")
		return
	}

	c.JSON(http.StatusOK, gin.H{"message": "dataset assay deleted successfully"})
}

// ListDatasetAssay godoc
// @Summary      数据集-Assay 映射列表
// @Description  查询 DatasetAssay 列表
// @Tags         数据管理
// @Produce      json
// @Success      200      {array}   types.DatasetAssay
// @Failure      401      {object}  errors.AppError
// @Failure      500      {object}  errors.AppError
// @Security     Bearer
// @Router       /data/dataset-assay/list [get]
func (h *DataHandler) ListDatasetAssay(c *gin.Context) {
	if _, ok := getCurrentUserID(c); !ok {
		return
	}

	items, err := h.dataService.ListDatasetAssay(c.Request.Context())
	if err != nil {
		handleDataError(c, err, "failed to list dataset assay")
		return
	}

	c.JSON(http.StatusOK, items)
}

// ImportAssayTSV godoc
// @Summary      通过 TSV 导入 Assay/File
// @Description  解析 TSV 文本（表头为列名），按 dataset+sample_name+assay_role、assay+文件列 逐级 upsert；未映射的列作为 File 列（FileKey=列名）
// @Tags         数据管理
// @Accept       json
// @Produce      json
// @Param        request  body      types.ImportAssayTSVRequest  true  "请求参数"
// @Success      200      {object}  types.ImportAssayTSVResult
// @Failure      400      {object}  errors.AppError
// @Failure      401      {object}  errors.AppError
// @Failure      404      {object}  errors.AppError
// @Failure      500      {object}  errors.AppError
// @Security     Bearer
// @Router       /data/import/assay-tsv [post]
func (h *DataHandler) ImportAssayTSV(c *gin.Context) {
	userID, ok := getCurrentUserID(c)
	if !ok {
		return
	}

	var req types.ImportAssayTSVRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.Error(errors.NewValidationError("invalid request parameters").WithDetails(err.Error()))
		return
	}

	project, err := h.projectService.GetActiveProjectByUserID(c.Request.Context(), userID)
	if err != nil {
		handleDataError(c, err, "failed to get active project by user id")
		return
	}
	req.ProjectID = project.ID

	result, err := h.dataService.ImportAssayTSV(c.Request.Context(), &req)
	if err != nil {
		handleDataError(c, err, "failed to import assay tsv")
		return
	}

	c.JSON(http.StatusOK, result)
}
