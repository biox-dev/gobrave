package dag

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/biox-dev/gobrave/internal/dag/executor"
	"github.com/biox-dev/gobrave/internal/dag/prepare"
	"github.com/biox-dev/gobrave/internal/event"
	"github.com/biox-dev/gobrave/internal/logger"
	"github.com/biox-dev/gobrave/internal/types"
	"github.com/biox-dev/gobrave/internal/types/interfaces"
)

type NodeFailureCleanupFunc func(ctx context.Context, node *types.AnalysisNode)

type NodeDispatcher struct {
	runtime       *RuntimeEngine
	repo          interfaces.AnalysisRepository
	bus           event.Bus
	containerExec *executor.ContainerExecutor
	cleanup       NodeFailureCleanupFunc
	preparer      prepare.NodeRuntimePreparer
}

func NewNodeDispatcher(
	repo interfaces.AnalysisRepository,
	bus event.Bus,
	containerExec *executor.ContainerExecutor,
	preparer prepare.NodeRuntimePreparer,
	requestParser NodeRequestParser,
	// cleanup NodeFailureCleanupFunc,
) *NodeDispatcher {
	runtime := NewRuntimeEngine(repo)
	runtime.SetRequestParser(requestParser)

	return &NodeDispatcher{runtime: runtime, repo: repo, bus: bus, containerExec: containerExec,
		cleanup: nil, preparer: preparer}
}

func (d *NodeDispatcher) Dispatch(ctx context.Context, analysisNodeID int64) error {
	node, err := d.repo.GetAnalysisNodeByID(ctx, analysisNodeID)
	if err != nil {
		return err
	}
	analysisID := node.AnalysisID
	if err := d.preparer.Prepare(ctx, node); err != nil {
		// _, _ = d.runtime.CompleteNode(ctx, node.ID, StatusFailed, nil, 1, fmt.Sprintf("prepare runtime failed: %v", err), nil, nil)
		// d.runCleanup(ctx, node)
		// d.publish(RuntimeEvent{
		// 	Name:           EventNodeFailed,
		// 	AnalysisID:     analysisID,
		// 	AnalysisNodeID: node.ID,
		// 	NodeID:         node.NodeID,
		// 	OccurredAt:     time.Now().UTC(),
		// 	Payload: map[string]any{
		// 		"error": fmt.Sprintf("prepare runtime failed: %v", err),
		// 	},
		// })
		return err
	}

	// Record the digests of the artifacts that are about to run. Execution-time
	// preparation is the only place where the authoritative run.sh / params.json
	// pair is produced (schedulers explicitly skip output cleanup when they probe),
	// so it is also the only place where the digests can be captured without
	// preparing the node a second time. Missing digests would only cost a rerun.
	d.persistArtifactFingerprint(ctx, node)

	// 容器节点不在这里置 running：容器执行器只把创建请求写入 outbox 就返回
	// （result.Deferred），此时节点应保持 submitted，表示「已提交、排队等待容器」；
	// 真正的 running 由 NodeCompletionCoordinator 收到 ContainerStarted 事件后迁移。
	// 只有同步执行器（非 deferred）在同一调用里跑完，才在这里补一次 running。
	// TODO 这里都走到docker了，真正的runtime在 CreateByTemplateWithOptions
	result, execErr := d.containerExec.Execute(ctx, node)
	if execErr != nil {
		// submitted -> failed 是状态机允许的迁移。
		_, _ = d.runtime.CompleteNode(ctx, node.ID, StatusFailed, nil, 1, execErr.Error(), nil, nil, 0)
		d.runCleanup(ctx, node)
		d.publish(RuntimeEvent{
			Name:           EventNodeFailed,
			AnalysisID:     analysisID,
			AnalysisNodeID: node.ID,
			NodeID:         node.NodeID,
			OccurredAt:     time.Now().UTC(),
			Payload: map[string]any{
				"error": execErr.Error(),
			},
		})
		return execErr
	}

	if result == nil {
		result = &executor.Result{Status: StatusDone, ExitCode: 0}
	}
	if result.Deferred {
		// 创建请求已入 outbox，节点保持 submitted；running 等容器启动事件驱动。
		return nil
	}

	// 同步执行器：执行已经结束，补落 running + started_at 后直接完成。
	node, err = d.runtime.MarkNodeRunning(ctx, node.ID)
	if err != nil {
		return err
	}
	d.publish(RuntimeEvent{
		Name:           EventNodeRunning,
		AnalysisID:     analysisID,
		AnalysisNodeID: node.ID,
		NodeID:         node.NodeID,
		OccurredAt:     time.Now().UTC(),
	})
	status := result.Status
	if status == "" {
		status = StatusDone
	}
	_, err = d.runtime.CompleteNode(
		ctx,
		node.ID,
		status,
		result.ResolvedOutputs,
		result.ExitCode,
		result.ErrorMessage,
		nil,
		nil,
		0,
	)
	if err != nil {
		return fmt.Errorf("complete node failed: %w", err)
	}

	eventName := EventNodeCompleted
	if status == StatusFailed {
		eventName = EventNodeFailed
		d.runCleanup(ctx, node)
	}
	d.publish(RuntimeEvent{
		Name:           eventName,
		AnalysisID:     analysisID,
		AnalysisNodeID: node.ID,
		NodeID:         node.NodeID,
		OccurredAt:     time.Now().UTC(),
		Payload: map[string]any{
			"status": status,
		},
	})
	return nil
}

