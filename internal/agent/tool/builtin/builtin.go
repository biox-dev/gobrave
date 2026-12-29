// Package builtin 提供框架内置的工具（如 get_weather）。
//
// 约定：所有内置工具都直接实现 tool.Tool（通常用 tool.NewFunc 构造），不引入
// adapter 层；新工具在本包新建文件实现后，把构造函数追加到 All()，并在 Deps 中
// 暴露它需要的进程级静态依赖即可接入各 Provider 的 tool-call 链路。
//
// 依赖约定：进程级静态服务（分析节点执行器 / 浏览器 / 技能解析等）通过构造函数
// 从 Deps 注入；随请求变化的事实（用户 / 会话 / 项目 / RuntimeContext）与权限
// 仍由 Provider 在执行工具前注入 ctx。
package builtin

import (
	"sort"

	"github.com/biox-dev/gobrave/internal/agent/skill"
	"github.com/biox-dev/gobrave/internal/agent/tool"
)

// All 返回框架内置的全部工具。新增内置工具时在此追加，并把所需依赖从 Deps 传入。
//
// 排序按资源域分组（同一资源的 list / get / create / update 相邻），便于对照维护：
// 交互 → 文件 / 数据集 → 容器模板 → 脚本 → 分析节点 → 工作流 → 分析运行 → 报告 → 组件仓库 → 技能 / Profile。
func All(d Deps) []tool.Tool {
	return []tool.Tool{
		// 交互与通用能力。
		GetWeather(),
		AskUserTool(),
		AgentTool(d),
		Exec(d.Terminal, d.SessionContainerTemplate),
		UIAction(d.UIActions),
		SaveMemory(d.MemorySaver),
		// 会话：只允许更新当前会话（标题 / 资源类型 / 默认容器模板，目标取自执行事实，不接受模型指定 session_id）。
		UpdateSession(d.SessionUpdater),
		// 查看当前会话概要（标题 / 资源类型 / 默认容器模板，只读，目标同样取自执行事实）。
		GetSession(d.SessionReader),

		// 文件 / 数据集。
		ListFile(d.FileBrowser),
		GetFile(d.FileReader),
		UpdateFile(d.FileUpdater),
		ListDataset(d.FileBrowser),
		GetDataset(d.DatasetBrowser),
		CreateDataset(d.DatasetListWriter),
		UpdateDataset(d.DatasetListWriter),
		AddFileToDataset(d.DatasetWriter),
		ImportDatasetDirFiles(d.DatasetWriter),

		// 容器模板：列出 / 查看 / 创建 / 更新共享运行配置与绑定行。
		ListContainerTemplates(d.TemplateBrowser),
		GetContainerTemplate(d.TemplateBrowser),
		CreateContainerTemplateSpec(d.ContainerTemplateSpecWriter),
		UpdateContainerTemplateSpec(d.ContainerTemplateSpecWriter),
		CreateContainerTemplateDefinition(d.ContainerTemplateDefinitionWriter),
		UpdateContainerTemplateDefinition(d.ContainerTemplateDefinitionWriter),

		// 应用会话：按容器模板创建 Web / 终端会话（容器由服务层拉起）。
		CreateWebAppSession(d.AppSessions),
		CreateTerminalAppSession(d.AppSessions),

		// 脚本：列出 / 查看 / 创建 / 更新。
		ListProjectScripts(d.ScriptBrowser),
		GetScript(d.ScriptBrowser),
		CreateScript(d.ScriptWriter, d.SessionResources),
		UpdateScript(d.ScriptWriter),

		// 分析节点：列出 / 查看（含系统登记产物）/ 创建 / 更新 / 参数 / 运行。
		ListProjectAnalysisNodes(d.NodeBrowser),
		GetAnalysisNode(d.NodeBrowser),
		CreateAnalysisNodeScript(d.NodeCreator, d.SessionResources),
		CreateAnalysisNodeJob(d.AgentRunner, d.SessionContainerTemplate, d.SessionResources),
		UpdateAnalysisNodeScript(d.NodeUpdater, d.NodeBrowser),
		UpdateAnalysisNodeJob(d.NodeUpdater, d.NodeBrowser),
		BuildAnalysisNodeParams(d.ParamsBuilder),
		RunAnalysisNode(d.Runner),

		// 工作流：列出 / 查看 / 创建 / 更新。
		ListProjectWorkflows(d.WorkflowBrowser),
		GetWorkflow(d.WorkflowBrowser),
		CreateWorkflow(d.WorkflowWriter, d.SessionResources),
		UpdateWorkflow(d.WorkflowWriter),

		// 分析运行：列出 / 创建 / 查看 / 更新 / 提交。
		ListProjectAnalysesWorkflow(d.AnalysisBrowser),
		CreateAnalysisWorkflow(d.analysisCreator(), d.SessionResources),
		GetAnalysisWorkflow(d.AnalysisBrowser),
		UpdateAnalysisWorkflow(d.analysisUpdater(), d.AnalysisBrowser),
		RunAnalysisWorkflow(d.AnalysisRunner),

		// 异步任务：按 task_type + task_id 查询 / 等待（run_* 的 async=true 提交后使用）。
		GetTask(d.taskService()),
		WaitTask(d.taskService()),

		// 会话资源：资源类型在 Agent 创建成功时写入 Session.Resources，供前端面板使用。

		// 计划（plan）：agent 的步骤树（报告只是其中一种消费方式）。
		CreatePlan(d.Plan, d.SessionResources),
		// list_plans 不注册：计划是项目级产物，按项目列举会绕过会话范围。
		// ListPlans(d.Plan),
		GetPlan(d.Plan),
		UpdatePlan(d.Plan, d.SessionResources),
		DeletePlan(d.Plan),
		// 进度上报：只改节点运行态，不动计划结构（因此无需写授权）。
		ReportPlanProgress(d.Plan),
		// 项目报告：正文读写（create_report / update_report）+ 按 ID 查看。
		GetReport(d.ReportBrowser),
		CreateReport(d.ReportWriter, d.SessionResources),
		UpdateReport(d.ReportWriter),

		// 组件仓库（store）：分页查询 / 查看 / 下载 / 检查更新 / 发布 / 发布到远程 / 安装（与 handler 的 store、publish、install 端点 1:1）。
		PageStore(d.StoreBrowser),
		GetStore(d.StoreGetter),
		DownloadStore(d.StoreDownloader),
		ReDownloadStore(d.StoreDownloader),
		PublishWorkflowToStore(d.StorePublisher),
		PublishScriptToStore(d.StorePublisher),
		PublishStoreRemote(d.StoreRemotePublisher),
		InstallWorkflowFromStore(d.StoreInstaller),
		InstallScriptFromStore(d.StoreInstaller),

		// 技能：指令正文与附属资源都按需通过工具加载（渐进式披露）。
		skill.GetSkill(d.Skills),
		skill.LoadSkillResource(d.Skills),
		skill.CreateSkill(d.SkillWriter),
		skill.EditSkill(d.SkillWriter),

		// Profile：修改当前 Profile 的系统提示词（update_profile_prompt）。
		UpdateProfilePrompt(d.ProfilePromptWriter),
	}
}

// Names 返回框架内置工具的名称列表（升序）。
//
// 只构造工具定义、不执行工具，因此可以安全地传入零值 Deps。供内置 Profile 显式
// 声明工具白名单使用：名单与 All 同源，新增内置工具会自动进入名单，不会漂移。
func Names() []string {
	tools := All(Deps{})
	names := make([]string, 0, len(tools))
	for _, t := range tools {
		if name := t.Definition().Name; name != "" {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	return names
}
