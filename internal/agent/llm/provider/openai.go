package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/openai/openai-go"
	"github.com/openai/openai-go/option"
	"github.com/openai/openai-go/packages/resp"
)

// openaiClient 是 OpenAI Chat Completions 协议客户端。
//
// 所有 OpenAI 兼容网关（deepseek / zhipu / groq / openrouter / xai / 自建网关）共用它，
// 仅 BaseURL 与默认参数不同。
type openaiClient struct {
	opts   Options
	client openai.Client
}

func newOpenAIClient(opts Options) Client {
	// debug 级别下打印实际发出的请求体（含 reasoning_effort 等非标准字段）。
	requestOptions := []option.RequestOption{option.WithMiddleware(debugMiddleware)}
	if opts.APIKey != "" {
		requestOptions = append(requestOptions, option.WithAPIKey(opts.APIKey))
	}
	if baseURL := resolveBaseURL(opts); baseURL != "" {
		requestOptions = append(requestOptions, option.WithBaseURL(baseURL))
	}
	return &openaiClient{opts: opts, client: openai.NewClient(requestOptions...)}
}

// Stream 实现 Client：把增量文本 / 推理内容逐块发出，结束时发送完整聚合结果。
func (c *openaiClient) Stream(ctx context.Context, messages []Message, tools []Tool) <-chan Event {
	params := c.params(messages, tools)
	// 厂商扩展参数（reasoning_effort）以请求体 JSON 补丁的形式追加，
	// 每次尝试都复用同一组选项。
	extraOptions := c.extraOptions()
	events := make(chan Event)

	go func() {
		defer close(events)
		attempts := 0
		for {
			attempts++
			stream := c.client.Chat.Completions.NewStreaming(ctx, params, extraOptions...)
			acc := openai.ChatCompletionAccumulator{}
			content := ""
			chunks := 0
			// 最后一个带 usage 的原始 chunk（IncludeUsage=true 时在流末尾，choices 为空）。
			// accumulator 只累加 prompt/completion/total_tokens，不累加 prompt_tokens_details，
			// 缓存命中数必须从原始 chunk 读，否则会一直是 0。
			lastUsage := openai.CompletionUsage{}
			hasUsage := false

			for stream.Next() {
				chunks++
				chunk := stream.Current()
				acc.AddChunk(chunk)
				if chunk.Usage.PromptTokens > 0 || chunk.Usage.CompletionTokens > 0 || chunk.Usage.TotalTokens > 0 {
					lastUsage = chunk.Usage
					hasUsage = true
				}
				for _, choice := range chunk.Choices {
					if reasoning := reasoningDelta(choice.Delta); reasoning != "" {
						events <- Event{Type: EventThinkingDelta, Thinking: reasoning}
					}
					if choice.Delta.Content != "" {
						content += choice.Delta.Content
						events <- Event{Type: EventContentDelta, Content: choice.Delta.Content}
					}
				}
			}

			err := stream.Err()
			if err == nil || errors.Is(err, io.EOF) {
				// 正常流式响应至少有一个 chunk（首个 chunk 带 role）。一个都收不到，说明网关
				// 在 2xx 响应里返回了非 SSE 的内容（如 JSON 错误体），SDK 的 SSE 解码器解不出
				// 任何事件，既不报错也没有内容；这里按空响应报错，避免上层把「什么都没发生」
				// 当成一次成功的空回答。
				if chunks == 0 {
					events <- Event{
						Type:  EventError,
						Error: fmt.Errorf("provider returned an empty stream (no SSE chunks): %s", c.apiModel()),
					}
					return
				}
				usage := acc.Usage
				if hasUsage {
					usage = lastUsage
				}
				events <- Event{Type: EventComplete, Response: c.response(acc, usage, content)}
				return
			}

			retry, after, retryErr := shouldRetryOpenAI(attempts, err)
			if retryErr != nil {
				events <- Event{Type: EventError, Error: retryErr}
				return
			}
			if retry {
				select {
				case <-ctx.Done():
					events <- Event{Type: EventError, Error: ctx.Err()}
					return
				case <-time.After(time.Duration(after) * time.Millisecond):
					continue
				}
			}
			events <- Event{Type: EventError, Error: retryErr}
			return
		}
	}()

	return events
}

