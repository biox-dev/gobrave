package compiler

import "testing"

func genomeRecords() []any {
	return []any{
		map[string]any{
			"analysis_result_id": "f1",
			"file_name":          "GCF_1.fna",
			"path":               "/data/GCF_1.fna",
		},
		map[string]any{
			"analysis_result_id": "f2",
			"file_name":          "GCF_2.fna",
			"path":               "/data/GCF_2.fna",
		},
	}
}

// TestScatterEachBindsWholeItemToDeclaredNames 覆盖「inputs 无 columns」格式：
// 同一份 genome_list 被不同脚本用不同句柄（genome / genome_file）消费时，
// 编译器应按各节点自己的 scatter.names 把整条 item 绑定到对应输入口。
func TestScatterEachBindsWholeItemToDeclaredNames(t *testing.T) {
	dag := map[string]any{
		"inputs": []any{
			map[string]any{
				"name":       "genome_list",
				"type":       "FileSelect",
				"input_type": "file",
				"multiple":   true,
			},
		},
		"edges": []any{},
		"nodes": []any{
			map[string]any{
				"node_id":   "quast_1",
				"script_id": "s-quast",
				"inputs": map[string]any{
					"genome": map[string]any{"type": "file", "required": true},
				},
				"scatter": map[string]any{
					"field": "genome_list",
					"mode":  "each",
					"names": []any{"genome"},
				},
			},
			map[string]any{
				"node_id":   "prokka_1",
				"script_id": "s-prokka",
				"inputs": map[string]any{
					"genome_file": map[string]any{"type": "file", "required": true},
				},
				"scatter": map[string]any{
					"field": "genome_list",
					"mode":  "each",
					"names": []any{"genome_file"},
				},
			},
		},
	}

	runtimeDAG, err := BuildRuntimeTasks(1, map[string]any{"genome_list": genomeRecords()}, map[string]any{}, dag)
	if err != nil {
		t.Fatalf("BuildRuntimeTasks failed: %v", err)
	}

	nodes, ok := runtimeDAG["analysis_nodes"].([]map[string]any)
	if !ok {
		t.Fatalf("analysis_nodes type mismatch: %T", runtimeDAG["analysis_nodes"])
	}
	if len(nodes) != 4 {
		t.Fatalf("expected 4 analysis nodes (2 per scatter node), got %d", len(nodes))
	}

	paths := map[string][]string{}
	for _, node := range nodes {
		scriptID := node["script_id"]
		handle := ""
		switch scriptID {
		case "s-quast":
			handle = "genome"
		case "s-prokka":
			handle = "genome_file"
		default:
			t.Fatalf("unexpected script_id %v", scriptID)
		}
		resolved, _ := node["resolved_inputs"].(map[string]any)
		record, ok := resolved[handle].(map[string]any)
		if !ok {
			t.Fatalf("%v resolved_inputs[%s] type mismatch: %T", scriptID, handle, resolved[handle])
		}
		paths[handle] = append(paths[handle], anyToString(record["path"]))
	}

	want := []string{"/data/GCF_1.fna", "/data/GCF_2.fna"}
	for _, handle := range []string{"genome", "genome_file"} {
		got := paths[handle]
		if len(got) != 2 || got[0] != want[0] || got[1] != want[1] {
			t.Fatalf("%s paths = %v, want %v", handle, got, want)
		}
	}
}

// TestScatterEachProjectsColumnsByPosition 覆盖「inputs 有 columns、脚本句柄名与列名不同」
// 的场景：names 只声明 targetHandle，sourceHandle 按位置取 columns[i]。
func TestScatterEachProjectsColumnsByPosition(t *testing.T) {
	dag := map[string]any{
		"inputs": []any{
			map[string]any{
				"name":       "reads",
				"type":       "DatasetSelect",
				"input_type": "file",
				"columns":    []any{"reads1", "reads2"},
			},
		},
		"edges": []any{},
		"nodes": []any{
			map[string]any{
				"node_id":   "align_1",
				"script_id": "s-align",
				"inputs": map[string]any{
					"r1": map[string]any{"type": "file", "required": true},
					"r2": map[string]any{"type": "file", "required": true},
				},
				"scatter": map[string]any{
					"field": "reads",
					"mode":  "each",
					"names": []any{"r1", "r2"},
				},
			},
		},
	}

	params := map[string]any{
		"reads": []any{
			map[string]any{"reads1": "AAAA", "reads2": "BBBB"},
		},
	}
	runtimeDAG, err := BuildRuntimeTasks(1, params, map[string]any{}, dag)
	if err != nil {
		t.Fatalf("BuildRuntimeTasks failed: %v", err)
	}

	nodes, _ := runtimeDAG["analysis_nodes"].([]map[string]any)
	if len(nodes) != 1 {
		t.Fatalf("expected 1 analysis node, got %d", len(nodes))
	}
	resolved, _ := nodes[0]["resolved_inputs"].(map[string]any)
	if resolved["r1"] != "AAAA" {
		t.Fatalf("resolved_inputs.r1 = %v, want AAAA", resolved["r1"])
	}
	if resolved["r2"] != "BBBB" {
		t.Fatalf("resolved_inputs.r2 = %v, want BBBB", resolved["r2"])
	}
}

// TestScatterEachHonoursExplicitBind 覆盖 scatter.bind：显式指定脚本句柄取 item 的哪个字段。
func TestScatterEachHonoursExplicitBind(t *testing.T) {
	dag := map[string]any{
		"inputs": []any{
			map[string]any{
				"name":       "genome_list",
				"type":       "FileSelect",
				"input_type": "file",
				"multiple":   true,
			},
		},
		"edges": []any{},
		"nodes": []any{
			map[string]any{
				"node_id":   "prokka_1",
				"script_id": "s-prokka",
				"inputs": map[string]any{
					"genome_file": map[string]any{"type": "file", "required": true},
				},
				"scatter": map[string]any{
					"field": "genome_list",
					"mode":  "each",
					"names": []any{"genome_file"},
					"bind":  map[string]any{"genome_file": "path"},
				},
			},
		},
	}

	runtimeDAG, err := BuildRuntimeTasks(1, map[string]any{"genome_list": genomeRecords()}, map[string]any{}, dag)
	if err != nil {
		t.Fatalf("BuildRuntimeTasks failed: %v", err)
	}

	nodes, _ := runtimeDAG["analysis_nodes"].([]map[string]any)
	if len(nodes) != 2 {
		t.Fatalf("expected 2 analysis nodes, got %d", len(nodes))
	}
	got := make([]string, 0, len(nodes))
	for _, node := range nodes {
		resolved, _ := node["resolved_inputs"].(map[string]any)
		got = append(got, anyToString(resolved["genome_file"]))
	}
	if got[0] != "/data/GCF_1.fna" || got[1] != "/data/GCF_2.fna" {
		t.Fatalf("genome_file bind = %v", got)
	}
}

func anyToString(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}
