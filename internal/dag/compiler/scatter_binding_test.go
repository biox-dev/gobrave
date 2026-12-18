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

// portWrappedRows 模拟参数渲染层对 FileSelect multiple 的包装结果：
// params[field] = [{ "<port>": record }, ...]
func portWrappedRows(port string) []any {
	rows := make([]any, 0)
	for _, record := range genomeRecords() {
		rows = append(rows, map[string]any{port: record})
	}
	return rows
}

func inputNode(id, name, typ string, extra map[string]any, ports ...string) map[string]any {
	input := map[string]any{"name": name, "type": typ, "input_type": "file"}
	for k, v := range extra {
		input[k] = v
	}
	outputs := map[string]any{}
	for _, port := range ports {
		outputs[port] = map[string]any{"type": "file"}
	}
	return map[string]any{
		"node_id":   id,
		"node_type": "input",
		"input":     input,
		"outputs":   outputs,
	}
}

func scriptNode(id, scriptID string, inputs map[string]any, scatter bool) map[string]any {
	node := map[string]any{
		"node_id":   id,
		"node_type": "script",
		"script_id": scriptID,
		"inputs":    inputs,
	}
	if scatter {
		node["scatter"] = "each"
	}
	return node
}

func dagEdge(source, sourceHandle, target, targetHandle string) map[string]any {
	return map[string]any{
		"source":       source,
		"sourceHandle": sourceHandle,
		"target":       target,
		"targetHandle": targetHandle,
	}
}

func nodesByScript(runtimeDAG map[string]any) map[string][]map[string]any {
	out := map[string][]map[string]any{}
	nodes, _ := runtimeDAG["analysis_nodes"].([]map[string]any)
	for _, node := range nodes {
		script, _ := node["script_id"].(string)
		out[script] = append(out[script], node)
	}
	return out
}

// TestScatterInputEdgeBindsPerScriptPort 覆盖 FileSelect multiple：
// 同一份 genome_list 被不同脚本用不同端口（genome / genome_file）消费，
// 编译器按 edges 的 sourceHandle 从端口键的 row 里取值。
func TestScatterInputEdgeBindsPerScriptPort(t *testing.T) {
	dag := map[string]any{
		"nodes": []any{
			inputNode("input-genome_list", "genome_list", "FileSelect",
				map[string]any{"multiple": true, "port_name": "genome"}, "genome"),
			scriptNode("quast_1", "s-quast", map[string]any{"genome": map[string]any{"type": "file", "required": true}}, true),
			scriptNode("prokka_1", "s-prokka", map[string]any{"genome_file": map[string]any{"type": "file", "required": true}}, true),
		},
		"edges": []any{
			dagEdge("input-genome_list", "genome", "quast_1", "genome"),
			dagEdge("input-genome_list", "genome", "prokka_1", "genome_file"),
		},
	}

	runtimeDAG, err := BuildRuntimeTasks(1, map[string]any{"genome_list": portWrappedRows("genome")}, map[string]any{}, dag)
	if err != nil {
		t.Fatalf("BuildRuntimeTasks failed: %v", err)
	}

	byScript := nodesByScript(runtimeDAG)
	for _, script := range []string{"s-quast", "s-prokka"} {
		if len(byScript[script]) != 2 {
			t.Fatalf("%s expected 2 nodes, got %d", script, len(byScript[script]))
		}
	}

	handles := map[string]string{"s-quast": "genome", "s-prokka": "genome_file"}
	for script, inputHandle := range handles {
		paths := make([]string, 0, 2)
		for _, node := range byScript[script] {
			resolved, _ := node["resolved_inputs"].(map[string]any)
			record, ok := resolved[inputHandle].(map[string]any)
			if !ok {
				t.Fatalf("%s resolved_inputs[%s] type mismatch: %T", script, inputHandle, resolved[inputHandle])
			}
			paths = append(paths, anyToString(record["path"]))
		}
		if paths[0] != "/data/GCF_1.fna" || paths[1] != "/data/GCF_2.fna" {
			t.Fatalf("%s paths = %v", script, paths)
		}
	}
}

