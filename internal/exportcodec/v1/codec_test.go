package v1

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/biox-dev/gobrave/internal/exportcodec"
	"github.com/biox-dev/gobrave/internal/types"
	"github.com/biox-dev/gobrave/internal/types/interfaces"
	"github.com/biox-dev/gobrave/internal/utils"
)

// testGitIdentity 是测试用的提交身份（NewCodec 需要它才能在 Write 后提交）。
var testGitIdentity = utils.GitIdentity{Name: "test", Email: "test@example.com"}

// fakeWorkflowService 只实现写侧用到的两个方法；其余方法由嵌入的（nil）接口提供，
// 测试不会调用它们，这样避免为一个窄用途去实现 30+ 个方法。
type fakeWorkflowService struct {
	interfaces.WorkflowService
	script   *types.ScriptJSONExportResponse
	workflow *types.WorkflowJSONExportResponse
	err      error
}

func (f *fakeWorkflowService) GenerateScriptJSONByScriptID(ctx context.Context, scriptID int64) (*types.ScriptJSONExportResponse, error) {
	if f.err != nil {
		return nil, f.err
	}
	return f.script, nil
}

func (f *fakeWorkflowService) GenerateWorkflowJSONByWorkflowID(ctx context.Context, workflowID int64, storageBaseDir string) (*types.WorkflowJSONExportResponse, error) {
	if f.err != nil {
		return nil, f.err
	}
	return f.workflow, nil
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

// TestWriteScriptFilesStampsVersion 保证写出的 script.json 顶层 version 等于 Codec.Version()，
// 否则安装侧从 Registry 取 Codec 时无法路由回同一个版本。
func TestWriteScriptFilesStampsVersion(t *testing.T) {
	codec := NewCodec(&fakeWorkflowService{
		script: &types.ScriptJSONExportResponse{
			ScriptID: "s-1",
			Script:   map[string]any{"name": "demo"},
		},
	}, nil, testGitIdentity)

	scriptDir := filepath.Join(t.TempDir(), "nested", "script")
	if _, err := codec.WriteCommitScriptFiles(context.Background(), exportcodec.ScriptWriteRequest{ScriptPK: 1, ScriptDir: scriptDir}); err != nil {
		t.Fatalf("WriteScriptFiles: %v", err)
	}

	raw, err := os.ReadFile(filepath.Join(scriptDir, exportcodec.ScriptJSONFileName))
	if err != nil {
		t.Fatalf("read %s: %v", exportcodec.ScriptJSONFileName, err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if decoded["version"] != exportcodec.VersionV1 {
		t.Fatalf("version = %#v, want %q", decoded["version"], exportcodec.VersionV1)
	}
	if decoded["script_id"] != "s-1" {
		t.Fatalf("script_id = %#v, want s-1", decoded["script_id"])
	}
}

// TestWriteWorkflowFilesSnapshotsScripts 覆盖 v1 的目录布局约定：
// workflow.json 只保留 workflow 自身（不再导出 scripts / 容器资产 / dag_definition），
// 引用的脚本快照到 <workflowDir>/script/<scriptID>，且每个快照目录内生成 script.json。
func TestWriteWorkflowFilesSnapshotsScripts(t *testing.T) {
	baseDir := t.TempDir()
	projectID := int64(1)
	scriptID := "s-1"

	scriptDir := utils.GetScriptFileDir(baseDir, projectID, scriptID)
	writeFile(t, filepath.Join(scriptDir, "main.R"), "print('hi')\n")
	writeFile(t, filepath.Join(scriptDir, ".git", "HEAD"), "ref: refs/heads/main\n")

	codec := NewCodec(&fakeWorkflowService{
		script: &types.ScriptJSONExportResponse{
			ScriptID: scriptID,
			Script:   map[string]any{"name": "demo"},
		},
		workflow: &types.WorkflowJSONExportResponse{
			WorkflowID: "wf-1",
			Workflow:   map[string]any{"name": "demo"},
			Scripts: []types.WorkflowScriptRef{
				{ID: 11, ScriptID: scriptID},
				{ID: 12, ScriptID: "s-2"},
			},
		},
	}, nil, testGitIdentity)

	workflowDir := filepath.Join(t.TempDir(), "workflow")
	payload, err := codec.WriteCommitWorkflowFiles(context.Background(), exportcodec.WorkflowWriteRequest{
		WorkflowPK:  1,
		ProjectID:   projectID,
		BaseDir:     baseDir,
		WorkflowDir: workflowDir,
	})
	if err != nil {
		t.Fatalf("WriteWorkflowFiles: %v", err)
	}
	if payload.Version != exportcodec.VersionV1 {
		t.Fatalf("payload.Version = %q, want %q", payload.Version, exportcodec.VersionV1)
	}

	raw, err := os.ReadFile(filepath.Join(workflowDir, exportcodec.WorkflowJSONFileName))
	if err != nil {
		t.Fatalf("read %s: %v", exportcodec.WorkflowJSONFileName, err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if decoded["version"] != exportcodec.VersionV1 {
		t.Fatalf("version = %#v, want %q", decoded["version"], exportcodec.VersionV1)
	}
	for _, omitted := range []string{"scripts", "container_template_specs", "container_template_definitions"} {
		if _, exists := decoded[omitted]; exists {
			t.Fatalf("workflow.json must not contain %q: %s", omitted, raw)
		}
	}
	workflowMap, _ := decoded["workflow"].(map[string]any)
	if _, exists := workflowMap["dag_definition"]; exists {
		t.Fatalf("workflow.json must not contain workflow.dag_definition: %s", raw)
	}

	// 快照命中：文件在约定位置，且 .git 未被带进 workflow 仓库。
	if _, err := os.Stat(filepath.Join(ScriptSnapshotDir(workflowDir, scriptID), "main.R")); err != nil {
		t.Fatalf("snapshot main.R missing: %v", err)
	}
	if _, err := os.Stat(filepath.Join(ScriptSnapshotDir(workflowDir, scriptID), ".git")); !os.IsNotExist(err) {
		t.Fatalf("script .git must not be snapshotted, stat err = %v", err)
	}
	// 每个脚本快照目录都必须生成 script.json（源脚本目录不存在时也生成元数据）。
	for _, id := range []string{scriptID, "s-2"} {
		snapshotScriptJSON := filepath.Join(ScriptSnapshotDir(workflowDir, id), exportcodec.ScriptJSONFileName)
		snapshotRaw, readErr := os.ReadFile(snapshotScriptJSON)
		if readErr != nil {
			t.Fatalf("read snapshot script.json for %s: %v", id, readErr)
		}
		var snapshotMap map[string]any
		if unmarshalErr := json.Unmarshal(snapshotRaw, &snapshotMap); unmarshalErr != nil {
			t.Fatalf("unmarshal snapshot script.json for %s: %v", id, unmarshalErr)
		}
		if snapshotMap["version"] != exportcodec.VersionV1 {
			t.Fatalf("snapshot %s script.json version = %#v, want %q", id, snapshotMap["version"], exportcodec.VersionV1)
		}
	}
}

// TestDecodeWorkflowRoundTrip 保证写出与读回是同一套格式（version 相同、字段可还原）。
func TestDecodeWorkflowRoundTrip(t *testing.T) {
	workflowDir := t.TempDir()
	codec := NewCodec(&fakeWorkflowService{
		workflow: &types.WorkflowJSONExportResponse{
			WorkflowID: "wf-1",
			Workflow:   map[string]any{"name": "demo"},
		},
	}, nil, testGitIdentity)
	written, err := codec.WriteCommitWorkflowFiles(context.Background(), exportcodec.WorkflowWriteRequest{
		WorkflowDir: workflowDir,
		BaseDir:     t.TempDir(),
	})
	if err != nil {
		t.Fatalf("WriteWorkflowFiles: %v", err)
	}

	raw, err := os.ReadFile(filepath.Join(workflowDir, exportcodec.WorkflowJSONFileName))
	if err != nil {
		t.Fatalf("read workflow.json: %v", err)
	}

	version, err := exportcodec.PeekVersion(raw)
	if err != nil {
		t.Fatalf("PeekVersion: %v", err)
	}
	if version != written.Version {
		t.Fatalf("peek version = %q, want %q", version, written.Version)
	}

	decoded, err := codec.DecodeWorkflow(raw)
	if err != nil {
		t.Fatalf("DecodeWorkflow: %v", err)
	}
	if decoded.WorkflowID != "wf-1" {
		t.Fatalf("workflow_id = %q, want wf-1", decoded.WorkflowID)
	}
	if decoded.Workflow["name"] != "demo" {
		t.Fatalf("workflow.name = %#v, want demo", decoded.Workflow["name"])
	}
}

// TestWriteFilesWithoutCommit 覆盖「保存只落盘、不提交 git」的约定（SaveScript / SaveWorkflow
// 分别调 WriteScriptFiles / WriteWorkflowFiles）：两个方法都应写出导出文件，但不初始化 git 仓库、
// 也不产生提交，目录保持 dirty 以驱动前端展示「生成并提交」按钮。
func TestWriteFilesWithoutCommit(t *testing.T) {
	codec := NewCodec(&fakeWorkflowService{
		script:   &types.ScriptJSONExportResponse{ScriptID: "s-1", Script: map[string]any{"name": "demo"}},
		workflow: &types.WorkflowJSONExportResponse{WorkflowID: "wf-1", Workflow: map[string]any{"name": "demo"}},
	}, nil, testGitIdentity)

	scriptDir := filepath.Join(t.TempDir(), "script")
	if _, err := codec.WriteScriptFiles(context.Background(), exportcodec.ScriptWriteRequest{ScriptPK: 1, ScriptDir: scriptDir}); err != nil {
		t.Fatalf("WriteScriptFiles: %v", err)
	}
	assertWrittenWithoutGit(t, scriptDir, exportcodec.ScriptJSONFileName)

	workflowDir := filepath.Join(t.TempDir(), "workflow")
	if _, err := codec.WriteWorkflowFiles(context.Background(), exportcodec.WorkflowWriteRequest{
		WorkflowPK:  1,
		BaseDir:     t.TempDir(),
		WorkflowDir: workflowDir,
	}); err != nil {
		t.Fatalf("WriteWorkflowFiles: %v", err)
	}
	assertWrittenWithoutGit(t, workflowDir, exportcodec.WorkflowJSONFileName)
}

// assertWrittenWithoutGit 断言 dir 下有 fileName，且没有 git 仓库（即未提交）。
func assertWrittenWithoutGit(t *testing.T, dir, fileName string) {
	t.Helper()
	if _, err := os.Stat(filepath.Join(dir, fileName)); err != nil {
		t.Fatalf("%s should be written into %s: %v", fileName, dir, err)
	}
	if _, err := os.Stat(filepath.Join(dir, ".git")); !os.IsNotExist(err) {
		t.Fatalf("write-only path must not commit, .git stat err = %v", err)
	}
}

// TestWriteRequiresWorkflowService 校验未注入 WorkflowService 时给出明确错误，
// 而不是在调用 service 时 nil panic。
func TestWriteRequiresWorkflowService(t *testing.T) {
	codec := NewCodec(nil, nil, testGitIdentity)
	if _, err := codec.WriteScriptFiles(context.Background(), exportcodec.ScriptWriteRequest{ScriptDir: t.TempDir()}); err == nil {
		t.Fatal("WriteScriptFiles without workflow service should fail")
	}
	if _, err := codec.WriteWorkflowFiles(context.Background(), exportcodec.WorkflowWriteRequest{WorkflowDir: t.TempDir(), BaseDir: t.TempDir()}); err == nil {
		t.Fatal("WriteWorkflowFiles without workflow service should fail")
	}
	if _, err := codec.WriteCommitScriptFiles(context.Background(), exportcodec.ScriptWriteRequest{ScriptDir: t.TempDir()}); err == nil {
		t.Fatal("WriteCommitScriptFiles without workflow service should fail")
	}
	if _, err := codec.WriteCommitWorkflowFiles(context.Background(), exportcodec.WorkflowWriteRequest{WorkflowDir: t.TempDir(), BaseDir: t.TempDir()}); err == nil {
		t.Fatal("WriteCommitWorkflowFiles without workflow service should fail")
	}
}
