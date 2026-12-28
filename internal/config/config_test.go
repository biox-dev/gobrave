package config

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/biox-dev/gobrave/internal/types"
	"github.com/biox-dev/gobrave/internal/utils"
)

// writeConfig 写入一个临时 config.yml，并把 CLI 配置路径指向它。
func writeConfig(t *testing.T, content string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.yml")
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write config: %v", err)
	}
	withConfigPath(t, path)
}

// TestLoadConfigOnlyOverridesKeysPresentInFile 锁定合并语义：
// config.yml 中未出现的键必须保留默认值，只有显式出现的键才被覆盖。
func TestLoadConfigOnlyOverridesKeysPresentInFile(t *testing.T) {
	writeConfig(t, `server:
  port: 9099
container:
  default_runtime: k8s
llm:
  model: deepseek-v4-pro
`)

	cfg, err := LoadConfig()
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}

	if cfg.Server.Port != 9099 {
		t.Errorf("port = %d, want 9099", cfg.Server.Port)
	}
	// server 段只声明了 port，其余字段应保持默认值。
	if cfg.Server.Host != "0.0.0.0" {
		t.Errorf("server not merged: %+v", *cfg.Server)
	}
	if cfg.Server.ShutdownTimeout != 30*time.Second {
		t.Errorf("shutdown_timeout = %v, want 30s", cfg.Server.ShutdownTimeout)
	}
	// 文件中完全没有出现的段应保持默认值。
	if cfg.Database.Driver != "sqlite" || cfg.Database.SSLMode != "disable" {
		t.Errorf("database not defaulted: %+v", *cfg.Database)
	}
	if cfg.Realtime.Transport != "ws" || cfg.Realtime.AckMaxRetries != 3 {
		t.Errorf("realtime not defaulted: %+v", *cfg.Realtime)
	}
	if cfg.Proxy == nil {
		t.Errorf("proxy not defaulted: %+v", cfg.Proxy)
	}
	// container 段只声明了 default_runtime，布尔默认值不能被零值覆盖。
	if cfg.Container.DefaultRuntime != "k8s" {
		t.Errorf("default_runtime = %q, want k8s", cfg.Container.DefaultRuntime)
	}

	if cfg.Container.CreateQueueMaxConcurrency != 3 || cfg.Container.CreateQueueMaxPending != 50 {
		t.Errorf("container queue defaults lost: %+v", *cfg.Container)
	}
	if cfg.Container.Kubernetes.Namespace != "default" {
		t.Errorf("kubernetes not defaulted: %+v", *cfg.Container.Kubernetes)
	}
	// llm 段只声明了 model，provider/cli_url 默认值应保留。
	if cfg.LLM.Model != "deepseek-v4-pro" || cfg.LLM.CLIURL != "localhost:4321" {
		t.Errorf("llm not merged: %+v", *cfg.LLM)
	}
	if cfg.LLM.Provider == nil {
		t.Error("llm.provider should not be nil")
	}
}

// TestLoadConfigEmptySectionFallsBackToDefaults 校验空段（如 `container:`）回退到默认值。
func TestLoadConfigEmptySectionFallsBackToDefaults(t *testing.T) {
	writeConfig(t, "container:\nserver:\n")

	cfg, err := LoadConfig()
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if cfg.Container == nil || cfg.Container.DefaultRuntime != "docker" {
		t.Fatalf("container = %+v, want defaults", cfg.Container)
	}
	if cfg.Container.CreateQueueMaxConcurrency != 3 {
		t.Errorf("create_queue_max_concurrency = %d, want 3", cfg.Container.CreateQueueMaxConcurrency)
	}
	if cfg.Server.Port != 8082 || cfg.Server.Host != "0.0.0.0" {
		t.Errorf("server = %+v, want defaults", *cfg.Server)
	}
}

// TestApplyConfigDataBlankFileKeepsDefaults 校验空文件 / 纯空白文件不修改默认值。
func TestApplyConfigDataBlankFileKeepsDefaults(t *testing.T) {
	for _, data := range []string{"", "   ", "\n# only a comment\n"} {
		cfg := defaultConfig(LoadOptions{})
		if err := applyConfigData(cfg, []byte(data), LoadOptions{}); err != nil {
			t.Fatalf("applyConfigData(%q): %v", data, err)
		}
		if cfg.Server.Port != 8082 || cfg.Server.Host != "0.0.0.0" {
			t.Errorf("data %q changed defaults: %+v", data, *cfg.Server)
		}
		if cfg.Container.DefaultRuntime != "docker" {
			t.Errorf("data %q changed container defaults: %+v", data, *cfg.Container)
		}
	}
}

