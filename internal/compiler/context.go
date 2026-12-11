package compiler

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
)

type Stage interface {
	Name() string
	Run(ctx *CompileContext) error
}

type cacheKey struct {
	NodeID string
	Handle string
	Scope  string
}

type NodeRuntimeState struct {
	OriginalNodeID string
	Node           map[string]any
	Kind           string
	NodeIDBase     string
	NodeID         string
	NodeName       string
	ScriptID       string
	SampleLabel    string
	Sample         map[string]any
	Inputs         map[string]any
	Outputs        map[string]any
	ResolvedInputs map[string]any
	// RequestParam 汇总节点自身的原始请求值（按输入句柄 name 建键）。目前只由散列
	// (scatter each) 节点写入：item 里按句柄名命中的原始值放到这里，而不是直接写进
	// resolved_inputs，落库后由 nodebuild.Materialize 的解析器据此生成结构化
	// resolved_inputs（与 select-assay 输入同一口径）。
	RequestParam   map[string]any
	ResolvedOutput map[string]any
	InputErrors    []string
	MaxRetry       int
}

type CompileContext struct {
	AnalysisID int64
	Params     map[string]any
	// RequestParam 是本次分析的原始 request_param（已解析成 map）。它由调用方
	// 从 analysis.request_param 透传进来，用于为每个 runtime 节点生成
	// analysis_node.request_param，语义与 Params 派生 resolved_inputs 一致。
	RequestParam map[string]any
	Dag          map[string]any
	Abort        bool

	Nodes []map[string]any
	Edges []map[string]any

	NodeMap   map[string]map[string]any
	Incoming  map[string][]map[string]any
	Outgoing  map[string][]map[string]any
	Order     []string
	NodeKind  map[string]string
	NodeLabel map[string][]string

	NodeSamplesMap map[string]map[string]map[string]any
	OutputCache    map[cacheKey]any
	NodeStates     map[string][]*NodeRuntimeState
	StateOrder     []*NodeRuntimeState

	AnalysisNodes []map[string]any
	AnalysisEdges []map[string]any
}

func NewCompileContext(analysisID int64, params map[string]any, requestParam map[string]any, dagDefinition map[string]any) *CompileContext {
	if params == nil {
		params = map[string]any{}
	}
	if requestParam == nil {
		requestParam = map[string]any{}
	}
	if dagDefinition == nil {
		dagDefinition = map[string]any{}
	}
	return &CompileContext{
		AnalysisID:     analysisID,
		Params:         params,
		RequestParam:   requestParam,
		Dag:            dagDefinition,
		Abort:          false,
		Incoming:       map[string][]map[string]any{},
		Outgoing:       map[string][]map[string]any{},
		NodeMap:        map[string]map[string]any{},
		NodeKind:       map[string]string{},
		NodeLabel:      map[string][]string{},
		NodeSamplesMap: map[string]map[string]map[string]any{},
		OutputCache:    map[cacheKey]any{},
		NodeStates:     map[string][]*NodeRuntimeState{},
		AnalysisNodes:  make([]map[string]any, 0),
		AnalysisEdges:  make([]map[string]any, 0),
	}
}

func asMap(v any) map[string]any {
	m, ok := v.(map[string]any)
	if !ok || m == nil {
		return map[string]any{}
	}
	return m
}

func asMapSlice(v any) []map[string]any {
	raw, ok := v.([]any)
	if !ok {
		return nil
	}
	res := make([]map[string]any, 0, len(raw))
	for _, item := range raw {
		if m, ok := item.(map[string]any); ok {
			res = append(res, m)
		}
	}
	return res
}

func cloneMap(src map[string]any) map[string]any {
	if src == nil {
		return map[string]any{}
	}
	dst := make(map[string]any, len(src))
	for k, v := range src {
		dst[k] = v
	}
	return dst
}

// FilterRequestParamByHandles 从 analysis 的原始 request_param 中，只保留键与节点
// 输入句柄（inputs_patterns 的 name）相同的项。
//
// 这与 inputs_patterns 的填充口径一致：inputs_patterns 按脚本 form json（io_schema
// 的 inputs）里的 name 建键，节点的 request_param 也用同一组 name 过滤，所以节点
// 只携带脚本声明过的输入对应的请求值，而不是整份 analysis 请求。
//
// 导出版本供其他调度器（如 dataflow V3）复用，保证各调度器的节点 request_param
// 口径完全一致。
func FilterRequestParamByHandles(requestParam map[string]any, inputs map[string]any) map[string]any {
	if len(requestParam) == 0 || len(inputs) == 0 {
		return map[string]any{}
	}
	out := make(map[string]any, len(inputs))
	for handle := range inputs {
		if value, ok := requestParam[handle]; ok {
			out[handle] = value
		}
	}
	return out
}

