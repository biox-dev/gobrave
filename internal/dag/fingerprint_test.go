package dag

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/biox-dev/gobrave/internal/dag/prepare"
	"github.com/biox-dev/gobrave/internal/types"
)

// recordingPreparer 记录 Render / Prepare 调用次数，用于验证调度器指纹只渲染、不落盘。
type recordingPreparer struct {
	artifacts    *prepare.Artifacts
	renderCalls  int
	prepareCalls int
}

func (p *recordingPreparer) Render(_ context.Context, _ *types.AnalysisNode) (*prepare.Artifacts, error) {
	p.renderCalls++
	return p.artifacts, nil
}

func (p *recordingPreparer) Prepare(_ context.Context, _ *types.AnalysisNode) (*prepare.Artifacts, error) {
	p.prepareCalls++
	return p.artifacts, nil
}

func TestPreparerFingerprinterUsesRenderOnly(t *testing.T) {
	dir := t.TempDir()
	mainFile := filepath.Join(dir, "main.sh")
	if err := os.WriteFile(mainFile, []byte("echo main\n"), 0o644); err != nil {
		t.Fatalf("write main file failed: %v", err)
	}

	preparer := &recordingPreparer{
		artifacts: &prepare.Artifacts{
			RunScript:  []byte("run\n"),
			ParamsJSON: []byte("{}\n"),
			MainFile:   mainFile,
		},
	}
	fingerprinter := NewPreparerFingerprinter(preparer)

	node := &types.AnalysisNode{}
	if err := fingerprinter.Fingerprint(context.Background(), node); err != nil {
		t.Fatalf("Fingerprint failed: %v", err)
	}
	if preparer.renderCalls != 1 {
		t.Fatalf("expected 1 Render call, got %d", preparer.renderCalls)
	}
	if preparer.prepareCalls != 0 {
		t.Fatalf("Fingerprint must not call Prepare (writes workspace), got %d calls", preparer.prepareCalls)
	}

	digests, err := preparer.artifacts.Digests()
	if err != nil {
		t.Fatalf("Digests failed: %v", err)
	}
	if node.ScriptMD5 != digests.ScriptMD5 || node.ParamsMD5 != digests.ParamsMD5 || node.IOSchemaMD5 != digests.IOSchemaMD5 {
		t.Fatalf("unexpected node digests: got=(%s,%s,%s) want=(%s,%s,%s)",
			node.ScriptMD5, node.ParamsMD5, node.IOSchemaMD5, digests.ScriptMD5, digests.ParamsMD5, digests.IOSchemaMD5)
	}
}
