package dag

import (
	"context"
	"fmt"

	"github.com/biox-dev/gobrave/internal/dag/prepare"
	"github.com/biox-dev/gobrave/internal/types"
	"github.com/biox-dev/gobrave/internal/types/interfaces"
)

// NodeArtifactFingerprinter predicts a node's runtime artifacts and records their
// digests on the node.
//
// It is deliberately narrower than prepare.NodeRuntimePreparer: a scheduler only
// needs the digests to decide whether a persisted node can be reused, it must not
// own execution-time preparation (output cleanup, script symlinks, ...) which stays
// with the dispatcher. Depending on the full preparer here is what made every
// materialized node look like it had to be prepared by the scheduler too.
//
// It is shared by every scheduler that runs the fingerprint cache policies
// (dynamic V2 and dataflow V3), so a probe is always rendered the same way no
// matter which scheduler evaluates the cache.
type NodeArtifactFingerprinter interface {
	// Fingerprint materializes the node artifacts and fills in CommandMD5 / ParamsMD5.
	Fingerprint(ctx context.Context, node *types.AnalysisNode) error
}

// PreparerFingerprinter adapts the runtime preparer to the scheduler-side
// fingerprinting contract.
//
// The preparer stays the single source of truth for run.sh / params.json
// rendering, so a scheduler borrows it to predict the artifacts instead of
// re-implementing the rendering rules (and drifting from the dispatcher).
type PreparerFingerprinter struct {
	preparer prepare.NodeRuntimePreparer
	// scripts 用于按 node.ScriptID 查询绑定脚本，取 MainFile / IOSchemaFile 一起参与指纹。
	scripts interfaces.WorkflowRepository
}

// NewPreparerFingerprinter wraps a NodeRuntimePreparer.
func NewPreparerFingerprinter(preparer prepare.NodeRuntimePreparer, scripts interfaces.WorkflowRepository) *PreparerFingerprinter {
	return &PreparerFingerprinter{preparer: preparer, scripts: scripts}
}

// The container registers this adapter under NodeArtifactFingerprinter via dig.As,
// which is only validated at runtime - keep this compile-time proof in sync.
var _ NodeArtifactFingerprinter = (*PreparerFingerprinter)(nil)

// Fingerprint implements NodeArtifactFingerprinter.
//
// Output cleanup is explicitly disabled: a probe runs for nodes that may well be
// reused as-is, and wiping their output directory would delete the results the
// downstream nodes still reference. The dispatcher cleans the output directory
// when it prepares the node for an actual execution.
func (f *PreparerFingerprinter) Fingerprint(ctx context.Context, node *types.AnalysisNode) error {
	if node == nil {
		return fmt.Errorf("analysis node is nil")
	}
	if f == nil || f.preparer == nil {
		return fmt.Errorf("node runtime preparer is not configured")
	}

	if err := f.preparer.Prepare(prepare.WithSkipCleanOutput(ctx), node); err != nil {
		return fmt.Errorf("prepare node runtime artifacts failed: %w", err)
	}

	// 指纹除派生出来的 run.sh / params.json 外，还要包含它们实际引用的源文件：
	//   - command_md5 = run.sh（CommandFile）+ 脚本主文件（MainFile）
	//   - params_md5  = params.json（ParamsFile）+ io_schema.json（IOSchemaFile）
	// 这样脚本正文或 io_schema 改动时，即使 run.sh / params.json 本身没变也能判定失效。
	mainFile, ioSchemaFile, err := resolveNodeScriptArtifactFiles(ctx, f.scripts, node)
	if err != nil {
		return fmt.Errorf("resolve node script artifacts failed: %w", err)
	}

	commandMD5, err := artifactMD5Hex([]string{node.CommandFile(), mainFile}, nil)
	if err != nil {
		return fmt.Errorf("compute command md5 failed: %w", err)
	}
	paramsMD5, err := artifactMD5Hex([]string{node.ParamsFile()}, []string{ioSchemaFile})
	if err != nil {
		return fmt.Errorf("compute params md5 failed: %w", err)
	}

	node.CommandMD5 = commandMD5
	node.ParamsMD5 = paramsMD5
	return nil
}

// resolveNodeScriptArtifactFiles 返回参与指纹计算的脚本文件路径：
//   - 命令节点没有绑定脚本：主文件就是节点自己的 ScriptFile()，没有 io_schema；
//   - 脚本节点：按 node.ScriptID 直接查询绑定脚本，取 MainFile 与 IOSchemaFile。
func resolveNodeScriptArtifactFiles(ctx context.Context, scripts interfaces.WorkflowRepository, node *types.AnalysisNode) (mainFile string, ioSchemaFile string, err error) {
	if node == nil {
		return "", "", fmt.Errorf("analysis node is nil")
	}
	if node.IsCommandNode() {
		return node.ScriptFile(), "", nil
	}
	if scripts == nil {
		return "", "", fmt.Errorf("workflow repository is not configured")
	}
	script, err := scripts.GetScriptByID(ctx, node.ScriptID)
	if err != nil {
		return "", "", fmt.Errorf("load script failed: %w", err)
	}
	return script.MainFile(), script.IOSchemaFile(), nil
}
