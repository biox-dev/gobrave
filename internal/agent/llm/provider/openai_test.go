package provider

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/openai/openai-go"
)

// TestConvertMessagesPassesReasoningContent 验证思考内容会以厂商扩展字段
// reasoning_content 回传给模型。
//
// 思考模式下带 tool_calls 的 assistant 消息缺少该字段会被厂商拒绝
// （DeepSeek: The `reasoning_content` in the thinking mode must be passed back to the API），
// 而 openai-go 没有对应字段，只能作为额外字段并入消息 JSON，因此这里直接校验序列化结果。
func TestConvertMessagesPassesReasoningContent(t *testing.T) {
	c := &openaiClient{}
	messages := c.convertMessages([]Message{{
		Role:      RoleAssistant,
		Reasoning: "think",
		ToolCalls: []ToolCall{{ID: "call-1", Name: "echo", Input: `{"a":1}`}},
	}})
	if len(messages) != 1 {
		t.Fatalf("messages = %d, want 1", len(messages))
	}

	raw, err := json.Marshal(messages[0])
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if got, _ := decoded["reasoning_content"].(string); got != "think" {
		t.Fatalf("reasoning_content = %v, want think (json=%s)", decoded["reasoning_content"], raw)
	}
	if calls, ok := decoded["tool_calls"].([]any); !ok || len(calls) != 1 {
		t.Fatalf("tool_calls = %v, want the original call", decoded["tool_calls"])
	}
}

// TestConvertMessagesOmitsEmptyReasoningContent 验证没有思考内容时不发送该字段，
// 避免非思考模型收到未知字段。
func TestConvertMessagesOmitsEmptyReasoningContent(t *testing.T) {
	c := &openaiClient{}
	messages := c.convertMessages([]Message{{Role: RoleAssistant, Content: "hi"}})

	raw, err := json.Marshal(messages[0])
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if strings.Contains(string(raw), "reasoning_content") {
		t.Fatalf("json = %s, want no reasoning_content", raw)
	}
}

// TestOpenAIUsageParsesPromptDetailsCachedTokens 验证标准字段
// prompt_tokens_details.cached_tokens 会被归一到 CacheReadTokens，且 InputTokens 不含缓存部分。
func TestOpenAIUsageParsesPromptDetailsCachedTokens(t *testing.T) {
	var u openai.CompletionUsage
	if err := json.Unmarshal([]byte(`{
		"prompt_tokens": 1000,
		"completion_tokens": 50,
		"total_tokens": 1050,
		"prompt_tokens_details": {"cached_tokens": 800}
	}`), &u); err != nil {
		t.Fatalf("unmarshal usage: %v", err)
	}
	got := openaiUsage(u)
	if got.InputTokens != 200 || got.CacheReadTokens != 800 || got.OutputTokens != 50 {
		t.Fatalf("usage = %+v, want input=200 cache_read=800 output=50", got)
	}
}

// TestOpenAIUsageParsesDeepSeekPromptCacheFields 验证 DeepSeek 的顶层扩展字段
// prompt_cache_hit_tokens / prompt_cache_miss_tokens 会被识别（它不走 prompt_tokens_details）。
func TestOpenAIUsageParsesDeepSeekPromptCacheFields(t *testing.T) {
	var u openai.CompletionUsage
	if err := json.Unmarshal([]byte(`{
		"prompt_tokens": 1000,
		"completion_tokens": 50,
		"total_tokens": 1050,
		"prompt_cache_hit_tokens": 800,
		"prompt_cache_miss_tokens": 200
	}`), &u); err != nil {
		t.Fatalf("unmarshal usage: %v", err)
	}
	got := openaiUsage(u)
	if got.InputTokens != 200 || got.CacheReadTokens != 800 || got.OutputTokens != 50 {
		t.Fatalf("usage = %+v, want input=200 cache_read=800 output=50", got)
	}
}

// TestShouldRetryOpenAIQuotaErrorNotRetried 验证额度类 429 不会被重试。
//
// 智谱在余额不足时返回 HTTP 429 + code=1113（与限流同状态码），如果按限流重试，
// 调用方会在指数退避里静默等待几分钟，用户只能看到 UI 卡住。
func TestShouldRetryOpenAIQuotaErrorNotRetried(t *testing.T) {
	apiErr := &openai.Error{
		StatusCode: 429,
		Code:       "1113",
		Message:    "余额不足或无可用资源包,请充值。",
	}

	retry, _, err := shouldRetryOpenAI(1, apiErr)
	if retry {
		t.Fatalf("retry = true, want false for quota error")
	}
	if err == nil || !strings.Contains(err.Error(), "余额不足") {
		t.Fatalf("err = %v, want vendor message preserved", err)
	}
	if !strings.Contains(err.Error(), "1113") {
		t.Fatalf("err = %v, want vendor code preserved", err)
	}
}

// TestShouldRetryOpenAIRateLimitRetried 验证真正的限流（429 且非额度问题）仍然重试。
func TestShouldRetryOpenAIRateLimitRetried(t *testing.T) {
	apiErr := &openai.Error{
		StatusCode: 429,
		Code:       "1302",
		Message:    "您当前使用该API的并发数过高，请降低并发。",
		Response:   &http.Response{Header: http.Header{}},
	}

	retry, after, err := shouldRetryOpenAI(1, apiErr)
	if err != nil {
		t.Fatalf("err = %v, want nil", err)
	}
	if !retry {
		t.Fatal("retry = false, want true for rate limit")
	}
	if after <= 0 {
		t.Fatalf("after = %d, want positive backoff", after)
	}
}
