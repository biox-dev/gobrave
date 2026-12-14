package nodebuild

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	dagruntime "github.com/biox-dev/gobrave/internal/dag"
	"github.com/biox-dev/gobrave/internal/types"
)

// fileSelectRecordParser 是 analysisform.BuildParseAnalysisResult 在 FileSelect 上的
// 最小等价实现：把 {"file": id} / {"files": [ids]} 解析成 go_file 记录（path /
// file_name / form_type），单条返回对象、多条返回数组，与真实解析器口径一致。
type fileSelectRecordParser struct {
	paths map[string]string
}

func (p fileSelectRecordParser) ParseRequestParam(_ context.Context, _ int64, requestParam map[string]any) (map[string]any, error) {
	out := map[string]any{}
	for handle, raw := range requestParam {
		value, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		ids := []string{}
		candidate, exists := value["files"]
		if !exists {
			candidate = value["file"]
		}
		switch v := candidate.(type) {
		case string:
			ids = append(ids, v)
		case []string:
			ids = append(ids, v...)
		case []any:
			for _, item := range v {
				if s, ok := item.(string); ok {
					ids = append(ids, s)
				}
			}
		}

		records := make([]any, 0, len(ids))
		for _, id := range ids {
			path, exists := p.paths[id]
			if !exists {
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

// TestMaterializeGatherMatchesStandaloneNodeInputs 用真实的物化链路验证：
// 3 个 scatter 实例经 gather 进入同一个 FileSelect 输入，最终 resolved_inputs 与
// 「同一个节点单独运行、在表单里选中同样 3 个文件」完全一致（连实例身份
// input_hash 都相同），因此脚本不需要兼容「路径字符串数组」这种额外形态。
func TestMaterializeGatherMatchesStandaloneNodeInputs(t *testing.T) {
	analysis := testAnalysis(t)
	parser := fileSelectRecordParser{paths: map[string]string{
		"101": "/data/prokka/g1/g1.fna",
		"102": "/data/prokka/g2/g2.fna",
		"103": "/data/prokka/g3/g3.fna",
	}}

	inputsPatterns := types.JSONMap{
		"genome_list": map[string]any{"type": "FileSelect", "multiple": true, "required": true},
	}

	// ---- gather 节点：编译产物 + 3 条入边 + 上游 output_file_ids ----
	edges := make([]*types.AnalysisEdge, 0, 3)
	upstream := map[string]*types.AnalysisNode{}
	for i, name := range []string{"g1", "g2", "g3"} {
		nodeID := "prokka_1_" + name
		fileID := []string{"101", "102", "103"}[i]
		upstream[nodeID] = &types.AnalysisNode{
			NodeID:          nodeID,
			Status:          dagruntime.StatusDone,
			ResolvedOutputs: types.JSONMap{"prokka_fna": "/data/prokka/" + name + "/" + name + ".fna"},
			OutputFileIDs:   types.JSONMap{"prokka_fna": fileID},
		}
		edges = append(edges, &types.AnalysisEdge{
			SourceNode:   nodeID,
			TargetNode:   "fastani_1",
			SourceHandle: "prokka_fna",
			TargetHandle: "genome_list",
		})
	}

	gathered, err := Materialize(MaterializeRequest{
		Analysis: analysis,
		Spec: &Spec{
			NodeID:         "fastani_1",
			ScriptID:       42,
			InputsPatterns: inputsPatterns,
			// 编译器对 gather 句柄写的是列表占位，运行期由上游产物填充。
			ResolvedInputs: types.JSONMap{"genome_list": []any{}},
		},
		Status:   dagruntime.StatusReady,
		Incoming: edges,
		Upstream: upstream,
		Ctx:      context.Background(),
		Parser:   parser,
	})
	if err != nil {
		t.Fatalf("materialize gather node failed: %v", err)
	}

	// ---- 独立节点：用户在同一脚本节点的表单里勾选这 3 个文件 ----
	standalone, err := Materialize(MaterializeRequest{
		Analysis: analysis,
		Spec: &Spec{
			NodeID:         "fastani_1",
			ScriptID:       42,
			InputsPatterns: inputsPatterns,
			RequestParam: types.JSONMap{
				"genome_list": map[string]any{"files": []any{"101", "102", "103"}},
			},
		},
		Status: dagruntime.StatusReady,
		Ctx:    context.Background(),
		Parser: parser,
	})
	if err != nil {
		t.Fatalf("materialize standalone node failed: %v", err)
	}

	gatheredJSON, err := json.Marshal(gathered.ResolvedInputs["genome_list"])
	if err != nil {
		t.Fatalf("marshal gathered inputs: %v", err)
	}
	standaloneJSON, err := json.Marshal(standalone.ResolvedInputs["genome_list"])
	if err != nil {
		t.Fatalf("marshal standalone inputs: %v", err)
	}
	if string(gatheredJSON) != string(standaloneJSON) {
		t.Fatalf("gather inputs differ from a standalone run\n gather: %s\nstandalone: %s", gatheredJSON, standaloneJSON)
	}

	// 记录形态必须是解析后的文件记录（脚本按 item["path"] 读取），而不是 gather
	// 合并进来的路径字符串。
	records, ok := gathered.ResolvedInputs["genome_list"].([]any)
	if !ok || len(records) != 3 {
		t.Fatalf("genome_list should be 3 file records, got %T %v", gathered.ResolvedInputs["genome_list"], gathered.ResolvedInputs["genome_list"])
	}
	first, _ := records[0].(map[string]any)
	if first["path"] != "/data/prokka/g1/g1.fna" {
		t.Fatalf("first record should be the parsed file record, got %v", first)
	}

	// 实例身份相同意味着缓存/复用口径也一致：同一批文件无论来自 gather 还是表单
	// 选择，都被识别为同一个节点实例。
	if gathered.InputHash != standalone.InputHash {
		t.Fatalf("instance hash differs: gather=%s standalone=%s", gathered.InputHash, standalone.InputHash)
	}
}
