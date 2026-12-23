package agentanalysis

import (
	"context"
	"strings"

	"github.com/biox-dev/gobrave/internal/agent/runtimecontext"
	"github.com/biox-dev/gobrave/internal/types"
	"github.com/biox-dev/gobrave/internal/types/interfaces"
)

// buildNodeTaskStatus 把节点记录（+ 可选容器实例与日志）组装为统一任务状态。
func buildNodeTaskStatus(node *types.AnalysisNode, inst *types.ContainerInstance, log string) runtimecontext.AnalysisTaskStatus {
	if node == nil {
		return runtimecontext.AnalysisTaskStatus{}
	}
	normalized := node.Status.Normalized()
	terminal := isAnalysisNodeTerminal(normalized)
	success := terminal && isAnalysisNodeSuccess(normalized)
	status := runtimecontext.AnalysisTaskStatus{
		TaskType:      runtimecontext.TaskTypeAnalysisNode,
		TaskID:        node.ID,
		Name:          node.Name,
		Status:        node.Status.String(),
		Terminal:      terminal,
		Success:       success,
		ExitCode:      node.ExitCode,
		ErrorMessage:  strings.TrimSpace(node.ErrorMessage),
		ScriptID:      node.ScriptID,
		AnalysisRunID: node.AnalysisID,
		WorkspaceDir:  node.Dir(),
		OutputDir:     node.OutputDirectory(),
		ParamsPath:    node.ParamsFile(),
		LogPath:       node.LogFile(),
		Log:           log,
	}
	container := taskContainer(node, inst)
	status.Containers = []runtimecontext.AnalysisTaskContainer{container}
	if container.ContainerInstanceID != 0 {
		status.ContainerInstanceID = container.ContainerInstanceID
		status.ContainerStatus = container.ContainerStatus
	}
	return status
}

// taskContainer 组装单个节点对应的容器信息条目（容器尚未创建时 ContainerInstanceID 为 0）。
func taskContainer(node *types.AnalysisNode, inst *types.ContainerInstance) runtimecontext.AnalysisTaskContainer {
	item := runtimecontext.AnalysisTaskContainer{}
	if node != nil {
		item.AnalysisNodeID = node.ID
		item.NodeName = node.Name
	}
	if inst != nil {
		item.ContainerInstanceID = inst.ID
		item.ContainerStatus = string(inst.Status)
		item.RuntimeID = inst.RuntimeID
	}
	return item
}

// listNodeContainers 按 owner (dag_node, node.ID) 批量读取节点容器实例。
// 查询失败或没有实例时返回空 map（任务状态不因容器信息缺失而失败）。
func listNodeContainers(ctx context.Context, repo interfaces.ContainerRepository, nodes []*types.AnalysisNode) map[int64]*types.ContainerInstance {
	result := map[int64]*types.ContainerInstance{}
	if repo == nil || len(nodes) == 0 {
		return result
	}
	ownerIDs := make([]int64, 0, len(nodes))
	for _, node := range nodes {
		if node != nil && node.ID > 0 {
			ownerIDs = append(ownerIDs, node.ID)
		}
	}
	if len(ownerIDs) == 0 {
		return result
	}
	instances, err := repo.ListContainerInstanceByOwnerTypeAndOwnerIDs(ctx, types.ContainerOwnerDagNode, ownerIDs)
	if err != nil {
		return result
	}
	for _, inst := range instances {
		if inst == nil || inst.OwnerType != types.ContainerOwnerDagNode || inst.OwnerID <= 0 {
			continue
		}
		if existing := result[inst.OwnerID]; existing == nil || inst.ID > existing.ID {
			result[inst.OwnerID] = inst
		}
	}
	return result
}
