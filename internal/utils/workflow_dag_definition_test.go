package utils

import (
	"encoding/json"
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
