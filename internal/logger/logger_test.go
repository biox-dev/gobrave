package logger

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// brokenStdout 用一个已关闭的文件冒充无效 stdout：桌面端 GUI 构建
// （Windows -H windowsgui）就是这种情况，对 stdout 的写入会失败。
func brokenStdout(t *testing.T) {
	t.Helper()
	f, err := os.CreateTemp(t.TempDir(), "stdout")
	if err != nil {
		t.Fatalf("创建临时文件失败: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("关闭临时文件失败: %v", err)
	}
	orig := os.Stdout
	os.Stdout = f
	t.Cleanup(func() { os.Stdout = orig })
}

// resetLogger 在用例结束后把全局日志切到独立的临时文件，避免污染真实日志。
func resetLogger(t *testing.T, logPath string) {
	t.Helper()
	t.Cleanup(func() { Configure(Options{Path: logPath + ".after", Color: "never"}) })
}

// Configure 必须保证文件日志先于 stdout：io.MultiWriter 在第一个 writer 出错后
// 就不再继续，若文件排在后面，stdout 无效会让落盘静默失效。
func TestConfigureFileFirstSurvivesBrokenStdout(t *testing.T) {
	brokenStdout(t)
	logPath := filepath.Join(t.TempDir(), "app.log")

	Configure(Options{Path: logPath, Color: "never"})
	resetLogger(t, logPath)

	Infof(context.Background(), "桌面端冒烟日志 %s", "file-first")

	data, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("读取日志文件失败: %v", err)
	}
	if !strings.Contains(string(data), "桌面端冒烟日志 file-first") {
		t.Fatalf("日志未落盘，实际内容: %q", string(data))
	}
}

// Output=file 时不应再写 stdout。
func TestConfigureOutputFileSkipsStdout(t *testing.T) {
	stdoutSink := filepath.Join(t.TempDir(), "stdout.txt")
	f, err := os.Create(stdoutSink)
	if err != nil {
		t.Fatalf("创建临时文件失败: %v", err)
	}
	orig := os.Stdout
	os.Stdout = f
	t.Cleanup(func() {
		os.Stdout = orig
		_ = f.Close()
	})

	logPath := filepath.Join(t.TempDir(), "app.log")
	Configure(Options{Path: logPath, Color: "never", Output: "file"})
	resetLogger(t, logPath)

	Infof(context.Background(), "仅文件 %s", "file-only")

	if data, err := os.ReadFile(logPath); err != nil || !strings.Contains(string(data), "仅文件 file-only") {
		t.Fatalf("日志未写入文件: %q, %v", string(data), err)
	}
	if data, err := os.ReadFile(stdoutSink); err != nil || strings.Contains(string(data), "仅文件") {
		t.Fatalf("Output=file 不应写 stdout: %q, %v", string(data), err)
	}
}

// Output=stdout 时不创建日志文件。
func TestConfigureOutputStdoutSkipsFile(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "app.log")
	Configure(Options{Path: logPath, Color: "never", Output: "stdout"})
	resetLogger(t, logPath)

	Infof(context.Background(), "仅 stdout")

	if _, err := os.Stat(logPath); err == nil {
		t.Fatalf("Output=stdout 不应创建日志文件 %s", logPath)
	}
}

// AgentLogf 应写入 agent_log 目录下的按天文件，且不写 stdout。
func TestAgentLogfWritesFileSkipsStdout(t *testing.T) {
	configDir := t.TempDir()
	t.Setenv("BRAVE_CONFIG_DIR", configDir)

	stdoutSink := filepath.Join(t.TempDir(), "stdout.txt")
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

	AgentLogf(context.Background(), "[LLM] request %s %s\n%s", "POST", "http://example.com", `{"model":"x"}`)

	day := time.Now().Format("2006-01-02")
	path := filepath.Join(configDir, "agent_log", "llm_request-"+day+".log")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读取 agent 日志失败: %v", err)
	}
	if !strings.Contains(string(data), "[LLM] request POST http://example.com") ||
		!strings.Contains(string(data), `{"model":"x"}`) {
		t.Fatalf("agent 日志内容不符合预期: %q", string(data))
	}

	if out, err := os.ReadFile(stdoutSink); err != nil {
		t.Fatalf("读取 stdout 临时文件失败: %v", err)
	} else if strings.Contains(string(out), "[LLM]") {
		t.Fatalf("AgentLogf 不应输出到 stdout: %q", string(out))
	}
}

// agent 日志文件被外部删除后，下一条日志应重新创建该文件，
// 而不是继续写已 unlink 的 inode（否则表现为删除后不再生成日志，直到重启）。
func TestAgentLogfRecreatesFileAfterDeleted(t *testing.T) {
	configDir := t.TempDir()
	t.Setenv("BRAVE_CONFIG_DIR", configDir)

	day := time.Now().Format("2006-01-02")
	path := filepath.Join(configDir, "agent_log", "llm_request-"+day+".log")

	AgentLogf(context.Background(), "第一条 %s", "before-delete")
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("首次写入应创建 agent 日志: %v", err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatalf("删除 agent 日志失败: %v", err)
	}

	AgentLogf(context.Background(), "第二条 %s", "after-delete")

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("删除后应重新创建 agent 日志: %v", err)
	}
	if !strings.Contains(string(data), "after-delete") {
		t.Fatalf("重新创建的文件缺少新日志: %q", string(data))
	}
}
