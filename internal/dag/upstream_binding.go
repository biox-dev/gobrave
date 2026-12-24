package dag

import (
	"context"
	"encoding/json"
	"sort"
	"strings"

	"github.com/biox-dev/gobrave/internal/analysisform"
	"github.com/biox-dev/gobrave/internal/logger"
	"github.com/biox-dev/gobrave/internal/types"
)

// This file holds the pull-side counterpart of the removed push propagation.
//
// The dynamic / dataflow schedulers materialize a node only after its upstream is
// already satisfied, so an upstream-completion callback can never reach the node:
// it did not exist yet. Inputs are therefore bound when the node is materialized
// (or, for nodes persisted ahead of time by the static scheduler, right before
// they are prepared for execution).
//
// Binding has two halves:
//   - params / resolved_inputs receive the upstream's resolved output value (done
//     by nodebuild.MergeUpstreamInputs when a graph snapshot is available);
//   - inputs whose declared type needs the *original* request form (currently only
//     SelectAssay, which expects {"files": "<go_file id>"}) additionally get a
//     request_param rewrite and a structured resolved_inputs produced by the
//     script form parser. That rewrite is what this file provides.
//
// Scope note - which writer owns request_param:
//   - a node's OWN input values (analysis form values, and the per-sample row of a
//     scatter(each) instance) are written by the compiler
//     (compiler.RuntimeNodeBuilder.Build + backfillFileSelectRequestParams). The
//     compiler is the only component that materializes those values, and it must
//     do so for every scheduler - including the static one, whose rows are
//     compiled at save time and never pass through this file;
//   - this file only OVERRIDES the handles fed by an upstream *analysis node*,
//     because only the upstream's runtime output_file_ids can say which file the
//     edge actually carried. A scatter node fed by a workflow input node has no
//     runtime edge at all (input nodes produce no analysis_edges, see
//     compiler.EdgeStage), so it cannot be handled here - which is exactly why
//     that half lives in the compiler.

// UpstreamInputBinding is one resolved incoming edge feeding a downstream input.
type UpstreamInputBinding struct {
	// TargetHandle is the downstream input handle (the edge target_handle).
	TargetHandle string
	// SourceHandle is the upstream output handle (the edge source_handle).
	SourceHandle string
	// FileID is the go_file primary key recorded for the upstream output handle,
	// empty when the upstream output is not a mirrorable file.
	FileID string
}

// BuildUpstreamInputBindings turns the incoming edges of one node into handle
// bindings, reading each source node's recorded output file id. Edges without a
// resolvable source node are skipped; edges whose source produced no file id are
// kept but carry an empty FileID so callers can decide how to treat them.
func BuildUpstreamInputBindings(incoming []*types.AnalysisEdge, upstream map[string]*types.AnalysisNode) []UpstreamInputBinding {
	if len(incoming) == 0 {
		return nil
	}
	bindings := make([]UpstreamInputBinding, 0, len(incoming))
	for _, edge := range incoming {
		if edge == nil {
			continue
		}
		targetHandle := strings.TrimSpace(edge.TargetHandle)
		sourceHandle := strings.TrimSpace(edge.SourceHandle)
		if targetHandle == "" || sourceHandle == "" {
			continue
		}
		source := upstream[strings.TrimSpace(edge.SourceNode)]
		if source == nil {
			continue
		}
		bindings = append(bindings, UpstreamInputBinding{
			TargetHandle: targetHandle,
			SourceHandle: sourceHandle,
			FileID:       OutputFileIDFor(source, sourceHandle),
		})
	}
	return bindings
}

// OutputFileIDFor returns the recorded go_file id of one output handle of a node,
// or an empty string when none was recorded.
func OutputFileIDFor(node *types.AnalysisNode, handle string) string {
	if node == nil || len(node.OutputFileIDs) == 0 {
		return ""
	}
	value, ok := node.OutputFileIDs[strings.TrimSpace(handle)]
	if !ok || value == nil {
		return ""
	}
	s, _ := value.(string)
	return strings.TrimSpace(s)
}

