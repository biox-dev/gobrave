package handler

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestVisualizationResultsPathPrefersBitmap 校验同一图片组同时存在 pdf 与位图时，
// 主 url 使用位图（png/jpg），pdf 仅保留在 urls 列表中。
func TestVisualizationResultsPathPrefersBitmap(t *testing.T) {
	tests := []struct {
		name     string
		files    []string
		wantURL  string
		wantURLs int
	}{
		{
			name:     "pdf 与 png 并存时使用 png",
			files:    []string{"plot.pdf", "plot.png"},
			wantURL:  "/plot.png",
			wantURLs: 2,
		},
		{
			name:     "download.pdf 与 png 并存时使用 png",
			files:    []string{"plot.download.pdf", "plot.png"},
			wantURL:  "/plot.png",
			wantURLs: 2,
		},
		{
			name:     "只有 pdf 时保持 pdf",
			files:    []string{"plot.pdf"},
			wantURL:  "/plot.pdf",
			wantURLs: 1,
		},
		{
			name:     "只有 png 时使用 png",
			files:    []string{"plot.png"},
			wantURL:  "/plot.png",
			wantURLs: 1,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			for _, name := range tt.files {
				if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o644); err != nil {
					t.Fatalf("write %s: %v", name, err)
				}
			}

			result, err := visualizationResultsPath(dir, "", nil)
			if err != nil {
				t.Fatalf("visualizationResultsPath: %v", err)
			}
			if len(result.Images) != 1 {
				t.Fatalf("images len = %d, want 1", len(result.Images))
			}

			img := result.Images[0]
			url, _ := img["url"].(string)
			if !strings.HasSuffix(url, tt.wantURL) {
				t.Fatalf("primary url = %q, want suffix %q", url, tt.wantURL)
			}
			urls, _ := img["urls"].([]map[string]string)
			if len(urls) != tt.wantURLs {
				t.Fatalf("urls len = %d, want %d", len(urls), tt.wantURLs)
			}
		})
	}
}
