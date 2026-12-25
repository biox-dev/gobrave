// Package agentscript 提供 Agent 内置工具所需的脚本写能力：
// 创建脚本（create_script，PlanCreate + Apply）、更新脚本（update_script，
// PlanEdit / PlanUpdate + Apply），以及脚本 io_schema.json 的默认模板与清洗逻辑。
//
// 计划阶段只读现状并算出每个目标文件的真实路径与 before → after，供工具在授权前展示
// diff；Apply 按同一份计划写库并落盘，因此批准的内容与写入的内容一致。
//
// 这些实现只依赖 tool 包定义的接口与业务服务，由 container 包在 DI 中装配。
package agentscript