func (c *openaiClient) params(messages []Message, tools []Tool) openai.ChatCompletionNewParams {
	params := openai.ChatCompletionNewParams{
		Model:    openai.ChatModel(c.apiModel()),
		Messages: c.convertMessages(messages),
		Tools:    c.convertTools(tools),
		StreamOptions: openai.ChatCompletionStreamOptionsParam{
			IncludeUsage: openai.Bool(true),
		},
	}
	if c.opts.Model.CanReason {
		params.MaxCompletionTokens = openai.Int(c.opts.MaxTokens)
	} else {
		params.MaxTokens = openai.Int(c.opts.MaxTokens)
	}
	return params
}

// extraOptions 返回 OpenAI 兼容厂商的扩展请求参数。
//
// reasoning_effort 不在 openai-go 的类型定义里（DeepSeek 等厂商扩展），
// 只能用 WithJSONSet 在序列化后的请求体上追加；为空时不发送，由厂商默认决定。
// DeepSeek 语义：none 关闭思考模式，low / high / max 开启并指定强度。
func (c *openaiClient) extraOptions() []option.RequestOption {
	effort := strings.TrimSpace(c.opts.ReasoningEffort)
	if effort == "" {
		return nil
	}
	return []option.RequestOption{option.WithJSONSet("reasoning_effort", effort)}
}

func (c *openaiClient) apiModel() string {
	if c.opts.Model.APIModel != "" {
		return c.opts.Model.APIModel
	}
	return string(c.opts.Model.ID)
}

func (c *openaiClient) convertMessages(messages []Message) []openai.ChatCompletionMessageParamUnion {
	out := make([]openai.ChatCompletionMessageParamUnion, 0, len(messages)+1)
	if c.opts.SystemPrompt != "" {
		out = append(out, openai.SystemMessage(c.opts.SystemPrompt))
	}

	for _, msg := range messages {
		switch msg.Role {
		case RoleUser:
			out = append(out, openai.UserMessage(msg.Content))

		case RoleAssistant:
			assistant := openai.ChatCompletionAssistantMessageParam{}
			if msg.Content != "" {
				assistant.Content = openai.ChatCompletionAssistantMessageParamContentUnion{
					OfString: openai.String(msg.Content),
				}
			}
			if len(msg.ToolCalls) > 0 {
				assistant.ToolCalls = make([]openai.ChatCompletionMessageToolCallParam, 0, len(msg.ToolCalls))
				for _, call := range msg.ToolCalls {
					assistant.ToolCalls = append(assistant.ToolCalls, openai.ChatCompletionMessageToolCallParam{
						ID:   call.ID,
						Type: "function",
						Function: openai.ChatCompletionMessageToolCallFunctionParam{
							Name:      call.Name,
							Arguments: call.Input,
						},
					})
				}
			}
			// reasoning_content 是厂商扩展字段（DeepSeek 等），openai-go 没有对应字段，
			// 只能作为额外字段并入消息 JSON。思考模式下带 tool_calls 的 assistant 消息
			// 必须原样回传，否则厂商会拒绝后续请求。
			if msg.Reasoning != "" {
				assistant.WithExtraFields(map[string]any{"reasoning_content": msg.Reasoning})
			}
			out = append(out, openai.ChatCompletionMessageParamUnion{OfAssistant: &assistant})

		case RoleTool:
			for _, result := range msg.ToolResults {
				out = append(out, openai.ToolMessage(result.Content, result.ToolCallID))
			}
		}
	}
	return out
}

func (c *openaiClient) convertTools(tools []Tool) []openai.ChatCompletionToolParam {
	out := make([]openai.ChatCompletionToolParam, 0, len(tools))
	for _, t := range tools {
		schema := t.InputSchema
		if schema == nil {
			schema = map[string]any{"type": "object", "properties": map[string]any{}}
		}
		out = append(out, openai.ChatCompletionToolParam{
			Function: openai.FunctionDefinitionParam{
				Name:        t.Name,
				Description: openai.String(t.Description),
				Parameters:  openai.FunctionParameters(schema),
			},
		})
	}
	return out
}

