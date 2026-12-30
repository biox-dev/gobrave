package container

import (
	"context"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"

	agentservice "github.com/biox-dev/gobrave/internal/agent/application/service"
	agentclient "github.com/biox-dev/gobrave/internal/agent/client"
	agentpolicy "github.com/biox-dev/gobrave/internal/agent/policy"
	"github.com/biox-dev/gobrave/internal/agent/runtimecontext"
	agenttypes "github.com/biox-dev/gobrave/internal/agent/types"
	agentinterfaces "github.com/biox-dev/gobrave/internal/agent/types/interface"

	// sqlite_vec "github.com/asg017/sqlite-vec-go-bindings/cgo"
	// "github.com/minebiome/ai-agent-go/internal/application/repository"
	// "github.com/minebiome/ai-agent-go/internal/application/service"
	// "github.com/minebiome/ai-agent-go/internal/config"
	// "github.com/minebiome/ai-agent-go/internal/grpcserver"
	// "github.com/minebiome/ai-agent-go/internal/handler"
	agentrepository "github.com/biox-dev/gobrave/internal/agent/application/repository"
	lspmanager "github.com/biox-dev/gobrave/internal/agent/lsp/manager"
	"github.com/biox-dev/gobrave/internal/agent/mcp"
	agentproviders "github.com/biox-dev/gobrave/internal/agent/providers"
	"github.com/biox-dev/gobrave/internal/agent/skill"
	"github.com/biox-dev/gobrave/internal/agent/tool"
	"github.com/biox-dev/gobrave/internal/agent/tool/builtin"
	"github.com/biox-dev/gobrave/internal/agent/tool/coder"
	"github.com/biox-dev/gobrave/internal/agent/tool/coder/hostshell"
	"github.com/biox-dev/gobrave/internal/application/repository"
	"github.com/biox-dev/gobrave/internal/application/service"
	"github.com/biox-dev/gobrave/internal/config"
	"github.com/biox-dev/gobrave/internal/container/agentanalysis"
	"github.com/biox-dev/gobrave/internal/container/agentscript"
	"github.com/biox-dev/gobrave/internal/container/agentworkflow"
	containerruntime "github.com/biox-dev/gobrave/internal/container_runtime"
	dockerruntime "github.com/biox-dev/gobrave/internal/container_runtime/docker"
	kubernetesruntime "github.com/biox-dev/gobrave/internal/container_runtime/kubernetes"
	"github.com/biox-dev/gobrave/internal/container_runtime/provision"
	"github.com/biox-dev/gobrave/internal/dag"
	dagruntime "github.com/biox-dev/gobrave/internal/dag"
	"github.com/biox-dev/gobrave/internal/dag/executor"
	nodeorchestrator "github.com/biox-dev/gobrave/internal/dag/node_orchestrator"
	"github.com/biox-dev/gobrave/internal/dag/prepare"
	scheduler "github.com/biox-dev/gobrave/internal/dag/scheduler"
	schedulerdataflow "github.com/biox-dev/gobrave/internal/dag/scheduler/dataflow"
	schedulerdynamic "github.com/biox-dev/gobrave/internal/dag/scheduler/dynamic"
	schedulerdynamic2 "github.com/biox-dev/gobrave/internal/dag/scheduler/dynamic2"
	schedulerstatic "github.com/biox-dev/gobrave/internal/dag/scheduler/static"
	"github.com/biox-dev/gobrave/internal/event"
	"github.com/biox-dev/gobrave/internal/exportcodec"
	exportcodecv1 "github.com/biox-dev/gobrave/internal/exportcodec/v1"
	"github.com/biox-dev/gobrave/internal/handler"
	"github.com/biox-dev/gobrave/internal/logger"
	"github.com/biox-dev/gobrave/internal/manager"
	"github.com/biox-dev/gobrave/internal/realtime"
	"github.com/biox-dev/gobrave/internal/route"
	"github.com/biox-dev/gobrave/internal/router"
	"github.com/biox-dev/gobrave/internal/types"
	"github.com/biox-dev/gobrave/internal/types/interfaces"
	"github.com/biox-dev/gobrave/internal/utils"

	// "github.com/minebiome/ai-agent-go/internal/router"
	// "github.com/minebiome/ai-agent-go/internal/types"
	// "github.com/minebiome/ai-agent-go/internal/utils"

	"github.com/ncruces/go-sqlite3/gormlite"
	"go.uber.org/dig"
	"gorm.io/driver/mysql"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"
)

// must is a helper function for error handling
// Panics if the error is not nil, useful for configuration steps that must succeed
// Parameters:
//   - err: Error to check
func must(err error) {
	if err != nil {
		panic(err)
	}
}

// resolveSkillsDir 计算用户技能目录（$BaseDir/.skills）；未配置返回空串。
func resolveSkillsDir(cfg *config.Config) string {
	if cfg == nil || cfg.Storage == nil {
		return ""
	}
	baseDir := strings.TrimSpace(cfg.Storage.BaseDir)
	if baseDir == "" {
		return ""
	}
	return filepath.Join(baseDir, ".skills")
}

// buildSkillRegistry 构建 Agent 技能注册表。
//
// 技能是带 frontmatter 的 SKILL.md 文档（不是可执行工具）：用户技能从 $BaseDir/.skills
// 目录发现。该注册表既用于把技能元信息注入系统提示词，也用于技能查看 API。
//
// 注册表在进程内是单例，并被 skill.Store 在运行期热更新（保存 / 删除技能时
// Register / Unregister），因此 Agent 运行期间新增的改动立即对后续调用生效。
func buildSkillRegistry(cfg *config.Config) *skill.Registry {
	reg := skill.NewRegistry()

	skillsDir := resolveSkillsDir(cfg)
	if skillsDir == "" {
		return reg
	}
	// 目录不存在，则创建
	if _, err := os.Stat(skillsDir); os.IsNotExist(err) {
		if err := os.MkdirAll(skillsDir, 0755); err != nil {
			logger.Warnf(context.Background(), "[Container] Failed to create skills directory: %v", err)
		}
	}
	for _, s := range skill.Discover([]string{skillsDir}) {
		reg.Register(s)
	}

	return reg
}

// buildSkillStore 构建用户技能的文件存储（落盘目录同 buildSkillRegistry）。
func buildSkillStore(cfg *config.Config) *skill.Store {
	return skill.NewStore(resolveSkillsDir(cfg))
}

// ensureBuiltinSkills 在启动时把内置技能写入用户技能目录（$BaseDir/.skills）。
//
// 是否覆盖已存在的 SKILL.md 由 config.agent.overwrite_builtin_skills 决定：
// 未配置 / true 时每次启动都覆盖（保证磁盘上的内置技能与代码中的定义一致）；
// false 时只补齐缺失的内置技能，保留用户对已有文件的修改。
// 写入失败只记录日志，不阻断启动（技能缺失不影响主流程，可随下次重启重新写入）。
func ensureBuiltinSkills(cfg *config.Config) error {
	dir := resolveSkillsDir(cfg)
	if dir == "" {
		return nil
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		logger.Warnf(context.Background(), "[Container] Failed to create skills directory: %v", err)
		return err
	}
	overwrite := config.ResolveOverwriteBuiltinSkills(cfg)
	opts := skill.BuiltinWriteOptions{Overwrite: overwrite}
	if err := skill.EnsureBuiltinSkillsWithOptions(dir, opts); err != nil {
		logger.Warnf(context.Background(), "[Container] Failed to write builtin skills: %v", err)
		return err
	}
	if !overwrite {
		logger.Infof(context.Background(), "[Container] agent.overwrite_builtin_skills=false, existing builtin skills under %s are kept as-is", dir)
	}
	return nil
}

// agentProviders 把 config.agent.providers 映射为 agent 层的模型提供商配置表。
//
// 每次调用都基于当前生效的 config.Config 重新生成，因此可视化配置页保存 agent 段后，
// 下一次 Agent 请求即可使用新的 base_url / api_key，无需重启进程。
// key 统一小写（与 Provider 内部按模型名查找的方式一致）。
func agentProviders(cfg *config.Config) map[string]agentclient.ModelProviderConfig {
	if cfg == nil || cfg.Agent == nil || len(cfg.Agent.Providers) == 0 {
		return nil
	}
	providers := make(map[string]agentclient.ModelProviderConfig, len(cfg.Agent.Providers))
	for name, pc := range cfg.Agent.Providers {
		providers[strings.ToLower(strings.TrimSpace(name))] = agentclient.ModelProviderConfig{
			ModelID:             pc.ModelID,
			BaseURL:             pc.BaseURL,
			APIKey:              pc.APIKey,
			Provider:            pc.Provider,
			APIModel:            pc.APIModel,
			Name:                pc.Name,
			ContextWindow:       pc.ContextWindow,
			DefaultMaxTokens:    pc.DefaultMaxTokens,
			CanReason:           pc.CanReason,
			SupportsAttachments: pc.SupportsAttachments,
			CostPer1MIn:         pc.CostPer1MIn,
			CostPer1MOut:        pc.CostPer1MOut,
			CostPer1MInCached:   pc.CostPer1MInCached,
			CostPer1MOutCached:  pc.CostPer1MOutCached,
			ReasoningEffort:     pc.ReasoningEffort,
			Extra:               pc.Extra,
		}
	}
	return providers
}