func nodeKey(node map[string]any) string {
	// `node_id` is the workflow-instance identity and must be unique even when
	// the same script is reused multiple times in a DAG.
	return strings.TrimSpace(fmt.Sprintf("%v", firstNonNil(node["node_id"], node["id"], node["name"], "")))
}

func nodeName(node map[string]any) string {
	return fmt.Sprintf("%v", firstNonNil(node["name"], node["id"], "node"))
}

func nodeIDBase(node map[string]any) string {
	// Prefer node_id to avoid collisions when multiple nodes share the same name/script.
	raw := strings.TrimSpace(fmt.Sprintf("%v", firstNonNil(node["node_id"], node["id"], node["name"], "")))
	if raw == "" {
		raw = "node"
	}
	re := regexp.MustCompile(`\s+`)
	return re.ReplaceAllString(raw, "_")
}

func buildNodeID(nodeIDBase string, sampleLabel string) string {
	if strings.TrimSpace(sampleLabel) == "" {
		return nodeIDBase
	}
	re := regexp.MustCompile(`\s+`)
	normalized := re.ReplaceAllString(strings.TrimSpace(sampleLabel), "_")
	return nodeIDBase + "_" + normalized
}

func scriptID(node map[string]any) string {
	return fmt.Sprintf("%v", firstNonNil(node["script_id"], node["name"], node["id"], ""))
}

func sampleLabel(sample map[string]any, index int) string {
	nodeNameVal := sample["node_name"]
	fileNameVal := sample["file_name"]
	// 统一结构下 sample 是「端口键的 map」（如 {"genome": {...record...}}），
	// 元数据在端口值里；这里回退到内层 map 取 file_name / analysis_result_id。
	if nodeNameVal == nil || fileNameVal == nil || sample["analysis_result_id"] == nil {
		for _, value := range sample {
			record, ok := value.(map[string]any)
			if !ok {
				continue
			}
			if nodeNameVal == nil {
				nodeNameVal = record["node_name"]
			}
			if fileNameVal == nil {
				fileNameVal = record["file_name"]
			}
			if sample["analysis_result_id"] == nil {
				sample["analysis_result_id"] = record["analysis_result_id"]
			}
			if fileNameVal != nil {
				break
			}
		}
	}
	if nodeNameVal != nil && nodeNameVal != "" && fileNameVal != nil && fileNameVal != "" {
		return fmt.Sprintf("%s (%s) (%d)", nodeNameVal, fileNameVal, index+1)
	}
	if fileNameVal != "" && fileNameVal != nil {
		return fmt.Sprintf("%s (%d)", fileNameVal, index+1)
	}
	if nodeNameVal != "" && nodeNameVal != nil {
		return fmt.Sprintf("%s (%d)", nodeNameVal, index+1)
	}
	analysisResultID := fmt.Sprintf("%v", firstNonNil(sample["analysis_result_id"], ""))
	return strings.TrimSpace(fmt.Sprintf("%s (%d)", analysisResultID, index+1))
}

func sampleValue(sample map[string]any, handle string) any {
	if v, ok := sample[handle]; ok {
		return v
	}
	norm := normalizeKey
	mapped := make(map[string]any, len(sample))
	for k, v := range sample {
		mapped[norm(k)] = v
	}
	if v, ok := mapped[norm(handle)]; ok {
		return v
	}
	return nil
}

func sampleExtraMeta(sample map[string]any, inputHandles []string) map[string]any {
	norm := normalizeKey
	consumed := map[string]struct{}{}
	for _, h := range inputHandles {
		consumed[norm(h)] = struct{}{}
	}
	extra := map[string]any{}
	for k, v := range sample {
		if v == nil {
			continue
		}
		if _, ok := consumed[norm(k)]; ok {
			continue
		}
		extra[k] = v
	}
	return extra
}

func schemaType(schema map[string]any) string {
	return strings.ToLower(strings.TrimSpace(fmt.Sprintf("%v", firstNonNil(schema["type"], ""))))
}

