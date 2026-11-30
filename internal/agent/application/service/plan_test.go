package service

import (
	"testing"

	agenttypes "github.com/biox-dev/gobrave/internal/agent/types"
	"github.com/biox-dev/gobrave/internal/utils"
)

// TestNormalizePlanItems 覆盖计划节点清洗：
// 生成缺失 ID、丢弃空标题、悬空 / 自引用父节点提升为根、补默认状态。
func TestNormalizePlanItems(t *testing.T) {
	_ = utils.InitSnowflake(1)
	items := NormalizePlanItems([]agenttypes.PlanItem{
		{Title: "概述", Summary: "  背景  "},
		{Title: "  "},
		{Title: "差异分析", ParentID: 999, Status: "bogus"},
	})

	if len(items) != 2 {
		t.Fatalf("item count = %d, want 2", len(items))
	}
	for _, item := range items {
		if item.ID <= 0 {
			t.Fatalf("item %q got empty id", item.Title)
		}
		if item.ParentID != 0 {
			t.Fatalf("item %q parent = %d, want 0", item.Title, item.ParentID)
		}
		if item.Status != agenttypes.PlanItemPending {
			t.Fatalf("item %q status = %q, want pending", item.Title, item.Status)
		}
	}
	if items[0].Summary != "背景" {
		t.Fatalf("summary = %q, want trimmed", items[0].Summary)
	}
}