// buildMCPTools 连接配置中的外部 MCP 服务并返回其工具。
//
// 未配置 mcp.servers（或总开关关闭）时返回 nil。单个服务连接失败只记录日志
// 并跳过，不会阻断进程启动；工具在进程内缓存，修改配置后需重启生效。
func buildMCPTools(cfg *config.Config) []tool.Tool {
	if cfg == nil {
		return nil
	}
	servers := mcp.ServersFromConfig(cfg.MCP)
	if len(servers) == 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), cfg.MCP.Timeout())
	defer cancel()

	tools := mcp.NewManager(servers).Tools(ctx)
	logger.GetLogger(ctx).Infof("mcp: 已注册 %d 个 MCP 工具（服务数 %d）", len(tools), len(servers))
	return tools
}

// agentToolDeps 汇总构建工具注册表所需的进程级静态依赖。
//
// 用 dig.In 聚合注入，避免 buildAgentTools / buildAgentClient 维护超长参数列表；
// 新增工具的依赖只需在这里加一个字段。
type agentToolDeps struct {
	dig.In

	Config      *config.Config
	Runner      runtimecontext.AnalysisNodeRunner
	AgentRunner runtimecontext.AgentAnalysisRunner
	Terminal    runtimecontext.ContainerTerminalRunner
	// UIActions 把 Agent 的 UI 动作推给当前用户（ui_action）。
	UIActions      runtimecontext.UIActionPusher
	ContainerShell hostshell.ContainerShellService
	FileReader     runtimecontext.FileReader
	ScriptWriter   runtimecontext.ScriptWriter
	NodeCreator    runtimecontext.AnalysisNodeCreator
	ParamsBuilder  runtimecontext.AnalysisNodeParamsBuilder
	NodeUpdater    runtimecontext.AnalysisNodeUpdater
	WorkflowWriter runtimecontext.WorkflowWriter
	AnalysisRunner runtimecontext.AnalysisRunner
	MemorySaver    runtimecontext.MemorySaver
	Browser        *projectResourceBrowser
	// ReportWriter 创建 / 更新项目报告（create_report / update_report）。
	ReportWriter *projectReportWriter
	// StoreTools 组件仓库（store）查询 / 发布 / 安装 / 发布到远程（page_store / publish_* /
	// publish_store_remote / install_*）。
	StoreTools *storeTools
	// AppSessions 按容器模板创建 Web / 终端应用会话
	// （create_web_app_session / create_terminal_app_session）。
	AppSessions runtimecontext.AppSessionCreator
	Skills      *skill.Registry
	// SkillStore 用户技能的文件存储（create_skill / edit_skill 落盘用）。
	SkillStore *skill.Store
	// Profiles Profile 管理器（update_profile_prompt 修改当前 Profile 的系统提示词）。
	Profiles *agentservice.ProfileManager
	Files    agentinterfaces.HistoryService
	LSP      *lspmanager.Manager
	// Sessions 供注册表级工具更新当前会话（update_session / get_session 等）。
	Sessions agentinterfaces.SessionService
	// SubAgentTurns 子 Agent 工具的会话轮次执行器（延迟绑定 ChatService，避免构造环）。
	SubAgentTurns *agentservice.SubAgentTurnRunner
	// Plan agent 计划读写（create / list / get / update / delete_plan）。
	Plan agentinterfaces.PlanService
}

// buildAgentTools 构造工具注册表，并把内置 / coder / MCP 工具注册进去。
//
// 注册表交给 dig 管理为进程内单例：Provider（暴露给模型）与工具目录接口
// （/agent/tool/*）拿到的是同一个实例。本函数是工具依赖的单点装配处：进程级
// 静态服务在这里装入 builtin.Deps / coder.Deps；Provider 只负责每次调用时注入
// RuntimeContext / TaskFacts / 权限等请求级上下文。
func buildAgentTools(in agentToolDeps) *tool.Registry {
	tools := tool.NewRegistry()
	var skillResolver runtimecontext.SkillResolver
	if in.Skills != nil {
		skillResolver = in.Skills.Resolver()
	}
	// 技能写能力：注册表负责热更新，Store 负责落盘（与前端技能管理走同一套路径）。
	// 同时告知 Writer 启动时是否会覆盖内置技能，使其能提醒用户「本次修改会在重启后被覆盖」。
	var skillWriter runtimecontext.SkillWriter
	if in.Skills != nil && in.SkillStore != nil {
		skillWriter = skill.NewWriter(in.Skills, in.SkillStore,
			skill.WithOverwriteBuiltinSkills(config.ResolveOverwriteBuiltinSkills(in.Config)))
	}
	var sessionTemplateLookup containerTemplateLookup
	if in.Browser != nil {
		sessionTemplateLookup = in.Browser
	}
	builtinDeps := builtin.Deps{
		Runner:            in.Runner,
		AgentRunner:       in.AgentRunner,
		Terminal:          in.Terminal,
		UIActions:         in.UIActions,
		FileReader:        in.FileReader,
		ScriptWriter:      in.ScriptWriter,
		NodeCreator:       in.NodeCreator,
		ParamsBuilder:     in.ParamsBuilder,
		NodeUpdater:       in.NodeUpdater,
		WorkflowWriter:    in.WorkflowWriter,
		AnalysisRunner:    in.AnalysisRunner,
		MemorySaver:       in.MemorySaver,
		SessionUpdater:    newSessionUpdater(in.Sessions, in.UIActions, sessionTemplateLookup),
		SessionReader:     newSessionReader(in.Sessions, sessionTemplateLookup),
		ScriptBrowser:     in.Browser,
		NodeBrowser:       in.Browser,
		WorkflowBrowser:   in.Browser,
		AnalysisBrowser:   in.Browser,
		TemplateBrowser:   in.Browser,
		DatasetBrowser:    in.Browser,
		DatasetWriter:     in.Browser,
		FileBrowser:       in.Browser,
		FileUpdater:       in.Browser,
		DatasetListWriter: in.Browser,
		ReportBrowser:     in.Browser,
		ReportWriter:      in.ReportWriter,
		// 组件仓库（store）：分页查询 / 查看 / 下载 / 检查更新 / 发布 / 发布到远程 / 安装
		// （page_store / get_store / download_store / redownload_store / publish_* / install_*）。
		StoreBrowser:         in.StoreTools,
		StoreGetter:          in.StoreTools,
		StoreDownloader:      in.StoreTools,
		StorePublisher:       in.StoreTools,
		StoreRemotePublisher: in.StoreTools,
		StoreInstaller:       in.StoreTools,
		// 容器模板写能力：共享运行配置与「运行配置 × 镜像」绑定行。
		ContainerTemplateSpecWriter:       in.Browser,
		ContainerTemplateDefinitionWriter: in.Browser,
		// 应用会话创建能力：按容器模板创建 Web / 终端应用会话。
		AppSessions: in.AppSessions,
		Plan:        in.Plan,
		// 资源创建成功后把类型写入当前会话的 resources 列表。
		SessionResources: in.Sessions,
		// exec 固定使用会话默认容器模板（切换容器先 update_session，再 exec）。
		SessionContainerTemplate: newSessionContainerTemplateProvider(in.Sessions),
		Skills:                   skillResolver,
		SkillWriter:              skillWriter,
		// Profile 写能力：修改当前 Profile 的系统提示词（update_profile_prompt）。
		// 同时告知 Writer 启动时是否会覆盖内置提示词，使其能提醒用户「本次修改会在重启后被覆盖」。
		ProfilePromptWriter: profilePromptWriter(in),
		// 子 Agent 工具复用 ChatService 的会话轮次链路（CreateTurn + StartTurn），
		// 由容器延迟绑定 ChatService，避免 工具注册表 → ChatService → AgentService →
		// Provider → 工具注册表 的构造环。
		SubAgentRuns: in.SubAgentTurns,
	}
	for _, t := range builtin.All(builtinDeps) {
		tools.Register(t)
	}
	for _, t := range coder.All(coder.Deps{
		History: in.Files,
		LSP:     in.LSP,
		Config:  in.Config,
		// 代理设置由装配层从配置取值后注入，工具只消费 utils.ProxySettings，
		// 不自行从配置拼接代理来源。
		Proxy:          utils.ProxySettings{}.FromConfig(configProxySource(in.Config)),
		ContainerShell: in.ContainerShell,
	}) {
		tools.Register(t)
	}
	// 外部 MCP 服务提供的工具：工具名为 <服务名>_<工具名>，与内置工具同池调度（权限门禁复用）。
	for _, t := range buildMCPTools(in.Config) {
		tools.Register(t)
	}
	return tools
}

// configProxySource 返回 config.Proxy 作为出站代理来源（供 utils.ProxySettings.FromConfig 读取）。
// cfg 或 proxy 段为 nil 时返回 nil，等价于直连。
func configProxySource(cfg *config.Config) utils.ProxySource {
	if cfg == nil || cfg.Proxy == nil {
		return nil
	}
	return cfg.Proxy
}

// profilePromptWriter 构造 Profile 系统提示词写能力（update_profile_prompt 工具）。
//
// 同时告知 Writer 启动同步内置 Profile 时是否会覆盖已有 system_prompt，
// 使其能在修改内置 Profile 时提醒用户「本次修改会在重启后被覆盖」。
func profilePromptWriter(in agentToolDeps) runtimecontext.ProfilePromptWriter {
	if in.Profiles == nil {
		return nil
	}
	return agentservice.NewProfilePromptWriter(in.Profiles, config.ResolveOverwriteBuiltinProfile(in.Config))
}

