package compiler

import "testing"

// TestBuildRuntimeTasks_NodeScopedParamsAreIsolated 验证同一个脚本被两个节点复用、且
// 两个节点都声明了同名输入时，每个节点只拿到自己的参数（request_param 与
// resolved_inputs 都不串值）。
func TestBuildRuntimeTasks_NodeScopedParamsAreIsolated(t *testing.T) {
	params := map[string]any{
		"analysis_name": "run",
		"nodes": map[string]any{
			"prokka_1": map[string]any{"species": "crispatus"},
			"prokka_2": map[string]any{"species": "lactis"},
		},
	}
	requestParam := map[string]any{
		"nodes": map[string]any{
			"prokka_1": map[string]any{"species": "crispatus"},
			"prokka_2": map[string]any{"species": "lactis"},
		},
	}

	runtimeDAG, err := BuildRuntimeTasks(1, params, requestParam, map[string]any{
		"nodes": []any{
			map[string]any{
				"node_id":   "prokka_1",
				"node_type": "script",
				"script_id": "prokka-script",
				"name":      "prokka-1",
				"inputs": map[string]any{
					"species": map[string]any{"type": "BaseInput", "required": false},
				},
				"outputs": map[string]any{
					"out": map[string]any{"pattern": "out.txt", "required": true, "type": "file"},
				},
			},
			map[string]any{
				"node_id":   "prokka_2",
				"node_type": "script",
				"script_id": "prokka-script",
				"name":      "prokka-2",
				"inputs": map[string]any{
					"species": map[string]any{"type": "BaseInput", "required": false},
				},
				"outputs": map[string]any{
					"out": map[string]any{"pattern": "out.txt", "required": true, "type": "file"},
				},
			},
		},
		"edges": []any{},
	})
	if err != nil {
		t.Fatalf("BuildRuntimeTasks failed: %v", err)
	}

	nodes, ok := runtimeDAG["analysis_nodes"].([]map[string]any)
	if !ok {
		t.Fatalf("analysis_nodes type mismatch: %T", runtimeDAG["analysis_nodes"])
	}
	if len(nodes) != 2 {
		t.Fatalf("expected 2 analysis nodes, got %d", len(nodes))
	}

	want := map[string]string{
		"prokka_1": "crispatus",
		"prokka_2": "lactis",
	}
	for _, node := range nodes {
		nodeID := node["node_id"].(string)
		nodeRequestParam, _ := node["request_param"].(map[string]any)
		resolvedInputs, _ := node["resolved_inputs"].(map[string]any)
		if nodeRequestParam["species"] != want[nodeID] {
			t.Fatalf("node %s request_param.species = %v, want %v", nodeID, nodeRequestParam["species"], want[nodeID])
		}
		if resolvedInputs["species"] != want[nodeID] {
			t.Fatalf("node %s resolved_inputs.species = %v, want %v", nodeID, resolvedInputs["species"], want[nodeID])
		}
	}
}
