package logger

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/biox-dev/gobrave/internal/utils"
	"gopkg.in/natefinch/lumberjack.v2"
)

// agent_log.go 负责 agent 运行期的「采集类」日志（目前是 LLM 原始 API 请求报文）。
//
// 这类日志动辄几十 KB 一条，混进普通日志会把控制台刷屏，因此单独落到项目
// agent_log 目录下，按天一个文件（llm_request-YYYY-MM-DD.log），
// 不写 stdout，也不写 gobrave.log。

// agentLogDirName 是 agent 日志目录名，按统一外部路径规则解析：
// 设置了 BRAVE_CONFIG_DIR 时相对它解析，否则相对当前工作目录。
const agentLogDirName = "agent_log"

var (
	agentLogMu     sync.Mutex
	agentLogFile   io.WriteCloser // 当前打开的 agent 日志文件
	agentLogTarget string         // 当前文件的绝对路径，目录或日期变化时重建
)

// AgentLogf 把一条 agent 采集类日志写入项目 agent_log 目录下的按天文件。
//
// 与 Debugf 的区别：不输出到控制台，也不进入普通应用日志文件。
// 目录解析失败或写文件失败时只记一条普通错误日志，不会回退到控制台刷屏。
func AgentLogf(c context.Context, format string, args ...interface{}) {
	writeAgentLog(fmt.Sprintf(format, args...))
}

func writeAgentLog(msg string) {
	now := time.Now()
	day := now.Format("2006-01-02")

	agentLogMu.Lock()
	defer agentLogMu.Unlock()

	w, err := agentLogWriterLocked(day)
	if err != nil {
		appLogger.Errorf("logger: open agent log failed: %v", err)
		return
	}

	line := fmt.Sprintf("%s | %s\n", now.Format("2006-01-02 15:04:05.000"), msg)
	if _, err := io.WriteString(w, line); err != nil {
		appLogger.Errorf("logger: write agent log failed: %v", err)
	}
}

// agentLogWriterLocked 返回当天的 agent 日志写入器。
//
// 缓存键是「绝对路径」（含目录与日期），因此跨天或测试里切换
// BRAVE_CONFIG_DIR 时会自动关闭旧文件并打开新文件。
func agentLogWriterLocked(day string) (io.Writer, error) {
	dir, err := utils.ResolveExternalPath(agentLogDirName)
	if err != nil {
		return nil, err
	}
	target := filepath.Join(dir, fmt.Sprintf("llm_request-%s.log", day))

	if agentLogFile != nil && agentLogTarget == target {
		// 文件被外部删除（如手动清理日志）后，继续写已打开的文件句柄只会写进
		// 已 unlink 的 inode，路径上不会重新出现文件，表现为“删除后不再生成日志，
		// 直到重启进程”。因此复用前先确认文件仍在，不在就关闭旧句柄重建。
		if _, err := os.Stat(target); err == nil {
			return agentLogFile, nil
		}
		_ = agentLogFile.Close()
		agentLogFile = nil
		agentLogTarget = ""
	}
	if agentLogFile != nil {
		_ = agentLogFile.Close()
		agentLogFile = nil
		agentLogTarget = ""
	}

	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}

	f := &lumberjack.Logger{
		Filename:   target,
		MaxSize:    50, // megabytes
		MaxBackups: 3,
		MaxAge:     28, // days
		Compress:   true,
	}
	agentLogFile = f
	agentLogTarget = target
	return f, nil
}
