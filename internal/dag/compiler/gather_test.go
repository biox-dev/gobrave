package compiler

import (
	"strings"
	"testing"
)

// gatherDAG 是 scatter + gather 的最小形态：
// 输入节点（FileSelect multiple，端口 genome）→ prokka（scatter each）→ fastani（gather）。
// fastaniGather 可以是 "list" 简写，也可以是 {"field": ..., "mode": "list"} 完整写法。
func gatherDAG(fastaniGather any, fastaniScatter bool) map[string]any {
	fastani := scriptNode("fastani_1", "s-fastani", map[string]any{
		"genome_list": map[string]any{"type": "FileSelect", "required": true, "multiple": true},
	}, fastaniScatter)
	if fastaniGather != nil {
		fastani["gather"] = fastaniGather
	}
	return map[string]any{
		"nodes": []any{
			inputNode("input-genome_list", "genome_list", "FileSelect",
				map[string]any{"multiple": true, "port_name": "genome"}, "genome"),
			scriptNode("prokka_1", "s-prokka", map[string]any{
				"genome_file": map[string]any{"type": "file", "required": true},
			}, true),
			fastani,
		},
		"edges": []any{
			dagEdge("input-genome_list", "genome", "prokka_1", "genome_file"),
			dagEdge("prokka_1", "prokka_fna", "fastani_1", "genome_list"),
		},
	}
}

// TestGatherCollectsSampleInstancesIntoOneNode 覆盖 gather.list：
// 下游节点只编译成一个实例，且 gather 句柄上的 resolved_inputs 是列表占位
// （真实值在运行期由上游 outputs.json 合并进来）。
func TestGatherCollectsSampleInstancesIntoOneNode(t *testing.T) {
	dag := gatherDAG(map[string]any{"field": "genome_list", "mode": "list"}, false)

	runtimeDAG, err := BuildRuntimeTasks(1, map[string]any{"genome_list": portWrappedRows("genome")}, map[string]any{}, dag)
	if err != nil {
		t.Fatalf("BuildRuntimeTasks failed: %v", err)
	}

	byScript := nodesByScript(runtimeDAG)
	if len(byScript["s-prokka"]) != 2 {
		t.Fatalf("prokka expected 2 scattered nodes, got %d", len(byScript["s-prokka"]))
	}
	if len(byScript["s-fastani"]) != 1 {
		t.Fatalf("gather node expected 1 node, got %d", len(byScript["s-fastani"]))
	}

	fastani := byScript["s-fastani"][0]
	resolved, _ := fastani["resolved_inputs"].(map[string]any)
	values, ok := resolved["genome_list"].([]any)
	if !ok {
		t.Fatalf("genome_list expected list placeholder, got %T", resolved["genome_list"])
	}
	if len(values) != 0 {
		t.Fatalf("genome_list compile-time placeholder expected empty, got %v", values)
	}

	// 每个 prokka 实例一条边，指向同一个聚合节点实例。
	fanIn := 0
	for _, edge := range runtimeDAG["analysis_edges"].([]map[string]any) {
		if edge["target_node"] == fastani["node_id"] && edge["target_handle"] == "genome_list" {
			fanIn++
		}
	}
	if fanIn != 2 {
		t.Fatalf("expected 2 fan-in edges into the gather node, got %d", fanIn)
	}
}

// TestGatherWithoutDeclarationExpandsPerSample 是对照组：不声明 gather 时，
// 下游节点跟随上游样本展开（这正是漏写 gather 时的错误形态）。
func TestGatherWithoutDeclarationExpandsPerSample(t *testing.T) {
	dag := gatherDAG(nil, false)

	runtimeDAG, err := BuildRuntimeTasks(1, map[string]any{"genome_list": portWrappedRows("genome")}, map[string]any{}, dag)
	if err != nil {
		t.Fatalf("BuildRuntimeTasks failed: %v", err)
	}
	if got := len(nodesByScript(runtimeDAG)["s-fastani"]); got != 2 {
		t.Fatalf("without gather expected 2 per-sample nodes, got %d", got)
	}
}

// TestGatherShorthandList 覆盖 "gather": "list" 简写：句柄由入边 targetHandle
// 推导（与 scatter 一样不需要重复写 field），结果与完整写法一致。
func TestGatherShorthandList(t *testing.T) {
	for name, gatherValue := range map[string]any{
		"shorthand":   "list",
		"map-nofield": map[string]any{"mode": "list"},
		"object":      map[string]any{"field": "genome_list", "mode": "list"},
	} {
		t.Run(name, func(t *testing.T) {
			dag := gatherDAG(gatherValue, false)
			runtimeDAG, err := BuildRuntimeTasks(1, map[string]any{"genome_list": portWrappedRows("genome")}, map[string]any{}, dag)
			if err != nil {
				t.Fatalf("BuildRuntimeTasks failed: %v", err)
			}
			byScript := nodesByScript(runtimeDAG)
			if got := len(byScript["s-fastani"]); got != 1 {
				t.Fatalf("gather node expected 1 node, got %d", got)
			}
			resolved, _ := byScript["s-fastani"][0]["resolved_inputs"].(map[string]any)
			if _, ok := resolved["genome_list"].([]any); !ok {
				t.Fatalf("genome_list expected list placeholder, got %T", resolved["genome_list"])
			}
		})
	}
}