// buildAgentClient 构建 Agent 调用门面。
//
// 模型提供商配置表（按模型名索引）由 config.agent.providers 实时映射进
// Options.ProviderSource，供 Provider 每次调用时按 Profile.Model 解析出
// base_url / api_key 等 LLM 配置；用哪个 Agent（Provider）由 Profile.Provider 决定。
// 工具注册表由 buildAgentTools 准备（同一份单例也供 /agent/tool/* 查询）。
// sessions / messages 是会话与消息服务：供 custom Provider 为子 Agent 创建子会话并落库。
func buildAgentClient(cfg *config.Config, registry *agentclient.Registry, tools *tool.Registry, sessions agentinterfaces.SessionService, messages agentinterfaces.MessageService, terminals runtimecontext.ContainerTerminalRunner) *agentclient.Client {
	opts := agentclient.Options{
		Tools:    tools,
		Sessions: sessions,
		Messages: messages,
		// 一次 Agent 请求结束统一回收会话级资源：宿主机持久 shell + terminal_exec
		// 在各容器模板上创建的容器终端（同一次执行可能创建多个）。
		CleanupSession: func(sessionID int64) {
			hostshell.CloseShell(sessionID)
			if terminals != nil {
				terminals.CloseAgentTerminals(sessionID)
			}
		},
	}

	// 模型提供商配置表按需实时生成：可视化配置页保存 agent 段后，内存中的 cfg 会被立即更新，
	// 下一次请求即可读到新的 providers，无需重启进程。
	if cfg != nil {
		opts.ProviderSource = func() map[string]agentclient.ModelProviderConfig {
			return agentProviders(cfg)
		}
	}

	return agentclient.NewClient(registry, opts)
}

type eventHandlerGroupIn struct {
	dig.In
	Handlers []event.Handler `group:"event_handlers"`
}

// userAgentConfigProvider 把用户的 Agent 配置读取适配为 agentinterfaces.UserAgentConfigProvider，
// 使权限策略能按 userID 读取存储在 User.AgentConfig 中的许可配置。
type userAgentConfigProvider struct {
	repo interfaces.UserRepository
}

func (p userAgentConfigProvider) GetAgentConfig(ctx context.Context, userID int64) (types.UserAgentConfig, error) {
	if userID == 0 {
		return types.UserAgentConfig{}, nil
	}
	user, err := p.repo.GetUserByID(ctx, userID)
	if err != nil {
		return types.UserAgentConfig{}, err
	}
	return user.AgentConfig, nil
}

// resolveDockerWSLDaemon 决定 docker runtime 是否按 WSL2 daemon 语义翻译挂载路径。
//
// 显式配置 container.docker.wsl_daemon 优先；未配置时按 DOCKER_HOST 自动推断
// （Windows + tcp://… 视为连接 WSL2 内的 dockerd）。
func resolveDockerWSLDaemon(cfg *config.Config) bool {
	if cfg != nil && cfg.Container != nil && cfg.Container.Docker != nil && cfg.Container.Docker.WSLDaemon != nil {
		return *cfg.Container.Docker.WSLDaemon
	}
	return dockerruntime.AutoDetectWSLDaemon()
}

// runtimeStatusRealtimeCategory 是前端 RuntimeStatus 组件注册的组件类目。
//
// 后端起在 runtime 就绪后以 component.invoke(category, id=*, method=runtimeChanged)
// 广播；前端 useComponentStore 收到后重新拉取 /container/runtime/info。
const runtimeStatusRealtimeCategory = "runtime-status"

// runtimeProvisionManager 构造运行时预置管理器，并在后台拉起 daemon。
//
// 返回 nil 表示「不启用自管预置」：此时 docker runtime 完全沿用历史行为
// （client.FromEnv），不产生任何额外的 WSL / systemctl 调用。
//
// 启用条件是显式配置 container.docker.provision.enabled=true。
// 该开关与平台无关：Windows 上预置的是自管 WSL 发行版，Linux 上预置的是本机 dockerd；
// 参数（Distro / DownloadURL / Endpoint）在 Linux 上被实现忽略。
//
// StartAsync 由 Manager 自己放到 goroutine 中执行：dockerd 冷启动要数秒，
// 不能阻塞进程启动 / 界面打开。Manager 同时被安装向导（status / download /
// install / start 接口）复用，因此这里只负责构造与唤醒，不作为 endpoint 的来源。
func runtimeProvisionManager(cfg *config.Config) *provision.Manager {
	if !config.RuntimeProvisionEnabled(cfg) {
		return nil
	}
	provCfg := config.ResolveRuntimeProvisionConfig(cfg)
	inner := provision.New(provision.Config{
		BaseDir:     config.StorageBaseDir(cfg),
		DownloadURL: provCfg.DownloadURL,
		Distro:      provCfg.Distro,
		Endpoint:    provCfg.Endpoint,
		Detach:      provCfg.Detach,
	})
	mgr := provision.NewManager(inner)
	mgr.StartAsync(context.Background())
	return mgr
}

