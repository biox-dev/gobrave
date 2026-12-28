package config

import (
	"context"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/biox-dev/gobrave/internal/logger"
	"github.com/biox-dev/gobrave/internal/types"
	"github.com/biox-dev/gobrave/internal/utils"
	"github.com/goccy/go-yaml"
)

// CLIFlags holds command-line arguments that can override config.yml values.
type CLIFlags struct {
	ConfigPath     string // --config, config file path
	Port           int    // --port, server port
	Host           string // --host, server host
	LogPath        string // --log-path, server log path
	LogLevel       string // --log-level, log level (debug/info/warn/error/fatal)
	GinMode        string // --gin-mode, gin run mode (debug/release/test)
	DBDriver       string // --db-driver, database driver (sqlite/postgres)
	DBHost         string // --db-host, database host
	DBPort         string // --db-port, database port
	DBUser         string // --db-user, database user
	DBPassword     string // --db-password, database password
	DBName         string // --db-name, database name
	DBPath         string // --db-path, sqlite database file path
	DBSSLMode      string // --db-ssl-mode, database ssl mode
	DefaultRuntime string // --default-runtime, default container runtime (docker/k8s/k3s)
	BaseDir        string // --base-dir, storage base directory

	// disableRegistration points to a bool set by --disable-registration.
	// nil means the flag was not provided on the command line.
	disableRegistration *bool
}

// DisableRegistrationSet reports whether --disable-registration was explicitly
// provided on the command line and returns its value.
func (f *CLIFlags) DisableRegistrationSet() (value bool, ok bool) {
	if f.disableRegistration == nil {
		return false, false
	}
	return *f.disableRegistration, true
}

// cliFlags holds the parsed command-line overrides.
// Set via SetCLIFlags before LoadConfig is called.
var cliFlags *CLIFlags

// SetCLIFlags sets the CLI overrides to be applied by LoadConfig.
// Call this before LoadConfig is invoked (e.g. in main.go).
func SetCLIFlags(f *CLIFlags) {
	cliFlags = f
}

// ParseCLIFlags parses command-line flags into a CLIFlags struct.
// It does NOT call flag.Parse() — the caller should do that.
func ParseCLIFlags() *CLIFlags {
	f := &CLIFlags{}
	flag.StringVar(&f.ConfigPath, "config", "", "Path to config.yml file")
	flag.IntVar(&f.Port, "port", 0, "Server port (overrides config.yml)")
	flag.StringVar(&f.Host, "host", "", "Server host (overrides config.yml)")
	flag.StringVar(&f.LogPath, "log-path", "", "Server log path (overrides config.yml)")
	flag.StringVar(&f.LogLevel, "log-level", "", "Log level: debug, info, warn, error, fatal (overrides config.yml)")
	flag.StringVar(&f.GinMode, "gin-mode", "", "Gin run mode: debug, release, test (overrides config.yml)")
	flag.StringVar(&f.DBDriver, "db-driver", "", "Database driver: sqlite or postgres")
	flag.StringVar(&f.DBHost, "db-host", "", "Database host")
	flag.StringVar(&f.DBPort, "db-port", "", "Database port")
	flag.StringVar(&f.DBUser, "db-user", "", "Database user")
	flag.StringVar(&f.DBPassword, "db-password", "", "Database password")
	flag.StringVar(&f.DBName, "db-name", "", "Database name")
	flag.StringVar(&f.DBPath, "db-path", "", "SQLite database file path")
	flag.StringVar(&f.DBSSLMode, "db-ssl-mode", "", "Database SSL mode")
	flag.StringVar(&f.DefaultRuntime, "default-runtime", "", "Default container runtime: docker, k8s, k3s")
	flag.StringVar(&f.BaseDir, "base-dir", "", "Storage base directory (overrides config.yml)")
	flag.Func("disable-registration", "Disable user registration (true/false)", func(s string) error {
		v, err := strconv.ParseBool(s)
		if err != nil {
			return fmt.Errorf("invalid boolean value %q for --disable-registration: %v", s, err)
		}
		f.disableRegistration = &v
		return nil
	})
	return f
}

type Config struct {
	Server      *ServerConfig    `yaml:"server"   json:"server"`
	Database    *DatabaseConfig  `yaml:"database" json:"database"`
	Proxy       *ProxyConfig     `yaml:"proxy"    json:"proxy"`
	Route       *RouteConfig     `yaml:"route"    json:"route"`
	Storage     *StorageConfig   `yaml:"storage"  json:"storage"`
	Git         *GitConfig       `yaml:"git"      json:"git"`
	Realtime    *RealtimeConfig  `yaml:"realtime" json:"realtime"`
	LLM         *LLMConfig       `yaml:"llm" json:"llm"`
	Agent       *AgentConfig     `yaml:"agent" json:"agent"`
	MCP         *MCPConfig       `yaml:"mcp" json:"mcp"`
	Container   *ContainerConfig `yaml:"container" json:"container"`
	Scheduler   *SchedulerConfig `yaml:"scheduler" json:"scheduler"`
	DebugConfig *DebugConfig     `yaml:"debug" json:"debug"`
	User        *UserConfig      `yaml:"user"  json:"user"`
	Log         *LogConfig       `yaml:"log"   json:"log"`
}

// SchedulerConfig 是 DAG 调度器的统一配置。
type SchedulerConfig struct {
	// Default 是新建分析未显式指定调度器时使用的默认调度器。
	// 合法取值：dag / dynamic / dynamic2 / dataflow。
	// 空值或非法值回退 DefaultSchedulerMode（dynamic2，即
	// internal/dag/scheduler/dynamic2）。
	Default string `yaml:"default" json:"default"`
}

// DefaultSchedulerMode 是 scheduler.default 未配置时的默认调度器。
// 指向 internal/dag/scheduler/dynamic2。
const DefaultSchedulerMode = types.SchedulerModeDynamic2

// DefaultSchedulerConfig 返回 scheduler 段在代码中的默认配置。
func DefaultSchedulerConfig() *SchedulerConfig {
	return &SchedulerConfig{Default: DefaultSchedulerMode}
}

// NormalizeDefaultSchedulerMode 归一化 scheduler.default 的取值。
//
// 与 types.NormalizeSchedulerMode 共用 types.ParseSchedulerMode 的同一张名称表，
// 但两者用途和兜底语义不同：
//   - 这里用于「配置项校验」：空值回退 DefaultSchedulerMode（新建分析的默认调度器），
//     非法值返回错误；且只接受规范名，不接受历史别名，避免默认值被意外配给旧调度器。
//   - types.NormalizeSchedulerMode 用于「已持久化行的归属判定」：空值/未知值回退静态图调度器。
func NormalizeDefaultSchedulerMode(mode string) (string, error) {
	v := strings.ToLower(strings.TrimSpace(mode))
	if v == "" {
		return DefaultSchedulerMode, nil
	}
	canonical, ok := types.ParseSchedulerMode(v)
	// canonical != v 说明输入是历史别名（如 dynamic_v2 → dynamic），配置项不接受。
	if !ok || canonical != v {
		return "", fmt.Errorf("unsupported scheduler.default %q, expected one of %s, %s, %s, %s",
			mode, types.SchedulerModeDag, types.SchedulerModeDynamic, types.SchedulerModeDynamic2, types.SchedulerModeDataflow)
	}
	return canonical, nil
}

// ResolveDefaultSchedulerMode 返回新建分析使用的默认调度器：
// scheduler.default 优先；未配置或非法值时回退 DefaultSchedulerMode（dynamic2）。
func ResolveDefaultSchedulerMode(cfg *Config) string {
	if cfg == nil || cfg.Scheduler == nil {
		return DefaultSchedulerMode
	}
	mode, err := NormalizeDefaultSchedulerMode(cfg.Scheduler.Default)
	if err != nil {
		return DefaultSchedulerMode
	}
	return mode
}

// DebugConfig 调试开关。
type DebugConfig struct {
	// EnableDagOrchestrator 为 true 时，提交分析会把编排器入参写入调试目录。
	EnableDagOrchestrator bool `yaml:"enable_dag_orchestrator" json:"enable_dag_orchestrator"`
}

// LogConfig 控制进程日志的级别与输出方式。
// 它的取值最终由 logger.Configure 应用，因此修改后无需改动日志代码。
type LogConfig struct {
	// Level 日志级别：trace/debug/info/warn/error/fatal/panic。默认 info。
	// 需要开启 debug 模式时将其设为 debug 即可。
	Level string `yaml:"level" json:"level"`
	// Path 日志文件路径；为空时使用默认路径 logs/app.log。
	Path string `yaml:"path" json:"path"`
	// Color 颜色模式：auto（默认，仅终端着色）/always/never。
	Color string `yaml:"color" json:"color"`
	// Output 输出去向：auto（默认，stdout + 文件）/file（仅文件）/stdout（仅标准输出）。
	// 无控制台的 GUI 进程（如桌面端打包版）应设为 file。
	Output string `yaml:"output" json:"output"`
	// LLMRequests 是否打印 LLM 原始 API 请求（含 prompt / 历史 / 工具定义）。
	// 需要同时把 Level 设为 debug 才会生效，默认关闭。
	LLMRequests bool `yaml:"llm_requests" json:"llm_requests"`
}

// DefaultLogConfig 返回 log 段在代码中的默认配置。
func DefaultLogConfig() *LogConfig {
	return &LogConfig{Level: "info", Color: "auto", Output: "auto"}
}