// TestScatterInputEdgeMapsColumnsToDifferentPorts 覆盖 DatasetSelect：
// sourceHandle 用列名，targetHandle 用脚本端口名（r1 / r2）。
func TestScatterInputEdgeMapsColumnsToDifferentPorts(t *testing.T) {
	dag := map[string]any{
		"nodes": []any{
			inputNode("input-reads", "reads", "DatasetSelect",
				map[string]any{"columns": []any{"reads1", "reads2"}}, "reads1", "reads2"),
			scriptNode("align_1", "s-align", map[string]any{
				"r1": map[string]any{"type": "file", "required": true},
				"r2": map[string]any{"type": "file", "required": true},
			}, true),
		},
		"edges": []any{
			dagEdge("input-reads", "reads1", "align_1", "r1"),
			dagEdge("input-reads", "reads2", "align_1", "r2"),
		},
	}

	params := map[string]any{
		"reads": []any{
			map[string]any{"reads1": "AAAA", "reads2": "BBBB"},
			map[string]any{"reads1": "CCCC", "reads2": "DDDD"},
		},
	}
	runtimeDAG, err := BuildRuntimeTasks(1, params, map[string]any{}, dag)
	if err != nil {
		t.Fatalf("BuildRuntimeTasks failed: %v", err)
	}

	nodes, _ := runtimeDAG["analysis_nodes"].([]map[string]any)
	if len(nodes) != 2 {
		t.Fatalf("expected 2 analysis nodes, got %d", len(nodes))
	}
	wantR1 := []string{"AAAA", "CCCC"}
	wantR2 := []string{"BBBB", "DDDD"}
	for i, node := range nodes {
		resolved, _ := node["resolved_inputs"].(map[string]any)
		if resolved["r1"] != wantR1[i] || resolved["r2"] != wantR2[i] {
			t.Fatalf("node %d resolved = %#v", i, resolved)
		}
	}
}

// TestSingletonInputEdgeBindsSingleFileSelect 覆盖非 scatter 的 FileSelect：
// params[db] = { "db": record }，单例节点按端口取整条记录。
func TestSingletonInputEdgeBindsSingleFileSelect(t *testing.T) {
	record := map[string]any{"path": "/data/checkm2", "file_name": "checkm2-database"}
	dag := map[string]any{
		"nodes": []any{
			inputNode("input-checkm2_db", "checkm2_db", "FileSelect",
				map[string]any{"port_name": "db"}, "db"),
			scriptNode("checkm2_1", "s-checkm2", map[string]any{"db": map[string]any{"type": "file", "required": true}}, false),
		},
		"edges": []any{
			dagEdge("input-checkm2_db", "db", "checkm2_1", "db"),
		},
	}

	runtimeDAG, err := BuildRuntimeTasks(1, map[string]any{"checkm2_db": map[string]any{"db": record}}, map[string]any{}, dag)
	if err != nil {
		t.Fatalf("BuildRuntimeTasks failed: %v", err)
	}

	nodes, _ := runtimeDAG["analysis_nodes"].([]map[string]any)
	if len(nodes) != 1 {
		t.Fatalf("expected 1 analysis node, got %d", len(nodes))
	}
	resolved, _ := nodes[0]["resolved_inputs"].(map[string]any)
	got, ok := resolved["db"].(map[string]any)
	if !ok || got["path"] != record["path"] {
		t.Fatalf("resolved_inputs.db = %#v", resolved["db"])
	}

	// 输入边不应写入运行期 analysis_edges。
	if edges, _ := runtimeDAG["analysis_edges"].([]map[string]any); len(edges) != 0 {
		t.Fatalf("input edges must not be persisted, got %#v", edges)
	}
}

func anyToString(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}