// ApplySelectAssayBindings rewrites target.request_param into the original input
// form for every FileSelect input that has recorded upstream file ids, then
// replaces the matching resolved_inputs with the structured recipe produced by the
// parser. It returns true when the target was modified.
//
// Multiple incoming edges can feed the same target handle - a scatter(each)
// producer feeding a gather(list) consumer, or any other fan-in. Those edges are
// folded into ONE FileSelect request value (`{"files": ["<id1>", "<id2>", ...]}`),
// which is exactly the value the form submits when the user selects those same
// files by hand. The parser therefore produces the same structured resolved_inputs
// a standalone node run would get (file records with path/file_name/...), so a
// gather consumer script needs no special-casing for "a list of paths".
//
// target is mutated in place (RequestParam and ResolvedInputs). parser may be nil,
// in which case only request_param is rewritten and resolved_inputs keeps the
// merged raw value.
func ApplySelectAssayBindings(ctx context.Context, parser NodeRequestParser, target *types.AnalysisNode, bindings []UpstreamInputBinding) bool {
	if target == nil || len(bindings) == 0 {
		return false
	}
	patterns := map[string]any(target.InputsPatterns)

	requestParams := map[string]any{}
	if raw := strings.TrimSpace(target.RequestParam); raw != "" {
		if err := json.Unmarshal([]byte(raw), &requestParams); err != nil {
			// 已有 request_param 不是 JSON 对象时绝不能当成空请求值继续写回，
			// 否则节点的其它参数会被这次绑定整片覆盖掉。
			logger.Warnf(ctx, "[upstream_binding] skip rewriting request_param: existing value is not a json object, analysis_id=%d node_id=%s err=%v",
				target.AnalysisID, target.NodeID, err)
			return false
		}
		if requestParams == nil {
			// JSON null 反序列化成 nil map，直接赋值会 panic。
			requestParams = map[string]any{}
		}
	}

	// 先按 targetHandle 归并入边的 file id：逐条写 request_param 只会保留最后一条，
	// gather 出来的多文件列表就会退化成单个文件。
	fileIDsByHandle := map[string][]string{}
	missingByHandle := map[string]int{}
	handleOrder := make([]string, 0, len(bindings))
	for _, binding := range bindings {
		inputCfg := asMap(patterns[binding.TargetHandle])
		if strings.TrimSpace(asString(inputCfg["type"])) != analysisform.FileSelect {
			continue
		}
		if _, exists := fileIDsByHandle[binding.TargetHandle]; !exists {
			handleOrder = append(handleOrder, binding.TargetHandle)
		}
		if binding.FileID == "" {
			// 上游产物没有登记成 go_file（例如产物不存在/不是普通文件），无法还原成
			// 文件记录；保留已合并的原始值，但要留下可排查的日志。
			missingByHandle[binding.TargetHandle]++
			continue
		}
		fileIDsByHandle[binding.TargetHandle] = appendUniqueString(fileIDsByHandle[binding.TargetHandle], binding.FileID)
	}

	changed := false
	for _, handle := range handleOrder {
		ids := fileIDsByHandle[handle]
		if len(ids) == 0 {
			continue
		}
		if len(ids) > 1 || isTruthyFlag(asMap(patterns[handle])["multiple"]) {
			// 多选形态：与前端 FileSelect multiple 提交的值一致，解析后是「每个文件
			// 一条」的记录数组，并且单文件时仍退化为对象（解析器口径）。
			requestParams[handle] = map[string]any{"file": ids}
		} else {
			requestParams[handle] = map[string]any{"file": ids[0]}
		}
		changed = true
	}
	if missing := sumInts(missingByHandle); missing > 0 {
		logger.Warnf(ctx, "[upstream_binding] %d upstream file output(s) carry no go_file id and were left as raw values, analysis_id=%d node_id=%s handles=%s",
			missing, target.AnalysisID, target.NodeID, strings.Join(sortedKeys(missingByHandle), ","))
	}
	if !changed {
		return false
	}

	encoded, err := json.Marshal(requestParams)
	if err != nil {
		return false
	}
	target.RequestParam = string(encoded)

	resolvedInputs := map[string]any(target.ResolvedInputs)
	if resolvedInputs == nil {
		resolvedInputs = map[string]any{}
	}
	overwriteResolvedInputs(resolvedInputs, target, parseNodeRequestParam(ctx, parser, target, requestParams))
	target.ResolvedInputs = types.JSONMap(resolvedInputs)
	return true
}

// appendUniqueString appends value to values unless it is already present.
func appendUniqueString(values []string, value string) []string {
	value = strings.TrimSpace(value)
	if value == "" {
		return values
	}
	for _, existing := range values {
		if existing == value {
			return values
		}
	}
	return append(values, value)
}

// sumInts returns the total of a counting map (used for log line counts).
func sumInts(values map[string]int) int {
	total := 0
	for _, value := range values {
		total += value
	}
	return total
}

