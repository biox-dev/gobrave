package v1

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/biox-dev/gobrave/internal/exportcodec"
	"github.com/biox-dev/gobrave/internal/types"
	"github.com/biox-dev/gobrave/internal/types/interfaces"
	"github.com/biox-dev/gobrave/internal/utils"
)

// installStubWorkflowService 记录 InstallWorkflow 落库的 workflow / script 行，
// 其余方法由嵌入的（nil）接口提供。
type installStubWorkflowService struct {
	interfaces.WorkflowService
	workflows    map[string]*types.Workflow
	scripts      map[string]*types.Script
	createdOrder []string
}

func newInstallStubWorkflowService() *installStubWorkflowService {
	return &installStubWorkflowService{
		workflows: make(map[string]*types.Workflow),
		scripts:   make(map[string]*types.Script),
	}
}

func installStubWorkflowKey(projectID int64, id string) string {
	return fmt.Sprintf("%d/%s", projectID, id)
}

func (s *installStubWorkflowService) ExistsWorkflowInProjectByWorkflowID(_ context.Context, projectID int64, workflowID string) (*types.Workflow, error) {
	return s.workflows[installStubWorkflowKey(projectID, workflowID)], nil
}

func (s *installStubWorkflowService) CreateWorkflow(_ context.Context, workflow *types.Workflow) error {
	workflow.ID = int64(len(s.workflows) + 100)
	s.workflows[installStubWorkflowKey(workflow.ProjectID, workflow.WorkflowID)] = workflow
	s.createdOrder = append(s.createdOrder, "workflow:"+workflow.WorkflowID)
	return nil
}

func (s *installStubWorkflowService) UpdateWorkflow(_ context.Context, workflow *types.Workflow) error {
	s.workflows[installStubWorkflowKey(workflow.ProjectID, workflow.WorkflowID)] = workflow
	return nil
}

func (s *installStubWorkflowService) ExistsScriptInProjectByScriptID(_ context.Context, projectID int64, scriptID string) (*types.Script, error) {
	return s.scripts[installStubWorkflowKey(projectID, scriptID)], nil
}

func (s *installStubWorkflowService) CreateScript(_ context.Context, script *types.Script) error {
	script.ID = int64(len(s.scripts) + 200)
	s.scripts[installStubWorkflowKey(script.ProjectID, script.ScriptID)] = script
	s.createdOrder = append(s.createdOrder, "script:"+script.ScriptID)
	return nil
}

func (s *installStubWorkflowService) UpdateScript(_ context.Context, script *types.Script) error {
	s.scripts[installStubWorkflowKey(script.ProjectID, script.ScriptID)] = script
	return nil
}

// TestInstallWorkflowTraversesScriptSnapshots 覆盖新的 v1 安装口径：
// workflow.json 只落库 workflow；脚本从 <workflowDir>/script/*/script.json 逐个
// 按 InstallScript 的逻辑安装（含容器资产），并还原脚本文件到本地脚本目录。
func TestInstallWorkflowTraversesScriptSnapshots(t *testing.T) {
	baseDir := t.TempDir()
	workflowDir := t.TempDir()
	projectID := int64(7)
	storeID := int64(3)

	writeFile(t, filepath.Join(workflowDir, exportcodec.WorkflowJSONFileName),
		`{"version":"v1","workflow_id":"wf-1","workflow":{"workflow_id":"wf-1","name":"demo-workflow","category":"default"}}`)
	writeFile(t, filepath.Join(ScriptSnapshotDir(workflowDir, "s-1"), exportcodec.ScriptJSONFileName), `{
  "version": "v1",
  "script_id": "s-1",
  "script": {"name": "script-one", "component_type": "script"},
  "container_template_specs": [{"id": "300", "name": "spec-300"}],
  "container_template_definitions": [{"id": "200", "spec_id": "300", "image_name": "docker.io/a/b:1"}]
}`)
	writeFile(t, filepath.Join(ScriptSnapshotDir(workflowDir, "s-1"), "main.py"), "print('one')\n")
	writeFile(t, filepath.Join(ScriptSnapshotDir(workflowDir, "s-2"), exportcodec.ScriptJSONFileName),
		`{"version":"v1","script_id":"s-2","script":{"name":"script-two"}}`)
	writeFile(t, filepath.Join(ScriptSnapshotDir(workflowDir, "s-2"), "main.sh"), "echo two\n")
	// 没有 script.json 的目录不算脚本快照，应被忽略。
	writeFile(t, filepath.Join(workflowDir, ScriptSnapshotDirName, "no-json", "main.py"), "ignored\n")

	wfSvc := newInstallStubWorkflowService()
	containerSvc := newFakeContainerService()
	codec := NewCodec(wfSvc, containerSvc, testGitIdentity)

	raw, err := os.ReadFile(filepath.Join(workflowDir, exportcodec.WorkflowJSONFileName))
	if err != nil {
		t.Fatalf("read workflow.json: %v", err)
	}
	result, err := codec.InstallWorkflow(context.Background(), exportcodec.WorkflowInstallRequest{
		Raw:         raw,
		ProjectID:   projectID,
		StoreID:     storeID,
		BaseDir:     baseDir,
		WorkflowDir: workflowDir,
	})
	if err != nil {
		t.Fatalf("InstallWorkflow: %v", err)
	}
	if result.WorkflowID != "wf-1" || result.InstalledWorkflowID == 0 {
		t.Fatalf("workflow result = %+v", result)
	}
	if result.InstalledScriptCount != 2 {
		t.Fatalf("InstalledScriptCount = %d, want 2", result.InstalledScriptCount)
	}
	if result.ContainerTemplateSpecCount != 1 || result.ContainerTemplateDefinitionCount != 1 {
		t.Fatalf("container counts = (%d, %d), want (1, 1)",
			result.ContainerTemplateSpecCount, result.ContainerTemplateDefinitionCount)
	}

	workflow := wfSvc.workflows[installStubWorkflowKey(projectID, "wf-1")]
	if workflow == nil || workflow.Name != "demo-workflow" || workflow.ProjectID != projectID || workflow.StoreID != storeID {
		t.Fatalf("installed workflow = %+v", workflow)
	}
	for _, scriptID := range []string{"s-1", "s-2"} {
		script := wfSvc.scripts[installStubWorkflowKey(projectID, scriptID)]
		if script == nil || script.ProjectID != projectID || script.StoreID != storeID {
			t.Fatalf("installed script %s = %+v", scriptID, script)
		}
	}
	if _, exists := wfSvc.scripts[installStubWorkflowKey(projectID, "no-json")]; exists {
		t.Fatal("directory without script.json must not be installed")
	}
	if len(containerSvc.specs) != 1 || len(containerSvc.definitions) != 1 {
		t.Fatalf("container assets = (%d specs, %d definitions), want (1, 1)",
			len(containerSvc.specs), len(containerSvc.definitions))
	}

	// 脚本文件连同 script.json 还原到本地脚本目录。
	for scriptID, fileName := range map[string]string{"s-1": "main.py", "s-2": "main.sh"} {
		targetDir := utils.GetScriptFileDir(baseDir, projectID, scriptID)
		for _, name := range []string{fileName, exportcodec.ScriptJSONFileName} {
			if _, statErr := os.Stat(filepath.Join(targetDir, name)); statErr != nil {
				t.Fatalf("script %s file %s not restored: %v", scriptID, name, statErr)
			}
		}
	}
}
