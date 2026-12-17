package dynamic2

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"

	dagruntime "github.com/biox-dev/gobrave/internal/dag"
	"github.com/biox-dev/gobrave/internal/logger"
	"github.com/biox-dev/gobrave/internal/types"
	"github.com/biox-dev/gobrave/internal/types/interfaces"
)

// Name implements interfaces.DagOrchestrator. It is the persisted
// analysis.scheduler_mode value and the registry key for this scheduler.
func (o *Orchestrator) Name() string { return types.SchedulerModeDynamic2 }

// PersistsGraphOnSave implements interfaces.DagOrchestrator: this scheduler
// materializes analysis nodes at runtime, so no graph is persisted at save
// time.
func (o *Orchestrator) PersistsGraphOnSave() bool { return false }

// WaitForAnalysis implements interfaces.DagOrchestrator and blocks until the
// run reaches a terminal state, waking up on the shared completion hub.
func (o *Orchestrator) WaitForAnalysis(ctx context.Context, analysisID int64) (string, error) {
	return o.completions.Wait(ctx, analysisID)
}

// StopAsync implements interfaces.DagOrchestrator. It persists the "stopping"
// signal first (the cross-instance stop flag) and then cancels the live
// in-process run when this process owns one.
func (o *Orchestrator) StopAsync(ctx context.Context, analysisID int64) error {
	if analysisID <= 0 {
		return fmt.Errorf("analysis_id is required")
	}
	analysis, err := o.repo.GetAnalysisByID(ctx, analysisID)
	if err != nil {
		return err
	}
	if analysis != nil && strings.EqualFold(strings.TrimSpace(analysis.JobStatus), types.AnalysisStatusStopped) {
		return nil
	}

	if err := o.repo.UpdateAnalysisByID(ctx, analysisID, map[string]any{
		"job_status": types.AnalysisStatusStopping,
		"updated_at": time.Now().UTC(),
	}); err != nil {
		return err
	}

	if o.registry != nil && o.registry.RequestStop(analysisID) {
		// A live run in this process was cancelled; its loop writes the terminal
		// status, so nothing else to do here.
		return nil
	}
	return nil
}

// RecoverRunningAnalyses adopts a single analysis owned by this scheduler.
func (o *Orchestrator) RecoverRunningAnalyses(ctx context.Context, item *types.AnalysisWorkflow) (bool, error) {
	if o == nil || o.repo == nil || !o.ownsAnalysis(item) {
		return false, nil
	}

	switch strings.ToLower(strings.TrimSpace(item.JobStatus)) {
	case types.AnalysisStatusStopping:
		if o.registry != nil && o.registry.RequestStop(item.ID) {
			return false, nil
		}
		o.finalizeStop(item.ID)
		return false, nil
	default:
		if o.registry != nil && o.registry.IsRunning(item.ID) {
			return false, nil
		}
		if !o.isLeaseStale(item) {
			return false, nil
		}
		parseAnalysisResult, dagDefinition, err := o.loadRecoveryInputs(ctx, item)
		if err != nil {
			return false, err
		}
		if err := o.startAsync(ctx, item.ID, parseAnalysisResult, dagDefinition, true); err != nil {
			return false, err
		}
		return o.registry != nil && o.registry.IsRunning(item.ID), nil
	}
}

// ownsAnalysis reports whether this scheduler is responsible for item.
func (o *Orchestrator) ownsAnalysis(item *types.AnalysisWorkflow) bool {
	if item == nil || item.ID <= 0 {
		return false
	}
	return types.NormalizeSchedulerMode(item.SchedulerMode) == types.SchedulerModeDynamic2
}

// isLeaseStale reports whether the run's lease looks abandoned.
func (o *Orchestrator) isLeaseStale(item *types.AnalysisWorkflow) bool {
	if item == nil {
		return false
	}
	if item.UpdatedAt.IsZero() {
		return true
	}
	return time.Since(item.UpdatedAt) > o.opts.LeaseTTL
}

// loadRecoveryInputs rebuilds the two inputs a resumed run needs: the
// submitted params written to analysis.ParamsPath at save time and the workflow
// DAG definition referenced by analysis.workflow_id.
func (o *Orchestrator) loadRecoveryInputs(ctx context.Context, item *types.AnalysisWorkflow) (map[string]any, map[string]any, error) {
	if o.workflowService == nil {
		return nil, nil, fmt.Errorf("workflow service is not configured, cannot rebuild dag definition")
	}

	paramsPath := strings.TrimSpace(item.ParamsFile())
	if paramsPath == "" {
		return nil, nil, fmt.Errorf("analysis params_path is empty, cannot rebuild runtime inputs")
	}
	raw, err := os.ReadFile(paramsPath)
	if err != nil {
		return nil, nil, fmt.Errorf("read analysis params file %q failed: %w", paramsPath, err)
	}
	parseAnalysisResult := map[string]any{}
	if err := json.Unmarshal(raw, &parseAnalysisResult); err != nil {
		return nil, nil, fmt.Errorf("decode analysis params file %q failed: %w", paramsPath, err)
	}

	workflowID := item.WorkflowID
	if workflowID <= 0 {
		return nil, nil, fmt.Errorf("analysis workflow_id is empty or invalid, cannot rebuild dag definition")
	}
	dagDefinition, err := o.workflowService.GetWorkflowVisByWorkflowID(ctx, workflowID)
	if err != nil {
		return nil, nil, fmt.Errorf("rebuild dag definition for workflow_id=%d failed: %w", workflowID, err)
	}
	return parseAnalysisResult, dagDefinition, nil
}

