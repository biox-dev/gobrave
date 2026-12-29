package provider

import (
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/biox-dev/gobrave/internal/logger"
)

// TestLogAPIRequestWritesAgentLogFile 验证 log.llm_requests 开启时，
// 请求报文写入 agent_log 目录下的按天文件，且不打印到控制台、不写普通日志。
func TestLogAPIRequestWritesAgentLogFile(t *testing.T) {
	base := t.TempDir()
	t.Setenv("BRAVE_CONFIG_DIR", base)

	// 使用临时日志配置，避免污染真实日志。
	logger.Configure(logger.Options{
		Level:       "debug",
		LLMRequests: true,
		Path:        filepath.Join(base, "app.log"),
		Output:      "file",
		Color:       "never",
	})
	t.Cleanup(func() {
		logger.Configure(logger.Options{Path: filepath.Join(base, "after.log"), Color: "never"})
	})

	// 拦截 stdout，确认长报文不会打印到控制台。
	stdoutSink := filepath.Join(base, "stdout.txt")
	f, err := os.Create(stdoutSink)
	if err != nil {
		t.Fatalf("创建 stdout 临时文件失败: %v", err)
	}
	orig := os.Stdout
	os.Stdout = f
	t.Cleanup(func() {
		os.Stdout = orig
		_ = f.Close()
	})

	body := `{"model":"deepseek","messages":[{"role":"user","content":"hi"}]}`
	req, err := http.NewRequest(http.MethodPost, "https://api.example.com/v1/chat/completions", strings.NewReader(body))
	if err != nil {
		t.Fatalf("构造请求失败: %v", err)
	}

	nextCalled := false
	resp, err := debugMiddleware(req, func(r *http.Request) (*http.Response, error) {
		nextCalled = true
		// 记录后必须还原 body，后续中间件要能读到完整报文。
		got, err := io.ReadAll(r.Body)
		if err != nil {
			t.Fatalf("读取透传 body 失败: %v", err)
		}
		if string(got) != body {
			t.Fatalf("透传 body = %q, want %q", got, body)
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("ok"))}, nil
	})
	if err != nil {
		t.Fatalf("debugMiddleware 返回错误: %v", err)
	}
	if !nextCalled {
		t.Fatalf("未调用后续中间件")
	}
	_ = resp.Body.Close()

	day := time.Now().Format("2006-01-02")
	path := filepath.Join(base, "agent_log", "llm_request-"+day+".log")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读取 agent 日志失败: %v", err)
	}
	// 请求体应完整写入并格式化成多行缩进的 JSON。
	if !strings.Contains(string(data), "\n  \"model\": \"deepseek\",") ||
		!strings.Contains(string(data), "\"content\": \"hi\"") {
		t.Fatalf("agent 日志缺少格式化后的请求体: %q", string(data))
	}

	if out, err := os.ReadFile(stdoutSink); err != nil {
		t.Fatalf("读取 stdout 临时文件失败: %v", err)
	} else if strings.Contains(string(out), body) {
		t.Fatalf("请求体不应打印到控制台: %q", string(out))
	}

	if app, err := os.ReadFile(filepath.Join(base, "app.log")); err == nil && strings.Contains(string(app), body) {
		t.Fatalf("请求体不应写入普通日志文件: %s", string(app))
	}
}

// TestLogAPIRequestDisabledSkipsAgentLog 验证 log.llm_requests 关闭时不落盘。
func TestLogAPIRequestDisabledSkipsAgentLog(t *testing.T) {
	base := t.TempDir()
	t.Setenv("BRAVE_CONFIG_DIR", base)

	logger.Configure(logger.Options{
		Level:       "debug",
		LLMRequests: false,
		Path:        filepath.Join(base, "app.log"),
		Output:      "file",
		Color:       "never",
	})
	t.Cleanup(func() {
		logger.Configure(logger.Options{Path: filepath.Join(base, "after.log"), Color: "never"})
	})

	req, err := http.NewRequest(http.MethodPost, "https://api.example.com/v1/chat/completions", strings.NewReader(`{"a":1}`))
	if err != nil {
		t.Fatalf("构造请求失败: %v", err)
	}
	if _, err := debugMiddleware(req, func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("ok"))}, nil
	}); err != nil {
		t.Fatalf("debugMiddleware 返回错误: %v", err)
	}

	if entries, err := os.ReadDir(filepath.Join(base, "agent_log")); err == nil && len(entries) > 0 {
		t.Fatalf("llm_requests 关闭时不应生成 agent 日志: %v", entries)
	}
}