type UserConfig struct {
	DisableRegistration bool   `yaml:"disable_registration" json:"disable_registration"`
	JWTSecret           string `yaml:"jwt_secret" json:"jwt_secret"`
}

type LLMConfig struct {
	CLIURL      string             `yaml:"cli_url" json:"cli_url"`
	Model       string             `yaml:"model" json:"model"`
	GitHubToken string             `yaml:"github_token" json:"github_token"`
	Provider    *LLMProviderConfig `yaml:"provider" json:"provider"`
}

type LLMProviderConfig struct {
	Type        string `yaml:"type" json:"type"`
	BaseURL     string `yaml:"base_url" json:"base_url"`
	APIKey      string `yaml:"api_key" json:"api_key"`
	BearerToken string `yaml:"bearer_token" json:"bearer_token"`
}

// AgentConfig 是 AI Agent 调用框架的配置。
// 用于灵活切换第三方 Agent（claude_code / codex / copilot）以及后续自研 Agent。
type AgentConfig struct {
	// Providers 是「模型提供商」配置表，key 为模型名（与 Profile.Model 对应）。
	// 一次请求使用的模型由 Profile.Model 指定，据此在此表中查找 base_url / api_key 等 LLM 配置。
	Providers map[string]ModelProviderConfig `yaml:"providers" json:"providers"`

	// OverwriteBuiltinSkills 控制启动时把内置技能落盘时，是否覆盖已存在的 SKILL.md。
	//
	// nil（未配置）/ true：覆盖写入，保证 $BaseDir/.skills 下的内置技能与二进制内置版本一致（历史行为）。
	// false：仅在文件缺失时写入；已存在的同名 SKILL.md 保留用户改动，不再随启动被覆盖
	// （内置技能升级后也不会自动同步，需要手动删除对应目录或改回 true）。
	OverwriteBuiltinSkills *bool `yaml:"overwrite_builtin_skills" json:"overwrite_builtin_skills"`

	// OverwriteBuiltinProfile 控制启动时同步内置 Profile 时，是否覆盖数据库中已存在的记录。
	//
	// nil（未配置）/ true：用代码内置的 Profile 定义覆盖已存在的内置 Profile（含
	// builtin/prompts/*.md 的 system_prompt 与名称 / 技能 / 工具 / 模型等字段），
	// 保证升级后自动生效（历史行为）。
	// false：已存在的内置 Profile 保持原样、不再更新，仅创建数据库中缺失的记录。
	OverwriteBuiltinProfile *bool `yaml:"overwrite_builtin_profile" json:"overwrite_builtin_profile"`

	// Compaction 是跨轮会话历史压缩配置。
	Compaction AgentCompactionConfig `yaml:"compaction" json:"compaction"`

	// History 是跨轮会话历史的裁剪配置：只影响「发给模型的历史」，
	// agent_messages 原文、前端时间线与恢复执行都不受影响。
	History AgentHistoryConfig `yaml:"history" json:"history"`
}

// DefaultToolResultMaxRunes 是 agent.history.tool_result_max_runes 的默认值：
// 历史中单条工具结果超过该长度时保留首尾、省略中间，避免反复回放旧轮次的
// 大段工具输出消耗 token。
const DefaultToolResultMaxRunes = 2000

// newIntPtr 返回指向给定 int 的指针，用于区分「未配置」与显式零值。
func newIntPtr(v int) *int { return &v }

// AgentHistoryConfig 控制跨轮会话历史发给模型时的裁剪。
type AgentHistoryConfig struct {
	// IncludeToolCalls 为 false 时历史中不回放工具往返（assistant(tool_calls) + tool 结果），
	// 只保留 assistant 正文。未配置时默认 true。
	IncludeToolCalls *bool `yaml:"include_tool_calls" json:"include_tool_calls"`
	// IncludeReasoning 为 true 时历史中回放思考内容（思考只随带 tool_calls 的
	// assistant 消息回传）。未配置时默认 false。
	IncludeReasoning *bool `yaml:"include_reasoning" json:"include_reasoning"`
	// ToolResultMaxRunes 是历史中单条工具结果的截断长度（保留首尾、省略中间）。
	// 未配置时默认 DefaultToolResultMaxRunes（2000）；显式 <=0 表示不截断。
	ToolResultMaxRunes *int `yaml:"tool_result_max_runes" json:"tool_result_max_runes"`
}

// ToolResultMaxRunesValue 返回历史工具结果的截断上限；未配置时默认 2000。
func (c *AgentHistoryConfig) ToolResultMaxRunesValue() int {
	if c == nil || c.ToolResultMaxRunes == nil {
		return DefaultToolResultMaxRunes
	}
	return *c.ToolResultMaxRunes
}

// IncludeToolCallsEnabled 报告历史中是否回放工具往返；未配置时默认 true。
func (c *AgentHistoryConfig) IncludeToolCallsEnabled() bool {
	if c == nil || c.IncludeToolCalls == nil {
		return true
	}
	return *c.IncludeToolCalls
}

// IncludeReasoningEnabled 报告历史中是否回放思考内容；未配置时默认 false。
func (c *AgentHistoryConfig) IncludeReasoningEnabled() bool {
	if c == nil || c.IncludeReasoning == nil {
		return false
	}
	return *c.IncludeReasoning
}

// AgentCompactionConfig 控制跨轮会话历史压缩。
//
// 压缩只影响「发给模型的历史」，agent_messages 原文始终保留。
type AgentCompactionConfig struct {
	// Enabled 为 false 时关闭自动压缩（已生成的摘要仍会继续使用）。
	// 未配置时默认开启。
	Enabled *bool `yaml:"enabled" json:"enabled"`
	// TriggerRatio 是同步压缩阈值（估算用量 / 可用预算），默认 0.85。
	TriggerRatio float64 `yaml:"trigger_ratio" json:"trigger_ratio"`
	// PreCompactRatio 是轮末异步预压缩阈值，默认 0.60，应小于 TriggerRatio。
	PreCompactRatio float64 `yaml:"pre_compact_ratio" json:"pre_compact_ratio"`
	// KeepTurns 是保留原文的最近轮数（一轮 = 一次用户输入），默认 6。
	KeepTurns int `yaml:"keep_turns" json:"keep_turns"`
	// MaxSummaryTokens 是摘要输出的最大 token 数，默认 1024。
	MaxSummaryTokens int `yaml:"max_summary_tokens" json:"max_summary_tokens"`
	// Provider / Model 是摘要调用使用的模型；为空时沿用本轮对话模型。
	Provider string `yaml:"provider" json:"provider"`
	Model    string `yaml:"model" json:"model"`
	// TimeoutSeconds 是单次摘要调用的超时，默认 90 秒。
	TimeoutSeconds int `yaml:"timeout_seconds" json:"timeout_seconds"`
}

// OverwriteBuiltinProfileEnabled 报告启动同步内置 Profile 时是否覆盖已存在的记录。
// 未配置时返回 true，保持「内置 Profile 以代码为准」的历史行为。
func (c *AgentConfig) OverwriteBuiltinProfileEnabled() bool {
	if c == nil || c.OverwriteBuiltinProfile == nil {
		return true
	}
	return *c.OverwriteBuiltinProfile
}

// ResolveOverwriteBuiltinProfile 返回当前配置下启动同步内置 Profile 时是否覆盖已存在的记录。
func ResolveOverwriteBuiltinProfile(cfg *Config) bool {
	if cfg == nil {
		return true
	}
	return cfg.Agent.OverwriteBuiltinProfileEnabled()
}

// OverwriteBuiltinSkillsEnabled 报告启动时是否覆盖已存在的内置技能文件。
// 未配置时返回 true，保持「内置技能以代码为准」的历史行为。
func (c *AgentConfig) OverwriteBuiltinSkillsEnabled() bool {
	if c == nil || c.OverwriteBuiltinSkills == nil {
		return true
	}
	return *c.OverwriteBuiltinSkills
}

// ResolveOverwriteBuiltinSkills 返回当前配置下启动时是否覆盖已存在的内置技能文件。
func ResolveOverwriteBuiltinSkills(cfg *Config) bool {
	if cfg == nil {
		return true
	}
	return cfg.Agent.OverwriteBuiltinSkillsEnabled()
}

