package compiler

import (
	"fmt"
	"sort"
	"strings"

	"github.com/biox-dev/gobrave/internal/analysisform"
)

type ResolveStage struct {
	sampleStrategy    ResolveStrategy
	singletonStrategy ResolveStrategy
}

type ResolveStrategy interface {
	Resolve(ctx *CompileContext, state *NodeRuntimeState) error
}

func (s *ResolveStage) Name() string { return "ResolveStage" }

func (s *ResolveStage) Run(ctx *CompileContext) error {
	if s.sampleStrategy == nil {
		s.sampleStrategy = &SampleResolveStrategy{}
	}
	if s.singletonStrategy == nil {
		s.singletonStrategy = &SingletonResolveStrategy{}
	}

	for _, nid := range ctx.Order {
		states := ctx.NodeStates[nid]
		for _, state := range states {
			var err error
			if state.Kind == "sample" {
				err = s.sampleStrategy.Resolve(ctx, state)
			} else {
				err = s.singletonStrategy.Resolve(ctx, state)
			}
			if err != nil {
				return err
			}
		}
	}
	return nil
}

type SampleResolveStrategy struct{}

func (s *SampleResolveStrategy) Resolve(ctx *CompileContext, state *NodeRuntimeState) error {
	incoming := ctx.Incoming[state.OriginalNodeID]
	for _, inputHandle := range sortedMapKeys(state.Inputs) {
		inputSchema := asMap(state.Inputs[inputHandle])
		var inEdgeMatch map[string]any
		for _, edge := range incoming {
			if edgeValue(edge, "targetHandle", "target_handle") == inputHandle {
				inEdgeMatch = edge
				break
			}
		}

		if inEdgeMatch != nil {
			src := fmt.Sprintf("%v", firstNonNil(inEdgeMatch["source"], ""))
			sourceNode := ctx.NodeMap[src]
			sourceHandle := edgeValue(inEdgeMatch, "sourceHandle", "source_handle")

			if isInputNode(sourceNode) {
				// 输入边：sample 是端口键的 map（如 {"genome": record}），
				// 直接取 row[sourceHandle]，不做任何 list-item 特判。
				resolved := sampleValue(state.Sample, sourceHandle)
				resolved = projectInputValueBySchema(resolved, inputSchema)
				state.ResolvedInputs[inputHandle] = resolved
				state.InputErrors = append(state.InputErrors, collectRequiredInputErrors(inputHandle, inputSchema, resolved)...)
				continue
			}

			sourceIDBase := nodeIDBase(sourceNode)
			resolved := ctx.OutputCache[cacheKey{NodeID: buildNodeID(sourceIDBase, state.SampleLabel), Handle: sourceHandle, Scope: state.SampleLabel}]
			if resolved == nil {
				resolved = ctx.OutputCache[cacheKey{NodeID: sourceIDBase, Handle: sourceHandle, Scope: ""}]
			}
			if resolved == nil {
				resolved = ctx.OutputCache[cacheKey{NodeID: sourceIDBase, Handle: sourceHandle, Scope: "aggregate"}]
			}

			resolved = projectInputValueBySchema(resolved, inputSchema)
			state.ResolvedInputs[inputHandle] = resolved
			state.InputErrors = append(state.InputErrors, collectRequiredInputErrors(inputHandle, inputSchema, resolved)...)
			continue
		}

		byName := sampleValue(state.Sample, inputHandle)
		direct := byName
		if direct == nil {
			// 旧结构回退：无输入边的 scatter 测试场景。统一结构下绑定由 edges 表达，
			// 这里不会命中。
			if bound, ok := legacyScatterBoundValue(state.Node, state.Sample, inputHandle); ok {
				direct = bound
			}
		}
		if direct == nil && !isScatterEachNode(state.Node) {
			// 节点级参数（params.nodes.<node_id>）作为兜底：旧扁平模型里它们位于
			// params 顶层，会随 state.Sample 一起命中；现在收敛到 nodes 分组后，
			// 非散列的下游节点需要显式取本节点的值。
			direct = analysisform.ScopedParam(ctx.Params, state.OriginalNodeID, inputHandle)
		}
		if direct != nil {
			// 散列(each)节点里，按句柄名命中的 item 值属于「原始请求值」，应写进节点的
			// request_param，而不是直接写进 resolved_inputs：request_param 保留原始值，
			// 落库时（nodebuild.Materialize）再由解析器据其生成结构化 resolved_inputs，
			// 与 select-assay 输入同一口径。
			//
			// 只有「按名称」(sampleValue) 命中的值走这条路；按输入边 / 整行 item 命中的
			// 分支仍写回 resolved_inputs，因为整行 item 不是可解析的原始表单值。
			if byName != nil && isScatterEachNode(state.Node) {
				if state.RequestParam == nil {
					state.RequestParam = map[string]any{}
				}
				state.RequestParam[inputHandle] = direct
				continue
			}
			direct = projectInputValueBySchema(direct, inputSchema)
			state.ResolvedInputs[inputHandle] = direct
			state.InputErrors = append(state.InputErrors, collectRequiredInputErrors(inputHandle, inputSchema, direct)...)
			continue
		}

		if fmt.Sprintf("%v", firstNonNil(inputSchema["type"], "")) == "CollectedSampleSelect" {
			state.ResolvedInputs[inputHandle] = state.Sample
			continue
		}

		state.InputErrors = append(state.InputErrors, collectRequiredInputErrors(inputHandle, inputSchema, nil)...)
	}

	extra := sampleExtraMeta(state.Sample, sampleConsumedHandles(ctx, state))
	if len(extra) > 0 {
		if _, exists := state.ResolvedInputs["meta"]; !exists {
			state.ResolvedInputs["meta"] = extra
		}
	}

	hasInputErr := len(state.InputErrors) > 0
	for _, outputHandle := range sortedMapKeys(state.Outputs) {
		outputCfg := asMap(state.Outputs[outputHandle])
		var outputValue any
		if !hasInputErr {
			outputValue = state.ResolvedInputs[outputHandle]
		}
		if !hasInputErr {
			if pattern, ok := outputCfg["pattern"].(string); ok && pattern != "" {
				outputValue = renderOutputPattern(pattern, state.Sample, state.SampleLabel)
			}
		}
		state.ResolvedOutput[outputHandle] = outputValue
		ctx.OutputCache[cacheKey{NodeID: state.NodeID, Handle: outputHandle, Scope: state.SampleLabel}] = outputValue
	}

	return nil
}

