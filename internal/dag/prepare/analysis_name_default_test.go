package prepare

import "testing"

// TestApplyAnalysisNameDefault 覆盖系统自动注入 analysis_name：
// 脚本无需在 io_schema 声明该输入，流程脚本用 AnalysisWorkflow.Name，
// 独立脚本用 AnalysisNode.Name。
func TestApplyAnalysisNameDefault(t *testing.T) {
	// 没有 analysis_name 时注入名称（io_schema 未声明也不影响）。
	params := map[string]any{"output_dir": "/out"}
	applyAnalysisNameDefault(params, " workflow_run_name ")
	if got, _ := params["analysis_name"].(string); got != "workflow_run_name" {
		t.Fatalf("analysis_name should be injected, got %q", got)
	}

	// 已有值也统一为系统名称。
	params = map[string]any{"analysis_name": "stale_value"}
	applyAnalysisNameDefault(params, "workflow_run_name")
	if got, _ := params["analysis_name"].(string); got != "workflow_run_name" {
		t.Fatalf("analysis_name should use system name, got %q", got)
	}

	// 名称为空时不动现有值。
	params = map[string]any{"analysis_name": "keep_me"}
	applyAnalysisNameDefault(params, "  ")
	if got, _ := params["analysis_name"].(string); got != "keep_me" {
		t.Fatalf("empty name must not blank analysis_name, got %q", got)
	}
}