// ModelProviderConfig 描述一个「模型提供商」的连接配置（base_url / api_key / 类型等）。
// 与具体 Agent 无关，可被多个 Agent 共享。
//
// Provider 是模型厂商类型（openai / anthropic / deepseek / gemini …），
// APIModel 是发给厂商的真实模型名（为空时回退 ModelID）。
// ContextWindow / DefaultMaxTokens / CanReason / SupportsAttachments 是模型能力元信息，
// 供 Agent 类库替代内置模型表。其余可选参数（如 bearer_token、wire_api）仍放在 Extra 中。
type ModelProviderConfig struct {
	// ModelID 是模型标识（配置表的 key），与 API 模型名分离。
	ModelID string `yaml:"model_id" json:"model_id"`
	BaseURL string `yaml:"base_url" json:"base_url"`
	APIKey  string `yaml:"api_key" json:"api_key"`

	// Provider 是模型厂商类型（openai / anthropic / deepseek / gemini …）。
	Provider string `yaml:"provider" json:"provider"`
	// APIModel 是发给厂商的真实模型名；为空时回退 ModelID。
	APIModel string `yaml:"api_model" json:"api_model"`
	// Name 是模型展示名（供前端 / TUI 显示）；为空时回退 ModelID。
	Name string `yaml:"name" json:"name"`

	// ContextWindow 模型上下文窗口（token）；0 表示未知。
	ContextWindow int64 `yaml:"context_window" json:"context_window"`
	// DefaultMaxTokens 模型默认最大输出 token；0 表示未知。
	DefaultMaxTokens int64 `yaml:"default_max_tokens" json:"default_max_tokens"`
	// CanReason 表示模型支持推理 / 思考过程。
	CanReason bool `yaml:"can_reason" json:"can_reason"`
	// SupportsAttachments 表示模型支持图片等附件。
	SupportsAttachments bool `yaml:"supports_attachments" json:"supports_attachments"`

	// CostPer1MIn / CostPer1MOut 是每百万输入 / 输出 token 的价格（美元）。
	// 仅用于会话费用统计与 TUI 展示，不参与请求。
	CostPer1MIn  float64 `yaml:"cost_per_1m_in" json:"cost_per_1m_in"`
	CostPer1MOut float64 `yaml:"cost_per_1m_out" json:"cost_per_1m_out"`
	// CostPer1MInCached / CostPer1MOutCached 是命中缓存的输入 / 输出价格。
	CostPer1MInCached  float64 `yaml:"cost_per_1m_in_cached" json:"cost_per_1m_in_cached"`
	CostPer1MOutCached float64 `yaml:"cost_per_1m_out_cached" json:"cost_per_1m_out_cached"`

	// ReasoningEffort 推理强度（openai 系 low / medium / high），空表示不指定。
	ReasoningEffort string `yaml:"reasoning_effort" json:"reasoning_effort"`

	Extra map[string]string `yaml:"extra" json:"extra"`
}

type RealtimeConfig struct {
	Transport             string `yaml:"transport" json:"transport"`
	MaxConnectionsPerUser int    `yaml:"max_connections_per_user" json:"max_connections_per_user"`
	AckTimeoutSeconds     int    `yaml:"ack_timeout_seconds" json:"ack_timeout_seconds"`
	AckMaxRetries         int    `yaml:"ack_max_retries" json:"ack_max_retries"`
}

type ContainerConfig struct {
	Kubernetes *KubernetesRuntimeConfig `yaml:"kubernetes" json:"kubernetes"`
	Docker     *DockerRuntimeConfig     `yaml:"docker" json:"docker"`
	// Runtimes is the list of container runtimes to register at startup.
	// e.g. [docker, k8s]. Each entry is normalized via normalizeContainerRuntime.
	Runtimes []string `yaml:"runtimes" json:"runtimes"`
	// DefaultRuntime is the runtime used when no specific runtime is selected.
	// Falls back to the first entry in Runtimes, then "docker".
	DefaultRuntime string `yaml:"default_runtime" json:"default_runtime"`
	// RefreshImageStatusOnStart           bool   `yaml:"refresh_image_status_on_start" json:"refresh_image_status_on_start"`
	RecoverRunningDagOnStart            bool   `yaml:"recover_running_dag_on_start" json:"recover_running_dag_on_start"`
	CleanupDagNodeContainersBeforeStart bool   `yaml:"cleanup_dag_node_containers_before_start" json:"cleanup_dag_node_containers_before_start"`
	DeleteContainerOnNodeSuccess        bool   `yaml:"delete_container_on_node_success" json:"delete_container_on_node_success"`
	DagNodeCleanupOnFailed              string `yaml:"dag_node_cleanup_on_failed" json:"dag_node_cleanup_on_failed"`
	DagNodeCleanupOnDagFinished         string `yaml:"dag_node_cleanup_on_dag_finished" json:"dag_node_cleanup_on_dag_finished"`
	// CreateQueueMaxConcurrency limits how many containers can be created concurrently.
	CreateQueueMaxConcurrency int `yaml:"create_queue_max_concurrency" json:"create_queue_max_concurrency"`
	// CreateQueueMaxPending limits how many creation requests can wait in the queue.
	CreateQueueMaxPending int `yaml:"create_queue_max_pending" json:"create_queue_max_pending"`
	// TerminalSessionTTLMinutes 是终端会话的空闲上限：空闲超过该时长即回收容器并删除记录。
	// <=0 使用默认 120 分钟。设置为很大的值时，只有显式删除 / 容器消失才会回收。
	TerminalSessionTTLMinutes int `yaml:"terminal_session_ttl_minutes" json:"terminal_session_ttl_minutes"`
	// TerminalMaxSessionsPerUser 是单用户同时存在的终端会话上限；<=0 使用默认 4。
	TerminalMaxSessionsPerUser int `yaml:"terminal_max_sessions_per_user" json:"terminal_max_sessions_per_user"`
	// TerminalBufferDir 是滚动缓冲落盘目录；留空使用 <storage.base_dir>/terminal_sessions。
	TerminalBufferDir string `yaml:"terminal_buffer_dir" json:"terminal_buffer_dir"`
	// TerminalBufferKB 是单个会话滚动缓冲的上限（KB）；<=0 使用默认 1024。
	TerminalBufferKB int `yaml:"terminal_buffer_kb" json:"terminal_buffer_kb"`

	// BashExecutionMode 决定 bash 工具的实际执行位置：host（宿主机，默认）或 container（容器）。
	// 该开关只影响执行位置，Agent 对此无感知（工具参数不变）。
	BashExecutionMode string `yaml:"bash_execution_mode" json:"bash_execution_mode"`
	// BashContainerTemplateID 是 container 模式下 bash 工具使用的容器模板 ID。
	// <=0 时使用 DefaultBashContainerTemplateID。
	// ,string 让 JSON 同时接受字符串与数字：int64 主键超出 JS 安全整数范围，
	// 前端以字符串传递，不加该标记会报 cannot unmarshal string into int64。
	BashContainerTemplateID int64 `yaml:"bash_container_template_id" json:"bash_container_template_id,string"`

	// NetworkMode 决定应用容器端口的可达方式（container.network_mode）。
	//
	// 默认 container_ip：gobrave 直接访问容器 IP（docker0 / k8s Pod IP），
	// 不占用宿主机端口；适用于 Linux、Docker Desktop 等能与 daemon 共享网络的主机。
	//
	// host_port：容器端口随机发布到宿主机（-p 0.0.0.0:<random>:<port>），
	// gobrave 通过 宿主机地址 + 随机端口 访问；多实例不会端口冲突。
	// 用于「gobrave 无法路由容器 IP」的场景，典型是 Windows + WSL2 自管 dockerd
	// （容器 IP 在发行版内的 docker0 网桥上，Windows 不可路由）。
	//
	// 默认 container_ip；Windows 桌面端（config.LoadOptions{Desktop: true}）
	// 默认 host_port。config.yml 中显式声明的取值始终优先。
	NetworkMode string `yaml:"network_mode" json:"network_mode"`

	// BaseURL 是容器反向代理服务（container proxy）的上游地址
	// （container.base_url）。
	//
	// 外部路由注册（traefik / k8s-ingress）把应用流量转发到这里，由容器代理
	// 再按容器 IP 转发给具体应用；桌面端则是本地反代的目标。
	//
	// 为空时回退 DefaultContainerBaseURL。历史上它位于 proxy.container，
	// 现在收敛到 container 段，因为它是容器能力的一部分，而非出站 HTTP 代理。
	BaseURL string `yaml:"base_url" json:"base_url"`

	// ProxyEnabled 控制是否向容器注入出站代理环境变量
	// （http_proxy / https_proxy / no_proxy，取值来自 proxy 段）。
	//
	// 默认 false：proxy 段仍用于服务端自身出站请求（git clone/fetch/push、
	// agent fetch 等），但容器保持模板 / 项目自身的 env，不注入代理。
	// 设为 true 时，容器创建阶段才调用 applyProxyEnv 注入非空的 proxy 取值。
	ProxyEnabled bool `yaml:"proxy_enabled" json:"proxy_enabled"`
}

// 容器代理上游的默认地址：为空或非法时使用。
const DefaultContainerBaseURL = "http://localhost:8089"

// 容器端口访问模式。
const (
	// ContainerNetworkModeContainerIP 直接访问容器 IP，不发布宿主机端口（默认）。
	ContainerNetworkModeContainerIP = "container_ip"
	// ContainerNetworkModeHostPort 随机发布到宿主机端口，经宿主机地址访问。
	ContainerNetworkModeHostPort = "host_port"
)

// NormalizeContainerNetworkMode 归一化容器网络模式：空值回退 container_ip，非法值报错。
func NormalizeContainerNetworkMode(mode string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "", ContainerNetworkModeContainerIP:
		return ContainerNetworkModeContainerIP, nil
	case ContainerNetworkModeHostPort:
		return ContainerNetworkModeHostPort, nil
	default:
		return "", fmt.Errorf("unsupported container.network_mode %q, expected one of %s, %s", mode, ContainerNetworkModeContainerIP, ContainerNetworkModeHostPort)
	}
}

// ResolveContainerNetworkMode 返回生效的容器网络模式（未配置或非法值一律回退默认）。
func ResolveContainerNetworkMode(cfg *Config) string {
	if cfg == nil || cfg.Container == nil {
		return ContainerNetworkModeContainerIP
	}
	mode, err := NormalizeContainerNetworkMode(cfg.Container.NetworkMode)
	if err != nil {
		return ContainerNetworkModeContainerIP
	}
	return mode
}

