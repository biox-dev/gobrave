package utils

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestNormalizeDagDefinitionDropsEdgeIDsAndVirtualEntries(t *testing.T) {
	raw := []byte(`{
		"nodes": [
			{"id": "n1", "script_id": "s1"},
			{"id": "__workflow_input__reads", "virtual": true}
		],
		"edges": [
			{"id": "e1", "source": "n0", "sourceHandle": "out", "target": "n1", "targetHandle": "reads1"},
			{"source": "__workflow_input__reads", "sourceHandle": "reads1", "target": "n1", "targetHandle": "reads1", "virtual": true}
		]
	}`)

	normalized := normalizeDagDefinition(raw)

	var dag map[string]any
	if err := json.Unmarshal(normalized, &dag); err != nil {
		t.Fatalf("normalized dag is invalid json: %v", err)
	}

	nodes, _ := dag["nodes"].([]any)
	if len(nodes) != 1 {
		t.Fatalf("nodes len = %d, want 1: %#v", len(nodes), nodes)
	}

	edges, _ := dag["edges"].([]any)
	if len(edges) != 1 {
		t.Fatalf("edges len = %d, want 1: %#v", len(edges), edges)
	}
	edge, _ := edges[0].(map[string]any)
	if _, exists := edge["id"]; exists {
		t.Fatalf("edge id should be removed: %#v", edge)
	}
}

func TestNormalizeDagDefinitionKeepsValidContentUnchanged(t *testing.T) {
	raw := []byte(`{"nodes":[{"id":"n1","script_id":"s1"}],"edges":[{"source":"n1","target":"n2","sourceHandle":"out","targetHandle":"in"}]}`)
	normalized := normalizeDagDefinition(raw)
	if string(normalized) != string(raw) {
		t.Fatalf("normalize modified a clean dag:\n got: %s\nwant: %s", normalized, raw)
	}
}

func readDagFile(t *testing.T, path string) map[string]any {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	var dag map[string]any
	if err := json.Unmarshal(raw, &dag); err != nil {
		t.Fatalf("decode %s: %v", path, err)
	}
	return dag
}

func TestWriteDagDefinitionPreservesInputsWhenMissing(t *testing.T) {
	path := filepath.Join(t.TempDir(), "dag_definition.json")

	if err := writeDagDefinitionFile(path, `{
		"nodes": [{"id": "n1", "script_id": "s1"}],
		"edges": [],
		"inputs": [{"name": "reads", "columns": ["reads1", "reads2"]}]
	}`); err != nil {
		t.Fatalf("seed write: %v", err)
	}

	// 画布保存只提交 nodes/edges，没有 inputs 键。
	if err := writeDagDefinitionFile(path, `{"nodes":[{"id":"n1","script_id":"s1"}],"edges":[]}`); err != nil {
		t.Fatalf("canvas write: %v", err)
	}

	dag := readDagFile(t, path)
	inputs, ok := dag["inputs"].([]any)
	if !ok || len(inputs) != 1 {
		t.Fatalf("inputs lost after canvas save: %#v", dag["inputs"])
	}
	input, _ := inputs[0].(map[string]any)
	if input["name"] != "reads" {
		t.Fatalf("unexpected inputs: %#v", inputs)
	}
}

func TestWriteDagDefinitionAllowsExplicitInputsClear(t *testing.T) {
	path := filepath.Join(t.TempDir(), "dag_definition.json")

	if err := writeDagDefinitionFile(path, `{"nodes":[],"edges":[],"inputs":[{"name":"reads"}]}`); err != nil {
		t.Fatalf("seed write: %v", err)
	}
	if err := writeDagDefinitionFile(path, `{"nodes":[],"edges":[],"inputs":[]}`); err != nil {
		t.Fatalf("clear write: %v", err)
	}

	dag := readDagFile(t, path)
	inputs, ok := dag["inputs"].([]any)
	if !ok || len(inputs) != 0 {
		t.Fatalf("explicit inputs clear was ignored: %#v", dag["inputs"])
	}
}
