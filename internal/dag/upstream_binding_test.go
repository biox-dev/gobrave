package dag

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/biox-dev/gobrave/internal/types"
)

// fakeFileSelectParser 是 analysisform.BuildParseAnalysisResult 在 FileSelect 上的
// 最小等价实现：把 request_param 的 {"file"|"files": id} 解析成 go_file 记录。
//
// 它同时记录每次收到的 request_param，测试据此断言「gather 喂给解析器的请求值」与
// 「单节点独立运行时表单提交的值」完全一致。
type fakeFileSelectParser struct {
	paths map[string]string
	calls []map[string]any
}

func (p *fakeFileSelectParser) ParseRequestParam(_ context.Context, _ int64, requestParam map[string]any) (map[string]any, error) {
	p.calls = append(p.calls, cloneAnyMapForTest(requestParam))

	out := map[string]any{}
	for handle, raw := range requestParam {
		ids := fileSelectIDsFromRequest(raw)
		records := make([]any, 0, len(ids))
		for _, id := range ids {
			path, ok := p.paths[id]
			if !ok {
				continue
			}
			records = append(records, map[string]any{
				"id":        id,
				"path":      path,
				"file_name": path[strings.LastIndex(path, "/")+1:],
				"form_type": "FileSelect",
			})
		}
		switch len(records) {
		case 0:
		case 1:
			out[handle] = records[0]
		default:
			out[handle] = records
		}
	}
	return out, nil
}

// fileSelectIDsFromRequest 对应 analysisform 的 fileSelectRequestRows：
// {"file": id} / {"files": [id]} / {"file": [id]}。
func fileSelectIDsFromRequest(raw any) []string {
	value, ok := raw.(map[string]any)
	if !ok {
		return nil
	}
	candidate, exists := value["files"]
	if !exists {
		candidate = value["file"]
	}
	switch v := candidate.(type) {
	case string:
		if strings.TrimSpace(v) == "" {
			return nil
		}
		return []string{v}
	case []string:
		return v
	case []any:
		ids := make([]string, 0, len(v))
		for _, item := range v {
			ids = append(ids, strings.TrimSpace(asString(item)))
		}
		return ids
	default:
		return nil
	}
}

