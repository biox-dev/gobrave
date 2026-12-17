package prepare

import (
	"context"

	"github.com/biox-dev/gobrave/internal/types"
)

type NodeRuntimePreparer interface {
	// Render 只生成运行期产物（params.json / env.sh / run.sh 等）的内存内容，
	// 不写盘、不创建目录/软链、不清理输出，供调度器计算指纹用。
	Render(ctx context.Context, node *types.AnalysisNode) (*Artifacts, error)
	// Prepare 渲染并把产物写入节点工作目录（含输出目录清理），返回实际写入的产物。
	Prepare(ctx context.Context, node *types.AnalysisNode) (*Artifacts, error)
}

// type NoopNodeRuntimePreparer struct{}

// func (NoopNodeRuntimePreparer) Prepare(context.Context, *types.AnalysisNode) error {
// 	return nil
// }