func (c *openaiClient) response(acc openai.ChatCompletionAccumulator, usage openai.CompletionUsage, content string) *Response {
	completion := acc.ChatCompletion
	finishReason := FinishUnknown
	toolCalls := make([]ToolCall, 0)
	if len(completion.Choices) > 0 {
		finishReason = openaiFinishReason(string(completion.Choices[0].FinishReason))
		for _, call := range completion.Choices[0].Message.ToolCalls {
			toolCalls = append(toolCalls, ToolCall{
				ID:    call.ID,
				Name:  call.Function.Name,
				Input: call.Function.Arguments,
			})
		}
	}
	if len(toolCalls) > 0 {
		finishReason = FinishToolUse
	}

	return &Response{
		Content:      content,
		ToolCalls:    toolCalls,
		FinishReason: finishReason,
		Usage:        openaiUsage(usage),
	}
}

// openaiUsage 把 OpenAI 兼容网关的 usage 归一化为内部 Usage。
//
// 两个坑导致缓存命中数经常是 0：
//  1. openai-go 的 ChatCompletionAccumulator 只累加 prompt_tokens / completion_tokens /
//     total_tokens，**不累加 prompt_tokens_details**，所以 CachedTokens 必须取自
//     原始的 usage chunk（见 Stream 里的 lastUsage），不能用 accumulator 里的 usage；
//  2. DeepSeek 等厂商不使用标准字段 prompt_tokens_details.cached_tokens，而是在 usage
//     顶层返回 prompt_cache_hit_tokens / prompt_cache_miss_tokens（落在 ExtraFields）。
//
// 口径：InputTokens 仅未命中缓存的输入，CacheReadTokens 为命中缓存的输入。
// OpenAI 兼容协议没有「写缓存」的 token 概念（那是 Anthropic 的 cache_creation_input_tokens），
// 所以这里的 CacheCreationTokens 恒为 0。
func openaiUsage(u openai.CompletionUsage) Usage {
	cached := u.PromptTokensDetails.CachedTokens
	if cached == 0 {
		cached = extraInt64(u.JSON.ExtraFields, "prompt_cache_hit_tokens")
	}
	input := u.PromptTokens - cached
	// 部分厂商直接给出未命中数量（prompt_tokens = hit + miss），优先用它。
	if miss := extraInt64(u.JSON.ExtraFields, "prompt_cache_miss_tokens"); miss > 0 {
		input = miss
	}
	if input < 0 {
		input = 0
	}
	return Usage{
		InputTokens:     input,
		OutputTokens:    u.CompletionTokens,
		CacheReadTokens: cached,
	}
}

// extraInt64 从 usage 的厂商扩展字段（未知字段）里读取整数；缺失或非法时返回 0。
func extraInt64(fields map[string]resp.Field, key string) int64 {
	field, ok := fields[key]
	if !ok {
		return 0
	}
	var value int64
	if err := json.Unmarshal([]byte(field.Raw()), &value); err != nil {
		return 0
	}
	return value
}

func openaiFinishReason(reason string) FinishReason {
	switch reason {
	case "stop":
		return FinishEndTurn
	case "length":
		return FinishMaxToken
	case "tool_calls":
		return FinishToolUse
	default:
		return FinishUnknown
	}
}

// reasoningDelta 从 OpenAI 兼容网关的非标准流式字段中提取推理增量。
//
// DeepSeek 等使用 reasoning_content，部分 OpenAI 模型使用 reasoning；二者都不在
// openai-go 的类型定义里，只能从 chunk 的 ExtraFields 读取。
//
// 注意：非标准字段的 IsPresent() 恒为 false，必须直接读取 Raw() 再反序列化。
func reasoningDelta(delta openai.ChatCompletionChunkChoiceDelta) string {
	for _, key := range []string{"reasoning_content", "reasoning"} {
		field, ok := delta.JSON.ExtraFields[key]
		if !ok {
			continue
		}
		raw := field.Raw()
		if raw == "" || raw == "null" {
			continue
		}
		var value string
		if err := json.Unmarshal([]byte(raw), &value); err != nil {
			continue
		}
		return value
	}
	return ""
}