// ResolveContainerBaseURL 返回容器反向代理服务的上游地址
// （container.base_url）；未配置时回退 DefaultContainerBaseURL。
func ResolveContainerBaseURL(cfg *Config) string {
	if cfg == nil || cfg.Container == nil {
		return DefaultContainerBaseURL
	}
	if v := strings.TrimSpace(cfg.Container.BaseURL); v != "" {
		return v
	}
	return DefaultContainerBaseURL
}

// bash 工具的执行模式。
const (
	// BashExecutionModeHost 表示 bash 工具在宿主机上执行命令。
	BashExecutionModeHost = "host"
	// BashExecutionModeContainer 表示 bash 工具在容器模板终端中执行命令。
	BashExecutionModeContainer = "container"
)

// DefaultBashContainerTemplateID 是 container 模式下 bash 工具默认使用的容器模板 ID。
// 取值即内置 ubuntu 模板（builtin/container_templates/ubuntu.json）的 definition 主键。
const DefaultBashContainerTemplateID int64 = 2112483278714834944

// ResolveBashContainerTemplateID 返回 container 模式下默认使用的容器模板 ID。
//
// 配置显式指定（>0）时以配置为准；未配置（cfg 为 nil / container 段为空 / <=0）时
// 回退 DefaultBashContainerTemplateID。会话创建与 container 模式 bash 共用该默认值。
func ResolveBashContainerTemplateID(cfg *Config) int64 {
	if cfg != nil && cfg.Container != nil && cfg.Container.BashContainerTemplateID > 0 {
		return cfg.Container.BashContainerTemplateID
	}
	return DefaultBashContainerTemplateID
}

// NormalizeBashExecutionMode 归一化 bash 执行模式：空值回退 host，非法值报错。
func NormalizeBashExecutionMode(mode string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "", BashExecutionModeHost:
		return BashExecutionModeHost, nil
	case BashExecutionModeContainer:
		return BashExecutionModeContainer, nil
	default:
		return "", fmt.Errorf("unsupported bash_execution_mode %q, expected one of %s, %s", mode, BashExecutionModeHost, BashExecutionModeContainer)
	}
}

type KubernetesRuntimeConfig struct {
	Namespace  string `yaml:"namespace" json:"namespace"`
	Kubeconfig string `yaml:"kubeconfig" json:"kubeconfig"`
	InCluster  bool   `yaml:"in_cluster" json:"in_cluster"`
}

// DockerRuntimeConfig 是 docker 运行时相关配置。
type DockerRuntimeConfig struct {
	// WSLDaemon 声明 docker daemon 是否运行在 WSL2 内。
	//
	// nil（未配置）：Windows 上按照 DOCKER_HOST（tcp://…）自动推断；
	// true：强制开启，bind mount 的 Source 会从 D:\x 翻译成 /mnt/d/x；
	// false：强制关闭，Source 保持 Windows 盘符路径（Docker Desktop npipe 等）。
	WSLDaemon *bool `yaml:"wsl_daemon" json:"wsl_daemon"`

	// Provision 是 gobrave 自管运行时预置（Windows 上是 WSL 发行版，Linux 上是
	// 本机 dockerd）的配置段。
	Provision *RuntimeProvisionConfig `yaml:"provision" json:"provision"`
}

// RuntimeProvisionConfig 描述 gobrave 自管运行时预置的下载与运行参数。
//
// Enabled 与平台无关（Windows 上启动自管 WSL 发行版，Linux 上拉起本机
// dockerd）；Distro / DownloadURL 仅 Windows 实现使用；Endpoint 两端都生效。
type RuntimeProvisionConfig struct {
	// Enabled 为 true 时启用运行时预置的启动自检：每次启动尝试 Start
	// （已安装则拉起 daemon），未安装时不安装任何东西，等待 UI 安装向导。
	//
	// 与平台无关：Windows 上启动 WSL 发行版（dockerd 由其内置 systemd 管理），
	// Linux 上拉起本机 dockerd。
	//
	// 默认 false；桌面端与 Windows 上同样默认关闭，需要时通过 config.yml 显式开启。
	Enabled bool `yaml:"enabled" json:"enabled"`
	// Distro 导入到 WSL 的发行版名，默认 gobrave-ubuntu-docker。仅 Windows 生效。
	//
	// 若系统上已存在同名发行版（例如 Ubuntu），安装/启动时直接接管并启动
	// 该发行版，无需 DownloadURL、也不会重新导入。
	Distro string `yaml:"distro" json:"distro"`
	// DownloadURL rootfs 包下载地址（安装向导使用）。仅 Windows 生效；
	// 接管已存在的同名发行版时可为空。
	DownloadURL string `yaml:"download_url" json:"download_url"`
	// Endpoint 是 daemon 地址，取值形如 tcp://localhost:2375 或
	// unix:///var/run/docker.sock。
	//
	// 显式配置优先（与 Linux 实现一致）：非空时直接使用该地址，不再从运行时
	// 反推；为空时 Windows 回退 tcp://localhost:2375，Linux 回退本机 socket。
	Endpoint string `yaml:"endpoint" json:"endpoint"`
	// Detach 控制常驻 wsl.exe 会话是否脱离 gobrave 进程（仅 Windows 生效）。
	//
	// false（默认）：随 gobrave 退出（含异常退出）一起结束，发行版与其中的
	// dockerd 随之停止；true：脱离 gobrave，退出后继续运行。
	// 无论取值如何，启动都是异步的，不会阻塞 gobrave。
	Detach bool `yaml:"detach" json:"detach"`
}

// 自管运行时预置的默认值。
const (
	// DefaultProvisionDistro 默认发行版名（仅 Windows 使用）。
	DefaultProvisionDistro = "gobrave-ubuntu-docker"
)

// DefaultRuntimeProvisionConfig 返回预置段的默认配置。
func DefaultRuntimeProvisionConfig() *RuntimeProvisionConfig {
	return &RuntimeProvisionConfig{
		Distro: DefaultProvisionDistro,
	}
}

// DefaultContainerConfig 返回 container 段在代码中的默认配置。
// LoadConfig 与可视化配置共用它，保证 config.yml 缺失/缺段时的默认值一致。
func DefaultContainerConfig() *ContainerConfig {
	return &ContainerConfig{
		DefaultRuntime: "docker",
		Kubernetes:     DefaultKubernetesRuntimeConfig(),
		Docker:         &DockerRuntimeConfig{Provision: DefaultRuntimeProvisionConfig()},
		BaseURL:        DefaultContainerBaseURL,
		// RefreshImageStatusOnStart:           true,
		RecoverRunningDagOnStart:            true,
		CleanupDagNodeContainersBeforeStart: true,
		DeleteContainerOnNodeSuccess:        true,
		DagNodeCleanupOnFailed:              "stop",
		DagNodeCleanupOnDagFinished:         "delete",
		CreateQueueMaxConcurrency:           3,
		CreateQueueMaxPending:               50,
		// 持久会话空闲上限 / 单用户配额 / 滚动缓冲。
		TerminalSessionTTLMinutes:  120,
		TerminalMaxSessionsPerUser: 4,
		TerminalBufferKB:           1024,
		// bash 工具默认在宿主机执行；切换为 container 时使用内置模板 ID。
		BashExecutionMode:       BashExecutionModeHost,
		BashContainerTemplateID: DefaultBashContainerTemplateID,
	}
}

// DefaultKubernetesRuntimeConfig 返回 kubernetes 段的默认配置。
func DefaultKubernetesRuntimeConfig() *KubernetesRuntimeConfig {
	return &KubernetesRuntimeConfig{Namespace: "default"}
}

type StorageConfig struct {
	// ImageDir string `yaml:"image_dir" json:"image_dir"`
	BaseDir string `yaml:"base_dir" json:"base_dir"`
}

// GitConfig 是版本仓库（脚本/工作流目录）的提交身份与远端凭据配置。
// SaveScript 等在初始化 git 仓库并提交变更时用它构造 commit 的 author/committer。
type GitConfig struct {
	User  string `yaml:"user"  json:"user"`
	Email string `yaml:"email" json:"email"`

	// AccessToken 是 https 远端（github / gitee / gitlab 等）推送/拉取使用的
	// Personal Access Token。remote 地址本身已经内嵌凭据
	// （https://<user>:<token>@host/owner/repo.git）时以地址为准，不使用该值。
	// 留空时回退到环境变量 GOBRAVE_GIT_ACCESS_TOKEN。
	AccessToken string `yaml:"access_token" json:"access_token"`
	// Username 是 access_token 对应的用户名。留空时使用
	// DefaultGitTokenUsername（github 的 PAT 场景为 x-access-token）。
	// gitee 等要求用户名的平台需要显式配置成自己的账号名。
	Username string `yaml:"username" json:"username"`

	// Branch 是脚本/工作流目录（发布源）与 store 裸仓库的默认分支名：
	// 新建仓库的初始化分支、跨仓库同步时的分支兜底都使用它。
	// 留空时回退到 DefaultGitBranch。
	Branch string `yaml:"branch" json:"branch"`
}

// 默认 git 提交身份：config.yml 未配置 git 段或字段为空时使用。
const (
	DefaultGitUser  = "gobrave"
	DefaultGitEmail = "gobrave@123.com"

	// DefaultGitTokenUsername 是 https 地址未写用户名、且 git.username 为空时的
	// PAT 用户名兜底：GitHub 接受任意用户名 + PAT，x-access-token 是官方推荐写法。
	DefaultGitTokenUsername = "x-access-token"

	// DefaultGitBranch 是脚本/工作流目录与 store 仓库的默认分支名。
	// 需要修改默认分支时只改这一处；config.yml 可用 git.branch 覆盖。
	DefaultGitBranch = "main"
)

