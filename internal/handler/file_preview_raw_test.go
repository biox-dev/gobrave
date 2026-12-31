package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/biox-dev/gobrave/internal/config"
	"github.com/biox-dev/gobrave/internal/middleware"
	"github.com/biox-dev/gobrave/internal/types"
	"github.com/biox-dev/gobrave/internal/types/interfaces"
	"github.com/gin-gonic/gin"
)

// stubFilePreviewDataService 只实现本测试用到的 GetFileByID，
// 其余方法由内嵌接口占位（不会被调用）。
type stubFilePreviewDataService struct {
	interfaces.DataService
	file *types.File
}

func (s stubFilePreviewDataService) GetFileByID(_ context.Context, _ int64) (*types.File, error) {
	return s.file, nil
}

// getPreviewRaw 直接挂载 handler（绕过认证中间件），返回响应记录器。
func getPreviewRaw(t *testing.T, baseDir string, file *types.File) *httptest.ResponseRecorder {
	t.Helper()

	gin.SetMode(gin.TestMode)
	engine := gin.New()
	engine.Use(middleware.ErrorHandler())
	h := &FileHandler{
		cfg:         &config.Config{Storage: &config.StorageConfig{BaseDir: baseDir}},
		dataService: stubFilePreviewDataService{file: file},
	}
	engine.GET("/api/v1/file/preview/raw", func(c *gin.Context) {
		c.Set(types.UserIDContextKey.String(), int64(1))
		h.PreviewFileRawByFileID(c)
	})

	id := "0"
	if file != nil {
		id = strconv.FormatInt(file.ID, 10)
	}
	recorder := httptest.NewRecorder()
	engine.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/api/v1/file/preview/raw?id="+id, nil))
	return recorder
}

func writePreviewFixture(t *testing.T, baseDir, relPath, content string) {
	t.Helper()
	target := filepath.Join(baseDir, relPath)
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(target, []byte(content), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
}

// 图片 / PDF 返回原始字节流 + 白名单 Content-Type + inline disposition。
func TestPreviewFileRawServesMedia(t *testing.T) {
	baseDir := t.TempDir()
	writePreviewFixture(t, baseDir, "dataset/plot.png", "PNG-BYTES")
	writePreviewFixture(t, baseDir, "dataset/figure.pdf", "%PDF-1.7")

	cases := []struct {
		name        string
		file        *types.File
		body        string
		contentType string
	}{
		{
			name:        "png",
			file:        &types.File{ID: 1, FileName: "plot.png", Path: filepath.Join(baseDir, "dataset/plot.png"), Format: "png"},
			body:        "PNG-BYTES",
			contentType: "image/png",
		},
		{
			name:        "pdf",
			file:        &types.File{ID: 2, FileName: "figure.pdf", Path: "dataset/figure.pdf", Format: "pdf"},
			body:        "%PDF-1.7",
			contentType: "application/pdf",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			recorder := getPreviewRaw(t, baseDir, tc.file)
			if recorder.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200 (body=%s)", recorder.Code, recorder.Body.String())
			}
			if body := recorder.Body.String(); body != tc.body {
				t.Fatalf("body = %q, want %q", body, tc.body)
			}
			if ct := recorder.Header().Get("Content-Type"); !strings.Contains(ct, tc.contentType) {
				t.Fatalf("content-type = %q, want %q", ct, tc.contentType)
			}
			if cd := recorder.Header().Get("Content-Disposition"); !strings.HasPrefix(cd, "inline") {
				t.Fatalf("content-disposition = %q, want inline", cd)
			}
			if nosniff := recorder.Header().Get("X-Content-Type-Options"); nosniff != "nosniff" {
				t.Fatalf("x-content-type-options = %q, want nosniff", nosniff)
			}
		})
	}
}

// 非白名单格式（HTML / 文本等）拒绝内联返回，避免同源下发可执行内容。
func TestPreviewFileRawRejectsNonMedia(t *testing.T) {
	baseDir := t.TempDir()
	writePreviewFixture(t, baseDir, "dataset/page.html", "<script>alert(1)</script>")

	recorder := getPreviewRaw(t, baseDir, &types.File{
		ID:       3,
		FileName: "page.html",
		Path:     "dataset/page.html",
		Format:   "html",
	})
	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", recorder.Code)
	}
	if body := recorder.Body.String(); strings.Contains(body, "script") {
		t.Fatalf("non-media content must not be returned: %q", body)
	}
}

// 路径越界与文件缺失分别返回 400 / 404。
func TestPreviewFileRawPathGuards(t *testing.T) {
	root := t.TempDir()
	baseDir := filepath.Join(root, "storage")
	writePreviewFixture(t, baseDir, "dataset/plot.png", "PNG-BYTES")
	// 放在 baseDir 之外的图片，路径穿越不应被读到。
	if err := os.WriteFile(filepath.Join(root, "outside.png"), []byte("SECRET"), 0o644); err != nil {
		t.Fatalf("write outside: %v", err)
	}

	t.Run("traversal", func(t *testing.T) {
		recorder := getPreviewRaw(t, baseDir, &types.File{
			ID:     4,
			Path:   "../outside.png",
			Format: "png",
		})
		if recorder.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400", recorder.Code)
		}
		if body := recorder.Body.String(); strings.Contains(body, "SECRET") {
			t.Fatalf("path traversal leaked content: %q", body)
		}
	})

	t.Run("missing", func(t *testing.T) {
		recorder := getPreviewRaw(t, baseDir, &types.File{
			ID:     5,
			Path:   "dataset/missing.png",
			Format: "png",
		})
		if recorder.Code != http.StatusNotFound {
			t.Fatalf("status = %d, want 404", recorder.Code)
		}
	})
}
