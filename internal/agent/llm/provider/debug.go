package provider

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"

	"github.com/biox-dev/gobrave/internal/logger"
)

// debugMiddleware 是挂到 SDK 上的 HTTP 中间件：debug 级别且 log.llm_requests 开启时
// 记录实际发出的 API 请求（写入项目 agent_log 目录，不打印到控制台）。
//
// openai-go / anthropic-sdk-go 都支持 option.WithMiddleware(debugMiddleware)，
// 两边的 MiddlewareNext 均为 func(*http.Request) (*http.Response, error) 的别名，
// 因此可以共用一个函数。中间件执行时 body 已由 SDK 序列化完成（含 WithJSONSet
// 追加的 reasoning_effort 等非标准字段），记录的就是真正发出去的报文。
func debugMiddleware(req *http.Request, next func(*http.Request) (*http.Response, error)) (*http.Response, error) {
	logAPIRequest(req)
	return next(req)
}

// logAPIRequest 在 debug 级别 + log.llm_requests 开启时记录请求方法、URL 与 JSON 请求体。
//
// 两个条件任一不满足就直接返回，不读取 body、不做任何字符串分配，正常运行没有额外开销。
// 记录内容写入项目 agent_log 目录下的按天文件（不打印到控制台，避免长报文刷屏）；
// 为方便排查问题，请求体完整写入并尽量格式化成多行缩进的 JSON。
// 记录后会还原 req.Body，不影响实际发送与 SDK 的重试（重试依赖 GetBody）。
func logAPIRequest(req *http.Request) {
	if req == nil || req.Body == nil || !logger.LLMRequestLogEnabled(req.Context()) {
		return
	}
	raw, err := io.ReadAll(req.Body)
	if err != nil {
		logger.AgentLogf(req.Context(), "[LLM] request %s %s (read body failed: %v)", req.Method, req.URL.String(), err)
		return
	}
	req.Body = io.NopCloser(bytes.NewReader(raw))

	logger.AgentLogf(req.Context(), "[LLM] request %s %s (body %d bytes)\n%s",
		req.Method, req.URL.String(), len(raw), formatRequestBody(raw))
}

// formatRequestBody 把请求体尽量格式化成多行缩进的 JSON，便于阅读；
// 不是合法 JSON 时原样返回，保证内容不丢。
func formatRequestBody(raw []byte) string {
	if len(bytes.TrimSpace(raw)) == 0 {
		return string(raw)
	}
	var pretty bytes.Buffer
	if err := json.Indent(&pretty, raw, "", "  "); err != nil {
		return string(raw)
	}
	return pretty.String()
}
