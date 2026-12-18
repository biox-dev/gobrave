package dynamic2

import (
	"context"
	"fmt"

	dagruntime "github.com/biox-dev/gobrave/internal/dag"
	"github.com/biox-dev/gobrave/internal/dag/nodebuild"
	"github.com/biox-dev/gobrave/internal/types"
)

// NodeBuilder assembles analysis_node entities from compiled templates.
//
// The actual "compiled template -> analysis_node row" translation lives in
// internal/dag/nodebuild, shared with the other schedulers, so every scheduler
// persists the same layout, input_hash and request_param semantics. The builder
// only adapts dynamic2's typed template graph to the shared spec.
type NodeBuilder struct {
	parser dagruntime.NodeRequestParser
}

// NewNodeBuilder creates a builder. The optional request parser turns a node's
// raw request_param into structured resolved_inputs (for example BaseInputNumber
// values such as min_contig/threads, and SelectAssay file forms).
func NewNodeBuilder(parsers ...dagruntime.NodeRequestParser) *NodeBuilder {
	builder := &NodeBuilder{}
	if len(parsers) > 0 {
		builder.parser = parsers[0]
	}
	return builder
}

// MaterializeRequest describes a node that does not exist yet for this run.
type MaterializeRequest struct {
	Analysis *types.AnalysisWorkflow
	Spec     *NodeSpec
	// ScriptID is the pipeline_components primary key resolved from
	// Spec.ScriptID (the compiler emitted component id).
	ScriptID     int64
	Status       types.AnalysisNodeStatus
	ErrorMessage string
	Incoming     []*EdgeSpec
	Upstream     map[string]*types.AnalysisNode
	Ctx          context.Context
}

// ProbeRequest describes a re-evaluation of an already persisted node.
type ProbeRequest struct {
	Analysis *types.AnalysisWorkflow
	Spec     *NodeSpec
	Existing *types.AnalysisNode
	ScriptID int64
	Incoming []*EdgeSpec
	Upstream map[string]*types.AnalysisNode
	Ctx      context.Context
}

// Materialize creates a brand new analysis node row with a dedicated workspace.
func (b *NodeBuilder) Materialize(req MaterializeRequest) (*types.AnalysisNode, error) {
	if req.Analysis == nil {
		return nil, fmt.Errorf("analysis is required")
	}
	if req.Spec == nil {
		return nil, fmt.Errorf("node spec is required")
	}

	return nodebuild.Materialize(nodebuild.MaterializeRequest{
		Analysis:     req.Analysis,
		Spec:         toNodeBuildSpec(req.Spec, req.ScriptID),
		Status:       req.Status,
		ErrorMessage: req.ErrorMessage,
		Incoming:     toAnalysisEdges(req.Analysis.ID, req.Incoming),
		Upstream:     req.Upstream,
		Ctx:          req.Ctx,
		Parser:       b.parser,
	})
}

// Probe rewrites the volatile fields of an existing node with the freshly
// compiled template while keeping its identity and workspace. The result is
// only used for fingerprint comparison and rerun bookkeeping.
func (b *NodeBuilder) Probe(req ProbeRequest) *types.AnalysisNode {
	if req.Existing == nil || req.Spec == nil {
		return nil
	}

	probe, err := nodebuild.Probe(nodebuild.ProbeRequest{
		Analysis: req.Analysis,
		Spec:     toNodeBuildSpec(req.Spec, req.ScriptID),
		Existing: req.Existing,
		Incoming: toAnalysisEdges(req.Analysis.ID, req.Incoming),
		Upstream: req.Upstream,
		Ctx:      req.Ctx,
		Parser:   b.parser,
	})
	if err != nil {
		// Probing must never fail the run: fall back to the persisted node, which
		// makes the cache policy decide from the stored row alone.
		return req.Existing
	}
	return probe
}

// toNodeBuildSpec adapts the dynamic2 typed template to the shared builder spec.
func toNodeBuildSpec(spec *NodeSpec, scriptID int64) *nodebuild.Spec {
	if spec == nil {
		return nil
	}
	return &nodebuild.Spec{
		AnalysisNodeID:        spec.AnalysisNodeID,
		NodeID:                spec.NodeID,
		NodeName:              spec.NodeName,
		SampleID:              spec.SampleID,
		ScriptID:              scriptID,
		InputsPatterns:        spec.InputsPatterns,
		ResolvedInputs:        spec.ResolvedInputs,
		OutputPatterns:        spec.OutputPatterns,
		ResolvedOutputs:       spec.ResolvedOutputs,
		RequestParam:          spec.RequestParam,
		UpstreamIDs:           spec.UpstreamIDs,
		DownstreamIDs:         spec.DownstreamIDs,
		InputValidationErrors: spec.InputValidationErrors,
		Retry:                 spec.Retry,
		MaxRetry:              spec.MaxRetry,
		RerunReason:           spec.RerunReason,
	}
}

// toAnalysisEdges converts dynamic2 edge specs into persistence entities.
func toAnalysisEdges(analysisID int64, edges []*EdgeSpec) []*types.AnalysisEdge {
	out := make([]*types.AnalysisEdge, 0, len(edges))
	for _, edge := range edges {
		if edge == nil {
			continue
		}
		out = append(out, &types.AnalysisEdge{
			AnalysisEdgeID: edge.AnalysisEdgeID,
			AnalysisID:     analysisID,
			SourceNode:     edge.SourceNode,
			TargetNode:     edge.TargetNode,
			SourceHandle:   edge.SourceHandle,
			TargetHandle:   edge.TargetHandle,
		})
	}
	return out
}