// shouldRetryOpenAI 判定一次调用错误是否值得重试，并返回应抛给上层的错误。
//
// 只有限流（429）与 5xx 值得重试，但 429 并不总是限流：厂商也用它表示「余额不足 /
// 资源包耗尽」（智谱 code=1113、OpenAI insufficient_quota 等）。这类错误重试多久都不会
// 成功，只会让调用方在指数退避的几分钟里收不到任何事件——表现为 UI 一直卡住，
// 用户点取消才收到 ctx.Canceled。因此额度类错误必须立即失败并透出厂商原文。
func shouldRetryOpenAI(attempts int, err error) (bool, int64, error) {
	var apiErr *openai.Error
	if !errors.As(err, &apiErr) {
		return false, 0, err
	}
	apiErrText := openaiErrorText(apiErr)
	if apiErr.StatusCode != 429 && apiErr.StatusCode < 500 {
		return false, 0, apiErrText
	}
	if isAccountQuotaError(apiErr) {
		return false, 0, apiErrText
	}
	if attempts > maxRetries {
		// 重试耗尽时带上厂商的真实错误，而不是只有一句 "maximum retry attempts reached"。
		return false, 0, fmt.Errorf("%w (after %d attempts)", apiErrText, attempts)
	}

	retryMs := 2000 * (1 << (attempts - 1))
	retryMs += retryMs / 5
	if apiErr.Response != nil {
		if values := apiErr.Response.Header.Values("Retry-After"); len(values) > 0 {
			var seconds int
			if _, scanErr := fmt.Sscanf(values[0], "%d", &seconds); scanErr == nil {
				retryMs = seconds * 1000
			}
		}
	}
	return true, int64(retryMs), nil
}

// openaiErrorText 把 SDK 的 APIError 转成可读错误。
//
// SDK 的 Error() 会把整段 HTTP 响应体原样拼进字符串，这里优先用结构化的 code / message
// （OpenAI 兼容网关都会返回），缺失时回退到原始响应体，不丢厂商给的信息。
func openaiErrorText(apiErr *openai.Error) error {
	code := strings.TrimSpace(apiErr.Code)
	message := strings.TrimSpace(apiErr.Message)
	if message == "" {
		message = strings.TrimSpace(apiErr.RawJSON())
	}
	if message == "" {
		message = http.StatusText(apiErr.StatusCode)
	}
	if code != "" {
		return fmt.Errorf("provider api error (status=%d, code=%s): %s", apiErr.StatusCode, code, message)
	}
	return fmt.Errorf("provider api error (status=%d): %s", apiErr.StatusCode, message)
}

// quotaErrorHints 是「账户额度 / 计费」类错误的特征（小写匹配）。
//
// 这类错误即便返回 429 也不该重试：重试不会恢复余额，只会把错误延迟几分钟才抛出。
var quotaErrorHints = []string{
	"insufficient_quota",
	"insufficient balance",
	"insufficient_balance",
	"exceeded your current quota",
	"credit balance",
	"billing",
	"arrearage",
	"余额",
	"欠费",
	"资源包",
	"充值",
}

// isAccountQuotaError 判断错误是否为账户额度 / 计费问题。
//
// 匹配范围包含 code / type / message 与原始响应体：不同网关把原因放在不同字段
// （智谱 code=1113 + 中文 message，OpenAI type=insufficient_quota）。
func isAccountQuotaError(apiErr *openai.Error) bool {
	haystack := strings.ToLower(strings.Join([]string{
		apiErr.Code, apiErr.Type, apiErr.Message, apiErr.RawJSON(),
	}, " "))
	for _, hint := range quotaErrorHints {
		if strings.Contains(haystack, hint) {
			return true
		}
	}
	return false
}