func scatterField(node map[string]any) string {
	scatter := asMap(node["scatter"])
	if strings.ToLower(strings.TrimSpace(fmt.Sprintf("%v", firstNonNil(scatter["mode"], "")))) != "each" {
		return ""
	}
	return strings.TrimSpace(fmt.Sprintf("%v", firstNonNil(scatter["field"], "")))
}

func gatherField(node map[string]any) string {
	gather := asMap(node["gather"])
	if strings.ToLower(strings.TrimSpace(fmt.Sprintf("%v", firstNonNil(gather["mode"], "")))) != "list" {
		return ""
	}
	return strings.TrimSpace(fmt.Sprintf("%v", firstNonNil(gather["field"], "")))
}

// nodeTypeOf 返回 DAG 节点类型（"input" / "script"）。缺省按 script 处理。
func nodeTypeOf(node map[string]any) string {
	if t := strings.TrimSpace(fmt.Sprintf("%v", firstNonNil(node["node_type"], ""))); t != "" {
		return t
	}
	return "script"
}

// isInputNode 报告节点是否是工作流输入节点。
func isInputNode(node map[string]any) bool {
	return strings.EqualFold(nodeTypeOf(node), "input")
}

// isScatterEachNode 报告节点是否声明了 scatter(each)。
// 统一结构下 scatter 是字符串 "each"；同时识别旧的 {mode:"each"} 以兼容内部测试。
func isScatterEachNode(node map[string]any) bool {
	switch v := node["scatter"].(type) {
	case string:
		return strings.EqualFold(strings.TrimSpace(v), "each")
	case map[string]any:
		return strings.EqualFold(strings.TrimSpace(fmt.Sprintf("%v", firstNonNil(v["mode"], ""))), "each")
	}
	return false
}

// legacyScatterField 返回旧结构 scatter.field（仅用于内部测试回退）。
func legacyScatterField(node map[string]any) string {
	scatter, ok := node["scatter"].(map[string]any)
	if !ok {
		return ""
	}
	return strings.TrimSpace(fmt.Sprintf("%v", firstNonNil(scatter["field"], "")))
}

// inputNodeParamsKey 返回输入节点解析到 params 的键（input.name）。
func inputNodeParamsKey(node map[string]any) string {
	input := asMap(node["input"])
	return strings.TrimSpace(fmt.Sprintf("%v", firstNonNil(input["name"], "")))
}

// scatterInputNode 返回驱动该节点展开的输入节点 id 与 params 键。
// 只有入边 source 是输入节点时才参与；多个不同输入节点视为歧义。
func scatterInputNode(ctx *CompileContext, nodeID string) (string, string) {
	found := ""
	for _, edge := range ctx.Incoming[nodeID] {
		src := strings.TrimSpace(fmt.Sprintf("%v", firstNonNil(edge["source"], "")))
		if !isInputNode(ctx.NodeMap[src]) {
			continue
		}
		if found != "" && found != src {
			return "", ""
		}
		found = src
	}
	if found == "" {
		return "", ""
	}
	return found, inputNodeParamsKey(ctx.NodeMap[found])
}

// scatterParamsKey 返回散列节点对应的 params 键；非散列节点返回空串。
func scatterParamsKey(ctx *CompileContext, node map[string]any) string {
	if !isScatterEachNode(node) {
		return ""
	}
	if _, key := scatterInputNode(ctx, nodeKey(node)); key != "" {
		return key
	}
	return legacyScatterField(node)
}

// scatterRows 返回散列展开的样本行。统一结构下每行都是「端口键的 map」，
// 因此解析侧只做 row[sourceHandle]；nil 表示无法展开。
func scatterRows(ctx *CompileContext, node map[string]any) []map[string]any {
	nodeID := nodeKey(node)
	if _, key := scatterInputNode(ctx, nodeID); key != "" {
		return rowsFromParams(ctx.Params[key])
	}
	if field := legacyScatterField(node); field != "" {
		return rowsFromParams(ctx.Params[field])
	}
	return nil
}