// BuildContainer 注册依赖并返回容器。
// cfg 由调用方（main）提前加载，因此 Gin 模式等需要在容器构建前生效的配置
// 可以直接从 cfg 读取，避免重复解析 config.yml。
func BuildContainer(container *dig.Container, cfg *config.Config) *dig.Container {
	ctx := context.Background()
	logger.Debugf(ctx, "[Container] Starting container initialization...")

	logger.Debugf(ctx, "[Container] Registering core infrastructure...")
	must(container.Provide(func() *config.Config { return cfg }))
	must(container.Provide(initDatabase))
	must(container.Provide(func() event.Bus { return event.NewOrderedMemoryBus() }))
	must(container.Provide(containerruntime.NewRegistry))
	must(container.Provide(func(cfg *config.Config) containerruntime.MonitoringRegistry {
		// Default to in-memory monitoring registry. This provider is intentionally
		// wired through DI so we can later switch to Redis-backed implementation
		// for distributed deployments.
		_ = cfg
		return containerruntime.NewInMemoryMonitoringRegistry()
	}))
	must(container.Invoke(func(reg containerruntime.MonitoringRegistry) {
		containerruntime.SetMonitoringRegistry(reg)
	}))
	must(container.Provide(func(cfg *config.Config) *provision.Manager {
		return runtimeProvisionManager(cfg)
	}))
	// Register container runtimes based on configuration
	must(container.Invoke(func(cfg *config.Config, reg *containerruntime.Registry, provMgr *provision.Manager) error {
		runtimes := config.ResolveContainerRuntimes(cfg)
		for _, name := range runtimes {
			switch name {
			case "docker":
				var opts []dockerruntime.DockerRuntimeOption

				// 启用自管预置时端点由 Manager 提供（底层实现按平台解析，已含默认值）；
				// 不做启动自检、不阻塞进程启动；daemon 未就绪时由 docker client
				// 首次调用时重试连接。
				endpoint := ""
				if config.RuntimeProvisionEnabled(cfg) {
					endpoint = provMgr.Endpoint()
					if endpoint != "" {
						opts = append(opts, dockerruntime.WithHost(endpoint))
					}
				}
				logger.Infof(ctx, "[Container] docker runtime endpoint=%q (provision_enabled=%v)", endpoint, config.RuntimeProvisionEnabled(cfg))

				// 路径语义统一交给 PathMapper：storage.base_dir 决定宿主盘符，
				// WSL 探测决定 bind Source 是否需要翻译成 daemon 视角。
				//
				// 注意不能写成 `resolveDockerWSLDaemon(cfg) || endpoint != ""`：
				// endpoint 非空只说明 daemon 可用，并不代表 daemon 跑在 WSL2 里。
				// Linux 上 provision 返回的是本机 unix:// socket，若因此把 wslDaemon
				// 置 true，POSIX 宿主路径会被 ToWSLDaemonPath 当作「已在 daemon 视角」，
				// 而 Windows 风格路径会被错误翻译成 /mnt/<drive>/...，导致 bind 失败。
				wslDaemon := resolveDockerWSLDaemon(cfg) || dockerruntime.AutoDetectWSLDaemonFor(endpoint)
				logger.Infof(ctx, "[Container] docker wsl_daemon=%v (configured=%v, auto_detected=%v)", wslDaemon, resolveDockerWSLDaemon(cfg), dockerruntime.AutoDetectWSLDaemonFor(endpoint))
				paths := containerruntime.NewPathMapper(config.StorageBaseDir(cfg), wslDaemon)
				opts = append(opts, dockerruntime.WithPathMapper(paths))

				// 容器端口是否发布到宿主机：默认不发布（直连容器 IP）。
				// host_port 模式用于 gobrave 无法路由容器 IP 的场景（如 Windows + WSL2 自管 dockerd）。
				if config.ResolveContainerNetworkMode(cfg) == config.ContainerNetworkModeHostPort {
					opts = append(opts, dockerruntime.WithPublishPort(true))
				}

				rt := dockerruntime.NewDockerRuntime(opts...)
				reg.Register(rt.Name(), rt)
			case "k8s", "k3s":
				kcfg := &config.KubernetesRuntimeConfig{Namespace: "default"}
				if cfg != nil && cfg.Container != nil && cfg.Container.Kubernetes != nil {
					kcfg = cfg.Container.Kubernetes
				}

				rt, err := kubernetesruntime.NewKubernetesRuntime(kubernetesruntime.KubernetesRuntimeConfig{
					RuntimeName: name,
					Namespace:   kcfg.Namespace,
					Kubeconfig:  kcfg.Kubeconfig,
					InCluster:   kcfg.InCluster,
				})
				if err != nil {
					return err
				}
				reg.Register(rt.Name(), rt)
			default:
				return fmt.Errorf("unsupported container runtime: %s", name)
			}
		}
		return nil
	}))

	logger.Debugf(ctx, "[Container] Registering timeline repository...")
	// must(container.Provide(repository.NewTimelineRepository))
	// must(container.Provide(repository.NewArticleRepository))
	// must(container.Provide(repository.NewArticleTranslationRepository))
	// must(container.Provide(repository.NewArticleAudioRepository))
	// must(container.Provide(repository.NewEntityRepository))
	// must(container.Provide(repository.NewTopicRepository))
	// must(container.Provide(repository.NewTopicArticleRepository))
	// must(container.Provide(repository.NewEntityTranslationRepository))
	// must(container.Provide(repository.NewArticleEntityRepository))
	// must(container.Provide(repository.NewArticleFeedRepository))
	// must(container.Provide(repository.NewSystemSettingRepository))
	must(container.Provide(repository.NewUserRepository))
	must(container.Provide(repository.NewAuthTokenRepository))
	// RunScriptBuilder 注册表：注册框架内置构建器（r / python / shell / qmd / jupyter），
	// 运行时按脚本类型解析，供 NodeRuntimePreparer 生成 run.sh 使用。
	must(container.Provide(func() *prepare.RunScriptBuilderRegistry {
		return prepare.NewRunScriptBuilderRegistry(prepare.DefaultRunScriptBuilders()...)
	}))
	must(container.Provide(repository.NewProjectRepository))
	must(container.Provide(repository.NewDataRepository))
	must(container.Provide(repository.NewStoreRepository))
	must(container.Provide(repository.NewAnalysisRepository))
	must(container.Provide(repository.NewWorkflowRepository))
	must(container.Provide(repository.NewContainerRepository))
	must(container.Provide(repository.NewLLMRepository))
	must(container.Provide(repository.NewAISummaryRepository))
	must(container.Provide(manager.NewDefaultContainerRuntimeResolver))
	// ContainerLifecycle 收敛 ContainerManager 与 ContainerCreateWorker 共享的
	// 状态迁移 / 运行时解析 / spec 组装能力，单例注入给两者，避免相互持有指针。
	must(container.Provide(manager.NewContainerLifecycle))
	must(container.Provide(manager.NewContainerManager))
	must(container.Provide(func(mgr *manager.ContainerManager) dagruntime.NodeContainerOperator {
		return mgr
	}))
	// Register the DAG container executor used by NodeDispatcher.
	must(container.Provide(executor.NewContainerExecutor))

	must(container.Provide(manager.NewOutboxDispatcher))
	// Provide ContainerCreateWorker as its concrete type.
	must(container.Provide(manager.NewContainerCreateWorker))
	// Also register the same instance in the event_handlers group so it receives bus events.
	must(container.Provide(func(w *manager.ContainerCreateWorker) event.Handler {
		return w
	}, dig.Group("event_handlers")))
	// Provide AISummaryWorker as its concrete type and register it as an event handler.
	must(container.Provide(func() *agentclient.Registry {
		return agentclient.NewRegistry(agentproviders.All()...)
	}))
	must(container.Provide(buildSkillRegistry))
	must(container.Provide(buildSkillStore))
	// 启动时把内置技能覆盖写入技能目录，确保磁盘上的内置技能与代码定义一致；
	// 必须在上面的 buildSkillRegistry 之后执行，使新写入的技能能被本次启动发现。
	must(container.Invoke(func(cfg *config.Config) error {
		return ensureBuiltinSkills(cfg)
	}))
	// 分析节点运行器：把「运行分析节点 + 读取日志」能力暴露给内置工具 run_analysis_node，
	// 经 RuntimeContextResolver 注入 RuntimeContext 后传到工具执行期。
	// 注入 EventRouter 后，等待节点完成改为订阅 NodeCompletionCoordinator 发布的
	// dag.node.completed / dag.node.failed 事件，仅保留低频状态轮询兜底。
	must(container.Provide(agentanalysis.NewNodeRunner))
	// 命令型分析节点创建器：把「创建命令节点并写入脚本、准备目录」能力暴露给
	// 内置工具 create_analysis_node_job（只创建；运行由 run_analysis_node 负责）。
	must(container.Provide(agentanalysis.NewAgentAnalysisRunner))
	// 终端会话注册表：把「模板 → 持久 PTY」的会话收敛到进程内，供 UI / Agent 共用。
	// 容器创建统一由 ContainerCreateWorker 负责（实例 + runtime.Create + runtime.Start）。
	// 会话事件（创建 / 删除 / busy / terminal.exec）通过 event.Bus 发布，由
	// manager.AppSessionEventHandler 统一推给前端，注册表自身不再持有 realtime.Hub。
	// 会话记录持久化：终端会话就是 AppSession（go_container_app_session），
	// 进程重启后按 (owner_type=app_session, owner_id=会话 ID) 认领原容器。
	must(container.Provide(manager.NewGormTerminalSessionStore))
	must(container.Provide(func(store *manager.GormTerminalSessionStore) manager.TerminalSessionStore {
		return store
	}))
	// 容器实例定位 / 删除：认领与关闭会话时按 owner 找到对应的 ContainerInstance。
	// interfaces.ContainerRepository 已经满足 TerminalInstanceStore 的最小契约。
	must(container.Provide(func(repo interfaces.ContainerRepository) manager.TerminalInstanceStore {
		return repo
	}))
	must(container.Provide(manager.NewTerminalSessionRegistry))
	// 同一注册表同时暴露为 Agent 工具端口，供 terminal_exec 注入。
	must(container.Provide(func(registry *manager.TerminalSessionRegistry) runtimecontext.ContainerTerminalRunner {
		return registry
	}))
	// 同一注册表再暴露为容器 shell 服务，供 bash 工具在 container 模式下注入。
	must(container.Provide(func(registry *manager.TerminalSessionRegistry) hostshell.ContainerShellService {
		return registry
	}))
	// 应用会话创建能力：把「按容器模板创建 Web / 终端应用会话」暴露给内置工具
	// create_web_app_session（ContainerService.CreateAppSessionByTemplate）与
	// create_terminal_app_session（TerminalSessionRegistry.CreateForTemplate）。
	// Provide 是惰性的，interfaces.ContainerService 在后面的 service.NewContainerService
	// 注册即可满足解析（只要本 Provide 早于 buildAgentTools 的 Invoke）。
	must(container.Provide(func(containerSvc interfaces.ContainerService, registry *manager.TerminalSessionRegistry) runtimecontext.AppSessionCreator {
		return newAgentAppSessionCreator(containerSvc, registry)
	}))
	// 文件读取器：把「按 go_file 主键解析文件路径 + 读取文件内容」能力暴露给内置工具
	// get_file，用于读取用户输入 @file:<id> 引用指向的文件（agent 传裸 ID）。
	must(container.Provide(newFileReader))
	// 脚本写能力：agentscript.NewWriter 返回 runtimecontext.ScriptWriter，同时服务
	// create_script（PlanCreate + Apply）与 update_script（PlanEdit / PlanUpdate + Apply）。
	must(container.Provide(agentscript.NewWriter))
	// 脚本分析节点创建器：把「读取脚本契约 → 创建独立分析节点 → 准备工作目录」能力
	// 暴露给内置工具 create_analysis_node_script。
	must(container.Provide(agentanalysis.NewScriptNodeCreator))
	// 分析节点参数生成器：把「按脚本 io_schema 解析 request_param → 刷新节点 → 写出
	// params.json」能力暴露给内置工具 build_analysis_node_params。
	must(container.Provide(agentanalysis.NewParamsBuilder))
	// 分析节点更新器：把「更新分析节点名称 / 命令型节点 / 脚本型节点」能力暴露给内置工具
	// update_analysis_node_job / update_analysis_node_script。
	must(container.Provide(agentanalysis.NewNodeUpdater))
	// 工作流写能力：agentworkflow.NewManager 返回 runtimecontext.WorkflowWriter，
	// 同时服务 create_workflow（PlanCreate + Apply）与 update_workflow（PlanEdit / PlanUpdate + Apply）。
	must(container.Provide(agentworkflow.NewManager))
	// 分析运行能力：创建 / 更新 / 提交分析运行（create_analysis_workflow / update_analysis_workflow / run_analysis_workflow）。
	must(container.Provide(agentanalysis.NewManager))
	// 项目资源浏览器：把「脚本 / 分析节点 / 容器模板 / 数据集 / 报告上下文」只读能力
	// 统一提供给内置只读工具。
	must(container.Provide(newProjectResourceBrowser))
	// 项目报告写能力：创建 / 更新报告并落盘正文文件 output.md
	// （create_report / update_report）。
	must(container.Provide(newProjectReportWriter))
	// 组件仓库（store）能力：分页查询 / 发布 / 安装（page_store / publish_workflow /
	// publish_script / install_workflow / install_script），与 handler 的 store 端点头寸一致。
	must(container.Provide(newStoreTools))
	// 记忆管理器以具体类型提供一次：既供 AgentService 使用，也供 memorySaver（save_memory 工具）
	// 复用同一个实例，避免记忆域出现两份独立的状态入口。
	must(container.Provide(func(mems agentinterfaces.MemoryRepository) *agentservice.MemoryManager {
		return agentservice.NewMemoryManager(agentservice.MemoryConfig{Repo: mems}) // Extractor: agenttypes.MockMemoryExtractor(),
	}))
	// 长期记忆写回器：把「保存一条用户记忆」能力暴露给内置工具 save_memory，
	// 使模型可把「遇到的可复现错误 / 注意事项」写入记忆，后续轮次随背景注入避免重复踩坑。
	must(container.Provide(newMemorySaver))
	// 子 Agent 轮次执行器：先以未绑定状态提供，容器启动时再绑定 ChatService。
	must(container.Provide(agentservice.NewSubAgentTurnRunner))
	// 工具注册表：进程内单例。buildAgentTools 构造注册表并注册全部工具，同一份
	// 实例同时交给 Agent Client（Provider 暴露给模型）与工具目录接口
	//（/agent/tool/*），保证两边口径一致。
	must(container.Provide(buildAgentTools))
	must(container.Provide(buildAgentClient))
	// Provide AgentService：编排层（任务/权限/事件/恢复）。
	// Repository 切换到数据库实现，使任务 / 权限 / 事件状态跨进程重启持久化。
	must(container.Provide(func(db *gorm.DB) agentinterfaces.TaskRepository {
		return agentrepository.NewGormTaskRepository(db)
	}))
	must(container.Provide(func(db *gorm.DB) agentinterfaces.PermissionRepository {
		return agentrepository.NewGormPermissionRepository(db)
	}))
	must(container.Provide(func(db *gorm.DB) agentinterfaces.QuestionRepository {
		return agentrepository.NewGormQuestionRepository(db)
	}))
	must(container.Provide(func(db *gorm.DB) agentinterfaces.MemoryRepository {
		return agentrepository.NewGormMemoryRepository(db)
	}))
	must(container.Provide(func(db *gorm.DB) agentinterfaces.ProfileRepository {
		return agentrepository.NewGormProfileRepository(db)
	}))
	// ProfileManager 以具体类型提供一次：既供 AgentService 使用，也供 update_profile_prompt
	// 工具（ProfilePromptWriter）复用同一个实例。
	must(container.Provide(func(repo agentinterfaces.ProfileRepository) *agentservice.ProfileManager {
		return agentservice.NewProfileManager(repo)
	}))
	// 系统启动时同步内置 Profile 到数据库（按 ID 判断：不存在则新增、已存在则更新）。
	// 已存在的内置 Profile 是否覆盖由 config.agent.overwrite_builtin_profile 决定。
	must(container.Invoke(func(cfg *config.Config, repo agentinterfaces.ProfileRepository) error {
		return agentservice.EnsureBuiltinProfiles(ctx, repo, config.ResolveOverwriteBuiltinProfile(cfg))
	}))
	must(container.Provide(func(
		client *agentclient.Client,
		tasks agentinterfaces.TaskRepository,
		perms agentinterfaces.PermissionRepository,
		questions agentinterfaces.QuestionRepository,
		messages agentinterfaces.MessageService,
		summaries agentinterfaces.SessionSummaryService,
		mems *agentservice.MemoryManager,
		profiles *agentservice.ProfileManager,
		skills *skill.Registry,
		userRepo interfaces.UserRepository,
		cfg *config.Config,
	) *agentservice.AgentService {

		compaction := agentservice.CompactionOptions{Enabled: true}
		if cfg != nil && cfg.Agent != nil {
			ac := cfg.Agent.Compaction
			compaction.Enabled = ac.Enabled == nil || *ac.Enabled
			compaction.TriggerRatio = ac.TriggerRatio
			compaction.PreCompactRatio = ac.PreCompactRatio
			compaction.KeepTurns = ac.KeepTurns
			compaction.MaxSummaryTokens = ac.MaxSummaryTokens
			compaction.SummaryProvider = ac.Provider
			compaction.SummaryModel = ac.Model
			if ac.TimeoutSeconds > 0 {
				compaction.SummaryTimeout = time.Duration(ac.TimeoutSeconds) * time.Second
			}
		}

		history := agentservice.HistoryOptions{ToolResultMaxRunes: config.DefaultToolResultMaxRunes}
		if cfg != nil && cfg.Agent != nil {
			history.SkipToolCalls = !cfg.Agent.History.IncludeToolCallsEnabled()
			history.IncludeReasoning = cfg.Agent.History.IncludeReasoningEnabled()
			history.ToolResultMaxRunes = cfg.Agent.History.ToolResultMaxRunesValue()
		}

		return agentservice.NewService(agentservice.ServiceConfig{
			Client:    client,
			Tasks:     tasks,
			Perms:     agentservice.NewPermissionManager(perms),
			Questions: agentservice.NewQuestionManager(questions),
			// 时间线消息（agent_messages）由 AgentService 在轮内即时持久化。
			Messages:   messages,
			Summaries:  summaries,
			Compaction: compaction,
			History:    history,
			Memory:     mems,
			Profiles:   profiles,
			Skills:     skills,
			Policy:     agentpolicy.NewUserPermissionPolicy(userAgentConfigProvider{repo: userRepo}),
		})
	}))
	// Provide agentinterfaces.SessionService / agentinterfaces.MessageService：会话与消息的增删改查（参考 opencode 分层）。
	// 使用数据库 Store，使会话历史跨进程重启持久化。
	must(container.Provide(func(db *gorm.DB, cfg *config.Config, hub *realtime.Hub) agentinterfaces.SessionService {
		return agentservice.NewSessionService(agentrepository.NewGormSessionStore(db, cfg), hub)
	}))
	// Agent 计划（跨会话共享的步骤树）：agent 工具（create / list / get / update / delete_plan）、
	// 报告撰写会话与前端计划面板共用。计划头与节点分表（agent_plans + agent_plan_items）。
	must(container.Provide(func(db *gorm.DB) agentinterfaces.PlanStore {
		return agentrepository.NewGormPlanStore(db)
	}))
	// 状态变化时推送 component.invoke(agent-plan-progress)，让前端实时刷新节点状态。
	must(container.Provide(func(store agentinterfaces.PlanStore, hub *realtime.Hub) agentinterfaces.PlanService {
		return agentservice.NewPlanService(store, hub)
	}))
	must(container.Provide(func(db *gorm.DB) agentinterfaces.MessageService {
		return agentservice.NewMessageService(agentrepository.NewGormMessageStore(db))
	}))
	// 会话历史摘要（跨轮压缩）：agent_session_summaries，按会话一条 + 水位 UpToSeq。
	must(container.Provide(func(db *gorm.DB) agentinterfaces.SessionSummaryService {
		return agentservice.NewSessionSummaryService(agentrepository.NewGormSessionSummaryStore(db))
	}))
	// Provide agentinterfaces.HistoryService：会话内文件版本历史（Write / Edit / Patch 落版本）。
	must(container.Provide(func(db *gorm.DB) agentinterfaces.HistoryService {
		return agentservice.NewHistoryService(agentrepository.NewGormHistoryStore(db))
	}))
	// Provide LSP 客户端管理器：diagnostics / view / edit / write / patch 通过它取 LSP 客户端。
	// 具体语言服务由上层按需调用 Manager.Start(ctx, servers) 启动（gobrave 暂无全局 LSP 配置）。
	must(container.Provide(func() *lspmanager.Manager {
		return lspmanager.NewManager()
	}))
	// Provide ChatService：多轮对话编排层（复用 AgentService 的任务状态机）。
	// 会话按项目隔离：项目 ID 由调用方（HTTP 层）随 TurnInput 提供；
	// 会话工作目录由 Session.EnsureWorkingDir 从存储根目录派生（<项目目录>/sessions/<sessionID>）。
	must(container.Provide(func(svc *agentservice.AgentService, sessions agentinterfaces.SessionService, messages agentinterfaces.MessageService, projects interfaces.ProjectService, containerRepo interfaces.ContainerRepository, uiActions runtimecontext.UIActionPusher) *agentservice.ChatService {
		return agentservice.NewChatService(svc, sessions, messages, projects, containerRepo, uiActions)
	}))
	must(container.Provide(manager.NewAISummaryContentProvider))
	must(container.Provide(manager.NewAISummaryWorker))
	must(container.Provide(func(w *manager.AISummaryWorker) event.Handler {
		return w
	}, dig.Group("event_handlers")))
	must(container.Provide(func(cfg *config.Config) (*route.Registry, error) {
		return route.NewRegistryFromConfig(cfg)
	}))
	// In-process gateway: database-backed path->backend resolver used by
	// AppSessionProxy. It is injected both as its concrete type (for the route
	// handler to add/remove records) and as route.PathRouteResolver.
	must(container.Provide(func(db *gorm.DB) (*route.Gateway, error) {
		return route.NewGateway(db)
	}))
	must(container.Provide(func(g *route.Gateway) route.PathRouteResolver {
		return g
	}))
	must(container.Provide(
		route.NewRouteRegistryHandler,
		dig.As(new(event.Handler)),
		dig.Group("event_handlers"),
	))
	must(container.Provide(
		manager.NewAppSessionEventHandler,
		dig.As(new(event.Handler)),
		dig.Group("event_handlers"),
	))
	// AgentAnalysis 状态同步已删除：命令型节点使用通用 AnalysisNode 生命周期。
	must(container.Provide(
		manager.NewAISummaryEventHandler,
		dig.As(new(event.Handler)),
		dig.Group("event_handlers"),
	))
	must(container.Provide(
		dag.NewDagRuntimeEventNotifier,
		dig.As(new(event.Handler)),
		dig.Group("event_handlers"),
	))
	// must(container.Provide(repository.NewTenantRepository))
	// must(container.Provide(repository.NewTraceRepository))
	// must(container.Provide(repository.NewRSSSourceRepository))

	logger.Debugf(ctx, "[Container] Registering timeline services...")
	// must(container.Provide(service.NewWeightedRankingStrategy))
	// must(container.Provide(service.NewFeedBuilder))
	// must(container.Provide(service.NewFeedDispatcher))
	// must(container.Provide(service.NewFeedEventProducer))
	// // must(container.Provide(service.NewFeedBackfillRunner))
	// // must(container.Provide(service.NewIngestionOrchestrator))
	// must(container.Provide(service.NewTimelineService))
	// must(container.Provide(service.NewArticleService))
	// must(container.Provide(service.NewArticleTranslationService))
	// must(container.Provide(service.NewArticleAudioService))
	// must(container.Provide(service.NewEntityService))
	// must(container.Provide(service.NewTopicService))
	// must(container.Provide(service.NewTopicArticleService))
	// must(container.Provide(service.NewEntityTranslationService))
	// must(container.Provide(service.NewArticleEntityService))
	// must(container.Provide(service.NewTenantService))
	must(container.Provide(service.NewUserService))
	must(container.Provide(service.NewProjectService))
	must(container.Provide(service.NewDataService))
	must(container.Provide(service.NewStoreService))
	must(container.Provide(service.NewAnalysisService))

	// NodeRuntimePreparer：文件系统实现，负责在节点执行前准备脚本 / 参数 / 工作目录。
	// 通过 dig.As 将其以 NodeRuntimePreparer 接口暴露，供 NewNodeDispatcher 注入。
	must(container.Provide(
		prepare.NewFileSystemNodeRuntimePreparer,
		dig.As(new(prepare.NodeRuntimePreparer)),
	))
	// 节点 request_param 解析器：复用 handler 侧静态分析的解析逻辑
	// (analysisform.BuildParseAnalysisResult)，把运行期 propagateOutputs 重写后的原始输入
	// （如文件选择输入的 {"files": "<id>"}）还原成结构化 resolved_inputs。
	// 以 dag.NodeRequestParser 接口注入 NodeDispatcher / NodeCompletionCoordinator。
	must(container.Provide(handler.NewNodeRequestParser))
	must(container.Provide(dag.NewNodeDispatcher))

	// 调度层指纹器：复用同一份 preparer 预测 run.sh / params.json 的摘要，
	// 只给缓存策略判断“已存在的节点能否复用”用。执行前的准备（含输出目录清理）
	// 仍然只保留 NodeDispatcher 一处，避免每个节点被 prepare 两次。
	must(container.Provide(
		dagruntime.NewPreparerFingerprinter,
		dig.As(new(dagruntime.NodeArtifactFingerprinter)),
	))

	// 进程级运行时事件路由器：整个进程只在下面的 event_handlers Invoke 里订阅 bus 一次，
	// 由它按 analysis_id 把 RuntimeEvent 路由给每个 run 自己的 sink。
	// 之所以不按 run 订阅：event.Bus 没有 Unsubscribe，每次 run Subscribe 都会永久留下
	// 一个订阅者 goroutine，且 OrderedMemoryBus 对每个订阅者是阻塞发送，并发 run 越多
	// 阻塞面越大、每个订阅者都会被其它 analysis 的事件唤醒。
	must(container.Provide(dagruntime.NewEventRouter))
	// 同一个 router 也注册为 event.Handler 进入 event_handlers 分组，
	// 复用容器末尾那一次统一的 bus.Subscribe。
	must(container.Provide(func(r *dagruntime.EventRouter) event.Handler {
		return r
	}, dig.Group("event_handlers")))
	// 进程级运行态登记表：v1 / v2 调度器共享同一份，使"本进程是否已有该 analysis 在跑"
	// 在重复提交判断、RequestStop、运行快照 / 恢复扫描上口径一致。
	must(container.Provide(dagruntime.NewRunningRegistry))
	// 进程级分析完成通知器：所有调度器在写入终态 job_status 后通过它唤醒
	// WaitForAnalysis 的等待者，避免调用方轮询数据库。
	must(container.Provide(dagruntime.NewAnalysisCompletionHub))

	must(container.Provide(nodeorchestrator.NewNodeOrchestrator))
	// All DAG schedulers are built once and registered under the stable name each
	// one persists in analysis.scheduler_mode. Submit / stop / recovery resolve the
	// owning scheduler through this single registry instead of hardcoding one per
	// endpoint. See internal/dag/scheduler/registry.go.
	must(container.Provide(newSchedulerRegistry))
	must(container.Provide(service.NewWorkflowService))
	must(container.Provide(service.NewContainerService))
	// 回填 ContainerManager 的「同步创建执行者」：终端会话需要「返回即 running」的
	// 创建语义（否则拿不到容器就 exec shell），由 CreateByTemplateWithOptions(Sync=true)
	// 直接调用 ContainerCreateWorker，跳过 outbox。
	//
	// 不能写成 Provide 的包装构造函数：ContainerCreateWorker 依赖 ContainerManager，
	// 直接互相构造会被 dig 判定为循环依赖；这里在两者都已注册之后用 Invoke 回填指针。
	must(container.Invoke(func(mgr *manager.ContainerManager, worker *manager.ContainerCreateWorker) {
		mgr.SetCreateWorker(worker)
	}))
	// 回填 ContainerManager 的「路由清理」依赖：清理全部容器时同时清空进程内网关路由
	// 与外部注册中心（traefik / k8s-ingress）里按容器实例绑定的路径。
	//
	// 与 SetCreateWorker / SetHub 一样用 Invoke 回填：这里会立即解析 *ContainerManager
	// （连带 interfaces.WorkflowService 等全部构造依赖），所以必须放在
	// service.NewWorkflowService / service.NewContainerService 之后。
	must(container.Invoke(func(mgr *manager.ContainerManager, gw *route.Gateway, reg *route.Registry) {
		mgr.SetRoutes(gw, reg)
	}))
	// 系统启动时导入内置容器模板（builtin/container_templates/*.json）：
	// 复用 InstallContainerAssetsWithOptions(SkipExisting=true) 按主键只补缺失
	// （运行配置 → 绑定行），已存在的行不会被文件覆盖，用户修改得以保留；
	// 想恢复成代码里的最新定义，删掉对应行后重启即可自动重新写入。
	//
	// 必须放在 service.NewContainerService 之后：dig 在 Invoke 时立即解析
	// interfaces.ContainerService，提前调用会报 “missing type” 并 panic。
	// 导入失败只记录日志，不阻断启动（与内置技能一致）。
	must(container.Invoke(func(containerService interfaces.ContainerService) error {
		if err := service.InstallBuiltinContainerTemplates(ctx, containerService); err != nil {
			logger.Warnf(ctx, "[Container] Failed to install builtin container templates: %v", err)
		}
		return nil
	}))
	must(container.Provide(service.NewLLMService))
	must(container.Provide(service.NewAISummaryService))
	must(container.Provide(service.NewFileContentService))
	// 导出/安装文件格式版本注册表（script.json / workflow.json 顶层的 version）。
	// 新增一个版本 = 新写一个 exportcodec 子包 + 这里多 Register 一行，
	// handler 侧只做 exportCodecs.Get(version)，不需要任何 switch version。
	// Codec 实现直接持有 WorkflowService（写侧按主键生成导出 payload，安装侧 upsert
	// workflow/script 行）、container/template/default（安装侧 upsert 容器资产）与 git 提交身份
	// （写侧落盘后自行提交目录改动，见 utils.CommitDirChanges）。
	must(container.Provide(func(cfg *config.Config, workflowService interfaces.WorkflowService, containerService interfaces.ContainerService) *exportcodec.Registry {
		reg := exportcodec.NewRegistry()
		gitUser, gitEmail := config.ResolveGitIdentity(cfg)
		reg.Register(exportcodecv1.NewCodec(workflowService, containerService, utils.GitIdentity{Name: gitUser, Email: gitEmail}))
		return reg
	}))
	must(container.Provide(
		dagruntime.NewNodeCompletionCoordinator,
		dig.As(new(event.Handler)),
		dig.Group("event_handlers"),
	))

	// must(container.Provide(service.NewTraceService))
	// must(container.Provide(service.NewAuthService))
	// must(container.Provide(service.NewRSSSourceService))

	// HTTP handlers layer
	logger.Debugf(ctx, "[Container] Registering HTTP handlers...")
	// must(container.Provide(handler.NewTimelineHandler))
	// // must(container.Provide(handler.NewParserCallbackHandler))
	// must(container.Provide(handler.NewArticleHandler))
	// must(container.Provide(handler.NewArticleTranslationHandler))
	// must(container.Provide(handler.NewArticleAudioHandler))
	// must(container.Provide(handler.NewEntityHandler))
	// must(container.Provide(handler.NewTopicHandler))
	// must(container.Provide(handler.NewTopicArticleHandler))
	// must(container.Provide(handler.NewEntityTranslationHandler))
	// must(container.Provide(handler.NewArticleEntityHandler))
	must(container.Provide(handler.NewAuthHandler))
	must(container.Provide(handler.NewProjectHandler))
	must(container.Provide(handler.NewDataHandler))
	must(container.Provide(handler.NewStoreHandler))
	must(container.Provide(handler.NewContainerHandler))
	must(container.Provide(handler.NewAnalysisHandler))
	must(container.Provide(handler.NewWorkflowHandler))
	must(container.Provide(handler.NewGitHandler))
	must(container.Provide(handler.NewSettingHandler))
	must(container.Provide(handler.NewConfigHandler))
	must(container.Provide(handler.NewUploadHandler))
	must(container.Provide(handler.NewFileHandler))
	must(container.Provide(handler.NewProxyHandler))
	must(container.Provide(realtime.NewHub))
	// ui_action 的推送出口：把 Agent 的 UI 动作推给当前用户的在线前端。
	//
	// 位置同样是硬约束：它依赖 *realtime.Hub，而 dig 的 Provide 虽然惰性，但
	// buildAgentTools（依赖 UIActionPusher）在本文件后面才被 Invoke —— 只要本句写在
	// Provide(realtime.NewHub) 之后即可解析成功。注意别挪到 Hub 注册之前。
	must(container.Provide(func(hub *realtime.Hub) runtimecontext.UIActionPusher {
		return manager.NewUIActionPusher(hub)
	}))
	// 回填 ContainerManager 的实时推送出口：容器创建 / 删除时向所有在线客户端广播
	// 「队列状态变化」，用于刷新前端 ContainerQueueMonitor。
	//
	// 位置是硬约束：dig 的 Invoke 会**立即**解析依赖，所以必须写在
	// Provide(realtime.NewHub) 之后；挪到前面就会报 “missing type: *realtime.Hub”
	// （这就是之前 startup panic 的原因）。
	//
	// 用 Invoke 回填而不是给 NewContainerManager 加构造参数，是为了让
	// 「创建 Manager」不被「注册 Hub」的位置绑定 —— 否则以后有人调整顺序又会被绊到。
	must(container.Invoke(func(mgr *manager.ContainerManager, hub *realtime.Hub) {
		mgr.SetHub(hub)
	}))
	// 运行时就绪（waitEndpoint 连通）后广播 component.invoke，
	// 前端 runtime-status 收到后重拉 /container/runtime/info，无需轮询。
	// 同样必须在 Provide(realtime.NewHub) 之后 Invoke。
	must(container.Invoke(func(provMgr *provision.Manager, hub *realtime.Hub) {
		provMgr.SetOnReady(func(ctx context.Context, endpoint string) {
			hub.Broadcast(map[string]any{
				"action": "component.invoke",
				"payload": map[string]any{
					"category": runtimeStatusRealtimeCategory,
					"id":       "*",
					"method":   "runtimeChanged",
					"args": map[string]any{
						"status":   "ready",
						"endpoint": endpoint,
					},
				},
			})
			logger.Infof(ctx, "[Container] runtime ready event broadcast, endpoint=%s", endpoint)
		})
	}))
	must(container.Provide(handler.NewRealtimeHandler))
	// RuntimeContextResolver：把业务 env(type,id) 解析为系统提示词 + 工作目录，
	// 供 Agent 会话（AgentHandler）使用。
	must(container.Provide(handler.NewRuntimeContextResolver))
	must(container.Provide(handler.NewAISummaryHandler))
	must(container.Provide(handler.NewAgentHandler))
	// must(container.Provide(handler.NewTraceHandler))

	// must(container.Provide(grpcserver.NewTraceServer))
	// must(container.Provide(grpcserver.NewArticleServer))
	// must(container.Provide(grpcserver.NewServer))
	logger.Debugf(ctx, "[Container] Registering task enqueuer...")
	redisAvailable := os.Getenv("REDIS_ADDR") != ""
	if redisAvailable {
		// 当有人需要 *TaskEnqueuer  时，请调用 NewAsyncqClient() 创建
		// 遵循依赖倒置原则
		// 不要依赖 client 而依赖 TaskEnqueuer task interfaces.TaskEnqueuer
		must(container.Provide(router.NewAsyncqClient, dig.As(new(interfaces.TaskEnqueuer))))
		must(container.Provide(router.NewAsynqServer))
	} else {
		syncExec := router.NewSyncTaskExecutor()
		must(container.Provide(func() interfaces.TaskEnqueuer { return syncExec }))
		must(container.Provide(func() *router.SyncTaskExecutor { return syncExec }))
	}

	// Router configuration
	logger.Debugf(ctx, "[Container] Registering router and starting task server...")
	must(container.Provide(router.NewRouter))
	if redisAvailable {
		must(container.Invoke(router.RunAsynqServer))
	} else {
		must(container.Invoke(router.RegisterSyncHandlers))
	}
	must(container.Invoke(func(mgr *manager.ContainerManager, reg *containerruntime.Registry) {
		for _, rt := range reg.List() {
			rt.SetEventHandler(mgr)
		}
	}))

	// Startup runtime reconciler
	must(container.Invoke(func(mgr *manager.ContainerManager) {
		mgr.RunRuntimeReconciler(context.Background(), 600*time.Second)
	}))
	// Startup event handlers
	must(container.Invoke(func(bus event.Bus, in eventHandlerGroupIn) {
		for _, h := range in.Handlers {
			bus.Subscribe(h)
		}
	}))

	// Startup agent task recovery：重启后重建运行态（见 design.md 第 6 / 19 节）。
	// 先确保 ChatService 已构造：它在构造函数里注册任务终态回调（会话轮次收尾），
	// 同时绑定到子 Agent 轮次执行器。dig 是懒加载的，若不显式 Invoke，Recover 先把
	// running 任务置为 failed 时 onTaskFinished 尚未注册，会话 CurrentTaskID /
	// 错误消息就不会被清理。
	must(container.Invoke(func(runner *agentservice.SubAgentTurnRunner, chat *agentservice.ChatService) {
		runner.BindChatService(chat)
	}))
	// Agent 实时事件流：全局只订阅一次 EventBus，按会话订阅关系路由到 WS
	// （页面通过 /agent/session/subscribe 登记会话）。
	// 必须在 Recover 之前注册：Recover 可能立即自动续跑任务并产生事件。
	must(container.Invoke(func(h *handler.AgentHandler) { h.StartEventStream() }))
	must(container.Invoke(func(svc *agentservice.AgentService) {
		if err := svc.Recover(context.Background()); err != nil {
			logger.Warnf(context.Background(), "[Container] agent task recovery failed: %v", err)
		}
	}))

	// Startup image status refresh
	// must(container.Invoke(func(cfg *config.Config, imageMgr *manager.ImageManager) {
	// 	enabled := true
	// 	if cfg != nil && cfg.Container != nil {
	// 		enabled = cfg.Container.RefreshImageStatusOnStart
	// 	}
	// 	if !enabled {
	// 		logger.Infof(context.Background(), "[Container] startup image status refresh disabled by config")
	// 		return
	// 	}

	// 	manager.RunImageStatusRefreshOnStart(imageMgr)
	// }))

	// Startup DAG recovery: a single unified entry that fetches every
	// running/stopping analysis and dispatches each to the scheduler that owns it
	// (by scheduler_mode). See dag.RecoverDag for details.
	must(container.Invoke(dag.RecoverDag))
	must(container.Invoke(manager.RunOutboxDispatcher))

	// The worker is subscribed to the event bus via dig.Group("event_handlers")
	// and acts as a pure consumer/executor for outbox request events.

	return container
}

