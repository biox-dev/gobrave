package analysisform

import (
	"reflect"
	"testing"
)

// FileSelect 支持单个对象 / 多选 id 列表 / 对象数组三种值形态，这里只覆盖把它们
// 归一化成「每个文件一行」的纯函数（其余解析步骤依赖 dataService）。
func TestFileSelectRequestRows(t *testing.T) {
	tests := []struct {
		name  string
		input interface{}
		want  []map[string]interface{}
	}{
		{
			name:  "single object",
			input: map[string]interface{}{"file": "1", "gene": "sym"},
			want:  []map[string]interface{}{{"file": "1", "gene": "sym"}},
		},
		{
			name:  "file id list shares other keys",
			input: map[string]interface{}{"file": []interface{}{"1", "2"}, "sheet": "S1"},
			want: []map[string]interface{}{
				{"file": "1", "sheet": "S1"},
				{"file": "2", "sheet": "S1"},
			},
		},
		{
			name:  "files key is expanded and dropped",
			input: map[string]interface{}{"files": []string{"1", "2"}, "node_name": "n"},
			want: []map[string]interface{}{
				{"file": "1", "node_name": "n"},
				{"file": "2", "node_name": "n"},
			},
		},
		{
			name: "object array is kept as is",
			input: []interface{}{
				map[string]interface{}{"file": "1", "a": "x"},
				map[string]interface{}{"file": "2", "a": "y"},
			},
			want: []map[string]interface{}{
				{"file": "1", "a": "x"},
				{"file": "2", "a": "y"},
			},
		},
		{
			name:  "plain id array",
			input: []interface{}{"1", "2"},
			want: []map[string]interface{}{
				{"file": "1"},
				{"file": "2"},
			},
		},
		{
			name:  "scalar id",
			input: "5",
			want:  []map[string]interface{}{{"file": "5"}},
		},
		{
			name:  "empty string has no rows",
			input: "",
			want:  nil,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := fileSelectRequestRows(tt.input)
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("fileSelectRequestRows(%#v) = %#v, want %#v", tt.input, got, tt.want)
			}
		})
	}
}

func TestExpandFileSelectRows(t *testing.T) {
	base := map[string]interface{}{"files": []string{"1"}, "sheet": "S1"}

	got := expandFileSelectRows(base, []string{"1", "2"})
	want := []map[string]interface{}{
		{"file": "1", "sheet": "S1"},
		{"file": "2", "sheet": "S1"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("expandFileSelectRows = %#v, want %#v", got, want)
	}

	// 原始 map 不能被修改。
	if _, ok := base["files"]; !ok {
		t.Fatalf("expandFileSelectRows mutated its input: %#v", base)
	}
}

func TestExtractIDsFileList(t *testing.T) {
	ids, single := extractIDs(map[string]interface{}{"file": []interface{}{"1", "2"}})
	if single {
		t.Fatalf("extractIDs(file list) single = true, want false")
	}
	if !reflect.DeepEqual(ids, []string{"1", "2"}) {
		t.Fatalf("extractIDs(file list) = %#v", ids)
	}

	ids, single = extractIDs([]interface{}{"1", "2"})
	if single || !reflect.DeepEqual(ids, []string{"1", "2"}) {
		t.Fatalf("extractIDs(id array) = %#v, single=%v", ids, single)
	}
}