// sortedKeys returns the keys of a counting map in a stable order, for logs.
func sortedKeys(values map[string]int) []string {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

// isTruthyFlag reports whether a JSON-ish input pattern flag is set. Booleans are
// the normal shape; strings/numbers appear in hand-written or legacy DAGs.
func isTruthyFlag(value any) bool {
	switch v := value.(type) {
	case bool:
		return v
	case string:
		v = strings.TrimSpace(strings.ToLower(v))
		return v == "true" || v == "1"
	case int:
		return v != 0
	case int64:
		return v != 0
	case float64:
		return v != 0
	default:
		return false
	}
}

// ApplyRequestParamParse parses target.request_param through the injected parser and
// overwrites the matching declared resolved_inputs. It returns true when the target was
// modified.
//
// It is the request_param-source counterpart of ApplySelectAssayBindings: where that one
// needs a resolved upstream edge (and its recorded file id) to know what to rewrite, this
// one derives resolved_inputs straight from request_param. It exists so a node whose
// inputs were written as raw request values - for example a scatter(each) item's
// per-handle value, keyed by the input name - can be turned into the structured recipe
// the script form expects, without requiring any upstream graph snapshot. parser may be
// nil, in which case nothing changes.
func ApplyRequestParamParse(ctx context.Context, parser NodeRequestParser, target *types.AnalysisNode) bool {
	if target == nil || parser == nil {
		return false
	}
	requestParams := map[string]any{}
	if raw := strings.TrimSpace(target.RequestParam); raw != "" {
		if err := json.Unmarshal([]byte(raw), &requestParams); err != nil {
			return false
		}
	}
	if len(requestParams) == 0 {
		return false
	}

	parsed := parseNodeRequestParam(ctx, parser, target, requestParams)
	if len(parsed) == 0 {
		return false
	}

	// Only overwrite the resolved_inputs of handles this node actually declares; a parsed
	// payload also carries non-input fields (analysis_name / colors / groups) that must not
	// leak into the node's inputs.
	declared := map[string]any(target.InputsPatterns)
	changed := false
	for key := range parsed {
		if _, ok := declared[key]; ok {
			changed = true
			break
		}
	}
	if !changed {
		return false
	}

	resolvedInputs := map[string]any(target.ResolvedInputs)
	if resolvedInputs == nil {
		resolvedInputs = map[string]any{}
	}
	overwriteResolvedInputs(resolvedInputs, target, parsed)
	target.ResolvedInputs = types.JSONMap(resolvedInputs)
	return true
}

// parseNodeRequestParam 调用注入的解析器把 request_param 还原成结构化配方。解析器未
// 注入或解析失败时返回 nil，调用方保留原始 resolved_inputs。
func parseNodeRequestParam(ctx context.Context, parser NodeRequestParser, target *types.AnalysisNode, requestParam map[string]any) map[string]any {
	if parser == nil || target == nil {
		return nil
	}
	parsed, err := parser.ParseRequestParam(ctx, target.ScriptID, requestParam)
	if err != nil {
		logger.Warnf(ctx, "[upstream_binding] parse target node request_param failed, analysis_id=%d node_id=%s script_id=%d err=%v",
			target.AnalysisID, target.NodeID, target.ScriptID, err)
		return nil
	}
	return parsed
}

// overwriteResolvedInputs 用解析结果按 key 覆盖 resolved_inputs。只覆盖目标节点声明的
// 输入句柄，避免 analysisform.BuildParseAnalysisResult 顺带产生的 analysis_name / colors / groups 等
// 非输入字段污染节点输入。
//
// analysis_name 额外保护：运行期重解析没有节点名（BuildParseAnalysisResult 传入
// nodeName=""），会合成一个空的 "analysis_name"。当脚本恰好把 analysis_name 声明成
// 输入句柄时，这个空值会覆盖编译器已算好的工作流级 analysis_name，导致下游节点产物
// 前缀被置空（例如 _muscat_ds_all.tsv）。因此空串不覆盖已有值，保留编译期结果。
func overwriteResolvedInputs(resolvedInputs map[string]any, target *types.AnalysisNode, parsed map[string]any) {
	if len(parsed) == 0 || target == nil {
		return
	}
	declared := map[string]any(target.InputsPatterns)
	for key, value := range parsed {
		if _, ok := declared[key]; !ok {
			continue
		}
		if key == "analysis_name" {
			if s, ok := value.(string); ok && strings.TrimSpace(s) == "" {
				continue
			}
		}
		resolvedInputs[key] = value
	}
}