// newSchedulerRegistry builds every DAG scheduler exactly once and registers it
// under the stable name the scheduler persists in analysis.scheduler_mode.
//
// Submit, stop and crash recovery all resolve the owning scheduler through this
// single table, so the three code paths can never disagree about who advances an
// analysis. Adding a scheduler is one Register call here plus a
// types.NormalizeSchedulerMode entry.
func newSchedulerRegistry(
	repo interfaces.AnalysisRepository,
	workflowRepo interfaces.WorkflowRepository,
	workflowService interfaces.WorkflowService,
	projectRepo interfaces.ProjectRepository,
	containerRepo interfaces.ContainerRepository,
	containerMgr *manager.ContainerManager,
	dispatcher *dagruntime.NodeDispatcher,
	fingerprinter dagruntime.NodeArtifactFingerprinter,
	runningRegistry *dagruntime.RunningRegistry,
	router *dagruntime.EventRouter,
	bus event.Bus,
	requestParser dagruntime.NodeRequestParser,
	completionHub *dagruntime.AnalysisCompletionHub,
	cfg *config.Config,
) *scheduler.Registry {
	registry := scheduler.NewRegistry()

	registry.Register(schedulerstatic.NewStaticDagOrchestrator(
		repo, workflowRepo, projectRepo, containerRepo, dispatcher, containerMgr, cfg, bus, runningRegistry, completionHub,
	))
	registry.Register(schedulerdynamic.NewDynamicDagOrchestratorV2(
		repo, workflowRepo, workflowService, containerRepo, dispatcher, fingerprinter, runningRegistry, router, bus, requestParser, completionHub,
	))
	registry.Register(schedulerdynamic2.NewDynamic2DagOrchestrator(
		repo, workflowRepo, workflowService, containerRepo, dispatcher, fingerprinter, runningRegistry, router, bus, requestParser, completionHub,
	))
	registry.Register(schedulerdataflow.NewDataflowDagOrchestratorV3(
		repo, workflowRepo, workflowService, containerRepo, containerMgr, projectRepo, dispatcher, fingerprinter, cfg, bus, router, requestParser, completionHub,
	))

	return registry
}