func cloneAnyMapForTest(in map[string]any) map[string]any {
	out := make(map[string]any, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

// gatherFixture 构造「3 个 scatter 实例 → 1 个 gather 节点」的绑定输入：
// 每个上游节点都已把 prokka_fna 登记成 go_file（output_file_ids），
// resolved_outputs 里则是脚本 outputs.json 的原始路径字符串。
func gatherFixture() ([]*types.AnalysisEdge, map[string]*types.AnalysisNode, *fakeFileSelectParser) {
	parser := &fakeFileSelectParser{paths: map[string]string{}}
	edges := make([]*types.AnalysisEdge, 0, 3)
	upstream := map[string]*types.AnalysisNode{}

	for i, name := range []string{"g1", "g2", "g3"} {
		nodeID := "prokka_1_" + name
		fileID := []string{"101", "102", "103"}[i]
		path := "/data/prokka/" + name + "/" + name + ".fna"
		parser.paths[fileID] = path

		upstream[nodeID] = &types.AnalysisNode{
			NodeID:          nodeID,
			Status:          types.AnalysisNodeStatusDone,
			ResolvedOutputs: types.JSONMap{"prokka_fna": path},
			OutputFileIDs:   types.JSONMap{"prokka_fna": fileID},
		}
		edges = append(edges, &types.AnalysisEdge{
			SourceNode:   nodeID,
			TargetNode:   "fastani_1",
			SourceHandle: "prokka_fna",
			TargetHandle: "genome_list",
		})
	}
	return edges, upstream, parser
}

// TestApplySelectAssayBindingsGatherJoinsFileIDs 覆盖 gather（多条入边喂同一个
// FileSelect 句柄）：request_param 必须变成多选形态 {"files": [id1,id2,id3]}，
// 而不是后写覆盖先写只留下最后一个 id。
func TestApplySelectAssayBindingsGatherJoinsFileIDs(t *testing.T) {
	edges, upstream, parser := gatherFixture()

	target := &types.AnalysisNode{
		NodeID:   "fastani_1",
		ScriptID: 7,
		InputsPatterns: types.JSONMap{
			"genome_list": map[string]any{"type": "FileSelect", "multiple": true},
		},
		ResolvedInputs: types.JSONMap{"genome_list": []any{}},
	}

	modified := ApplySelectAssayBindings(context.Background(), parser, target, BuildUpstreamInputBindings(edges, upstream))
	if !modified {
		t.Fatal("expected the gather input to be rewritten from file ids")
	}

	// 1) 交给解析器的请求值与「单节点独立运行、用户在表单里勾选这 3 个文件」完全一致。
	var requestParam map[string]any
	if err := json.Unmarshal([]byte(target.RequestParam), &requestParam); err != nil {
		t.Fatalf("request_param is not valid json: %v", err)
	}
	gotValue, _ := requestParam["genome_list"].(map[string]any)
	// 多选请求值既可能是 {"files": [...]}，也可能是 {"file": [...]}（两者解析器都接受）。
	gotIDs, _ := gotValue["files"].([]any)
	if gotIDs == nil {
		gotIDs, _ = gotValue["file"].([]any)
	}
	if len(gotIDs) != 3 {
		t.Fatalf("expected 3 file ids in the gather request value, got %v", requestParam["genome_list"])
	}
	if gotIDs[0] != "101" || gotIDs[1] != "102" || gotIDs[2] != "103" {
		t.Fatalf("file ids must keep the upstream edge order, got %v", gotIDs)
	}
	if len(parser.calls) != 1 {
		t.Fatalf("expected a single parse call, got %d", len(parser.calls))
	}

	// 2) resolved_inputs 是解析后的文件记录数组（与独立节点同一口径），
	//    而不是 gather 合并进来的路径字符串。
	records, ok := target.ResolvedInputs["genome_list"].([]any)
	if !ok {
		t.Fatalf("genome_list should be a record list, got %T", target.ResolvedInputs["genome_list"])
	}
	if len(records) != 3 {
		t.Fatalf("expected 3 file records, got %d", len(records))
	}
	first, _ := records[0].(map[string]any)
	if first["path"] != "/data/prokka/g1/g1.fna" || first["form_type"] != "FileSelect" {
		t.Fatalf("records must be parser output, got %v", first)
	}
}

// TestSelectAssayBindingsMatchStandaloneNodeInputs 是用户要求的对拍：把 gather 绑定
// 出来的 resolved_inputs 与「同一个节点单独运行、在表单里选中同一批文件」解析出的
// resolved_inputs 做深比较，两者必须完全一致。
func TestSelectAssayBindingsMatchStandaloneNodeInputs(t *testing.T) {
	edges, upstream, parser := gatherFixture()

	gathered := &types.AnalysisNode{
		NodeID:   "fastani_1",
		ScriptID: 7,
		InputsPatterns: types.JSONMap{
			"genome_list": map[string]any{"type": "FileSelect", "multiple": true},
		},
		ResolvedInputs: types.JSONMap{"genome_list": []any{}},
	}
	if !ApplySelectAssayBindings(context.Background(), parser, gathered, BuildUpstreamInputBindings(edges, upstream)) {
		t.Fatal("gather binding did not run")
	}

	// 独立节点：请求参数就是用户勾选这 3 个文件时表单提交的值。
	standaloneParser := &fakeFileSelectParser{paths: parser.paths}
	standaloneParam := map[string]any{"genome_list": map[string]any{"files": []any{"101", "102", "103"}}}
	expected, err := standaloneParser.ParseRequestParam(context.Background(), 7, standaloneParam)
	if err != nil {
		t.Fatalf("standalone parse failed: %v", err)
	}

	if got, want := jsonOf(t, gathered.ResolvedInputs["genome_list"]), jsonOf(t, expected["genome_list"]); got != want {
		t.Fatalf("gather resolved_inputs != standalone resolved_inputs\n got: %s\nwant: %s", got, want)
	}
}

// TestApplySelectAssayBindingsSingleFileKeepsObjectForm 保证单条入边仍是 {"file": id}
// （与历史行为一致），避免把单文件输入意外改成列表请求。
func TestApplySelectAssayBindingsSingleFileKeepsObjectForm(t *testing.T) {
	parser := &fakeFileSelectParser{paths: map[string]string{"101": "/data/g1.fna"}}
	upstream := map[string]*types.AnalysisNode{
		"align_1": {
			NodeID:          "align_1",
			Status:          types.AnalysisNodeStatusDone,
			ResolvedOutputs: types.JSONMap{"bam": "/data/a.bam"},
			OutputFileIDs:   types.JSONMap{"bam": "101"},
		},
	}
	edges := []*types.AnalysisEdge{{
		SourceNode: "align_1", TargetNode: "call_1", SourceHandle: "bam", TargetHandle: "bam",
	}}
	target := &types.AnalysisNode{
		NodeID:         "call_1",
		InputsPatterns: types.JSONMap{"bam": map[string]any{"type": "FileSelect"}},
	}

	if !ApplySelectAssayBindings(context.Background(), parser, target, BuildUpstreamInputBindings(edges, upstream)) {
		t.Fatal("single file binding did not run")
	}
	var requestParam map[string]any
	if err := json.Unmarshal([]byte(target.RequestParam), &requestParam); err != nil {
		t.Fatalf("request_param is not valid json: %v", err)
	}
	value, _ := requestParam["bam"].(map[string]any)
	if value["file"] != "101" {
		t.Fatalf("single file should keep {\"file\": id}, got %v", requestParam["bam"])
	}
	if _, isObject := target.ResolvedInputs["bam"].(map[string]any); !isObject {
		t.Fatalf("single file record expected, got %T", target.ResolvedInputs["bam"])
	}
}

func jsonOf(t *testing.T, value any) string {
	t.Helper()
	buf, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return string(buf)
}

// TestApplySelectAssayBindingsKeepsOtherRequestValues 覆盖非 gather（单条入边）节点：
// 绑定只改写 FileSelect 句柄，节点自身的其它 request 值（coverage / cpus）必须原样保留。
func TestApplySelectAssayBindingsKeepsOtherRequestValues(t *testing.T) {
	parser := &fakeFileSelectParser{paths: map[string]string{"101": "/data/prokka/g1.fna"}}
	upstream := map[string]*types.AnalysisNode{
		"prokka_1": {
			NodeID:          "prokka_1",
			Status:          types.AnalysisNodeStatusDone,
			ResolvedOutputs: types.JSONMap{"prokka_fna": "/data/prokka/g1.fna"},
			OutputFileIDs:   types.JSONMap{"prokka_fna": "101"},
		},
	}
	edges := []*types.AnalysisEdge{{
		SourceNode: "prokka_1", TargetNode: "eggnog_1", SourceHandle: "prokka_fna", TargetHandle: "protein_file",
	}}
	target := &types.AnalysisNode{
		NodeID:   "eggnog_1",
		ScriptID: 7,
		InputsPatterns: types.JSONMap{
			"protein_file": map[string]any{"type": "FileSelect"},
			"cpus":         map[string]any{"type": "BaseInputNumber"},
		},
		RequestParam: `{"coverage":0,"cpus":8}`,
	}

	if !ApplySelectAssayBindings(context.Background(), parser, target, BuildUpstreamInputBindings(edges, upstream)) {
		t.Fatal("expected the bound FileSelect handle to be rewritten")
	}

	var requestParam map[string]any
	if err := json.Unmarshal([]byte(target.RequestParam), &requestParam); err != nil {
		t.Fatalf("request_param is not valid json: %v", err)
	}
	if requestParam["coverage"] != float64(0) || requestParam["cpus"] != float64(8) {
		t.Fatalf("existing request values must be preserved, got %v", requestParam)
	}
	fileCfg, _ := requestParam["protein_file"].(map[string]any)
	if fileCfg["file"] != "101" {
		t.Fatalf("bound file id missing, got %v", requestParam["protein_file"])
	}
}

// TestApplySelectAssayBindingsSkipsUnparseableRequestParam 覆盖已有 request_param 不是
// JSON 对象的情况：必须整体跳过，绝不能把节点参数整片覆盖成只剩绑定值。
func TestApplySelectAssayBindingsSkipsUnparseableRequestParam(t *testing.T) {
	parser := &fakeFileSelectParser{paths: map[string]string{"101": "/data/prokka/g1.fna"}}
	upstream := map[string]*types.AnalysisNode{
		"prokka_1": {
			NodeID:          "prokka_1",
			Status:          types.AnalysisNodeStatusDone,
			ResolvedOutputs: types.JSONMap{"prokka_fna": "/data/prokka/g1.fna"},
			OutputFileIDs:   types.JSONMap{"prokka_fna": "101"},
		},
	}
	edges := []*types.AnalysisEdge{{
		SourceNode: "prokka_1", TargetNode: "fastani_1", SourceHandle: "prokka_fna", TargetHandle: "genome_list",
	}}
	original := `["not","an","object"]`
	target := &types.AnalysisNode{
		NodeID:         "fastani_1",
		InputsPatterns: types.JSONMap{"genome_list": map[string]any{"type": "FileSelect", "multiple": true}},
		RequestParam:   original,
		ResolvedInputs: types.JSONMap{"genome_list": []any{}},
	}

	if ApplySelectAssayBindings(context.Background(), parser, target, BuildUpstreamInputBindings(edges, upstream)) {
		t.Fatal("must not rewrite when the existing request_param cannot be parsed")
	}
	if target.RequestParam != original {
		t.Fatalf("request_param must stay untouched, got %q", target.RequestParam)
	}
	if len(parser.calls) != 0 {
		t.Fatalf("parser should not be called, got %d calls", len(parser.calls))
	}
}

// TestApplySelectAssayBindingsNoBindingsLeavesNodeUntouched 覆盖没有 FileSelect 入边的
// 普通节点（例如只在 analysis 表单里填值的节点）：函数不改任何字段。
func TestApplySelectAssayBindingsNoBindingsLeavesNodeUntouched(t *testing.T) {
	original := `{"coverage":0,"cpus":8,"eggnog_db_dir":{"file":"2126126632597983232"}}`
	target := &types.AnalysisNode{
		NodeID:         "eggnog_1",
		InputsPatterns: types.JSONMap{"eggnog_db_dir": map[string]any{"type": "FileSelect"}},
		RequestParam:   original,
	}
	if ApplySelectAssayBindings(context.Background(), &fakeFileSelectParser{}, target, nil) {
		t.Fatal("no bindings should leave the node untouched")
	}
	if target.RequestParam != original {
		t.Fatalf("request_param must stay untouched, got %q", target.RequestParam)
	}
}

// runtimeNameClobberParser 模拟运行期解析器（analysisRequestParser）：它调用
// analysisform.BuildParseAnalysisResult(..., nodeName="")，因此解析结果里总带一个空的
// analysis_name。用来回归「下游节点 analysis_name 被置空」的问题。
type runtimeNameClobberParser struct {
	fakeFileSelectParser
}

func (p *runtimeNameClobberParser) ParseRequestParam(ctx context.Context, scriptID int64, requestParam map[string]any) (map[string]any, error) {
	parsed, err := p.fakeFileSelectParser.ParseRequestParam(ctx, scriptID, requestParam)
	if err != nil {
		return nil, err
	}
	parsed["analysis_name"] = ""
	return parsed, nil
}

// TestApplySelectAssayBindingsKeepsWorkflowAnalysisName 回归：当脚本把 analysis_name
// 声明成输入句柄时，上游绑定重解析合成的空 analysis_name 不得覆盖编译器已算好的
// 工作流级 analysis_name（否则下游节点 params.json 被置空，产物名前缀丢失）。
func TestApplySelectAssayBindingsKeepsWorkflowAnalysisName(t *testing.T) {
	parser := &runtimeNameClobberParser{fakeFileSelectParser{paths: map[string]string{"101": "/data/prokka/g1.fna"}}}
	upstream := map[string]*types.AnalysisNode{
		"prokka_1": {
			NodeID:          "prokka_1",
			Status:          types.AnalysisNodeStatusDone,
			ResolvedOutputs: types.JSONMap{"prokka_fna": "/data/prokka/g1.fna"},
			OutputFileIDs:   types.JSONMap{"prokka_fna": "101"},
		},
	}
	edges := []*types.AnalysisEdge{{
		SourceNode: "prokka_1", TargetNode: "eggnog_1", SourceHandle: "prokka_fna", TargetHandle: "protein_file",
	}}
	target := &types.AnalysisNode{
		NodeID:   "eggnog_1",
		ScriptID: 7,
		InputsPatterns: types.JSONMap{
			"protein_file":  map[string]any{"type": "FileSelect"},
			"analysis_name": map[string]any{"type": "BaseInput", "required": true},
		},
		RequestParam:   `{"analysis_name":"node_scoped_name"}`,
		ResolvedInputs: types.JSONMap{"analysis_name": "workflow_analysis_name", "protein_file": "/data/prokka/g1.fna"},
	}

	if !ApplySelectAssayBindings(context.Background(), parser, target, BuildUpstreamInputBindings(edges, upstream)) {
		t.Fatal("expected the bound FileSelect handle to be rewritten")
	}

	if got, _ := target.ResolvedInputs["analysis_name"].(string); got != "workflow_analysis_name" {
		t.Fatalf("workflow analysis_name must be preserved, got %q", got)
	}
	if _, isObject := target.ResolvedInputs["protein_file"].(map[string]any); !isObject {
		t.Fatalf("bound file record expected, got %T", target.ResolvedInputs["protein_file"])
	}
}
