package agentanalysis

import (
	"context"
	"fmt"
	"strings"

	"github.com/biox-dev/gobrave/internal/agent/runtimecontext"
	agenttool "github.com/biox-dev/gobrave/internal/agent/tool"
	"github.com/biox-dev/gobrave/internal/analysisform"
	"github.com/biox-dev/gobrave/internal/config"
	"github.com/biox-dev/gobrave/internal/dag/prepare"
	"github.com/biox-dev/gobrave/internal/types"
	"github.com/biox-dev/gobrave/internal/types/interfaces"
)

// agentRunAnalysis 实现 runtimecontext.AgentAnalysisRunner：把「名称 + 容器模板 + 语言 + 脚本正文」的
// 模型请求转换成一条命令型 AnalysisNode（只创建，不运行）。
//
// 与脚本节点唯一的区别是：命令节点没有绑定脚本，容器模板取节点上的 ContainerTemplateID；
// 脚本正文写入 node.ScriptFile()（main.sh / main.R / main.py），run.sh 由 Prepare 按语言生成
// （见 prepare.writeNodeCommand）—— 因此运行 / 停止 / 缓存 / 日志口径与普通分析节点完全一致。
type agentRunAnalysis struct {
	analysisRepo interfaces.AnalysisRepository
	preparer     prepare.NodeRuntimePreparer
	cfg          *config.Config
}

// NewAgentAnalysisRunner 构建 create_analysis_node_agent 工具的执行器。
func NewAgentAnalysisRunner(
	analysisRepo interfaces.AnalysisRepository,
	preparer prepare.NodeRuntimePreparer,
	cfg *config.Config,
) runtimecontext.AgentAnalysisRunner {
	return &agentRunAnalysis{
		analysisRepo: analysisRepo,
		preparer:     preparer,
		cfg:          cfg,
	}
}

// CreateAgentAnalysis 创建命令型 AnalysisNode（只创建，不运行）。
//
// Prepare 未携带 prepare.WithSkipCleanOutput，因此每次创建都会清理节点输出目录，
// 避免上一轮运行的残留文件干扰本次执行结果。运行请由调用方随后调用
// run_analysis_node。
func (r *agentRunAnalysis) CreateAgentAnalysis(ctx context.Context, in runtimecontext.AgentAnalysisInput) (runtimecontext.AgentAnalysisResult, error) {
	var result runtimecontext.AgentAnalysisResult

	if in.ProjectID <= 0 {
		return result, fmt.Errorf("project id is required")
	}
	name := strings.TrimSpace(in.Name)
	if name == "" {
		return result, fmt.Errorf("name is required")
	}
	command := strings.TrimSpace(in.Code)
	if command == "" {
		return result, fmt.Errorf("code is required")
	}
	if r.analysisRepo == nil || r.preparer == nil {
		return result, fmt.Errorf("agent analysis services are not configured")
	}

	templateID := in.ContainerTemplateID
	if templateID <= 0 {
		return result, fmt.Errorf("container_template_id is required: the agent must pass an existing container template id")
	}

	node, err := analysisform.NewAnalysisNodeFromCommand(analysisform.CommandNodeSpec{
		ProjectID:           in.ProjectID,
		ContainerTemplateID: templateID,
		Language:            types.NormalizeScriptLanguage(in.Language),
		Code:                command,
		Name:                name,
		BaseDir:             r.storageBaseDir(),
	})
	if err != nil {
		return result, err
	}
	// 记录创建该节点的 Agent 会话（手动创建时为 0）。
	node.SessionID = agenttool.SessionIDFrom(ctx)
	if err := r.analysisRepo.CreateAnalysisNodes(ctx, []*types.AnalysisNode{node}); err != nil {
		return result, fmt.Errorf("create analysis node: %w", err)
	}
	// 脚本正文写入节点脚本文件（main.sh / main.R / main.py），Prepare 再据此生成 run.sh。
	if err := prepare.WriteNodeScript(node.ScriptFile(), command); err != nil {
		return result, fmt.Errorf("write node script: %w", err)
	}
	if _, err := r.preparer.Prepare(ctx, node); err != nil {
		return result, fmt.Errorf("prepare node workspace: %w", err)
	}

	return runtimecontext.AgentAnalysisResult{
		AgentAnalysisID: node.ID,
		Status:          node.Status.String(),
		WorkspaceDir:    node.Dir(),
		ScriptPath:      node.ScriptFile(),
		CommandPath:     node.CommandFile(),
	}, nil
}

// storageBaseDir 返回 storage.base_dir；未配置时返回空串（由节点构建回落到 "."）。
func (r *agentRunAnalysis) storageBaseDir() string {
	if r == nil || r.cfg == nil || r.cfg.Storage == nil {
		return ""
	}
	return strings.TrimSpace(r.cfg.Storage.BaseDir)
}