// TestSchedulerConfigDefaults 校验 scheduler 段的统一默认配置：
// 代码默认指向 dynamic2，可由 config.yml 显式覆盖，非法值回退默认。
func TestSchedulerConfigDefaults(t *testing.T) {
	cfg := defaultConfig(LoadOptions{})
	if cfg.Scheduler == nil {
		t.Fatal("defaultConfig().Scheduler is nil")
	}
	if cfg.Scheduler.Default != DefaultSchedulerMode || DefaultSchedulerMode != types.SchedulerModeDynamic2 {
		t.Fatalf("scheduler default = %q, want %q (dynamic2)", cfg.Scheduler.Default, DefaultSchedulerMode)
	}
	if got := ResolveDefaultSchedulerMode(cfg); got != types.SchedulerModeDynamic2 {
		t.Fatalf("ResolveDefaultSchedulerMode = %q, want dynamic2", got)
	}

	// 显式配置应覆盖默认值。
	writeConfig(t, "scheduler:\n  default: dataflow\n")
	cfg, err := LoadConfig()
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if got := ResolveDefaultSchedulerMode(cfg); got != types.SchedulerModeDataflow {
		t.Fatalf("ResolveDefaultSchedulerMode = %q, want dataflow", got)
	}

	// 非法值回退默认 dynamic2，避免启动失败。
	writeConfig(t, "scheduler:\n  default: not-a-scheduler\n")
	cfg, err = LoadConfig()
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if got := ResolveDefaultSchedulerMode(cfg); got != types.SchedulerModeDynamic2 {
		t.Fatalf("ResolveDefaultSchedulerMode = %q, want dynamic2", got)
	}
}

// TestGitConfigDefaultsAndResolve 校验 git 段的默认值与身份解析回退逻辑。
func TestGitConfigDefaultsAndResolve(t *testing.T) {
	// 默认配置应带上内置的 git 身份。
	cfg := defaultConfig(LoadOptions{})
	if cfg.Git == nil {
		t.Fatal("defaultConfig().Git is nil")
	}
	if cfg.Git.User != DefaultGitUser || cfg.Git.Email != DefaultGitEmail {
		t.Fatalf("default git = %+v, want %s <%s>", *cfg.Git, DefaultGitUser, DefaultGitEmail)
	}

	// 空 git 段（yaml 里的 `git:`）应回退到默认值而不是 nil。
	cfg = defaultConfig(LoadOptions{})
	if err := applyConfigData(cfg, []byte("git:\n"), LoadOptions{}); err != nil {
		t.Fatalf("applyConfigData: %v", err)
	}
	if cfg.Git == nil {
		t.Fatal("empty git section produced nil")
	}
	if cfg.Git.User != DefaultGitUser || cfg.Git.Email != DefaultGitEmail {
		t.Fatalf("empty git section = %+v, want defaults", *cfg.Git)
	}

	// 显式配置应按配置取值。
	cfg = defaultConfig(LoadOptions{})
	if err := applyConfigData(cfg, []byte("git:\n  user: alice\n  email: alice@example.com\n"), LoadOptions{}); err != nil {
		t.Fatalf("applyConfigData: %v", err)
	}
	if name, email := ResolveGitIdentity(cfg); name != "alice" || email != "alice@example.com" {
		t.Fatalf("ResolveGitIdentity = %s <%s>, want alice <alice@example.com>", name, email)
	}

	// 部分字段缺失或仅含空白时逐项回退。
	cfg = defaultConfig(LoadOptions{})
	cfg.Git = &GitConfig{User: "  ", Email: ""}
	if name, email := ResolveGitIdentity(cfg); name != DefaultGitUser || email != DefaultGitEmail {
		t.Fatalf("ResolveGitIdentity fallback = %s <%s>, want defaults", name, email)
	}

	// nil 配置也要安全返回默认身份。
	if name, email := ResolveGitIdentity(nil); name != DefaultGitUser || email != DefaultGitEmail {
		t.Fatalf("ResolveGitIdentity(nil) = %s <%s>, want defaults", name, email)
	}
}