func (d *NodeDispatcher) Stop(ctx context.Context, node *types.AnalysisNode) (*executor.Result, error) {
	if node == nil {
		return nil, fmt.Errorf("analysis node is required")
	}
	if d.containerExec == nil {
		return nil, fmt.Errorf("container executor is required")
	}
	stopCtx := executor.WithAction(ctx, executor.ActionStop)
	return d.containerExec.Execute(stopCtx, node)
}

func (d *NodeDispatcher) publish(evt RuntimeEvent) {
	if d.bus == nil {
		return
	}
	d.bus.Publish(evt)
}

func (d *NodeDispatcher) runCleanup(ctx context.Context, node *types.AnalysisNode) {
	if d.cleanup == nil || node == nil {
		return
	}
	d.cleanup(ctx, node)
}

// persistArtifactFingerprint stores the md5 digests of the artifacts a node is
// about to execute with, giving the scheduler-side cache policies (cache_type 3/4)
// a baseline to compare against on the next run.
//
// Failures are logged instead of returned: the digests only drive cache reuse, so
// a missing baseline degrades to "run the node again" rather than to a wrong result.
func (d *NodeDispatcher) persistArtifactFingerprint(ctx context.Context, node *types.AnalysisNode) {
	commandMD5, err := fileMD5Hex(node.CommandFile())
	if err != nil {
		logger.Warnf(ctx, "[NodeDispatcher] hash run script failed, node_id=%s path=%s err=%v", node.NodeID, node.CommandFile(), err)
		return
	}
	paramsMD5, err := fileMD5Hex(node.ParamsFile())
	if err != nil {
		logger.Warnf(ctx, "[NodeDispatcher] hash params payload failed, node_id=%s path=%s err=%v", node.NodeID, node.ParamsFile(), err)
		return
	}
	if err := d.repo.UpdateAnalysisNodeByID(ctx, node.ID, map[string]any{
		"command_md5": commandMD5,
		"params_md5":  paramsMD5,
	}); err != nil {
		logger.Warnf(ctx, "[NodeDispatcher] persist artifact digests failed, node_id=%s err=%v", node.NodeID, err)
		return
	}
	node.CommandMD5 = commandMD5
	node.ParamsMD5 = paramsMD5
}

// fileMD5Hex streams a file through MD5 and returns the lowercase hex digest.
func fileMD5Hex(path string) (string, error) {
	if path == "" {
		return "", fmt.Errorf("file path is empty")
	}
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()

	hasher := md5.New()
	if _, err := io.Copy(hasher, file); err != nil {
		return "", err
	}
	return hex.EncodeToString(hasher.Sum(nil)), nil
}
