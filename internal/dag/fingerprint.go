package dag

import (
	"context"
	"fmt"

	"github.com/biox-dev/gobrave/internal/dag/prepare"
	"github.com/biox-dev/gobrave/internal/types"
)

// NodeArtifactFingerprinter predicts a node's runtime artifacts and records their
// digests on the node.
//
// It is deliberately narrower than prepare.NodeRuntimePreparer: a scheduler only
// needs the digests to decide whether a persisted node can be reused, it must not
// own execution-time preparation (output cleanup, script symlinks, ...) which stays
// with the dispatcher. The fingerprinter only calls Render and computes digests
// from the in-memory artifacts without touching the node workspace.
//
// It is shared by every scheduler that runs the fingerprint cache policies
// (dynamic V2 and dataflow V3), so a probe is always rendered the same way no
// matter which scheduler evaluates the cache.
type NodeArtifactFingerprinter interface {
	// Fingerprint renders the node artifacts in memory and fills in ScriptMD5 / ParamsMD5 / IOSchemaMD5.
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
}

// NewPreparerFingerprinter wraps a NodeRuntimePreparer.
func NewPreparerFingerprinter(preparer prepare.NodeRuntimePreparer) *PreparerFingerprinter {
	return &PreparerFingerprinter{preparer: preparer}
}

// The container registers this adapter under NodeArtifactFingerprinter via dig.As,
// which is only validated at runtime - keep this compile-time proof in sync.
var _ NodeArtifactFingerprinter = (*PreparerFingerprinter)(nil)

// Fingerprint implements NodeArtifactFingerprinter.
//
// 只做内存渲染 + 摘要计算，完全不触碰节点工作目录：
//   - 不覆盖已复用节点的 run.sh / params.json / env.sh / 软链；
//   - 不清理输出目录（输出由执行期 Prepare 负责清理）。
func (f *PreparerFingerprinter) Fingerprint(ctx context.Context, node *types.AnalysisNode) error {
	if node == nil {
		return fmt.Errorf("analysis node is nil")
	}
	if f == nil || f.preparer == nil {
		return fmt.Errorf("node runtime preparer is not configured")
	}

	artifacts, err := f.preparer.Render(ctx, node)
	if err != nil {
		return fmt.Errorf("render node runtime artifacts failed: %w", err)
	}
	digests, err := artifacts.Digests()
	if err != nil {
		return fmt.Errorf("compute artifact digests failed: %w", err)
	}

	node.ScriptMD5 = digests.ScriptMD5
	node.ParamsMD5 = digests.ParamsMD5
	node.IOSchemaMD5 = digests.IOSchemaMD5
	return nil
}