// rowsFromParams 把 params 值归一成 []map：[]any 逐行取 map，map 视为单行。
func rowsFromParams(raw any) []map[string]any {
	switch v := raw.(type) {
	case []any:
		rows := make([]map[string]any, 0, len(v))
		for _, item := range v {
			if m, ok := item.(map[string]any); ok {
				rows = append(rows, cloneMap(m))
			}
		}
		return rows
	case map[string]any:
		return []map[string]any{cloneMap(v)}
	default:
		return nil
	}
}

// scatterBoundValue（旧）已废弃：统一结构下绑定由 edges 表达。

// resolveInputParamValue 从某个输入节点的 params 值里取出 sourceHandle 端口的值。
//   - map：map[port]
//   - []any：各行的 [port] 组成列表；只有一行时返回该值
func resolveInputParamValue(raw any, sourceHandle string) any {
	sourceHandle = strings.TrimSpace(sourceHandle)
	if sourceHandle == "" {
		return nil
	}
	switch v := raw.(type) {
	case map[string]any:
		return v[sourceHandle]
	case []any:
		values := make([]any, 0, len(v))
		for _, item := range v {
			m, ok := item.(map[string]any)
			if !ok {
				continue
			}
			if value, exists := m[sourceHandle]; exists {
				values = append(values, value)
			}
		}
		if len(values) == 1 {
			return values[0]
		}
		if len(values) > 1 {
			return values
		}
	}
	return nil
}

// legacyScatterBoundValue 旧结构回退：scatter.field 与句柄按复数/单数匹配时绑定整条 sample。
func legacyScatterBoundValue(node map[string]any, sample map[string]any, inputHandle string) (any, bool) {
	if !isScatterEachNode(node) || len(sample) == 0 {
		return nil, false
	}
	if scatterMatchesInputHandle(legacyScatterField(node), inputHandle) {
		return cloneMap(sample), true
	}
	return nil, false
}

// sampleConsumedHandles 返回从 sample 里应当排除的键：脚本输入句柄 + 输入边的
// sourceHandle（端口），避免端口值被当作 meta 重复写入 resolved_inputs。
func sampleConsumedHandles(ctx *CompileContext, state *NodeRuntimeState) []string {
	consumed := sortedMapKeys(state.Inputs)
	for _, edge := range ctx.Incoming[state.OriginalNodeID] {
		src := strings.TrimSpace(fmt.Sprintf("%v", firstNonNil(edge["source"], "")))
		if isInputNode(ctx.NodeMap[src]) {
			consumed = append(consumed, edgeValue(edge, "sourceHandle", "source_handle"))
		}
	}
	return consumed
}

func edgeValue(edge map[string]any, camel string, snake string) string {
	return strings.TrimSpace(fmt.Sprintf("%v", firstNonNil(edge[camel], edge[snake], "")))
}

func deriveUpstreamSampleLabels(ctx *CompileContext, nid string) []string {
	labelSets := make([][]string, 0)
	for _, inEdge := range ctx.Incoming[nid] {
		src := fmt.Sprintf("%v", firstNonNil(inEdge["source"], ""))
		if ctx.NodeKind[src] != "sample" {
			continue
		}
		srcLabels := append([]string(nil), ctx.NodeLabel[src]...)
		if len(srcLabels) > 0 {
			labelSets = append(labelSets, srcLabels)
		}
	}
	if len(labelSets) == 0 {
		return nil
	}
	orderedBase := append([]string(nil), labelSets[0]...)
	for _, labels := range labelSets[1:] {
		allow := map[string]struct{}{}
		for _, label := range labels {
			allow[label] = struct{}{}
		}
		filtered := make([]string, 0, len(orderedBase))
		for _, label := range orderedBase {
			if _, ok := allow[label]; ok {
				filtered = append(filtered, label)
			}
		}
		orderedBase = filtered
	}
	if len(orderedBase) > 0 {
		return orderedBase
	}
	merged := make([]string, 0)
	seen := map[string]struct{}{}
	for _, labels := range labelSets {
		for _, label := range labels {
			if _, ok := seen[label]; ok {
				continue
			}
			seen[label] = struct{}{}
			merged = append(merged, label)
		}
	}
	return merged
}

func requiredPropertyNames(schema map[string]any) []string {
	properties := asMap(schema["properties"])
	res := make([]string, 0)
	for name, cfg := range properties {
		if truthy(asMap(cfg)["required"]) {
			res = append(res, name)
		}
	}
	sort.Strings(res)
	return res
}