// envGitAccessToken 是 git.access_token 的环境变量兜底，避免把 token 明文写进
// config.yml。
const envGitAccessToken = "GOBRAVE_GIT_ACCESS_TOKEN"

// DefaultGitConfig 返回 git 段在代码中的默认配置。
// LoadConfig 与可视化配置共用它，保证 config.yml 缺失/缺段时的默认值一致。
func DefaultGitConfig() *GitConfig {
	return &GitConfig{User: DefaultGitUser, Email: DefaultGitEmail, Branch: DefaultGitBranch}
}

// ResolveGitIdentity 返回 git 提交使用的用户名与邮箱。
// cfg 为 nil、git 段缺失或字段为空时，逐项回退到默认值。
// 保证返回值始终非空（go-git 的 commit author 不允许为空）。
func ResolveGitIdentity(cfg *Config) (string, string) {
	name, email := DefaultGitUser, DefaultGitEmail
	if cfg == nil || cfg.Git == nil {
		return name, email
	}
	if v := strings.TrimSpace(cfg.Git.User); v != "" {
		name = v
	}
	if v := strings.TrimSpace(cfg.Git.Email); v != "" {
		email = v
	}
	return name, email
}

// ResolveGitBranch 返回脚本/工作流目录与 store 仓库使用的默认分支名。
// 优先 config.yml 的 git.branch，cfg 为 nil、git 段缺失或字段为空时回退到
// DefaultGitBranch。保证返回值始终非空（go-git 初始化仓库需要分支名）。
func ResolveGitBranch(cfg *Config) string {
	if cfg != nil && cfg.Git != nil {
		if v := strings.TrimSpace(cfg.Git.Branch); v != "" {
			return v
		}
	}
	return DefaultGitBranch
}

// ResolveGitAccessToken 返回 https 远端推送/拉取使用的 Personal Access Token。
// 优先 config.yml 的 git.access_token，其次环境变量 GOBRAVE_GIT_ACCESS_TOKEN；
// 都没有时返回空串（匿名访问）。
func ResolveGitAccessToken(cfg *Config) string {
	if cfg != nil && cfg.Git != nil {
		if v := strings.TrimSpace(cfg.Git.AccessToken); v != "" {
			return v
		}
	}
	return strings.TrimSpace(os.Getenv(envGitAccessToken))
}

// ResolveGitAccessTokenUsername 返回 Personal Access Token 对应的用户名。
// cfg 为 nil、git 段缺失或字段为空时回退到 DefaultGitTokenUsername。
func ResolveGitAccessTokenUsername(cfg *Config) string {
	if cfg != nil && cfg.Git != nil {
		if v := strings.TrimSpace(cfg.Git.Username); v != "" {
			return v
		}
	}
	return DefaultGitTokenUsername
}

// ProxyConfig 只负责出站 HTTP 代理的配置解析与字段绑定。
//
// 出站代理（http_proxy / https_proxy / no_proxy）的行为实现统一在
// internal/utils（utils.ProxySettings）；配置包只保留字段，不提供任何
// http.Client / Transport 构造能力。装配层（container）负责把 config.Proxy
// 的值填进 utils.ProxySettings 再注入使用方，见 utils.ProxySettings.FromConfig。
// 未配置时一律直连，不读取环境变量。
//
// 注意：内部服务地址（如容器代理上游）不属于出站代理，见 container.base_url。
type ProxyConfig struct {
	// HTTPProxy 是出站 http:// 请求使用的代理地址，例如 http://10.110.1.11:7890。
	// 为空表示不使用该协议的代理（不会回退到环境变量）。
	HTTPProxy string `yaml:"http_proxy" json:"http_proxy"`
	// HTTPSProxy 是出站 https:// 请求使用的代理地址，例如 http://10.110.1.11:7890。
	// 为空表示不使用该协议的代理（不会回退到环境变量）。
	HTTPSProxy string `yaml:"https_proxy" json:"https_proxy"`
	// NoProxy 是不走代理的主机列表（逗号分隔，支持域名 / IP / CIDR）。
	NoProxy string `yaml:"no_proxy" json:"no_proxy"`
}

// OutboundProxy 实现 utils.ProxySource，供 utils.ProxySettings.FromConfig 读取三项取值。
// p 为 nil 时返回三个空串（即直连）。
func (p *ProxyConfig) OutboundProxy() (httpProxy, httpsProxy, noProxy string) {
	if p == nil {
		return "", "", ""
	}
	return p.HTTPProxy, p.HTTPSProxy, p.NoProxy
}

type RouteConfig struct {
	// Registrys is the list of route registries to register at startup.
	// e.g. [gateway, traefik, k8s-ingress]. Each entry is normalized via
	// normalizeRouteRegistry.
	Registrys  []string               `yaml:"registrys"    json:"registrys"`
	AppsPrefix string                 `yaml:"apps_prefix"  json:"apps_prefix"`
	Traefik    *TraefikRouteConfig    `yaml:"traefik"      json:"traefik"`
	K8sIngress *K8sIngressRouteConfig `yaml:"k8s_ingress"  json:"k8s_ingress"`
}

const defaultAppsPrefix = "/apps"

// resolveDefaultBaseDir returns the default storage base directory.
// Priority: GOBRAVE_BASE_DIR env > abs(".gobrave") under the current working
// directory.
func resolveDefaultBaseDir() string {
	if dir := strings.TrimSpace(os.Getenv("GOBRAVE_BASE_DIR")); dir != "" {
		return dir
	}
	if abs, err := filepath.Abs(".gobrave"); err == nil {
		return abs
	}
	return ".gobrave"
}

type TraefikRouteConfig struct {
	Provider      string `yaml:"provider"        json:"provider"`
	BaseURL       string `yaml:"base_url"        json:"base_url"`
	UpsertPath    string `yaml:"upsert_path"     json:"upsert_path"`
	DeletePath    string `yaml:"delete_path"     json:"delete_path"`
	AuthToken     string `yaml:"auth_token"      json:"auth_token"`
	TimeoutSecond int    `yaml:"timeout_second"  json:"timeout_second"`
	FilePath      string `yaml:"file_path"       json:"file_path"`
}

type K8sIngressRouteConfig struct {
	Namespace        string            `yaml:"namespace"          json:"namespace"`
	Kubeconfig       string            `yaml:"kubeconfig"         json:"kubeconfig"`
	InCluster        bool              `yaml:"in_cluster"         json:"in_cluster"`
	IngressClassName string            `yaml:"ingress_class_name" json:"ingress_class_name"`
	Host             string            `yaml:"host"               json:"host"`
	PathType         string            `yaml:"path_type"          json:"path_type"`
	Annotations      map[string]string `yaml:"annotations"        json:"annotations"`
}

// ServerConfig 服务器配置
type ServerConfig struct {
	Port int `yaml:"port"             json:"port"`
	// GRPCPort        int           `yaml:"grpc_port"        json:"grpc_port"`
	Host            string        `yaml:"host"             json:"host"`
	ShutdownTimeout time.Duration `yaml:"shutdown_timeout" json:"shutdown_timeout" default:"30s"`
	// Mode 是 Gin 运行模式：debug / release / test。
	// 留空时回退到 GIN_MODE 环境变量，最后回退到默认值（debug）。
	Mode string `yaml:"mode" json:"mode"`
}

// DatabaseConfig 数据库配置
type DatabaseConfig struct {
	Driver   string `yaml:"driver"   json:"driver"`
	Host     string `yaml:"host"     json:"host"`
	Port     string `yaml:"port"     json:"port"`
	User     string `yaml:"user"     json:"user"`
	Password string `yaml:"password" json:"password"`
	Name     string `yaml:"name"     json:"name"`
	SSLMode  string `yaml:"ssl_mode" json:"ssl_mode"`
	Path     string `yaml:"path"     json:"path"`
	// LogLevel 控制 GORM 的 SQL 日志级别，取值 silent / error / warn / info。
	// 默认 warn（只打印慢查询与报错的 SQL）；设为 info 可打印每条 SQL，
	// 仅在排查问题时开启；设为 silent 完全关闭。
	// 该级别只影响 SQL 日志，与 log.level（进程日志级别）互不影响。
	LogLevel string `yaml:"log_level" json:"log_level"`
}

// 数据库 SQL 日志级别取值，与 GORM logger.LogLevel 一一对应。
const (
	// DatabaseLogLevelSilent 完全关闭 SQL 日志。
	DatabaseLogLevelSilent = "silent"
	// DatabaseLogLevelError 只打印执行报错的 SQL。
	DatabaseLogLevelError = "error"
	// DatabaseLogLevelWarn 打印慢查询与报错的 SQL。
	DatabaseLogLevelWarn = "warn"
	// DatabaseLogLevelInfo 打印每一条 SQL，仅用于排查问题。
	DatabaseLogLevelInfo = "info"
)

// DefaultDatabaseLogLevel 是 database.log_level 未配置或取值非法时的默认级别。
const DefaultDatabaseLogLevel = DatabaseLogLevelWarn

// normalizeDatabaseLogLevel 把 database.log_level 归一化为规范取值。
// 大小写与首尾空白会被忽略，warning 视作 warn；
// 空值与未识别的取值回退到 DefaultDatabaseLogLevel。
func normalizeDatabaseLogLevel(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case DatabaseLogLevelSilent:
		return DatabaseLogLevelSilent
	case DatabaseLogLevelError:
		return DatabaseLogLevelError
	case DatabaseLogLevelWarn, "warning":
		return DatabaseLogLevelWarn
	case DatabaseLogLevelInfo:
		return DatabaseLogLevelInfo
	default:
		return DefaultDatabaseLogLevel
	}
}