type SingletonResolveStrategy struct{}

func (s *SingletonResolveStrategy) Resolve(ctx *CompileContext, state *NodeRuntimeState) error {
	incoming := ctx.Incoming[state.OriginalNodeID]
	isAggregate := state.Kind == "aggregate"
	// 聚合句柄在 ClassifyStage 已解析（显式 gather.field 或由入边 targetHandle 推导）。
	gather := ctx.GatherTarget[state.OriginalNodeID]

	for _, inputHandle := range sortedMapKeys(state.Inputs) {
		inputSchema := asMap(state.Inputs[inputHandle])
		isList := isAggregate && gather != "" && inputHandle == gather
		values := make([]any, 0)
		for _, inEdge := range incoming {
			if edgeValue(inEdge, "targetHandle", "target_handle") != inputHandle {
				continue
			}
			src := fmt.Sprintf("%v", firstNonNil(inEdge["source"], ""))
			sourceNode := ctx.NodeMap[src]
			sourceHandle := edgeValue(inEdge, "sourceHandle", "source_handle")

			if isInputNode(sourceNode) {
				// 输入边：从 params[input.name] 里取 sourceHandle 端口的值。
				value := resolveInputParamValue(ctx.Params[inputNodeParamsKey(sourceNode)], sourceHandle)
				if value == nil {
					continue
				}
				// gather 句柄收的就是列表：输入节点的多行本身已经是列表，这里必须
				// 把行摊平，否则会得到 [[record1, record2]] 这种多包一层的结构。
				if isList {
					if rows, ok := value.([]any); ok {
						values = append(values, rows...)
						continue
					}
				}
				values = append(values, value)
				continue
			}

			sourceIDBase := nodeIDBase(sourceNode)
			sourceKind := ctx.NodeKind[src]

			switch sourceKind {
			case "sample":
				sourceLabels := ctx.NodeLabel[src]
				if len(sourceLabels) == 0 {
					sourceLabels = []string{""}
				}
				for _, sampleLabel := range sourceLabels {
					values = append(values, ctx.OutputCache[cacheKey{NodeID: buildNodeID(sourceIDBase, sampleLabel), Handle: sourceHandle, Scope: sampleLabel}])
				}
			case "singleton":
				values = append(values, ctx.OutputCache[cacheKey{NodeID: sourceIDBase, Handle: sourceHandle, Scope: ""}])
			default:
				values = append(values, ctx.OutputCache[cacheKey{NodeID: sourceIDBase, Handle: sourceHandle, Scope: "aggregate"}])
			}
		}

		filtered := make([]any, 0, len(values))
		for _, v := range values {
			if v != nil {
				filtered = append(filtered, v)
			}
		}

		if isList {
			state.ResolvedInputs[inputHandle] = filtered
			state.InputErrors = append(state.InputErrors, collectRequiredInputErrors(inputHandle, inputSchema, filtered)...)
			continue
		}
		if len(filtered) > 0 {
			state.ResolvedInputs[inputHandle] = filtered[0]
			state.InputErrors = append(state.InputErrors, collectRequiredInputErrors(inputHandle, inputSchema, filtered[0])...)
			continue
		}

		direct := ctx.Params[inputHandle]
		if direct == nil {
			// 节点级参数（request_param.nodes.<node_id> 解析后的值）：旧扁平模型里它们
			// 位于 params 顶层，现在收敛到 nodes 分组，这里保持同样的取值语义。
			direct = analysisform.ScopedParam(ctx.Params, state.OriginalNodeID, inputHandle)
		}
		if direct != nil {
			direct = projectInputValueBySchema(direct, inputSchema)
			state.ResolvedInputs[inputHandle] = direct
			state.InputErrors = append(state.InputErrors, collectRequiredInputErrors(inputHandle, inputSchema, direct)...)
			continue
		}

		state.InputErrors = append(state.InputErrors, collectRequiredInputErrors(inputHandle, inputSchema, nil)...)
	}

	hasInputErr := len(state.InputErrors) > 0
	for _, outputHandle := range sortedMapKeys(state.Outputs) {
		outputCfg := asMap(state.Outputs[outputHandle])
		var outputValue any
		if !hasInputErr {
			outputValue = state.ResolvedInputs[outputHandle]
		}
		if !hasInputErr {
			if pattern, ok := outputCfg["pattern"].(string); ok && pattern != "" {
				if isAggregate {
					outputValue = strings.ReplaceAll(pattern, "{sample}", "merged")
				} else {
					outputValue = renderOutputPattern(pattern, ctx.Params, state.SampleLabel)
				}
			}
		}
		state.ResolvedOutput[outputHandle] = outputValue
		scope := ""
		if isAggregate {
			scope = "aggregate"
		}
		ctx.OutputCache[cacheKey{NodeID: state.NodeID, Handle: outputHandle, Scope: scope}] = outputValue
	}

	return nil
}

func sortedMapKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
