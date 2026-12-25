// Package agentworkflow 提供 Agent 内置工具所需的「工作流」写能力：
// 创建工作流（create_workflow，PlanCreate + Apply）与更新工作流（update_workflow，
// PlanEdit / PlanUpdate + Apply）。
//
// 计划阶段只读现状并算出 dag_definition.json / README.md 的真实路径与落盘正文
// （dag_definition 已按落盘口径清洗 / 格式化），供工具在授权前展示 diff；
// Apply 按同一份计划写库并落盘，因此批准的内容与写入的内容一致。
//
// 只读能力（get_workflow）在 container 的 projectResourceBrowser 中实现，
// 与 get_script / get_analysis_node 共用同一份读取口径。
//
// 这些实现只依赖 tool 包定义的接口与业务服务，由 container 包在 DI 中装配。
package agentworkflow
