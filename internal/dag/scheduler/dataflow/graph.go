package dataflow

import (
	"context"
	"strings"

	"github.com/biox-dev/gobrave/internal/logger"
	"github.com/biox-dev/gobrave/internal/types/interfaces"
)

// prepareAnalysisByCacheTypeV3 handles cache-type driven pre-run behavior.
//
// The decision is delegated to the shared cache policy in internal/dag, which is
// also what the dynamic scheduler uses:
//   - CacheTypeRerunAll: clear the persisted runtime graph and rebuild from scratch.
//   - Every reuse policy: keep the persisted runtime graph; the per-node decision
//     (script / params fingerprints) is deferred to node reuse time.
func (o *dataflowDagOrchestratorV3) prepareAnalysisByCacheTypeV3(ctx context.Context, analysisID int64) error {
	if analysisID <= 0 {
		return nil
	}

	analysis, err := o.repo.GetAnalysisByID(ctx, analysisID)
	if err != nil {
		return err
	}
	if analysis == nil {
		return nil
	}

	// With no materialized node in hand only rerun_all reports a reset, so reuse
	// cache types keep whatever the previous run persisted.
	if !o.cachePolicies.ShouldResetGraph(analysis.CacheType) {
		logger.Infof(ctx,
			"[DataflowDagOrchestratorV3] cache_type %s, keep persisted graph, analysis_id=%d",
			o.cachePolicies.Resolve(analysis.CacheType).Name(),
			analysisID,
		)
		return nil
	}

	if err := o.repo.WithTransaction(ctx, func(tx interfaces.AnalysisRepository) error {
		if err := tx.DeleteAnalysisNodesByAnalysisID(ctx, analysisID); err != nil {
			return err
		}
		if err := tx.DeleteAnalysisEdgesByAnalysisID(ctx, analysisID); err != nil {
			return err
		}
		return nil
	}); err != nil {
		return err
	}
	logger.Infof(ctx,
		"[DataflowDagOrchestratorV3] cache_type rerun_all, cleared persisted graph, analysis_id=%d",
		analysisID,
	)

	return nil
}

func (o *dataflowDagOrchestratorV3) buildGraphSpec(analysisID int64, dagDefinition map[string]any) DataflowGraphSpec {
	spec := DataflowGraphSpec{AnalysisID: analysisID}

	edges := dynamicToMapSlice(dagDefinition["edges"])
	for _, edge := range edges {
		channelID := dataflowChannelID(
			strings.TrimSpace(dynamicToString(edge["source"])),
			strings.TrimSpace(dynamicToString(edge["sourceHandle"])),
			strings.TrimSpace(dynamicToString(edge["target"])),
			strings.TrimSpace(dynamicToString(edge["targetHandle"])),
		)
		spec.Channels = append(spec.Channels, DataflowChannelSpec{
			ChannelID:  channelID,
			FromNodeID: strings.TrimSpace(dynamicToString(edge["source"])),
			ToNodeID:   strings.TrimSpace(dynamicToString(edge["target"])),
			FromPort:   strings.TrimSpace(dynamicToString(edge["sourceHandle"])),
			ToPort:     strings.TrimSpace(dynamicToString(edge["targetHandle"])),
		})
	}

	nodeByID := map[string]*DataflowProcessSpec{}
	nodes := dynamicToMapSlice(dagDefinition["nodes"])
	// 入边 targetHandle："gather": "list" 简写时用它推导聚合句柄（与编译器同一口径）。
	incomingHandles := map[string][]string{}
	for _, ch := range spec.Channels {
		if ch.ToNodeID == "" || ch.ToPort == "" {
			continue
		}
		incomingHandles[ch.ToNodeID] = appendUniqueString(incomingHandles[ch.ToNodeID], ch.ToPort)
	}
	for _, node := range nodes {
		nodeID := strings.TrimSpace(dynamicToString(node["id"]))
		if nodeID == "" {
			continue
		}
		opType, scatterField, scatterMode, gatherField, gatherMode := resolveDataflowOperatorConfig(node, incomingHandles[nodeID])
		inputKeys := extractNodeInputKeys(node)
		if _, exists := nodeByID[nodeID]; !exists {
			nodeName := strings.TrimSpace(dynamicToString(resolveNodeField(node, "node_name")))
			if nodeName == "" {
				nodeName = strings.TrimSpace(dynamicToString(resolveNodeField(node, "name")))
			}
			nodeByID[nodeID] = &DataflowProcessSpec{
				NodeID:       nodeID,
				NodeName:     nodeName,
				SampleID:     strings.TrimSpace(dynamicToString(resolveNodeField(node, "sample_id"))),
				ScriptID:     strings.TrimSpace(dynamicToString(resolveNodeField(node, "script_id"))),
				InputKeys:    inputKeys,
				Inputs:       dynamicToMap(resolveNodeField(node, "inputs")),
				Outputs:      dynamicToMap(resolveNodeField(node, "outputs")),
				ResolvedIn:   dynamicToMap(resolveNodeField(node, "resolved_inputs")),
				ResolvedOut:  dynamicToMap(resolveNodeField(node, "resolved_outputs")),
				Executor:     strings.TrimSpace(dynamicToString(resolveNodeField(node, "executor"))),
				Retry:        dynamicIntFromAny(resolveNodeField(node, "retry"), 0),
				MaxRetry:     dynamicIntFromAny(resolveNodeField(node, "max_retry"), 3),
				RerunReason:  strings.TrimSpace(dynamicToString(resolveNodeField(node, "rerun_reason"))),
				OperatorType: opType,
				ScatterField: scatterField,
				ScatterMode:  scatterMode,
				GatherField:  gatherField,
				GatherMode:   gatherMode,
			}
		}
	}
	for _, ch := range spec.Channels {
		if ch.FromNodeID == "" || ch.ToNodeID == "" {
			continue
		}
		up, ok := nodeByID[ch.ToNodeID]
		if ok {
			up.UpstreamIDs = appendUniqueString(up.UpstreamIDs, ch.FromNodeID)
		}
		down, ok := nodeByID[ch.FromNodeID]
		if ok {
			down.Downstream = appendUniqueString(down.Downstream, ch.ToNodeID)
		}
	}
	for _, proc := range nodeByID {
		spec.Processes = append(spec.Processes, *proc)
	}
	return spec
}