// gormLogLevelFromString 把 database.log_level 映射为 GORM 的日志级别。
// 取值已在 config.ResolveDatabaseLogLevel 归一化，这里只做枚举映射，
// 未覆盖的取值兜底为 Warn，避免误开 Info 刷屏。
func gormLogLevelFromString(level string) gormlogger.LogLevel {
	switch level {
	case config.DatabaseLogLevelSilent:
		return gormlogger.Silent
	case config.DatabaseLogLevelError:
		return gormlogger.Error
	case config.DatabaseLogLevelInfo:
		return gormlogger.Info
	default:
		return gormlogger.Warn
	}
}

// newGormLogger 构建 GORM 日志器。
// 级别来自 database.log_level（silent/error/warn/info，默认 warn）；
// 慢查询阈值与输出目标保持 GORM 默认（200ms，stdout）；
// 同时忽略 ErrRecordNotFound，避免内置 Profile 等“按约定查不到”的查询
// 刷出 record not found 噪音，因为调用方已经把该错误转成领域错误处理。
func newGormLogger(cfg *config.Config) gormlogger.Interface {
	return gormlogger.New(
		log.New(os.Stdout, "\r\n", log.LstdFlags),
		gormlogger.Config{
			SlowThreshold:             200 * time.Millisecond,
			LogLevel:                  gormLogLevelFromString(config.ResolveDatabaseLogLevel(cfg)),
			IgnoreRecordNotFoundError: true,
			Colorful:                  true,
		},
	)
}

