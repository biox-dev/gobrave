package service

import "testing"

func TestEnrichWorkflowVisInputsAddsInputNodeAndScatterEdges(t *testing.T) {
	vis := map[string]any{
		"nodes": []any{
			map[string]any{
				"id":        "n1",
				"node_id":   "n1",
				"script_id": "s1",
				"position":  map[string]any{"x": 100.0, "y": 50.0},
				"scatter": map[string]any{
					"field": "reads",
					"mode":  "each",
					"names": []any{"reads1", "reads2"},
				},
				"inputs": map[string]any{
					"reads1": map[string]any{},
					"reads2": map[string]any{},
				},
			},
		},
		// n1.reads1 已有一条真实边，虚拟边不应重复添加。
		"edges": []any{
			map[string]any{
				"source": "n0", "sourceHandle": "clean_r1",
				"target": "n1", "targetHandle": "reads1",
			},
		},
		"inputs": []any{
			map[string]any{
				"name":       "reads",
				"label":      "reads",
				"input_type": "file",
				"columns":    []any{"reads1", "reads2"},
			},
		},
	}

	enrichWorkflowVisInputs(vis)

	nodes, _ := vis["nodes"].([]any)
	var inputNode map[string]any
	for _, nodeAny := range nodes {
		node, _ := nodeAny.(map[string]any)
		if node["is_workflow_input"] == true {
			inputNode = node
			break
		}
	}
	if inputNode == nil {
		t.Fatalf("expected a workflow input node, got %#v", nodes)
	}
	if got := inputNode["id"]; got != workflowInputNodePrefix+"reads" {
		t.Fatalf("input node id = %v", got)
	}
	position, _ := inputNode["position"].(map[string]any)
	if position["x"] != -220.0 {
		t.Fatalf("input node x = %v, want -220", position["x"])
	}

	edges, _ := vis["edges"].([]any)
	// 原有边 + 仅 reads2 的新虚拟边（reads1 已有真实连接）。
	if len(edges) != 2 {
		t.Fatalf("edges len = %d, want 2: %#v", len(edges), edges)
	}

	for _, edgeAny := range edges {
		edge, _ := edgeAny.(map[string]any)
		if edge["id"] == nil || edge["id"] == "" {
			t.Fatalf("edge missing derived id: %#v", edge)
		}
		if edge["targetHandle"] == "reads2" {
			if edge["source"] != workflowInputNodePrefix+"reads" || edge["sourceHandle"] != "reads2" {
				t.Fatalf("unexpected scatter edge: %#v", edge)
			}
			if edge["virtual"] != true {
				t.Fatalf("scatter edge should be marked virtual: %#v", edge)
			}
		}
	}
}