func (o *dataflowDagOrchestratorV3) logFrameworkPhase(ctx context.Context, spec DataflowGraphSpec) {
	logger.Infof(ctx,
		"[DataflowDagOrchestratorV3] framework bootstrap, analysis_id=%d processes=%d channels=%d",
		spec.AnalysisID,
		len(spec.Processes),
		len(spec.Channels),
	)
}

// resolveDataflowOperatorConfig 解析节点声明的算子（gather / scatter / 普通）。
//
// gather 支持两种写法，与编译器保持一致：
//   - "gather": "list"：聚合句柄由入边 targetHandle 推导（incomingHandles）；
//   - "gather": {"field": "<句柄>", "mode": "list"}：显式指定句柄。
//
// 简写形式下若入边指向多个不同句柄，视为歧义，不启用 gather（与编译器的报错口径
// 对应：完整写法里显式写 field 即可）。
func resolveDataflowOperatorConfig(node map[string]any, incomingHandles []string) (operatorType string, scatterField string, scatterMode string, gatherField string, gatherMode string) {
	gatherMode, gatherField = resolveDataflowGatherConfig(node["gather"])
	if gatherMode == "list" {
		if gatherField == "" && len(incomingHandles) == 1 {
			gatherField = strings.TrimSpace(incomingHandles[0])
		}
		if gatherField != "" {
			return string(dataflowOperatorTypeGather), "", "", gatherField, gatherMode
		}
	}

	scatter := dynamicToMap(node["scatter"])
	scatterMode = strings.ToLower(strings.TrimSpace(dynamicToString(scatter["mode"])))
	scatterField = strings.TrimSpace(dynamicToString(scatter["field"]))
	if (scatterMode == "each" || scatterMode == "list") && scatterField != "" {
		return string(dataflowOperatorTypeScatter), scatterField, scatterMode, "", ""
	}

	return string(dataflowOperatorTypeInput), "", "", "", ""
}

// resolveDataflowGatherConfig 把节点的 gather 声明归一成 (mode, field)，支持
// "gather": "list" 简写与 {"field": ..., "mode": "list"} 完整写法；简写时 field 为空。
func resolveDataflowGatherConfig(raw any) (mode string, field string) {
	switch v := raw.(type) {
	case string:
		return strings.ToLower(strings.TrimSpace(v)), ""
	case map[string]any:
		return strings.ToLower(strings.TrimSpace(dynamicToString(v["mode"]))), strings.TrimSpace(dynamicToString(v["field"]))
	default:
		return "", ""
	}
}
