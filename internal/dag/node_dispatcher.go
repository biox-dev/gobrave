package dag

import (
	"context"
	"fmt"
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
	artifacts, err := d.preparer.Prepare(ctx, node)
	if err != nil {
		logger.Errorf(ctx, "[NodeDispatcher] prepare runtime failed, analysis_id=%d analysis_node_id=%s node_id=%s err=%v",
			analysisID, node.AnalysisNodeID, node.NodeID, err)
		// Prepare 失败（例如刚停止的容器仍占用 output 目录）不能把节点留在 submitted：
		// 调度器会把 submitted 当作在途节点，再也不会重新派发，节点会永久卡住。
		// 回退为 ready，等待下一次调度轮询重新执行（也给了旧容器退出的时间）。
		if updateErr := d.repo.UpdateAnalysisNodeByID(ctx, node.ID, map[string]any{
			"status":     types.AnalysisNodeStatusReady,
			"updated_at": time.Now().UTC(),
		}); updateErr != nil {
			logger.Warnf(ctx, "[NodeDispatcher] reset node to ready failed, analysis_id=%d analysis_node_id=%s node_id=%s err=%v",
				analysisID, node.AnalysisNodeID, node.NodeID, updateErr)
		}
		return err
	}

	// Record the digests of the artifacts that are about to run. The digests are
	// computed from the same in-memory artifacts Prepare just wrote, so the
	// dispatcher never has to re-read or re-hash files.
	d.persistArtifactFingerprint(ctx, node, artifacts)

	// 容器节点不在这里置 running：容器执行器只把创建请求写入 outbox 就返回
	// （result.Deferred），此时节点应保持 submitted，表示「已提交、排队等待容器」；
	// 真正的 running 由 NodeCompletionCoordinator 收到 ContainerStarted 事件后迁移。
	// 只有同步执行器（非 deferred）在同一调用里跑完，才在这里补一次 running。
	// TODO 这里都走到docker了，真正的runtime在 CreateByTemplateWithOptions
	result, execErr := d.containerExec.Execute(ctx, node)
	if execErr != nil {
		// submitted -> failed 是状态机允许的迁移。
		_, _ = d.runtime.CompleteNode(ctx, node.ID, types.AnalysisNodeStatusFailed, nil, 1, execErr.Error(), nil, nil, 0)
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
		result = &executor.Result{Status: types.AnalysisNodeStatusDone.String(), ExitCode: 0}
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
	status := types.AnalysisNodeStatus(result.Status).Canonical()
	if status == "" {
		status = types.AnalysisNodeStatusDone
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
	if status == types.AnalysisNodeStatusFailed {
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
// 摘要直接取自 Prepare 渲染并写入同一份产物（Artifacts），不再重复读盘哈希。
// Failures are logged instead of returned: the digests only drive cache reuse, so
// a missing baseline degrades to "run the node again" rather than to a wrong result.
func (d *NodeDispatcher) persistArtifactFingerprint(ctx context.Context, node *types.AnalysisNode, artifacts *prepare.Artifacts) {
	if artifacts == nil {
		logger.Warnf(ctx, "[NodeDispatcher] prepare returned nil artifacts, node_id=%s", node.NodeID)
		return
	}
	digests, err := artifacts.Digests()
	if err != nil {
		logger.Warnf(ctx, "[NodeDispatcher] compute artifact digests failed, node_id=%s err=%v", node.NodeID, err)
		return
	}
	if err := d.repo.UpdateAnalysisNodeByID(ctx, node.ID, map[string]any{
		"script_md5":    digests.ScriptMD5,
		"params_md5":    digests.ParamsMD5,
		"io_schema_md5": digests.IOSchemaMD5,
	}); err != nil {
		logger.Warnf(ctx, "[NodeDispatcher] persist artifact digests failed, node_id=%s err=%v", node.NodeID, err)
		return
	}
	node.ScriptMD5 = digests.ScriptMD5
	node.ParamsMD5 = digests.ParamsMD5
	node.IOSchemaMD5 = digests.IOSchemaMD5
}
