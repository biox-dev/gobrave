package analysisform

import (
	"context"
	"testing"
)

// TestBuildParseAnalysisResultScopesNodeParams 验证同名脚本输入在不同节点实例下
// 互不覆盖：节点级参数收敛到 nodes.<node_id>.<name>，工作流级参数保持顶层。
func TestBuildParseAnalysisResultScopesNodeParams(t *testing.T) {
	formJSON := []interface{}{
		map[string]interface{}{"name": "kingdom", "type": "BaseSelect", "scope": ScopeWorkflow},
		map[string]interface{}{"name": "species", "type": "BaseInput", "scope": ScopeNode, "owner_id": "prokka_1"},
		map[string]interface{}{"name": "strain", "type": "BaseInput", "scope": ScopeNode, "owner_id": "prokka_1"},
		map[string]interface{}{"name": "species", "type": "BaseInput", "scope": ScopeNode, "owner_id": "prokka_2"},
	}
	requestParam := map[string]interface{}{
		"kingdom":    "Bacteria",
		"__internal": "keep-me",
		NodesParamKey: map[string]interface{}{
			"prokka_1": map[string]interface{}{"species": "crispatus", "strain": "X1"},
			"prokka_2": map[string]interface{}{"species": "lactis"},
		},
	}

	result, err := BuildParseAnalysisResult(context.Background(), nil, requestParam, formJSON, "run-1")
	if err != nil {
		t.Fatalf("BuildParseAnalysisResult failed: %v", err)
	}

	if result["kingdom"] != "Bacteria" {
		t.Fatalf("workflow-level kingdom = %v, want Bacteria", result["kingdom"])
	}
	if result["__internal"] != "keep-me" {
		t.Fatalf("flat __internal = %v, want keep-me", result["__internal"])
	}

	nodes, ok := result[NodesParamKey].(map[string]interface{})
	if !ok {
		t.Fatalf("result.%s type mismatch: %T", NodesParamKey, result[NodesParamKey])
	}
	first, _ := nodes["prokka_1"].(map[string]interface{})
	second, _ := nodes["prokka_2"].(map[string]interface{})
	if first["species"] != "crispatus" || first["strain"] != "X1" {
		t.Fatalf("nodes.prokka_1 = %#v, want species=crispatus strain=X1", first)
	}
	if second["species"] != "lactis" {
		t.Fatalf("nodes.prokka_2 = %#v, want species=lactis", second)
	}
	if _, exists := result["species"]; exists {
		t.Fatalf("node-scoped species must not leak to top level: %v", result["species"])
	}
}

// TestScopedParamPrefersNodeValue 验证编译器取值顺序：节点级优先，未命中回退工作流级。
func TestScopedParamPrefersNodeValue(t *testing.T) {
	params := map[string]interface{}{
		"species": "workflow-default",
		NodesParamKey: map[string]interface{}{
			"prokka_1": map[string]interface{}{"species": "crispatus"},
		},
	}
	if got := ScopedParam(params, "prokka_1", "species"); got != "crispatus" {
		t.Fatalf("node scoped value = %v, want crispatus", got)
	}
	if got := ScopedParam(params, "prokka_2", "species"); got != "workflow-default" {
		t.Fatalf("fallback value = %v, want workflow-default", got)
	}

	merged := NodeParams(map[string]interface{}{
		"kingdom": "Bacteria",
		NodesParamKey: map[string]interface{}{
			"prokka_1": map[string]interface{}{"species": "crispatus"},
		},
	}, "prokka_1")
	if merged["kingdom"] != "Bacteria" || merged["species"] != "crispatus" {
		t.Fatalf("NodeParams merge = %#v", merged)
	}
	if _, exists := merged[NodesParamKey]; exists {
		t.Fatalf("NodeParams must drop the %s grouping: %#v", NodesParamKey, merged)
	}
}