func initDatabase(cfg *config.Config) (*gorm.DB, error) {
	dbCfg := cfg.Database
	if dbCfg == nil {
		dbCfg = &config.DatabaseConfig{Driver: "sqlite", SSLMode: "disable"}
	}
	driver := dbCfg.Driver
	if driver == "" {
		driver = "sqlite"
	}
	driver = strings.ToLower(driver)

	var dialector gorm.Dialector
	switch driver {
	case "postgres":
		sslMode := dbCfg.SSLMode
		if sslMode == "" {
			sslMode = "disable"
		}
		port := dbCfg.Port
		if port == "" {
			port = "5432"
		}
		gormDSN := fmt.Sprintf(
			"host=%s port=%s user=%s password=%s dbname=%s sslmode=%s TimeZone=UTC",
			dbCfg.Host,
			port,
			dbCfg.User,
			dbCfg.Password,
			dbCfg.Name,
			sslMode,
		)
		dialector = postgres.Open(gormDSN)

		logger.Infof(context.Background(), "DB Config: user=%s host=%s port=%s dbname=%s",
			dbCfg.User,
			dbCfg.Host,
			port,
			dbCfg.Name,
		)
	case "mysql":
		host := dbCfg.Host
		if host == "" {
			host = "127.0.0.1"
		}
		port := dbCfg.Port
		if port == "" {
			port = "3306"
		}
		gormDSN := fmt.Sprintf(
			"%s:%s@tcp(%s:%s)/%s?charset=utf8mb4&parseTime=True&loc=UTC",
			dbCfg.User,
			dbCfg.Password,
			host,
			port,
			dbCfg.Name,
		)
		dialector = mysql.Open(gormDSN)

		logger.Infof(context.Background(), "DB Config: driver=mysql user=%s host=%s port=%s dbname=%s",
			dbCfg.User,
			host,
			port,
			dbCfg.Name,
		)
	case "sqlite":
		dbPath := dbCfg.Path
		if dbPath == "" {
			baseDir := cfg.Storage.BaseDir
			dbPath = filepath.Join(baseDir, "db", "gobrave.db")
		}
		resolvedDBPath, err := utils.ResolveExternalPath(dbPath)
		logger.Infof(context.Background(), "Resolved SQLite DB path: %s", resolvedDBPath)
		if err != nil {
			return nil, fmt.Errorf("failed to resolve sqlite db path: %w", err)
		}
		dbPath = resolvedDBPath
		if dir := filepath.Dir(dbPath); dir != "." && dir != "" {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				return nil, fmt.Errorf("failed to create SQLite data directory %s: %w", dir, err)
			}
		}
		// sqlite_vec.Auto()
		// 必须用 file: URI 组装 DSN：直接拼接 "path?option=value" 在 Windows 上
		// 会因 '?' 不是合法文件名字符而打开失败，且驱动只识别 _pragma 形式。
		dsn := utils.BuildSQLiteDSN(dbPath,
			"busy_timeout(5000)",
			"journal_mode(WAL)",
			"foreign_keys(on)",
		)
		dialector = gormlite.Open(dsn)
		logger.Infof(context.Background(), "DB Config: driver=sqlite path=%s", dbPath)
	default:
		return nil, fmt.Errorf("unsupported database driver: %s", driver)
	}
	logger.Infof(context.Background(), "DB Config: sql_log_level=%s", config.ResolveDatabaseLogLevel(cfg))
	db, err := gorm.Open(dialector, &gorm.Config{
		NowFunc: func() time.Time {
			return time.Now().UTC()
		},
		// SQL 日志级别由 database.log_level 控制（silent/error/warn/info，默认 warn）。
		Logger: newGormLogger(cfg),
	})
	if err != nil {
		return nil, err
	}

	if driver == "sqlite" {
		sqlDB, err := db.DB()
		if err != nil {
			return nil, fmt.Errorf("failed to get underlying sql.DB: %w", err)
		}
		if err := sqlDB.Ping(); err != nil {
			return nil, fmt.Errorf("failed to ping SQLite database: %w", err)
		}
	}

	if err := db.AutoMigrate(
		// &types.Timeline{},
		// &types.Article{},
		// &types.ArticleTranslation{},
		// &types.ArticleAudio{},
		// &types.Entity{},
		// &types.Topic{},
		// &types.TopicArticle{},
		// &types.EntityTranslation{},
		// &types.ArticleEntity{},
		// &types.ArticleFeed{},
		// &types.SystemSetting{},
		&types.User{},
		// &types.Tenant{},
		&types.Project{},
		&types.UserProject{},
		&types.ProjectReport{},
		&types.Literature{},
		&types.ProjectLiterature{},
		&types.Dataset{},
		&types.ProjectDataset{},
		&types.File{},
		&types.Store{},
		&types.Script{},
		&types.Workflow{},
		&types.AnalysisWorkflow{},
		&types.AnalysisNode{},
		&types.AnalysisEdge{},
		&types.AuthToken{},
		&types.ContainerTemplateSpec{},
		&types.ContainerTemplateDefinition{},
		&types.AppSession{},
		&types.ContainerInstance{},
		&types.ContainerEvent{},
		&types.LLMSession{},
		&types.LLMConversation{},
		&types.GatewayRoute{},
		&types.OutboxEvent{},
		&types.AISummary{},
		&agenttypes.Task{},
		&agenttypes.PermissionRequest{},
		&agenttypes.QuestionRequest{},
		&agenttypes.Session{},
		&agenttypes.Message{},
		&agenttypes.SessionSummary{},
		&agenttypes.File{},
		// Agent 计划（跨会话共享的步骤树）：计划头 + 节点（一行一个）。
		&agenttypes.AgentPlan{},
		&agenttypes.PlanItem{},
		&agenttypes.Memory{},
		&agenttypes.Profile{},
	// &types.Trace{},
	// &types.RSSSource{},
	); err != nil {
		return nil, fmt.Errorf("failed to auto migrate tables: %w", err)
	}

	// 旧版本把镜像单独存在 go_container_image，绑定行只保存 image_id；
	// 现在镜像名与拉取策略直接存在绑定行上，这里做一次性数据迁移并删除旧结构。
	if err := migrateLegacyContainerImages(db); err != nil {
		return nil, fmt.Errorf("failed to migrate legacy container images: %w", err)
	}

	// if err := migratePipelineComponentsContainerIDType(db, driver); err != nil {
	// 	return nil, fmt.Errorf("failed to migrate pipeline_components.container_id type: %w", err)
	// }

	// Get underlying SQL DB object
	sqlDB, err := db.DB()
	if err != nil {
		return nil, err
	}

	// Configure connection pool parameters
	if driver == "sqlite" {
		// SQLite only supports one concurrent writer even in WAL mode.
		// Limiting to a single open connection serialises all DB access and
		// prevents "database is locked" errors from concurrent goroutines.
		sqlDB.SetMaxOpenConns(1)
	} else {
		sqlDB.SetMaxIdleConns(10)
	}
	sqlDB.SetConnMaxLifetime(time.Duration(10) * time.Minute)

	return db, nil
}