func collectRequiredInputErrors(inputHandle string, inputSchema map[string]any, value any) []string {
	errs := make([]string, 0)
	typeName := schemaType(inputSchema)
	if typeName == "object" {
		obj, ok := value.(map[string]any)
		if !ok {
			if truthy(inputSchema["required"]) {
				errs = append(errs, fmt.Sprintf("missing required input: %s", inputHandle))
			}
			return errs
		}
		for _, prop := range requiredPropertyNames(inputSchema) {
			if obj[prop] == nil {
				errs = append(errs, fmt.Sprintf("missing required input: %s.%s", inputHandle, prop))
			}
		}
		return errs
	}
	if typeName == "list" {
		itemSchema := asMap(inputSchema["items"])
		if schemaType(itemSchema) != "object" {
			if truthy(inputSchema["required"]) && value == nil {
				errs = append(errs, fmt.Sprintf("missing required input: %s", inputHandle))
			}
			return errs
		}
		obj, ok := value.(map[string]any)
		if !ok {
			if truthy(inputSchema["required"]) {
				errs = append(errs, fmt.Sprintf("missing required input: %s", inputHandle))
			}
			return errs
		}
		for _, prop := range requiredPropertyNames(itemSchema) {
			if obj[prop] == nil {
				errs = append(errs, fmt.Sprintf("missing required input: %s.%s", inputHandle, prop))
			}
		}
		return errs
	}
	if truthy(inputSchema["required"]) && value == nil {
		errs = append(errs, fmt.Sprintf("missing required input: %s", inputHandle))
	}
	return errs
}

func projectInputValueBySchema(value any, inputSchema map[string]any) any {
	typeName := schemaType(inputSchema)
	if typeName == "object" {
		properties := asMap(inputSchema["properties"])
		if obj, ok := value.(map[string]any); ok {
			res := map[string]any{}
			for key := range properties {
				if obj[key] != nil {
					res[key] = obj[key]
				}
			}
			return res
		}
		return value
	}
	if typeName == "list" {
		itemSchema := asMap(inputSchema["items"])
		if schemaType(itemSchema) != "object" {
			return value
		}
		properties := asMap(itemSchema["properties"])
		if obj, ok := value.(map[string]any); ok {
			res := map[string]any{}
			for key := range properties {
				if obj[key] != nil {
					res[key] = obj[key]
				}
			}
			return res
		}
	}
	return value
}

func renderOutputPattern(pattern string, sample map[string]any, sampleLabel string) string {
	sampleName := fmt.Sprintf("%v", firstNonNil(sample["file_name"], sample["sample_id"], sampleLabel))
	return strings.ReplaceAll(pattern, "{sample}", sampleName)
}

func buildNodeName(name string, sampleLabel string) string {
	label := sampleLabel
	if strings.TrimSpace(label) == "" {
		label = "merged"
	}
	return fmt.Sprintf("%s (%s)", label, name)
}

func truthy(v any) bool {
	switch t := v.(type) {
	case bool:
		return t
	case string:
		return strings.EqualFold(strings.TrimSpace(t), "true") || strings.TrimSpace(t) == "1"
	case int:
		return t != 0
	case int64:
		return t != 0
	case float64:
		return t != 0
	default:
		return false
	}
}

func intOrDefault(v any, fallback int) int {
	switch t := v.(type) {
	case int:
		return t
	case int64:
		return int(t)
	case float64:
		return int(t)
	default:
		return fallback
	}
}

func firstNonNil(values ...any) any {
	for _, v := range values {
		if v == nil {
			continue
		}
		s := fmt.Sprintf("%v", v)
		if strings.TrimSpace(s) == "<nil>" {
			continue
		}
		if str, ok := v.(string); ok && strings.TrimSpace(str) == "" {
			continue
		}
		return v
	}
	return nil
}

func normalizeKey(key string) string {
	re := regexp.MustCompile(`[^a-z0-9]`)
	return re.ReplaceAllString(strings.ToLower(key), "")
}

func scatterMatchesInputHandle(scatter string, inputHandle string) bool {
	scatterNorm := normalizeKey(scatter)
	handleNorm := normalizeKey(inputHandle)
	if scatterNorm == "" || handleNorm == "" {
		return false
	}
	if scatterNorm == handleNorm {
		return true
	}
	if strings.TrimSuffix(scatterNorm, "s") == strings.TrimSuffix(handleNorm, "s") {
		return true
	}
	return false
}