// TestResolveGitBranch 校验默认分支名的取值优先级：git.branch > DefaultGitBranch。
func TestResolveGitBranch(t *testing.T) {
	if got := ResolveGitBranch(nil); got != DefaultGitBranch {
		t.Fatalf("ResolveGitBranch(nil) = %q, want %q", got, DefaultGitBranch)
	}
	if got := ResolveGitBranch(&Config{Git: &GitConfig{}}); got != DefaultGitBranch {
		t.Fatalf("ResolveGitBranch(zero git) = %q, want %q", got, DefaultGitBranch)
	}

	cfg := defaultConfig(LoadOptions{})
	if err := applyConfigData(cfg, []byte("git:\n  branch: dev\n"), LoadOptions{}); err != nil {
		t.Fatalf("applyConfigData: %v", err)
	}
	if got := ResolveGitBranch(cfg); got != "dev" {
		t.Fatalf("ResolveGitBranch = %q, want dev", got)
	}
}

// TestApplyGitConfigSetsUtilsDefaultBranch 校验默认分支名只定义在 config 侧，
// 加载配置时桥接到 utils（仓库初始化与分支兜底的统一取值入口）。
func TestApplyGitConfigSetsUtilsDefaultBranch(t *testing.T) {
	prev := utils.DefaultBranchName()
	t.Cleanup(func() { utils.SetDefaultBranchName(prev) })

	applyGitConfig(&Config{Git: &GitConfig{Branch: " dev "}})
	if got := utils.DefaultBranchName(); got != "dev" {
		t.Fatalf("utils.DefaultBranchName = %q, want dev", got)
	}

	// nil 配置不改变当前值；空白分支名回退到 DefaultGitBranch。
	applyGitConfig(nil)
	if got := utils.DefaultBranchName(); got != "dev" {
		t.Fatalf("utils.DefaultBranchName after nil cfg = %q, want dev", got)
	}
	applyGitConfig(&Config{Git: &GitConfig{Branch: "  "}})
	if got := utils.DefaultBranchName(); got != DefaultGitBranch {
		t.Fatalf("utils.DefaultBranchName after blank branch = %q, want %q", got, DefaultGitBranch)
	}
}

// TestResolveGitAccessToken 校验 https 远端 Personal Access Token 的取值优先级：
// config.yml 的 git.access_token 优先，其次环境变量 GOBRAVE_GIT_ACCESS_TOKEN，
// 都没有时为空串（匿名）；用户名留空时回退到 DefaultGitTokenUsername。
func TestResolveGitAccessToken(t *testing.T) {
	t.Setenv(envGitAccessToken, "")

	if got := ResolveGitAccessToken(nil); got != "" {
		t.Fatalf("ResolveGitAccessToken(nil) = %q, want empty", got)
	}
	cfg := &Config{Git: &GitConfig{}}
	if got := ResolveGitAccessToken(cfg); got != "" {
		t.Fatalf("default access token = %q, want empty", got)
	}
	if got := ResolveGitAccessTokenUsername(cfg); got != DefaultGitTokenUsername {
		t.Fatalf("default username = %q, want %q", got, DefaultGitTokenUsername)
	}

	// 环境变量兜底。
	t.Setenv(envGitAccessToken, "ghp_from_env")
	if got := ResolveGitAccessToken(cfg); got != "ghp_from_env" {
		t.Fatalf("env access token = %q, want ghp_from_env", got)
	}

	// config 优先于环境变量，且首尾空白被忽略。
	cfg.Git.AccessToken = "  ghp_from_config  "
	if got := ResolveGitAccessToken(cfg); got != "ghp_from_config" {
		t.Fatalf("config access token = %q, want ghp_from_config", got)
	}
	if got := ResolveGitAccessToken(&Config{Git: &GitConfig{AccessToken: "   "}}); got != "ghp_from_env" {
		t.Fatalf("blank config access token = %q, want env fallback", got)
	}

	// yaml 解析：git.access_token / git.username 正确绑定。
	cfg = defaultConfig(LoadOptions{})
	if err := applyConfigData(cfg, []byte("git:\n  access_token: ghp_yaml\n  username: alice\n"), LoadOptions{}); err != nil {
		t.Fatalf("applyConfigData: %v", err)
	}
	if got := ResolveGitAccessToken(cfg); got != "ghp_yaml" {
		t.Fatalf("yaml access token = %q, want ghp_yaml", got)
	}
	if got := ResolveGitAccessTokenUsername(cfg); got != "alice" {
		t.Fatalf("yaml username = %q, want alice", got)
	}
}

