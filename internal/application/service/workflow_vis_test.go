package service

import "testing"

func TestInputDagNodeDisplayName(t *testing.T) {
	node := map[string]any{
		"node_id":   "input-genome_list",
		"node_type": "input",
		"input": map[string]any{
			"name":  "genome_list",
			"label": "Genome FASTA list",
		},
		"outputs": map[string]any{
			"$self": map[string]any{"type": "file"},
		},
	}
	if !isInputDagNode(node) {
		t.Fatalf("expected input node to be detected")
	}
	if got := inputDagNodeDisplayName(node); got != "Genome FASTA list" {
		t.Fatalf("display name = %q, want input.label", got)
	}

	// node.name 优先于 input.label。
	node["name"] = "Genomes"
	if got := inputDagNodeDisplayName(node); got != "Genomes" {
		t.Fatalf("display name = %q, want node.name", got)
	}

	if isInputDagNode(map[string]any{"node_type": "script"}) {
		t.Fatalf("script node must not be treated as input")
	}
}

func TestEnsureVisEdgeIDs(t *testing.T) {
	edges := []any{
		map[string]any{
			"source": "input-reads", "sourceHandle": "reads1",
			"target": "align_1", "targetHandle": "reads_1",
		},
		map[string]any{"id": "keep-me", "source": "a", "target": "b"},
	}
	ensureVisEdgeIDs(edges)

	first, _ := edges[0].(map[string]any)
	if first["id"] != "xy-edge__input-readsreads1-align_1reads_1" {
		t.Fatalf("derived edge id = %v", first["id"])
	}
	second, _ := edges[1].(map[string]any)
	if second["id"] != "keep-me" {
		t.Fatalf("existing edge id overwritten: %v", second["id"])
	}
}
