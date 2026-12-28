package service

import (
	"strings"
	"testing"

	. "github.com/biox-dev/gobrave/internal/agent/types"
)

// historyOptionsFixture 是一段含「思考 + 工具往返 + 助手结论」的跨轮历史。
func historyOptionsFixture() []Message {
	return []Message{
		userMsg("分析一下"),
		agentMsg(KindReasoning, "t1", "", ReasoningBlock{ID: "r1", TurnID: "t1", Content: "先读文件"}),
		agentMsg(KindToolCall, "t1", "c1", ToolCall{ID: "c1", TurnID: "t1", Name: "read"}),
		agentMsg(KindToolResult, "t1", "c1", ToolResultBlock{ToolCallID: "c1", TurnID: "t1", Content: "A"}),
		{Role: RoleAssistant, Kind: KindAssistant, TurnID: "t2", Content: "结论"},
		userMsg("继续"),
	}
}

// TestHistoryOptionsSkipToolCalls 验证关闭工具回放后历史只剩 user / assistant 正文，
// 工具调用、工具结果与没有正文的工具轮次整轮丢弃。
func TestHistoryOptionsSkipToolCalls(t *testing.T) {
	out := promptMessagesWith(historyOptionsFixture(), HistoryOptions{SkipToolCalls: true})

	wantRoles := []string{RoleUser, RoleAssistant, RoleUser}
	if len(out) != len(wantRoles) {
		t.Fatalf("len = %d, want %d: %+v", len(out), len(wantRoles), out)
	}
	for i, want := range wantRoles {
		if out[i].Role != want {
			t.Fatalf("out[%d].role = %s, want %s (out=%+v)", i, out[i].Role, want, out)
		}
	}
	if out[1].Content != "结论" || len(out[1].ToolCalls) != 0 || out[1].Reasoning != "" {
		t.Fatalf("out[1] = %+v, want plain assistant answer", out[1])
	}
}

// TestHistoryOptionsIncludeReasoning 验证开启思考回放后，思考随带 tool_calls 的
// assistant 消息一起回传。
func TestHistoryOptionsIncludeReasoning(t *testing.T) {
	out := promptMessagesWith(historyOptionsFixture(), HistoryOptions{IncludeReasoning: true})

	wantRoles := []string{RoleUser, RoleAssistant, RoleTool, RoleAssistant, RoleUser}
	if len(out) != len(wantRoles) {
		t.Fatalf("len = %d, want %d: %+v", len(out), len(wantRoles), out)
	}
	if out[1].Reasoning != "先读文件" || len(out[1].ToolCalls) != 1 {
		t.Fatalf("out[1] = %+v, want reasoning + one tool call", out[1])
	}
}

// TestHistoryOptionsToolResultMaxRunes 验证工具结果按上限截断（保留首尾），
// 且 ToolResultMaxRunes=0 时不截断。
func TestHistoryOptionsToolResultMaxRunes(t *testing.T) {
	long := strings.Repeat("x", 200)
	history := []Message{
		userMsg("hi"),
		agentMsg(KindToolCall, "t1", "c1", ToolCall{ID: "c1", TurnID: "t1", Name: "echo"}),
		agentMsg(KindToolResult, "t1", "c1", ToolResultBlock{ToolCallID: "c1", TurnID: "t1", Content: long}),
	}

	full := promptMessagesWith(history, HistoryOptions{})
	if got := full[2].ToolResults[0].Content; got != long {
		t.Fatalf("content len = %d, want %d (no truncation by default)", len(got), len(long))
	}

	out := promptMessagesWith(history, HistoryOptions{ToolResultMaxRunes: 50})
	got := out[2].ToolResults[0].Content
	if len([]rune(got)) >= len(long) || !strings.Contains(got, "中间内容已省略") {
		t.Fatalf("truncated content = %q", got)
	}
}