// ResolveDatabaseLogLevel 返回当前生效的数据库 SQL 日志级别。
// cfg 或其 database 段为空时返回默认级别。
func ResolveDatabaseLogLevel(cfg *Config) string {
	if cfg == nil || cfg.Database == nil {
		return DefaultDatabaseLogLevel
	}
	return normalizeDatabaseLogLevel(cfg.Database.LogLevel)
}

// StorageBaseDir 返回 storage.base_dir（已去空白），未配置时返回空串。
//
// 它是宿主路径与容器路径的唯一锚点：盘符由它决定，容器路径由它派生
// （见 containerruntime.PathMapper）。
func StorageBaseDir(cfg *Config) string {
	if cfg == nil || cfg.Storage == nil {
		return ""
	}
	return strings.TrimSpace(cfg.Storage.BaseDir)
}

// StorageDrive 返回 storage.base_dir 所在的 Windows 盘符前缀（形如 `D:\`）。
//
// 容器内路径是 POSIX 的（/data/1），而 Windows 宿主上的 storage.base_dir 形如
// D:\workspace\gobrave\.gobrave；把容器路径还原成宿主路径时，盘符是唯一丢失的信息，
// 因此它由配置决定。Linux/macOS 上没有盘符，返回空串。
//
// 这是纯函数：盘符随时从 cfg 现算，调用方不需要额外缓存或初始化。
func StorageDrive(cfg *Config) string {
	baseDir := StorageBaseDir(cfg)
	if len(baseDir) < 2 || baseDir[1] != ':' {
		return ""
	}
	return baseDir[:2] + `\`
}

// type IngestConfig struct {
// 	Enabled                 bool   `yaml:"enabled" json:"enabled"`
// 	FetchIntervalSec        int    `yaml:"fetch_interval_sec" json:"fetch_interval_sec"`
// 	HTTPTimeoutSec          int    `yaml:"http_timeout_sec" json:"http_timeout_sec"`
// 	FetchWorkers            int    `yaml:"fetch_workers" json:"fetch_workers"`
// 	ParserGRPCAddr          string `yaml:"parser_grpc_addr" json:"parser_grpc_addr"`
// 	ParserGRPCInsecure      *bool  `yaml:"parser_grpc_insecure" json:"parser_grpc_insecure"`
// 	ParserGRPCTimeoutSec    int    `yaml:"parser_grpc_timeout_sec" json:"parser_grpc_timeout_sec"`
// 	ParserDispatchBatchSize int    `yaml:"parser_dispatch_batch_size" json:"parser_dispatch_batch_size"`
// 	ParserCallbackSecret    string `yaml:"parser_callback_secret" json:"parser_callback_secret"`
// }

// LoadOptions 选择加载配置时使用的形态默认值。
//
// 零值即服务端（命令行）形态。桌面端传入 Desktop，使 Windows 上的
// 默认值与单机场景对齐：容器端口走宿主机端口。
// config.yml 中显式声明的键始终覆盖这些默认值。
type LoadOptions struct {
	// Desktop 表示桌面端（单机）进程。仅 Windows 生效，见 desktopDefaults。
	Desktop bool
}

// desktopDefaults 报告是否应用桌面端默认值。
//
// 只在 Windows 桌面端生效：容器 IP 位于 WSL 发行版的 docker0 网桥上，
// Windows 侧不可路由，需要改用宿主机端口访问。
func desktopDefaults(opts LoadOptions) bool {
	return opts.Desktop && runtime.GOOS == "windows"
}

// defaultContainerNetworkMode 返回该形态下未配置 container.network_mode 时的默认值。
func defaultContainerNetworkMode(opts LoadOptions) string {
	if desktopDefaults(opts) {
		return ContainerNetworkModeHostPort
	}
	return ContainerNetworkModeContainerIP
}

// resolveContainerNetworkMode 归一化 container.network_mode：
// 空值回退本形态的默认值，非法值告警后同样回退。
func resolveContainerNetworkMode(c *ContainerConfig, opts LoadOptions) string {
	defaultMode := defaultContainerNetworkMode(opts)
	if c == nil || strings.TrimSpace(c.NetworkMode) == "" {
		return defaultMode
	}
	mode, err := NormalizeContainerNetworkMode(c.NetworkMode)
	if err != nil {
		logger.Warnf(context.Background(), "[Config] %v; falling back to %s", err, defaultMode)
		return defaultMode
	}
	return mode
}

// defaultConfig 返回代码内置的默认配置：config.yml 不存在、缺少某个键，
// 或某个键取值为空时都以它为准。
// LoadConfig 先构造默认配置，再用 config.yml 覆盖其中显式声明的键。
func defaultConfig(opts LoadOptions) *Config {
	container := DefaultContainerConfig()
	if desktopDefaults(opts) {
		// Windows 桌面端通过宿主机端口访问应用容器；
		// 运行时预置保持默认关闭，需要时由 config.yml 显式开启。
		container.NetworkMode = ContainerNetworkModeHostPort
	}

	return &Config{
		Server: &ServerConfig{
			Port: 8082,
			// GRPCPort:        9092,
			Mode:            "release",
			Host:            "0.0.0.0",
			ShutdownTimeout: 30 * time.Second,
		},
		Database: &DatabaseConfig{
			Driver:   "sqlite",
			Host:     "127.0.0.1",
			Port:     "5432",
			User:     "postgres",
			Name:     "postgres",
			SSLMode:  "disable",
			Path:     "",
			LogLevel: DefaultDatabaseLogLevel,
		},
		Proxy: &ProxyConfig{},
		Route: &RouteConfig{
			Registrys:  []string{},
			AppsPrefix: defaultAppsPrefix,
			Traefik: &TraefikRouteConfig{
				Provider:      "api",
				BaseURL:       "",
				UpsertPath:    "/api/providers/http/routes/{route_key}",
				DeletePath:    "/api/providers/http/routes/{route_key}",
				AuthToken:     "",
				TimeoutSecond: 5,
				FilePath:      "",
			},
			K8sIngress: &K8sIngressRouteConfig{
				Namespace:        "default",
				Kubeconfig:       "",
				InCluster:        false,
				IngressClassName: "",
				Host:             "",
				PathType:         "Prefix",
				Annotations:      map[string]string{},
			},
		},
		Storage: &StorageConfig{
			// ImageDir: "",
			BaseDir: resolveDefaultBaseDir(),
		},
		Git: DefaultGitConfig(),
		Realtime: &RealtimeConfig{
			Transport:             "ws",
			MaxConnectionsPerUser: 2,
			AckTimeoutSeconds:     10,
			AckMaxRetries:         3,
		},
		LLM: &LLMConfig{
			CLIURL:      "localhost:4321",
			Model:       "",
			GitHubToken: "",
			Provider: &LLMProviderConfig{
				Type:        "",
				BaseURL:     "",
				APIKey:      "",
				BearerToken: "",
			},
		},
		Agent: &AgentConfig{
			// 内置默认模型配置表：即使 config.yml 未配置 agent 段，也能在可视化配置页
			// 直接看到「厂商 / 模型 / api_key」，填完 API Key 即可使用。
			Providers: defaultBuiltinModelProviders(),
			History: AgentHistoryConfig{
				ToolResultMaxRunes: newIntPtr(DefaultToolResultMaxRunes),
			},
		},
		MCP:       DefaultMCPConfig(),
		Container: container,
		Scheduler: DefaultSchedulerConfig(),
		DebugConfig: &DebugConfig{
			EnableDagOrchestrator: false,
		},
		User: &UserConfig{
			DisableRegistration: false,
		},
		Log: DefaultLogConfig(),
	}
}

// LoadConfig 以服务端默认值加载配置。
func LoadConfig() (*Config, error) {
	return LoadConfigWith(LoadOptions{})
}

// LoadConfigWith 加载配置：先取代码内置默认值，再用 config.yml 覆盖。
// 文件中没有出现的键会保留默认值，具体语义见 applyConfigData。
func LoadConfigWith(opts LoadOptions) (*Config, error) {
	cfg := defaultConfig(opts)

	// Resolve config file path: CLI --config > BRAVE_CONFIG_DIR > cwd/config.yml
	configPath, err := ConfigFilePath()
	logger.Infof(context.Background(), "Resolved config.yml path: %s", configPath)
	if err != nil {
		return nil, fmt.Errorf("failed to resolve config path: %w", err)
	}

	data, err := os.ReadFile(configPath)
	if err != nil {
		if os.IsNotExist(err) {
			// Apply CLI overrides even when config file is missing
			applyCLIOverrides(cfg)
			applyLogConfig(cfg)
			applyGitConfig(cfg)
			return cfg, nil
		}
		return nil, fmt.Errorf("failed to read config file %s: %w", configPath, err)
	}

	if err := applyConfigData(cfg, data, opts); err != nil {
		return nil, fmt.Errorf("failed to parse config file %s: %w", configPath, err)
	}

	// Apply CLI overrides on top of config.yml values
	applyCLIOverrides(cfg)

	if cfg.Storage == nil {
		cfg.Storage = &StorageConfig{BaseDir: resolveDefaultBaseDir()}
	}
	if strings.TrimSpace(cfg.Storage.BaseDir) == "" {
		cfg.Storage.BaseDir = resolveDefaultBaseDir()
	}
	if cfg.Git == nil {
		cfg.Git = DefaultGitConfig()
	}
	if strings.TrimSpace(cfg.Git.User) == "" {
		cfg.Git.User = DefaultGitUser
	}
	if strings.TrimSpace(cfg.Git.Email) == "" {
		cfg.Git.Email = DefaultGitEmail
	}
	if strings.TrimSpace(cfg.Git.Branch) == "" {
		cfg.Git.Branch = DefaultGitBranch
	}
	if cfg.Container == nil {
		cfg.Container = DefaultContainerConfig()
	}
	cfg.Container.DefaultRuntime = normalizeContainerRuntime(cfg.Container.DefaultRuntime)
	if cfg.Container.Kubernetes == nil {
		cfg.Container.Kubernetes = DefaultKubernetesRuntimeConfig()
	}
	if strings.TrimSpace(cfg.Container.Kubernetes.Namespace) == "" {
		cfg.Container.Kubernetes.Namespace = "default"
	}
	cfg.Container.Kubernetes.Kubeconfig = strings.TrimSpace(cfg.Container.Kubernetes.Kubeconfig)
	// bash 工具执行位置：空值回退宿主机，非法值回退宿主机（避免因配置笔误导致启动失败）。
	if mode, err := NormalizeBashExecutionMode(cfg.Container.BashExecutionMode); err != nil {
		logger.Warnf(context.Background(), "[Config] %v; falling back to %s", err, BashExecutionModeHost)
		cfg.Container.BashExecutionMode = BashExecutionModeHost
	} else {
		cfg.Container.BashExecutionMode = mode
	}
	if cfg.Container.BashContainerTemplateID <= 0 {
		cfg.Container.BashContainerTemplateID = DefaultBashContainerTemplateID
	}
	// 容器代理上游地址：空值回退默认，避免路由层各写一份兜底值。
	cfg.Container.BaseURL = strings.TrimSpace(cfg.Container.BaseURL)
	if cfg.Container.BaseURL == "" {
		cfg.Container.BaseURL = DefaultContainerBaseURL
	}
	if cfg.Realtime == nil {
		cfg.Realtime = &RealtimeConfig{
			Transport:             "ws",
			MaxConnectionsPerUser: 2,
			AckTimeoutSeconds:     10,
			AckMaxRetries:         3,
		}
	}
	if cfg.LLM == nil {
		cfg.LLM = &LLMConfig{CLIURL: "localhost:4321", Provider: &LLMProviderConfig{}}
	}
	if cfg.LLM.Provider == nil {
		cfg.LLM.Provider = &LLMProviderConfig{}
	}
	cfg.LLM.CLIURL = strings.TrimSpace(cfg.LLM.CLIURL)
	if cfg.LLM.CLIURL == "" {
		cfg.LLM.CLIURL = "localhost:4321"
	}
	cfg.LLM.Model = strings.TrimSpace(cfg.LLM.Model)
	cfg.LLM.GitHubToken = strings.TrimSpace(cfg.LLM.GitHubToken)
	cfg.LLM.Provider.Type = strings.TrimSpace(cfg.LLM.Provider.Type)
	cfg.LLM.Provider.BaseURL = strings.TrimSpace(cfg.LLM.Provider.BaseURL)
	cfg.LLM.Provider.APIKey = strings.TrimSpace(cfg.LLM.Provider.APIKey)
	cfg.LLM.Provider.BearerToken = strings.TrimSpace(cfg.LLM.Provider.BearerToken)

	if cfg.Agent == nil {
		cfg.Agent = &AgentConfig{}
	}
	// 模型提供商配置表：以内置默认表为底，config.yml 中的条目按字段覆盖。
	// 这样「只填 provider + api_key」的极简配置也能补齐 base_url / 能力元信息。
	cfg.Agent.Providers = mergeModelProviderTable(defaultBuiltinModelProviders(), cfg.Agent.Providers)

	cfg.Realtime.Transport = normalizeRealtimeTransport(cfg.Realtime.Transport)
	if cfg.Realtime.MaxConnectionsPerUser <= 0 {
		cfg.Realtime.MaxConnectionsPerUser = 2
	}
	if cfg.Realtime.AckTimeoutSeconds <= 0 {
		cfg.Realtime.AckTimeoutSeconds = 10
	}
	if cfg.Realtime.AckMaxRetries < 0 {
		cfg.Realtime.AckMaxRetries = 3
	}
	if cfg.Scheduler == nil {
		cfg.Scheduler = DefaultSchedulerConfig()
	}
	// 默认调度器：空值回退默认；非法值告警后同样回退，避免配置笔误导致启动失败。
	if mode, err := NormalizeDefaultSchedulerMode(cfg.Scheduler.Default); err != nil {
		logger.Warnf(context.Background(), "[Config] %v; falling back to %s", err, DefaultSchedulerMode)
		cfg.Scheduler.Default = DefaultSchedulerMode
	} else {
		cfg.Scheduler.Default = mode
	}
	if cfg.DebugConfig == nil {
		cfg.DebugConfig = &DebugConfig{}
	}
	if cfg.User == nil {
		cfg.User = &UserConfig{}
	}
	if cfg.Log == nil {
		cfg.Log = DefaultLogConfig()
	}

	cfg.Container.DagNodeCleanupOnFailed = normalizeContainerCleanupPolicy(cfg.Container.DagNodeCleanupOnFailed, "stop")
	cfg.Container.DagNodeCleanupOnDagFinished = normalizeContainerCleanupPolicy(cfg.Container.DagNodeCleanupOnDagFinished, "delete")

	// 容器端口访问模式：空值回退本形态的默认值；非法值告警后同样回退，
	// 避免因配置笔误导致启动失败。
	cfg.Container.NetworkMode = resolveContainerNetworkMode(cfg.Container, opts)

	// docker 段：预置子段缺失时补默认值，避免装配层到处判空。
	// docker 段整体也可能被 `docker: null` 解成 nil，此时用默认值（即零值）重建。
	if cfg.Container.Docker == nil {
		cfg.Container.Docker = &DockerRuntimeConfig{}
	}
	normalizeRuntimeProvisionConfig(&cfg.Container.Docker)

	if cfg.Route == nil {
		cfg.Route = &RouteConfig{Registrys: []string{}}
	}
	cfg.Route.AppsPrefix = normalizePathPrefix(cfg.Route.AppsPrefix, defaultAppsPrefix)
	if cfg.Route.Traefik == nil {
		cfg.Route.Traefik = &TraefikRouteConfig{}
	}
	if strings.TrimSpace(cfg.Route.Traefik.Provider) == "" {
		cfg.Route.Traefik.Provider = "api"
	}
	if cfg.Route.Traefik.TimeoutSecond <= 0 {
		cfg.Route.Traefik.TimeoutSecond = 5
	}
	if strings.TrimSpace(cfg.Route.Traefik.UpsertPath) == "" {
		cfg.Route.Traefik.UpsertPath = "/api/providers/http/routes/{route_key}"
	}
	if strings.TrimSpace(cfg.Route.Traefik.DeletePath) == "" {
		cfg.Route.Traefik.DeletePath = "/api/providers/http/routes/{route_key}"
	}
	if cfg.Route.K8sIngress == nil {
		cfg.Route.K8sIngress = &K8sIngressRouteConfig{}
	}
	if strings.TrimSpace(cfg.Route.K8sIngress.Namespace) == "" {
		cfg.Route.K8sIngress.Namespace = "default"
	}
	cfg.Route.K8sIngress.Kubeconfig = strings.TrimSpace(cfg.Route.K8sIngress.Kubeconfig)
	cfg.Route.K8sIngress.IngressClassName = strings.TrimSpace(cfg.Route.K8sIngress.IngressClassName)
	cfg.Route.K8sIngress.Host = strings.TrimSpace(cfg.Route.K8sIngress.Host)
	cfg.Route.K8sIngress.PathType = normalizeIngressPathType(cfg.Route.K8sIngress.PathType)
	if cfg.Route.K8sIngress.Annotations == nil {
		cfg.Route.K8sIngress.Annotations = map[string]string{}
	}

	// 日志配置立即生效，使 config.yml 的 log.level 控制后续所有日志输出。
	applyLogConfig(cfg)
	// 默认分支立即生效，仓库初始化与分支兜底统一从 utils.DefaultBranchName() 读取。
	applyGitConfig(cfg)

	return cfg, nil
}

// applyLogConfig 把 log 段配置应用到全局 logger。
// config.yml 缺少 log 段时回退到 DefaultLogConfig。
func applyLogConfig(cfg *Config) {
	if cfg == nil {
		return
	}
	logCfg := cfg.Log
	if logCfg == nil {
		logCfg = DefaultLogConfig()
		cfg.Log = logCfg
	}
	logger.Configure(logger.Options{
		Level:       logCfg.Level,
		Path:        logCfg.Path,
		Color:       logCfg.Color,
		Output:      logCfg.Output,
		LLMRequests: logCfg.LLMRequests,
	})
}

// applyGitConfig 把默认分支名应用到 utils（仓库初始化与分支兜底统一走
// utils.DefaultBranchName）。分支名只在 config.go 定义，由这里桥接到 utils。
func applyGitConfig(cfg *Config) {
	if cfg == nil {
		return
	}
	utils.SetDefaultBranchName(ResolveGitBranch(cfg))
}

// applyConfigData 把 config.yml 的内容合并到 cfg 上，
// 只有 data 中显式出现的键才会覆盖 cfg，未出现的键保持原值。
//
// 因此 cfg 必须先由 defaultConfig(opts) 填好默认值再传入；
// 空文件与纯空白文件按“没有任何键”处理，直接保留默认值。
//
// 注意：YAML 里的空段（如 `server:`）解码结果是 null，会把整个指针段置空，
// 这里统一回退到默认值。另外 goccy/go-yaml 对结构体成员是逐字段覆盖的，
// 但 map 与 slice 会被整体替换，所以不要给这两类字段设置非空默认值。
func applyConfigData(cfg *Config, data []byte, opts LoadOptions) error {
	if strings.TrimSpace(string(data)) == "" {
		return nil
	}
	defaults := defaultConfig(opts)
	if err := yaml.Unmarshal(data, cfg); err != nil {
		return err
	}
	restoreDefaultSections(cfg, defaults)
	return nil
}

// restoreDefaultSections 把因空段而被解码为 nil 的配置段恢复为默认值，
// 避免后续访问（如 cfg.Server.Port）出现空指针。
func restoreDefaultSections(cfg, defaults *Config) {
	dst := reflect.ValueOf(cfg).Elem()
	src := reflect.ValueOf(defaults).Elem()
	for i := 0; i < dst.NumField(); i++ {
		field := dst.Field(i)
		if field.Kind() == reflect.Ptr && field.IsNil() {
			field.Set(src.Field(i))
		}
	}
}

func ResolveAppsPathPrefix(cfg *Config) string {
	if cfg == nil || cfg.Route == nil {
		return defaultAppsPrefix
	}
	return normalizePathPrefix(cfg.Route.AppsPrefix, defaultAppsPrefix)
}

func ResolveContainerRuntime(cfg *Config) string {
	if cfg == nil || cfg.Container == nil {
		return "docker"
	}
	// Prefer the explicit default runtime.
	if name := strings.TrimSpace(cfg.Container.DefaultRuntime); name != "" {
		return normalizeContainerRuntime(name)
	}
	// Fall back to the first entry in the runtimes list.
	for _, name := range cfg.Container.Runtimes {
		if n := strings.TrimSpace(name); n != "" {
			return normalizeContainerRuntime(n)
		}
	}
	return "docker"
}

// ResolveContainerRuntimes returns the normalized list of container runtimes
// to register at startup. It prefers the explicit `runtimes` list and falls
// back to the single resolved default runtime.
func ResolveContainerRuntimes(cfg *Config) []string {
	if cfg == nil || cfg.Container == nil {
		return []string{"docker"}
	}
	if len(cfg.Container.Runtimes) > 0 {
		if out := normalizeContainerRuntimes(cfg.Container.Runtimes); len(out) > 0 {
			return out
		}
	}
	return []string{ResolveContainerRuntime(cfg)}
}

// ResolveRuntimeProvisionConfig 返回容器运行时预置（provision）段配置；
// 任何一级缺失（cfg / container / docker / provision）都回退默认值。
//
// 该函数与平台无关：Distro / DownloadURL 仅 Windows 实现使用，Endpoint 两端都生效。
func ResolveRuntimeProvisionConfig(cfg *Config) *RuntimeProvisionConfig {
	if cfg == nil || cfg.Container == nil || cfg.Container.Docker == nil {
		return DefaultRuntimeProvisionConfig()
	}
	source := cfg.Container.Docker.Provision
	if source == nil {
		return DefaultRuntimeProvisionConfig()
	}
	out := *source
	if strings.TrimSpace(out.Distro) == "" {
		out.Distro = DefaultProvisionDistro
	}
	// Endpoint 不给默认值：留空表示由平台实现（provision.New）选择默认地址。
	out.Endpoint = strings.TrimSpace(out.Endpoint)
	return &out
}

// RuntimeProvisionEnabled 报告是否启用容器运行时预置的启动自检
// （container.docker.provision.enabled）。
//
// 与平台无关：Windows 上拉起 WSL 内的 dockerd，Linux 上拉起本机 dockerd。
func RuntimeProvisionEnabled(cfg *Config) bool {
	if cfg == nil || cfg.Container == nil || cfg.Container.Docker == nil {
		return false
	}
	source := cfg.Container.Docker.Provision
	return source != nil && source.Enabled
}

// normalizeRuntimeProvisionConfig 将预置段归一化到有效状态，
// 段缺失或字段为空时回退默认值。原地修改 d 的字段。
func normalizeRuntimeProvisionConfig(d **DockerRuntimeConfig) {
	if d == nil || *d == nil {
		return
	}
	docker := *d
	if docker.Provision == nil {
		docker.Provision = DefaultRuntimeProvisionConfig()
		return
	}
	provisionCfg := docker.Provision
	provisionCfg.Distro = strings.TrimSpace(provisionCfg.Distro)
	if provisionCfg.Distro == "" {
		provisionCfg.Distro = DefaultProvisionDistro
	}
	provisionCfg.DownloadURL = strings.TrimSpace(provisionCfg.DownloadURL)
	// Endpoint 允许为空：默认值由平台实现（provision.New）选择，config 不注入默认值。
	provisionCfg.Endpoint = strings.TrimSpace(provisionCfg.Endpoint)
}

// normalizeContainerRuntimes 归一化运行时名称并去重，保持首次出现的顺序。
func normalizeContainerRuntimes(names []string) []string {
	seen := make(map[string]struct{}, len(names))
	out := make([]string, 0, len(names))
	for _, name := range names {
		n := normalizeContainerRuntime(strings.TrimSpace(name))
		if _, ok := seen[n]; ok {
			continue
		}
		seen[n] = struct{}{}
		out = append(out, n)
	}
	return out
}

func normalizePathPrefix(value, fallback string) string {
	prefix := strings.TrimSpace(value)
	if prefix == "" {
		prefix = fallback
	}
	if !strings.HasPrefix(prefix, "/") {
		prefix = "/" + prefix
	}
	prefix = strings.TrimRight(prefix, "/")
	if prefix == "" {
		return fallback
	}
	return prefix
}

func normalizeContainerCleanupPolicy(value string, fallback string) string {
	v := strings.TrimSpace(strings.ToLower(value))
	switch v {
	case "none", "stop", "delete":
		return v
	default:
		return fallback
	}
}

func normalizeContainerRuntime(value string) string {
	v := strings.TrimSpace(strings.ToLower(value))
	switch v {
	case "", "docker":
		return "docker"
	case "k8s", "kubernetes":
		return "k8s"
	case "k3s":
		return "k3s"
	default:
		return "docker"
	}
}

func normalizeIngressPathType(value string) string {
	v := strings.TrimSpace(strings.ToLower(value))
	switch v {
	case "exact":
		return "Exact"
	case "prefix", "", "implementation-specific", "implementationspecific":
		if v == "implementation-specific" || v == "implementationspecific" {
			return "ImplementationSpecific"
		}
		return "Prefix"
	default:
		return "Prefix"
	}
}

func normalizeRealtimeTransport(value string) string {
	v := strings.TrimSpace(strings.ToLower(value))
	switch v {
	case "ws", "sse":
		return v
	default:
		return "ws"
	}
}

// applyCLIOverrides applies command-line flag values on top of the config.
// Only non-zero / non-empty values from CLI flags override the config.
func applyCLIOverrides(cfg *Config) {
	if cliFlags == nil {
		return
	}
	f := cliFlags

	// Server
	if f.Port != 0 {
		cfg.Server.Port = f.Port
	}
	if f.Host != "" {
		cfg.Server.Host = f.Host
	}
	if f.GinMode != "" {
		cfg.Server.Mode = f.GinMode
	}
	// Log level / path 统一作用于 logger 配置。
	if f.LogLevel != "" {
		if cfg.Log == nil {
			cfg.Log = DefaultLogConfig()
		}
		cfg.Log.Level = f.LogLevel
	}
	if f.LogPath != "" {
		if cfg.Log == nil {
			cfg.Log = DefaultLogConfig()
		}
		cfg.Log.Path = f.LogPath
	}

	// Database
	if cfg.Database == nil {
		cfg.Database = &DatabaseConfig{}
	}
	if f.DBDriver != "" {
		cfg.Database.Driver = f.DBDriver
	}
	if f.DBHost != "" {
		cfg.Database.Host = f.DBHost
	}
	if f.DBPort != "" {
		cfg.Database.Port = f.DBPort
	}
	if f.DBUser != "" {
		cfg.Database.User = f.DBUser
	}
	if f.DBPassword != "" {
		cfg.Database.Password = f.DBPassword
	}
	if f.DBName != "" {
		cfg.Database.Name = f.DBName
	}
	if f.DBPath != "" {
		cfg.Database.Path = f.DBPath
	}
	if f.DBSSLMode != "" {
		cfg.Database.SSLMode = f.DBSSLMode
	}

	// Default container runtime
	if f.DefaultRuntime != "" {
		if cfg.Container == nil {
			cfg.Container = &ContainerConfig{}
		}
		cfg.Container.DefaultRuntime = f.DefaultRuntime
	}

	// Storage
	if f.BaseDir != "" {
		if cfg.Storage == nil {
			cfg.Storage = &StorageConfig{}
		}
		cfg.Storage.BaseDir = f.BaseDir
	}

	// Debug / User
	if v, ok := f.DisableRegistrationSet(); ok {
		if cfg.User == nil {
			cfg.User = &UserConfig{}
		}
		cfg.User.DisableRegistration = v
	}
}
