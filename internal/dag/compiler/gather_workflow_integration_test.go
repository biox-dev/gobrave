package compiler

import (
	"encoding/json"
	"os"
	"testing"
)

// 与真实工作流对拍：从磁盘读 dag_definition.json + 各脚本 io_schema.json，
// 复刻 GetWorkflowVisByWorkflow 的补齐逻辑（script io_schema 的 inputs / outputs /
// gather 注入节点），确认「prokka(scatter each) → fastANI(gather list)」只编译出
// 一个 fastANI 实例。路径不存在时跳过，不阻塞常规单测。
const (
	realWorkflowDir = "/data2/brave_analysis_workspace/data/2121064339870846976/pipeline/workflow/60371da3-faf5-400b-b177-f75fef4c044e"
	realScriptDir   = "/data2/brave_analysis_workspace/data/2121064339870846976/pipeline/script"
)

func readJSONFile(path string, out any) bool {
	raw, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	return json.Unmarshal(raw, out) == nil
}

func TestRealWorkflowScatterToGather(t *testing.T) {
	var dag map[string]any
	if !readJSONFile(realWorkflowDir+"/dag_definition.json", &dag) {
		t.Skip("no real workflow dag_definition.json")
	}

	// 复刻 buildScriptVisItem：脚本节点按 io_schema 注入 inputs / outputs / gather。
	for _, nodeAny := range dag["nodes"].([]any) {
		node, _ := nodeAny.(map[string]any)
		scriptID, _ := node["script_id"].(string)
		if scriptID == "" {
			continue
		}
		var schema map[string]any
		if !readJSONFile(realScriptDir+"/"+scriptID+"/io_schema.json", &schema) {
			t.Skipf("no io_schema for script %s", scriptID)
		}
		node["inputs"] = gatherTestIOSchemaItems(schema["inputs"])
		node["outputs"] = gatherTestIOSchemaItems(schema["outputs"])
		// 节点自身的声明优先（与 buildScriptVisItem 的合并顺序一致），
		// 例如节点用 "gather": "list" 简写覆盖脚本 io_schema 的完整写法。
		if _, exists := node["gather"]; !exists {
			if g, ok := schema["gather"]; ok {
				node["gather"] = g
			}
		}
	}

	rows := make([]any, 0, 3)
	for i, name := range []string{"g1.fna", "g2.fna", "g3.fna"} {
		rows = append(rows, map[string]any{
			"genome": map[string]any{
				"id":                 []string{"f1", "f2", "f3"}[i],
				"analysis_result_id": name,
				"file_name":          name,
				"path":               "/data/" + name,
			},
		})
	}
	params := map[string]any{"genome_list": rows, "analysis_name": "ani_test"}

	runtimeDAG, err := BuildRuntimeTasks(1, params, map[string]any{}, dag)
	if err != nil {
		t.Fatalf("BuildRuntimeTasks failed: %v", err)
	}

	byScript := nodesByScript(runtimeDAG)
	for _, script := range []string{
		"276b12f8-ad6e-4590-ad2c-f8abbcbf4045", // quast
		"c2d4bb9a-41a9-4c28-95fe-de795d4ef085", // checkm2
		"717bad01-f9b5-46cc-8a3d-730c698901fc", // prokka
	} {
		if got := len(byScript[script]); got != 3 {
			t.Fatalf("%s expected 3 scattered nodes, got %d", script, got)
		}
	}
	if got := len(byScript["c86706f0-145c-4e96-a5ce-c29aa1fdd642"]); got != 1 {
		t.Fatalf("fastANI gather node expected 1 node, got %d", got)
	}
	fastani := byScript["c86706f0-145c-4e96-a5ce-c29aa1fdd642"][0]
	resolved, _ := fastani["resolved_inputs"].(map[string]any)
	records, ok := resolved["genome_list"].([]any)
	if !ok {
		t.Fatalf("genome_list expected list, got %T", resolved["genome_list"])
	}
	// 该工作流里 fastANI 的 genome_list 由输入节点直接驱动（不是散列上游），
	// 必须是摊平后的 3 条记录，不能是 [[r1, r2, r3]]。
	if len(records) != 3 {
		t.Fatalf("genome_list should hold the 3 input rows flat, got %v", records)
	}
	for i, want := range []string{"f1", "f2", "f3"} {
		record, isRecord := records[i].(map[string]any)
		if !isRecord {
			t.Fatalf("genome_list[%d] must be a record, got %T (nested list?)", i, records[i])
		}
		if record["id"] != want {
			t.Fatalf("genome_list[%d].id = %v, want %s", i, record["id"], want)
		}
	}
	if _, ok := fastani["meta"]; ok {
		t.Fatalf("gather node should not inherit per-sample meta: %v", fastani["resolved_inputs"])
	}
}

func gatherTestIOSchemaItems(raw any) map[string]any {
	out := map[string]any{}
	items, _ := raw.([]any)
	for _, itemAny := range items {
		item, ok := itemAny.(map[string]any)
		if !ok {
			continue
		}
		name, _ := item["name"].(string)
		if name == "" {
			continue
		}
		cp := map[string]any{}
		for k, v := range item {
			if k != "name" {
				cp[k] = v
			}
		}
		out[name] = cp
	}
	return out
}