// prepareNodesForResume rolls back in-flight nodes left behind by a dead
// process so they can be dispatched again.
func (o *Orchestrator) prepareNodesForResume(ctx context.Context, analysisID int64) error {
	nodes, err := o.repo.ListAnalysisNodesByAnalysisID(ctx, analysisID)
	if err != nil {
		return err
	}
	if len(nodes) == 0 {
		return nil
	}

	instanceByOwnerID, err := o.latestContainerInstanceByNode(ctx, nodes)
	if err != nil {
		return err
	}

	for _, node := range nodes {
		if node == nil || strings.TrimSpace(node.AnalysisNodeID) == "" {
			continue
		}
		targetStatus, shouldReset := dagruntime.ResumeNodeStatusForRestart(node.Status, instanceByOwnerID[int64(node.ID)] != nil)
		if !shouldReset {
			continue
		}
		if err := o.repo.UpdateAnalysisNodeByAnalysisNodeID(ctx, node.AnalysisNodeID, map[string]any{
			"status":     targetStatus,
			"updated_at": time.Now().UTC(),
		}); err != nil {
			return fmt.Errorf("reset analysis node %s for resume failed: %w", node.AnalysisNodeID, err)
		}
		logger.Infof(ctx, "[Dynamic2DagOrchestrator] reset node for resume, analysis_id=%d node_id=%s from=%s to=%s",
			analysisID, node.AnalysisNodeID, node.Status, targetStatus)
	}
	return nil
}

// latestContainerInstanceByNode maps analysis node primary keys to their most
// recent container instance, used to decide whether a running node survived a
// crash.
func (o *Orchestrator) latestContainerInstanceByNode(ctx context.Context, nodes []*types.AnalysisNode) (map[int64]*types.ContainerInstance, error) {
	result := map[int64]*types.ContainerInstance{}
	if o.containerRepo == nil {
		return result, nil
	}
	ownerIDs := make([]int64, 0, len(nodes))
	for _, node := range nodes {
		if node != nil && node.ID > 0 {
			ownerIDs = append(ownerIDs, int64(node.ID))
		}
	}
	if len(ownerIDs) == 0 {
		return result, nil
	}

	instances, err := o.containerRepo.ListContainerInstanceByOwnerTypeAndOwnerIDs(ctx, types.ContainerOwnerDagNode, ownerIDs)
	if err != nil {
		return nil, fmt.Errorf("list dag node container instances failed: %w", err)
	}
	for _, inst := range instances {
		if inst == nil || inst.OwnerType != types.ContainerOwnerDagNode || inst.OwnerID <= 0 {
			continue
		}
		if existing := result[inst.OwnerID]; existing == nil || inst.ID > existing.ID {
			result[inst.OwnerID] = inst
		}
	}
	return result, nil
}

// finalizeStop converges an analysis to a terminal stopped state when this
// process has no live run to cancel.
func (o *Orchestrator) finalizeStop(analysisID int64) {
	ctx := context.Background()
	if o.nodeStopper != nil {
		o.nodeStopper.StopActiveNodes(ctx, analysisID, dagruntime.ReasonStoppedByUser)
	}

	finalStatus := types.AnalysisStatusStopped
	if o.nodeStopper != nil {
		if err := o.nodeStopper.MarkNodesStopped(ctx, analysisID, dagruntime.ReasonStoppedByUser); err != nil {
			finalStatus = types.AnalysisStatusFailed
			logger.Warnf(ctx, "[Dynamic2DagOrchestrator] mark nodes stopped failed, analysis_id=%d err=%v", analysisID, err)
		}
	}
	if err := o.repo.UpdateAnalysisByID(ctx, analysisID, map[string]any{
		"job_status": finalStatus,
		"updated_at": time.Now().UTC(),
	}); err != nil {
		logger.Warnf(ctx, "[Dynamic2DagOrchestrator] persist stopped status failed, analysis_id=%d err=%v", analysisID, err)
	}
	o.completions.Notify(analysisID, finalStatus)
}

var _ interfaces.DagOrchestrator = (*Orchestrator)(nil)
