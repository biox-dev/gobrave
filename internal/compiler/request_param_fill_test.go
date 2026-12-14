package compiler

import "testing"

// fileRecordRows 构造 FileSelect multiple 的输入行（端口键包装），记录形态与
// analysisform 解析出来的 go_file 记录一致（含 id / file）。
func fileRecordRows(port string, ids []string) []any {
	rows := make([]any, 0, len(ids))
	for _, id := range ids {
		rows = append(rows, map[string]any{
			port: map[string]any{
				"id":        id,
				"file":      id,
				"file_name": id + ".fna",
				"path":      "/data/" + id + ".fna",
			},
		})
	}
	return rows
}

// TestRequestParamBackfillsFileSelectForScatterInstances 覆盖非 gather（散列）节点：
// 每个实例实际使用的文件来自样本行，request_param 必须带上 {"genome_file": {"file": id}}，
// 与「单独运行该节点」时的 request_param 形态一致；同时 analysis 表单值（cpus/gcode）
// 不能被丢。
func TestRequestParamBackfillsFileSelectForScatterInstances(t *testing.T) {
	dag := map[string]any{
		"nodes": []any{
			inputNode("input-genome_list", "genome_list", "FileSelect",
				map[string]any{"multiple": true, "port_name": "genome"}, "genome"),
			scriptNode("prokka_1", "s-prokka", map[string]any{
				"genome_file": map[string]any{"type": "FileSelect", "required": true},
				"cpus":        map[string]any{"type": "BaseInputNumber", "required": true},
				"gcode":       map[string]any{"type": "BaseInputNumber", "required": true},
			}, true),
		},
		"edges": []any{
			dagEdge("input-genome_list", "genome", "prokka_1", "genome_file"),
		},
	}

	params := map[string]any{
		"genome_list":   fileRecordRows("genome", []string{"f1", "f2"}),
		"analysis_name": "ani_test",
	}
	requestParam := map[string]any{"cpus": 8, "gcode": 11, "genome_list": map[string]any{"file": []any{"orig1", "orig2"}}}

	runtimeDAG, err := BuildRuntimeTasks(1, params, requestParam, dag)
	if err != nil {
		t.Fatalf("BuildRuntimeTasks failed: %v", err)
	}
	nodes := nodesByScript(runtimeDAG)["s-prokka"]
	if len(nodes) != 2 {
		t.Fatalf("expected 2 scattered nodes, got %d", len(nodes))
	}

	wantFiles := map[string]string{}
	for _, node := range nodes {
		rp, _ := node["request_param"].(map[string]any)
		fileCfg, ok := rp["genome_file"].(map[string]any)
		if !ok {
			t.Fatalf("request_param.genome_file missing, got %v", rp)
		}
		fileID, _ := fileCfg["file"].(string)
		if fileID == "" {
			t.Fatalf("request_param.genome_file.file should carry the go_file id, got %v", rp["genome_file"])
		}
		if rp["cpus"] != 8 || rp["gcode"] != 11 {
			t.Fatalf("analysis form values must be preserved, got %v", rp)
		}
		wantFiles[fileID] = node["sample_id"].(string)
	}
	if len(wantFiles) != 2 {
		t.Fatalf("each instance should carry its own file id, got %v", wantFiles)
	}
}

// TestRequestParamKeepsExistingFileSelectValue 覆盖 FileSelect 值已在 analysis 请求里
// 的句柄（例如表单选择的 checkm2_db）：不能被样本行的值覆盖。
func TestRequestParamKeepsExistingFileSelectValue(t *testing.T) {
	dag := map[string]any{
		"nodes": []any{
			inputNode("input-genome_list", "genome_list", "FileSelect",
				map[string]any{"multiple": true, "port_name": "genome"}, "genome"),
			scriptNode("checkm2_1", "s-checkm2", map[string]any{
				"genome":     map[string]any{"type": "FileSelect", "required": true},
				"checkm2_db": map[string]any{"type": "FileSelect", "required": true},
			}, true),
		},
		"edges": []any{
			dagEdge("input-genome_list", "genome", "checkm2_1", "genome"),
		},
	}
	params := map[string]any{"genome_list": fileRecordRows("genome", []string{"f1"})}
	requestParam := map[string]any{"checkm2_db": map[string]any{"file": "db-1"}}

	runtimeDAG, err := BuildRuntimeTasks(1, params, requestParam, dag)
	if err != nil {
		t.Fatalf("BuildRuntimeTasks failed: %v", err)
	}
	node := nodesByScript(runtimeDAG)["s-checkm2"][0]
	rp, _ := node["request_param"].(map[string]any)
	dbCfg, _ := rp["checkm2_db"].(map[string]any)
	if dbCfg["file"] != "db-1" {
		t.Fatalf("existing form value must win, got %v", rp)
	}
	fileCfg, _ := rp["genome"].(map[string]any)
	if fileCfg["file"] != "f1" {
		t.Fatalf("scatter file should be backfilled, got %v", rp)
	}
}

// TestRequestParamGatherPlaceholderNotBackfilled 覆盖 gather 句柄：编译期 resolved
// 输入是空列表占位，没有 id 可回填，request_param 保持 analysis 请求里的原值，真实
// 文件列表由运行期按上游 output_file_ids 绑定写入。
func TestRequestParamGatherPlaceholderNotBackfilled(t *testing.T) {
	dag := gatherDAG("list", false)
	params := map[string]any{
		"genome_list":   fileRecordRows("genome", []string{"f1", "f2"}),
		"analysis_name": "ani_test",
	}
	requestParam := map[string]any{"genome_list": map[string]any{"file": []any{"orig1", "orig2"}}}

	runtimeDAG, err := BuildRuntimeTasks(1, params, requestParam, dag)
	if err != nil {
		t.Fatalf("BuildRuntimeTasks failed: %v", err)
	}
	node := nodesByScript(runtimeDAG)["s-fastani"][0]
	rp, _ := node["request_param"].(map[string]any)
	value, _ := rp["genome_list"].(map[string]any)
	ids, _ := value["file"].([]any)
	if len(ids) != 2 || ids[0] != "orig1" {
		t.Fatalf("gather placeholder must not be backfilled at compile time, got %v", rp["genome_list"])
	}
}
