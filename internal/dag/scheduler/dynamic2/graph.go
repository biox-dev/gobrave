package dynamic2

import (
	"fmt"
	"strings"

	"github.com/biox-dev/gobrave/internal/types"
	"github.com/google/uuid"
)

// NodeSpec is one materializable process template produced by the runtime
// compiler. A spec is immutable for the duration of a run; every persisted
// analysis_node is derived from exactly one spec.
type NodeSpec struct {
	// AnalysisNodeID is the compiler assigned identity, stable across reruns.
	AnalysisNodeID string
	// NodeID is the runtime identity used by edges.
	NodeID string
	// NodeName is the human readable instance name.
	NodeName string
	// SampleID identifies the scattered sample, empty for singletons.
	SampleID string
	// ScriptID is the component id of the script to execute.
	ScriptID string
	// InputsPatterns declares input handles and their schemas.
	InputsPatterns types.JSONMap
	// ResolvedInputs holds the statically resolved input payload.
	ResolvedInputs types.JSONMap
	// OutputPatterns declares output handles and their schemas.
	OutputPatterns types.JSONMap
	// ResolvedOutputs holds the statically predicted outputs.
	ResolvedOutputs types.JSONMap
	// RequestParam is the original analysis request_param carried onto the node so
	// a single node can be re-run or edited with the same request context.
	RequestParam types.JSONMap
	// UpstreamIDs lists declared upstream node identities.
	UpstreamIDs []string
	// DownstreamIDs lists declared downstream node identities.
	DownstreamIDs []string
	// InputValidationErrors lists compile-time input problems.
	InputValidationErrors types.JSONSlice
	// Retry and MaxRetry configure in-place retries.
	Retry    int
	MaxRetry int
	// RerunReason carries a compiler supplied rerun explanation.
	RerunReason string
}

// EdgeSpec is a directed data channel between two node template identities.
type EdgeSpec struct {
	AnalysisEdgeID string
	SourceNode     string
	TargetNode     string
	SourceHandle   string
	TargetHandle   string
}

// Graph is an immutable, indexed view over the compiled runtime DAG.
//
// Keeping a dedicated graph model (instead of passing raw map[string]any rows
// around) is what allows the dependency tracker, reconciler and node builder to
// stay small and free of defensive type assertions.
type Graph struct {
	// AnalysisID is the persisted analysis primary key.
	AnalysisID int64

	order    []string
	nodes    map[string]*NodeSpec
	edges    []*EdgeSpec
	incoming map[string][]*EdgeSpec
	outgoing map[string][]string
	// upstream is the precomputed, de-duplicated dependency list per node. It
	// unions edge-derived and template-declared upstreams, restricted to nodes
	// that exist in the graph, so readiness queries never re-walk edge lists.
	upstream map[string][]string
}

// NewGraph builds a Graph from the payload returned by compiler.BuildRuntimeTasks.
func NewGraph(analysisID int64, compiled map[string]any) (*Graph, error) {
	if compiled == nil {
		return nil, fmt.Errorf("compiled runtime dag is empty")
	}

	graph := &Graph{
		AnalysisID: analysisID,
		nodes:      make(map[string]*NodeSpec),
		incoming:   make(map[string][]*EdgeSpec),
		outgoing:   make(map[string][]string),
		upstream:   make(map[string][]string),
	}

	for _, row := range toMapSlice(compiled["analysis_nodes"]) {
		spec := newNodeSpec(row)
		if spec == nil {
			continue
		}
		if _, exists := graph.nodes[spec.NodeID]; exists {
			continue
		}
		graph.nodes[spec.NodeID] = spec
		graph.order = append(graph.order, spec.NodeID)
	}

	for _, row := range toMapSlice(compiled["analysis_edges"]) {
		edge := newEdgeSpec(row)
		if edge == nil {
			continue
		}
		if _, ok := graph.nodes[edge.SourceNode]; !ok {
			continue
		}
		if _, ok := graph.nodes[edge.TargetNode]; !ok {
			continue
		}
		graph.edges = append(graph.edges, edge)
		graph.incoming[edge.TargetNode] = append(graph.incoming[edge.TargetNode], edge)
		graph.outgoing[edge.SourceNode] = append(graph.outgoing[edge.SourceNode], edge.TargetNode)
	}
	graph.indexUpstream()

	return graph, nil
}