// func migratePipelineComponentsContainerIDType(db *gorm.DB, driver string) error {
// 	columnTypes, err := db.Migrator().ColumnTypes(&types.Script{})
// 	if err == nil {
// 		for _, col := range columnTypes {
// 			if !strings.EqualFold(col.Name(), "container_id") {
// 				continue
// 			}
// 			dbType := strings.ToUpper(strings.TrimSpace(col.DatabaseTypeName()))
// 			if strings.Contains(dbType, "BIGINT") {
// 				return nil
// 			}
// 			break
// 		}
// 	}

// 	if driver == "mysql" {
// 		if err := db.Exec(`UPDATE pipeline_components SET container_id = NULL WHERE container_id IS NOT NULL AND TRIM(container_id) <> '' AND container_id NOT REGEXP '^[0-9]+$'`).Error; err != nil {
// 			return err
// 		}
// 		if err := db.Exec(`UPDATE pipeline_components SET container_id = NULL WHERE TRIM(container_id) = ''`).Error; err != nil {
// 			return err
// 		}
// 		if err := db.Exec(`ALTER TABLE pipeline_components MODIFY COLUMN container_id BIGINT NULL`).Error; err != nil {
// 			return err
// 		}
// 		return nil
// 	}

// 	if driver == "postgres" {
// 		if err := db.Exec(`UPDATE pipeline_components SET container_id = NULL WHERE container_id IS NOT NULL AND btrim(container_id) <> '' AND btrim(container_id) !~ '^[0-9]+$'`).Error; err != nil {
// 			return err
// 		}
// 		if err := db.Exec(`UPDATE pipeline_components SET container_id = NULL WHERE btrim(container_id) = ''`).Error; err != nil {
// 			return err
// 		}
// 		if err := db.Exec(`
// 			ALTER TABLE pipeline_components
// 			ALTER COLUMN container_id TYPE BIGINT USING NULLIF(btrim(container_id), '')::BIGINT
// 		`).Error; err != nil {
// 			return err
// 		}
// 		return nil
// 	}

// 	// SQLite has dynamic typing; AlterColumn keeps schema metadata aligned with model declaration.
// 	return db.Migrator().AlterColumn(&types.Script{}, "ContainerID")
// }
