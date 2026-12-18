package dynamic

import (
	"context"
	"fmt"
	"strings"
	"testing"

	dagruntime "github.com/biox-dev/gobrave/internal/dag"
	"github.com/biox-dev/gobrave/internal/types"
)

// flowQueueRepo 按 ready 顺序逐条 claim，用于验证流程队列只 claim 到上限。
type flowQueueRepo struct {
	stubAnalysisRepo
	claimed int
}

func (r *flowQueueRepo) ClaimNextReadyNode(_ context.Context, _ int64, from string, to string) (*types.AnalysisNode, error) {
	for _, node := range r.nodes {
		if strings.EqualFold(node.Status.Normalized(), from) {
			node.Status = types.AnalysisNodeStatus(to)
			r.claimed++
			return node, nil
		}
	}
	return nil, nil
}

// TestPumpReadyQueueRespectsFlowQueueSize 验证流程队列上限：
// flowLimit=2 时，5 个 ready 节点只 claim 2 个，其余保持 ready。
func TestPumpReadyQueueRespectsFlowQueueSize(t *testing.T) {
	ctx := context.Background()
	nodes := make([]*types.AnalysisNode, 0, 5)
	for i := 0; i < 5; i++ {
		nodes = append(nodes, &types.AnalysisNode{
			AnalysisNodeID: fmt.Sprintf("node-%d", i),
			NodeID:         fmt.Sprintf("n%d", i),
			AnalysisID:     7,
			Status:         types.AnalysisNodeStatusReady,
		})
	}

	repo := &flowQueueRepo{stubAnalysisRepo: stubAnalysisRepo{nodes: nodes}}
	orchestrator := &dynamicDagOrchestratorV2{repo: repo}
	runtimeEngine := dagruntime.NewRuntimeEngine(repo)
	pool := dagruntime.NewWorkerPool(nil, 1, 16)

	if err := orchestrator.pumpReadyQueue(ctx, runtimeEngine, 7, &dynamicExecutionPlan{}, pool, 2); err != nil {
		t.Fatalf("pump failed: %v", err)
	}
	if repo.claimed != 2 {
		t.Fatalf("flow queue limit 2: claimed %d nodes, want 2", repo.claimed)
	}

	submitted, ready := 0, 0
	for _, status := range nodeStatuses(&repo.stubAnalysisRepo) {
		switch status {
		case types.AnalysisNodeStatusSubmitted:
			submitted++
		case types.AnalysisNodeStatusReady:
			ready++
		}
	}
	if submitted != 2 || ready != 3 {
		t.Fatalf("node statuses submitted=%d ready=%d, want submitted=2 ready=3", submitted, ready)
	}
}