// indexUpstream precomputes the dependency list of every node.
//
// Dependencies come from two places: compiled edge rows and the template's own
// upstream_ids. Both are unioned and filtered to nodes that exist in the graph,
// so a dangling declaration can never make a node wait forever.
func (g *Graph) indexUpstream() {
	for _, nodeID := range g.order {
		collected := make([]string, 0, len(g.incoming[nodeID]))
		for _, edge := range g.incoming[nodeID] {
			collected = append(collected, edge.SourceNode)
		}
		if spec, ok := g.nodes[nodeID]; ok {
			collected = append(collected, spec.UpstreamIDs...)
		}
		deps := compactStrings(collected)
		upstream := make([]string, 0, len(deps))
		for _, dep := range deps {
			if _, ok := g.nodes[dep]; !ok {
				continue
			}
			if dep == nodeID {
				// Defensive: a self-dependency would deadlock readiness forever.
				continue
			}
			upstream = append(upstream, dep)
		}
		g.upstream[nodeID] = upstream
	}
}

// newNodeSpec converts one compiler row into a NodeSpec. Rows without a node_id
// are not schedulable and are dropped.
func newNodeSpec(row map[string]any) *NodeSpec {
	nodeID := trimmed(row["node_id"])
	if nodeID == "" {
		return nil
	}
	return &NodeSpec{
		AnalysisNodeID:        trimmed(row["analysis_node_id"]),
		NodeID:                nodeID,
		NodeName:              trimmed(row["node_name"]),
		SampleID:              trimmed(row["sample_id"]),
		ScriptID:              trimmed(row["script_id"]),
		InputsPatterns:        toJSONMap(row["inputs_patterns"]),
		ResolvedInputs:        toJSONMap(row["resolved_inputs"]),
		OutputPatterns:        toJSONMap(row["output_patterns"]),
		ResolvedOutputs:       toJSONMap(row["resolved_outputs"]),
		RequestParam:          toJSONMap(row["request_param"]),
		UpstreamIDs:           toStringSlice(row["upstream_ids"]),
		DownstreamIDs:         toStringSlice(row["downstream_ids"]),
		InputValidationErrors: toJSONSlice(row["input_validation_errors"]),
		Retry:                 toInt(row["retry"], 0),
		MaxRetry:              toInt(row["max_retry"], 3),
		RerunReason:           trimmed(row["rerun_reason"]),
	}
}

// newEdgeSpec converts one compiler edge row into an EdgeSpec.
func newEdgeSpec(row map[string]any) *EdgeSpec {
	source := trimmed(row["source_node"])
	target := trimmed(row["target_node"])
	if source == "" || target == "" {
		return nil
	}
	return &EdgeSpec{
		AnalysisEdgeID: fallbackString(trimmed(row["analysis_edge_id"]), uuid.NewString()),
		SourceNode:     source,
		TargetNode:     target,
		SourceHandle:   trimmed(row["source_handle"]),
		TargetHandle:   trimmed(row["target_handle"]),
	}
}

// Len returns the number of schedulable templates.
func (g *Graph) Len() int { return len(g.order) }

// Order returns node identities in compiler (topological) order.
func (g *Graph) Order() []string {
	out := make([]string, len(g.order))
	copy(out, g.order)
	return out
}

// Node resolves a node template by identity.
func (g *Graph) Node(nodeID string) (*NodeSpec, bool) {
	spec, ok := g.nodes[strings.TrimSpace(nodeID)]
	return spec, ok
}

// Incoming returns the edges whose target is nodeID.
func (g *Graph) Incoming(nodeID string) []*EdgeSpec {
	return g.incoming[strings.TrimSpace(nodeID)]
}

// UpstreamDependencies returns the precomputed upstream identities of nodeID.
//
// The returned slice is immutable: callers must not modify it.
func (g *Graph) UpstreamDependencies(nodeID string) []string {
	return g.upstream[strings.TrimSpace(nodeID)]
}

// DownstreamNodes returns the direct downstream identities of nodeID.
func (g *Graph) DownstreamNodes(nodeID string) []string {
	return compactStrings(g.outgoing[strings.TrimSpace(nodeID)])
}

// AnalysisEdges materialises the graph edges as persistence entities.
func (g *Graph) AnalysisEdges() []*types.AnalysisEdge {
	out := make([]*types.AnalysisEdge, 0, len(g.edges))
	for _, edge := range g.edges {
		out = append(out, &types.AnalysisEdge{
			AnalysisEdgeID: edge.AnalysisEdgeID,
			AnalysisID:     g.AnalysisID,
			SourceNode:     edge.SourceNode,
			TargetNode:     edge.TargetNode,
			SourceHandle:   edge.SourceHandle,
			TargetHandle:   edge.TargetHandle,
		})
	}
	return out
}