// TestResolveDatabaseLogLevel 校验 database.log_level 的默认值与归一化规则：
// 未配置 / 空值 / 非法值都收敛到 warn，别名 warning 视作 warn，大小写与空白被忽略。
func TestResolveDatabaseLogLevel(t *testing.T) {
	// 默认配置应为 warn。
	if got := ResolveDatabaseLogLevel(defaultConfig(LoadOptions{})); got != DatabaseLogLevelWarn {
		t.Fatalf("default level = %q, want %q", got, DatabaseLogLevelWarn)
	}

	cases := []struct {
		raw  string
		want string
	}{
		{"", DatabaseLogLevelWarn},
		{"  ", DatabaseLogLevelWarn},
		{"warn", DatabaseLogLevelWarn},
		{"WARN", DatabaseLogLevelWarn},
		{" warning ", DatabaseLogLevelWarn},
		{"info", DatabaseLogLevelInfo},
		{"Info", DatabaseLogLevelInfo},
		{"error", DatabaseLogLevelError},
		{"silent", DatabaseLogLevelSilent},
		{"verbose", DatabaseLogLevelWarn}, // 非法值回退
		{"trace", DatabaseLogLevelWarn},   // 非法值回退（GORM 无 trace 级别）
	}
	for _, tc := range cases {
		cfg := defaultConfig(LoadOptions{})
		cfg.Database.LogLevel = tc.raw
		if got := ResolveDatabaseLogLevel(cfg); got != tc.want {
			t.Errorf("ResolveDatabaseLogLevel(%q) = %q, want %q", tc.raw, got, tc.want)
		}
	}

	// nil / 缺段必须安全返回默认级别。
	if got := ResolveDatabaseLogLevel(nil); got != DefaultDatabaseLogLevel {
		t.Errorf("ResolveDatabaseLogLevel(nil) = %q, want %q", got, DefaultDatabaseLogLevel)
	}
	if got := ResolveDatabaseLogLevel(&Config{}); got != DefaultDatabaseLogLevel {
		t.Errorf("ResolveDatabaseLogLevel(no database) = %q, want %q", got, DefaultDatabaseLogLevel)
	}
}

// TestLoadConfigDatabaseLogLevel 校验 database.log_level 的 YAML 合并语义：
// 未声明时保留默认值，显式声明时按文件取值。
func TestLoadConfigDatabaseLogLevel(t *testing.T) {
	// 只声明 driver，log_level 应保持默认 warn。
	writeConfig(t, "database:\n  driver: sqlite\n")
	cfg, err := LoadConfig()
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if cfg.Database.LogLevel != DefaultDatabaseLogLevel {
		t.Errorf("log_level = %q, want %q", cfg.Database.LogLevel, DefaultDatabaseLogLevel)
	}

	// 显式声明时按文件取值。
	writeConfig(t, "database:\n  driver: sqlite\n  log_level: info\n")
	cfg, err = LoadConfig()
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if got := ResolveDatabaseLogLevel(cfg); got != DatabaseLogLevelInfo {
		t.Errorf("log_level = %q, want %q", got, DatabaseLogLevelInfo)
	}
}

// TestAgentHistoryToolResultMaxRunes 校验 agent.history.tool_result_max_runes：
// 未配置时默认 2000，显式 0 表示不截断，显式正数按配置生效。
func TestAgentHistoryToolResultMaxRunes(t *testing.T) {
	cfg := defaultConfig(LoadOptions{})
	if got := cfg.Agent.History.ToolResultMaxRunesValue(); got != DefaultToolResultMaxRunes {
		t.Fatalf("default = %d, want %d", got, DefaultToolResultMaxRunes)
	}

	writeConfig(t, "agent:\n  history:\n    tool_result_max_runes: 0\n")
	loaded, err := LoadConfig()
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if got := loaded.Agent.History.ToolResultMaxRunesValue(); got != 0 {
		t.Errorf("explicit 0 = %d, want 0 (disable truncation)", got)
	}

	writeConfig(t, "agent:\n  history:\n    tool_result_max_runes: 3000\n")
	loaded, err = LoadConfig()
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if got := loaded.Agent.History.ToolResultMaxRunesValue(); got != 3000 {
		t.Errorf("explicit 3000 = %d, want 3000", got)
	}
}

