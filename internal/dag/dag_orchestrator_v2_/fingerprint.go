package orchestratorv2

import (
	"context"
	"fmt"

	"github.com/biox-dev/gobrave/internal/dag/prepare"
	"github.com/biox-dev/gobrave/internal/types"
)

// Fingerprinter fills the ScriptMD5 / ParamsMD5 / IOSchemaMD5 fields of a node
// by preparing its runtime artifacts and hashing them.
//
// It is an interface (rather than a bare function) so cache policies stay
// testable without touching the filesystem.
type Fingerprinter interface {
	// Fingerprint prepares the node artifacts and stores their digests on node.
	Fingerprint(ctx context.Context, node *types.AnalysisNode) error
}

// PreparerFingerprinter is the production Fingerprinter backed by the DAG
// runtime preparer.
//
// The preparer regenerates params.json and run.sh from the current node
// payload, which is exactly the input of the cache comparison. Output cleanup
// is skipped so probing an already finished node never destroys its results.
type PreparerFingerprinter struct {
	preparer prepare.NodeRuntimePreparer
}

// NewPreparerFingerprinter wraps a NodeRuntimePreparer.
func NewPreparerFingerprinter(preparer prepare.NodeRuntimePreparer) *PreparerFingerprinter {
	return &PreparerFingerprinter{preparer: preparer}
}

// Fingerprint implements Fingerprinter.
func (f *PreparerFingerprinter) Fingerprint(ctx context.Context, node *types.AnalysisNode) error {
	if node == nil {
		return fmt.Errorf("analysis node is nil")
	}
	if f == nil || f.preparer == nil {
		return fmt.Errorf("node runtime preparer is not configured")
	}

	// 只做内存渲染，不触碰节点工作目录；摘要口径与 dispatcher 保持一致。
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
