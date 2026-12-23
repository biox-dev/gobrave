// Package agentanalysis 提供 Agent 内置工具所需的「分析节点」能力：
// 运行节点（run_analysis_node）、生成节点参数（build_analysis_node_params）、
// 更新节点信息（update_analysis_node_agent / update_analysis_node_script）、为已有脚本创建节点（create_analysis_node_script）、
// 创建命令型节点（create_analysis_node_agent，只创建不运行），
// 以及分析运行级别的创建、更新与提交（create_analysis_workflow / update_analysis_workflow / run_analysis_workflow，见 analysis_create.go / analysis_run.go）。
//
// 这些实现只依赖 tool 包定义的接口与业务服务，由 container 包在 DI 中装配。
package agentanalysis
