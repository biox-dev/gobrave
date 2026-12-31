package handler

import (
	"archive/zip"
	stderrs "errors"
	"fmt"
	"io"
	"mime"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	appErrors "github.com/biox-dev/gobrave/internal/errors"
	"github.com/biox-dev/gobrave/internal/logger"
	"github.com/biox-dev/gobrave/internal/types"
	"github.com/biox-dev/gobrave/internal/utils"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

// exportAnalysisNodesZipRequest 是 POST /analysis/node/export-zip 的请求体。
type exportAnalysisNodesZipRequest struct {
	// AnalysisNodeIDs 是待导出节点的 analysis_nodes.id 列表；第一个节点决定
	// 归档目录归属的脚本（script.Dir 与 script.Name）。
	AnalysisNodeIDs []int64ID `json:"analysis_node_ids"`
}

// ExportAnalysisNodesZip 把一组分析节点 OutputDirectory 下的内容拷贝到
// <projectDir>/export/<scriptName_当前时间>/<nodeName>/，再把该顶层目录打包成 zip
// 以附件形式返回给浏览器下载。
func (h *AnalysisHandler) ExportAnalysisNodesZip(c *gin.Context) {
	if _, ok := getCurrentUserID(c); !ok {
		return
	}

	var req exportAnalysisNodesZipRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.Error(appErrors.NewValidationError("invalid request body").WithDetails(err.Error()))
		return
	}
	if len(req.AnalysisNodeIDs) == 0 {
		c.Error(appErrors.NewValidationError("analysis_node_ids is required"))
		return
	}

	nodeIDs := make([]int64, 0, len(req.AnalysisNodeIDs))
	seen := make(map[int64]struct{}, len(req.AnalysisNodeIDs))
	for _, raw := range req.AnalysisNodeIDs {
		id := int64(raw)
		if id <= 0 {
			c.Error(appErrors.NewValidationError("analysis_node_ids must contain positive integers"))
			return
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		nodeIDs = append(nodeIDs, id)
	}
	if len(nodeIDs) == 0 {
		c.Error(appErrors.NewValidationError("analysis_node_ids is required"))
		return
	}

	ctx := c.Request.Context()
	nodes := make([]*types.AnalysisNode, 0, len(nodeIDs))
	for _, id := range nodeIDs {
		node, err := h.analysisService.GetAnalysisNodeByID(ctx, id)
		if err != nil {
			if stderrs.Is(err, gorm.ErrRecordNotFound) {
				c.Error(appErrors.NewNotFoundError(fmt.Sprintf("analysis node %d not found", id)))
				return
			}
			c.Error(appErrors.NewInternalServerError("failed to get analysis node").WithDetails(err.Error()))
			return
		}
		nodes = append(nodes, node)
	}

	firstNode := nodes[0]
	if firstNode.ScriptID <= 0 {
		c.Error(appErrors.NewValidationError("first analysis node has no bound script; cannot derive export directory"))
		return
	}
	script, err := h.workflowService.GetScriptByID(ctx, firstNode.ScriptID)
	if err != nil {
		if stderrs.Is(err, gorm.ErrRecordNotFound) {
			c.Error(appErrors.NewNotFoundError(fmt.Sprintf("script %d not found", firstNode.ScriptID)))
			return
		}
		c.Error(appErrors.NewInternalServerError("failed to get script").WithDetails(err.Error()))
		return
	}
	baseDir := strings.TrimSpace(firstNode.BaseDir())
	if baseDir == "" {
		baseDir = strings.TrimSpace(h.config.Storage.BaseDir)
	}
	projectID := firstNode.ProjectID
	if projectID <= 0 {
		projectID = script.ProjectID
	}
	if baseDir == "" || projectID <= 0 {
		c.Error(appErrors.NewInternalServerError("cannot resolve project export directory"))
		return
	}
	exportBaseDir := utils.GetProjectExportDir(baseDir, projectID)

	// 目录名：<scriptName>_<YYYYMMDD_HHMMSS>；同一秒内重复导出时追加序号避免互相覆盖。
	baseName := fmt.Sprintf("%s_%s", sanitizeExportDirName(script.Name, "script"), time.Now().Format("20060102_150405"))
	exportDirName := baseName
	exportRoot := ""
	for suffix := 1; ; suffix++ {
		candidate, pathErr := utils.SafePathUnderBase(exportBaseDir, filepath.Join(exportBaseDir, exportDirName))
		if pathErr != nil {
			c.Error(appErrors.NewInternalServerError("invalid export directory").WithDetails(pathErr.Error()))
			return
		}
		if _, statErr := os.Stat(candidate); os.IsNotExist(statErr) {
			exportRoot = candidate
			break
		} else if statErr != nil {
			c.Error(appErrors.NewInternalServerError("failed to access export directory").WithDetails(statErr.Error()))
			return
		}
		exportDirName = fmt.Sprintf("%s_%d", baseName, suffix)
	}
	if err := os.MkdirAll(exportRoot, 0o755); err != nil {
		c.Error(appErrors.NewInternalServerError("failed to create export directory").WithDetails(err.Error()))
		return
	}

	usedDirNames := make(map[string]struct{}, len(nodes))
	for _, node := range nodes {
		nodeLabel := exportNodeDisplayName(node)
		outputDir := strings.TrimSpace(node.OutputDirectory())
		if outputDir == "" {
			c.Error(appErrors.NewValidationError(fmt.Sprintf("analysis node %q has no output directory", nodeLabel)))
			return
		}
		info, statErr := os.Stat(outputDir)
		if statErr != nil {
			if os.IsNotExist(statErr) {
				c.Error(appErrors.NewValidationError(fmt.Sprintf("output directory not found for analysis node %q", nodeLabel)))
				return
			}
			c.Error(appErrors.NewInternalServerError("failed to access output directory").WithDetails(statErr.Error()))
			return
		}
		if !info.IsDir() {
			c.Error(appErrors.NewValidationError(fmt.Sprintf("output path is not a directory for analysis node %q", nodeLabel)))
			return
		}

		nodeDirName := sanitizeExportDirName(node.Name, fmt.Sprintf("node-%d", node.ID))
		if _, exists := usedDirNames[nodeDirName]; exists {
			nodeDirName = fmt.Sprintf("%s_%d", nodeDirName, node.ID)
		}
		usedDirNames[nodeDirName] = struct{}{}

		targetDir, pathErr := utils.SafePathUnderBase(exportRoot, filepath.Join(exportRoot, nodeDirName))
		if pathErr != nil {
			c.Error(appErrors.NewInternalServerError("invalid node export directory").WithDetails(pathErr.Error()))
			return
		}
		// CopyDir 把 outputDir 的内容拷进 targetDir（保留目录结构）。
		if err := utils.CopyDir(outputDir, targetDir); err != nil {
			c.Error(appErrors.NewInternalServerError(fmt.Sprintf("failed to copy output of analysis node %q", nodeLabel)).WithDetails(err.Error()))
			return
		}
	}

	zipPath, err := utils.SafePathUnderBase(exportBaseDir, filepath.Join(exportBaseDir, exportDirName+".zip"))
	if err != nil {
		c.Error(appErrors.NewInternalServerError("invalid zip path").WithDetails(err.Error()))
		return
	}
	if err := zipExportDirectory(exportRoot, zipPath); err != nil {
		c.Error(appErrors.NewInternalServerError("failed to zip export directory").WithDetails(err.Error()))
		return
	}
	// 压缩包只用于本次下载，响应结束后清理；拷贝出来的目录保留供查看。
	defer func() {
		if removeErr := os.Remove(zipPath); removeErr != nil && !os.IsNotExist(removeErr) {
			logger.Warnf(ctx, "failed to remove temporary export zip %s: %v", zipPath, removeErr)
		}
	}()

	zipFileName := exportDirName + ".zip"
	disposition := mime.FormatMediaType("attachment", map[string]string{"filename": zipFileName})
	if disposition == "" {
		disposition = "attachment"
	}
	c.Header("Content-Type", "application/zip")
	c.Header("Content-Disposition", disposition)
	c.Header("X-Content-Type-Options", "nosniff")
	c.Header("Cache-Control", "no-store")
	logger.Infof(ctx, "exported %d analysis node(s) to %s", len(nodes), exportRoot)
	c.File(zipPath)
}

// ExportAnalysisNodeZip 是 POST /analysis/node/:analysisNodeId/export-zip 的处理函数。
//
// 只接收单个分析节点 ID，把该节点 OutputDirectory 下的内容拷贝到
// <projectDir>/export/<节点名_当前时间>/，再打包成 zip 以附件形式返回。
func (h *AnalysisHandler) ExportAnalysisNodeZip(c *gin.Context) {
	if _, ok := getCurrentUserID(c); !ok {
		return
	}

	rawNodeID := strings.TrimSpace(c.Param("analysisNodeId"))
	if rawNodeID == "" {
		c.Error(appErrors.NewValidationError("analysisNodeId is required"))
		return
	}
	nodeID, err := strconv.ParseInt(rawNodeID, 10, 64)
	if err != nil || nodeID <= 0 {
		c.Error(appErrors.NewValidationError("analysisNodeId must be a positive integer"))
		return
	}

	ctx := c.Request.Context()
	node, err := h.analysisService.GetAnalysisNodeByID(ctx, nodeID)
	if err != nil {
		if stderrs.Is(err, gorm.ErrRecordNotFound) {
			c.Error(appErrors.NewNotFoundError(fmt.Sprintf("analysis node %d not found", nodeID)))
			return
		}
		c.Error(appErrors.NewInternalServerError("failed to get analysis node").WithDetails(err.Error()))
		return
	}

	baseDir := strings.TrimSpace(node.BaseDir())
	if baseDir == "" {
		baseDir = strings.TrimSpace(h.config.Storage.BaseDir)
	}
	projectID := node.ProjectID
	if projectID <= 0 && node.ScriptID > 0 {
		if script, scriptErr := h.workflowService.GetScriptByID(ctx, node.ScriptID); scriptErr == nil {
			projectID = script.ProjectID
		}
	}
	if baseDir == "" || projectID <= 0 {
		c.Error(appErrors.NewInternalServerError("cannot resolve project export directory"))
		return
	}

	nodeLabel := exportNodeDisplayName(node)
	outputDir := strings.TrimSpace(node.OutputDirectory())
	if outputDir == "" {
		c.Error(appErrors.NewValidationError(fmt.Sprintf("analysis node %q has no output directory", nodeLabel)))
		return
	}
	info, statErr := os.Stat(outputDir)
	if statErr != nil {
		if os.IsNotExist(statErr) {
			c.Error(appErrors.NewValidationError(fmt.Sprintf("output directory not found for analysis node %q", nodeLabel)))
			return
		}
		c.Error(appErrors.NewInternalServerError("failed to access output directory").WithDetails(statErr.Error()))
		return
	}
	if !info.IsDir() {
		c.Error(appErrors.NewValidationError(fmt.Sprintf("output path is not a directory for analysis node %q", nodeLabel)))
		return
	}

	exportBaseDir := utils.GetProjectExportDir(baseDir, projectID)

	// 目录名：<nodeName>_<YYYYMMDD_HHMMSS>；同一秒内重复导出时追加序号避免互相覆盖。
	baseName := fmt.Sprintf("%s_%s", sanitizeExportDirName(node.Name, fmt.Sprintf("node-%d", node.ID)), time.Now().Format("20060102_150405"))
	exportDirName := baseName
	exportRoot := ""
	for suffix := 1; ; suffix++ {
		candidate, pathErr := utils.SafePathUnderBase(exportBaseDir, filepath.Join(exportBaseDir, exportDirName))
		if pathErr != nil {
			c.Error(appErrors.NewInternalServerError("invalid export directory").WithDetails(pathErr.Error()))
			return
		}
		if _, statErr := os.Stat(candidate); os.IsNotExist(statErr) {
			exportRoot = candidate
			break
		} else if statErr != nil {
			c.Error(appErrors.NewInternalServerError("failed to access export directory").WithDetails(statErr.Error()))
			return
		}
		exportDirName = fmt.Sprintf("%s_%d", baseName, suffix)
	}
	if err := os.MkdirAll(exportRoot, 0o755); err != nil {
		c.Error(appErrors.NewInternalServerError("failed to create export directory").WithDetails(err.Error()))
		return
	}

	// CopyDir 把 OutputDirectory 的内容直接拷进 exportRoot（保留目录结构）。
	if err := utils.CopyDir(outputDir, exportRoot); err != nil {
		c.Error(appErrors.NewInternalServerError(fmt.Sprintf("failed to copy output of analysis node %q", nodeLabel)).WithDetails(err.Error()))
		return
	}

	zipPath, err := utils.SafePathUnderBase(exportBaseDir, filepath.Join(exportBaseDir, exportDirName+".zip"))
	if err != nil {
		c.Error(appErrors.NewInternalServerError("invalid zip path").WithDetails(err.Error()))
		return
	}
	if err := zipExportDirectory(exportRoot, zipPath); err != nil {
		c.Error(appErrors.NewInternalServerError("failed to zip export directory").WithDetails(err.Error()))
		return
	}
	// 压缩包只用于本次下载，响应结束后清理；拷贝出来的目录保留供查看。
	defer func() {
		if removeErr := os.Remove(zipPath); removeErr != nil && !os.IsNotExist(removeErr) {
			logger.Warnf(ctx, "failed to remove temporary export zip %s: %v", zipPath, removeErr)
		}
	}()

	zipFileName := exportDirName + ".zip"
	disposition := mime.FormatMediaType("attachment", map[string]string{"filename": zipFileName})
	if disposition == "" {
		disposition = "attachment"
	}
	c.Header("Content-Type", "application/zip")
	c.Header("Content-Disposition", disposition)
	c.Header("X-Content-Type-Options", "nosniff")
	c.Header("Cache-Control", "no-store")
	logger.Infof(ctx, "exported analysis node %d to %s", node.ID, exportRoot)
	c.File(zipPath)
}

// exportNodeDisplayName 返回节点用于错误提示的名称。
func exportNodeDisplayName(node *types.AnalysisNode) string {
	if node == nil {
		return ""
	}
	if name := strings.TrimSpace(node.Name); name != "" {
		return name
	}
	if id := strings.TrimSpace(node.AnalysisNodeID); id != "" {
		return id
	}
	return fmt.Sprintf("node-%d", node.ID)
}

// sanitizeExportDirName 把用户可控的名称清洗为单层目录名，避免路径分隔符与
// "." / ".." 造成的目录逃逸；清洗后为空则使用 fallback。
func sanitizeExportDirName(raw, fallback string) string {
	name := strings.TrimSpace(raw)
	if name == "" {
		return fallback
	}
	name = strings.NewReplacer(
		"/", "_",
		"\\", "_",
		"\x00", "_",
		"\n", "_",
		"\r", "_",
		"\t", "_",
	).Replace(name)
	name = strings.Trim(name, ". ")
	if name == "" || name == "." || name == ".." {
		return fallback
	}
	const maxRunes = 120
	if runes := []rune(name); len(runes) > maxRunes {
		name = string(runes[:maxRunes])
	}
	return name
}

// zipExportDirectory 把 srcDir 整个目录（包含顶层目录名）压缩到 zipPath。
func zipExportDirectory(srcDir, zipPath string) (err error) {
	zipFile, err := os.Create(zipPath)
	if err != nil {
		return err
	}
	defer func() {
		if closeErr := zipFile.Close(); err == nil && closeErr != nil {
			err = closeErr
		}
	}()

	writer := zip.NewWriter(zipFile)
	rootName := filepath.Base(srcDir)
	walkErr := filepath.Walk(srcDir, func(path string, info os.FileInfo, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(srcDir, path)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		entryName := filepath.ToSlash(filepath.Join(rootName, rel))
		if info.IsDir() {
			_, err := writer.Create(entryName + "/")
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			// 只跟随指向普通文件的软链；指向目录/失效的软链跳过，避免递归或报错。
			resolved, statErr := os.Stat(path)
			if statErr != nil || resolved.IsDir() {
				return nil
			}
			info = resolved
		}

		header, err := zip.FileInfoHeader(info)
		if err != nil {
			return err
		}
		header.Name = entryName
		header.Method = zip.Deflate
		dst, err := writer.CreateHeader(header)
		if err != nil {
			return err
		}
		src, err := os.Open(path)
		if err != nil {
			return err
		}
		defer src.Close()
		_, err = io.Copy(dst, src)
		return err
	})
	if walkErr != nil {
		_ = writer.Close()
		return walkErr
	}
	return writer.Close()
}