func TestGatherValidation(t *testing.T) {
	cases := []struct {
		name    string
		gather  any
		scatter bool
		wantErr string
	}{
		{
			name:    "field 与边 targetHandle 不一致",
			gather:  map[string]any{"field": "genome_paths", "mode": "list"},
			wantErr: `gather.field "genome_paths" must match the targetHandle`,
		},
		{
			name:    "mode 不支持",
			gather:  map[string]any{"field": "genome_list", "mode": "merge"},
			wantErr: `unsupported gather mode "merge"`,
		},
		{
			name:    "mode 不支持（简写非法值）",
			gather:  "merge",
			wantErr: `unsupported gather mode "merge"`,
		},
		{
			name:    "scatter 与 gather 同时声明",
			gather:  "list",
			scatter: true,
			wantErr: "scatter(each) and gather(list) cannot be combined",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dag := gatherDAG(tc.gather, tc.scatter)
			_, err := BuildRuntimeTasks(1, map[string]any{"genome_list": portWrappedRows("genome")}, map[string]any{}, dag)
			if err == nil {
				t.Fatalf("expected error containing %q, got nil", tc.wantErr)
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("error %q does not contain %q", err.Error(), tc.wantErr)
			}
			if !strings.Contains(err.Error(), "fastani_1") {
				t.Fatalf("error %q should name the offending node", err.Error())
			}
		})
	}
}

// TestGatherShorthandAmbiguous 覆盖简写形式的歧义：入边指向多个不同句柄时
// 无法推断聚合哪一列，必须显式写 field。
func TestGatherShorthandAmbiguous(t *testing.T) {
	nodes := []any{
		inputNode("input-genome_list", "genome_list", "FileSelect",
			map[string]any{"multiple": true, "port_name": "genome"}, "genome"),
		inputNode("input-annot", "annot_list", "FileSelect",
			map[string]any{"multiple": true, "port_name": "annot"}, "annot"),
		map[string]any{
			"node_id":   "merge_1",
			"node_type": "script",
			"script_id": "s-merge",
			"gather":    "list",
			"inputs": map[string]any{
				"genome_list": map[string]any{"type": "file", "required": true},
				"annot_list":  map[string]any{"type": "file", "required": true},
			},
		},
	}
	edges := []any{
		dagEdge("input-genome_list", "genome", "merge_1", "genome_list"),
		dagEdge("input-annot", "annot", "merge_1", "annot_list"),
	}

	_, err := BuildRuntimeTasks(1, map[string]any{}, map[string]any{}, map[string]any{"nodes": nodes, "edges": edges})
	if err == nil {
		t.Fatalf("expected ambiguity error, got nil")
	}
	if !strings.Contains(err.Error(), "gather is ambiguous") {
		t.Fatalf("unexpected error: %v", err)
	}
}

// TestGatherShorthandNoIncomingEdge 覆盖简写形式没有入边：没有 targetHandle 可推导，报错。
func TestGatherShorthandNoIncomingEdge(t *testing.T) {
	dag := map[string]any{
		"nodes": []any{
			map[string]any{"node_id": "merge_1", "node_type": "script", "script_id": "s-merge", "gather": "list"},
		},
		"edges": []any{},
	}
	_, err := BuildRuntimeTasks(1, map[string]any{}, map[string]any{}, dag)
	if err == nil || !strings.Contains(err.Error(), "needs at least one incoming edge") {
		t.Fatalf("unexpected error: %v", err)
	}
}

// TestGatherFromInputNodeFlattensRows 覆盖 gather 节点直接由工作流输入节点驱动
// （没有散列上游）：输入节点的多行本身已经是列表，gather 句柄必须是摊平后的记录数组
// （[record1, record2]），不能多包一层（[[record1, record2]]）。
func TestGatherFromInputNodeFlattensRows(t *testing.T) {
	dag := map[string]any{
		"nodes": []any{
			inputNode("input-genome_list", "genome_list", "FileSelect",
				map[string]any{"multiple": true, "port_name": "genome"}, "genome"),
			map[string]any{
				"node_id":   "fastani_1",
				"node_type": "script",
				"script_id": "s-fastani",
				"gather":    "list",
				"inputs": map[string]any{
					"genome_list": map[string]any{"type": "FileSelect", "required": true, "multiple": true},
				},
			},
		},
		"edges": []any{
			dagEdge("input-genome_list", "genome", "fastani_1", "genome_list"),
		},
	}

	params := map[string]any{"genome_list": fileRecordRows("genome", []string{"f1", "f2"})}
	runtimeDAG, err := BuildRuntimeTasks(1, params, map[string]any{}, dag)
	if err != nil {
		t.Fatalf("BuildRuntimeTasks failed: %v", err)
	}

	nodes := nodesByScript(runtimeDAG)["s-fastani"]
	if len(nodes) != 1 {
		t.Fatalf("gather node expected 1 node, got %d", len(nodes))
	}
	resolved, _ := nodes[0]["resolved_inputs"].(map[string]any)
	records, ok := resolved["genome_list"].([]any)
	if !ok {
		t.Fatalf("genome_list should be a list, got %T", resolved["genome_list"])
	}
	if len(records) != 2 {
		t.Fatalf("genome_list should contain the 2 input rows (flat), got %v", records)
	}
	for i, want := range []string{"f1", "f2"} {
		record, isRecord := records[i].(map[string]any)
		if !isRecord {
			t.Fatalf("genome_list[%d] must be a file record, got %T (nested list?)", i, records[i])
		}
		if record["id"] != want {
			t.Fatalf("genome_list[%d].id = %v, want %s", i, record["id"], want)
		}
	}
}