// clearProxyEnv 清空代理相关的环境变量（含大写形式），避免宿主机环境影响测试。
func clearProxyEnv(t *testing.T) {
	t.Helper()
	for _, key := range []string{
		"HTTP_PROXY", "http_proxy",
		"HTTPS_PROXY", "https_proxy",
		"NO_PROXY", "no_proxy",
		"ALL_PROXY", "all_proxy",
	} {
		t.Setenv(key, "")
	}
}

// TestProxyConfigOutboundProxy 校验 proxy 段解析：配置只描述取值，
// 并通过 OutboundProxy 暴露给 utils.ProxySettings.FromConfig；
// 代理选择 / 直连行为由 utils.ProxySettings 自身测试覆盖。
func TestProxyConfigOutboundProxy(t *testing.T) {
	writeConfig(t, `proxy:
  http_proxy: http://10.110.1.11:7890
  https_proxy: http://10.110.1.12:7890
  no_proxy: internal.example.com
`)
	cfg, err := LoadConfig()
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}

	httpProxy, httpsProxy, noProxy := cfg.Proxy.OutboundProxy()
	if httpProxy != "http://10.110.1.11:7890" {
		t.Errorf("http_proxy = %q, want http://10.110.1.11:7890", httpProxy)
	}
	if httpsProxy != "http://10.110.1.12:7890" {
		t.Errorf("https_proxy = %q, want http://10.110.1.12:7890", httpsProxy)
	}
	if noProxy != "internal.example.com" {
		t.Errorf("no_proxy = %q, want internal.example.com", noProxy)
	}
}

// TestProxyConfigNilSource 校验 nil 的 ProxyConfig 作为代理来源时返回三个空串，
// 且不读取环境变量（环境变量读取只发生在 utils.SystemProxySettings）。
func TestProxyConfigNilSource(t *testing.T) {
	clearProxyEnv(t)
	t.Setenv("http_proxy", "http://env-proxy:8080")
	t.Setenv("https_proxy", "http://env-proxy:8080")

	httpProxy, httpsProxy, noProxy := (*ProxyConfig)(nil).OutboundProxy()
	if httpProxy != "" || httpsProxy != "" || noProxy != "" {
		t.Errorf("nil ProxyConfig.OutboundProxy() = (%q, %q, %q), want empty", httpProxy, httpsProxy, noProxy)
	}
}

// TestResolveContainerBaseURL 校验容器代理上游地址：
// 未配置回退默认值，显式配置按文件取值，空白视为未配置。
func TestResolveContainerBaseURL(t *testing.T) {
	writeConfig(t, "container:\n  default_runtime: docker\n")
	cfg, err := LoadConfig()
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if got := ResolveContainerBaseURL(cfg); got != DefaultContainerBaseURL {
		t.Errorf("default base_url = %q, want %q", got, DefaultContainerBaseURL)
	}
	// 默认配置本身也应已填好，避免路由层再写一份兜底。
	if cfg.Container.BaseURL != DefaultContainerBaseURL {
		t.Errorf("cfg.Container.BaseURL = %q, want %q", cfg.Container.BaseURL, DefaultContainerBaseURL)
	}

	writeConfig(t, "container:\n  base_url: http://localhost:80\n")
	cfg, err = LoadConfig()
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if got := ResolveContainerBaseURL(cfg); got != "http://localhost:80" {
		t.Errorf("base_url = %q, want http://localhost:80", got)
	}

	// nil / 缺段同样回退默认值。
	if got := ResolveContainerBaseURL(nil); got != DefaultContainerBaseURL {
		t.Errorf("nil cfg base_url = %q, want %q", got, DefaultContainerBaseURL)
	}
}
