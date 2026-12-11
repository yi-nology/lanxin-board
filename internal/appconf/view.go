package appconf

import (
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	oekitconfig "github.com/oekit/core/config"
	"gopkg.in/yaml.v3"

	"lanxin-board/internal/fsutil"
)

// Path 返回配置文件位置；LANXIN_BOARD_CONFIG 可覆盖（测试/多实例用）。
func Path() string {
	if p := os.Getenv("LANXIN_BOARD_CONFIG"); p != "" {
		return p
	}
	home, _ := os.UserHomeDir()
	return home + "/.lanxin-board/config.yaml"
}

// View 是设置页可读写的完整配置视图（config.yaml 的全部字段）。
// 注意：LLM API key 不在这里，也不允许从网页写入；只返回环境变量名和
// 是否已设置，避免密钥进入浏览器、日志或 git。
type View struct {
	Path string `json:"config_path"`

	Listen              string `json:"listen"`
	SyncIntervalSeconds int    `json:"sync_interval_seconds"`
	SyncOverlapSeconds  int    `json:"sync_overlap_seconds"`
	SyncConcurrency     int    `json:"sync_concurrency"`
	BootstrapDays       int    `json:"bootstrap_days"`

	DSN               string `json:"dsn"`
	RetentionDays     int    `json:"retention_days"`
	PendingMaxAgeHour int    `json:"pending_max_age_hours"`

	LLMBaseURL          string   `json:"llm_base_url"`
	LLMModel            string   `json:"llm_model"`
	LLMAPIKeyEnv        string   `json:"llm_api_key_env"`
	LLMAPIKeyConfigured bool     `json:"llm_api_key_configured"`
	LLMIncludePrivate   bool     `json:"llm_include_private"`
	LLMDailyCallBudget  int      `json:"llm_daily_call_budget"`
	LLMAllowDomains     []string `json:"llm_allow_domains"`

	MCPAllowSend     bool     `json:"mcp_allow_send"`
	MCPSendAllowlist []string `json:"mcp_send_allowlist"`

	LanxinStatePath    string `json:"lanxin_state_path"`
	LanxinProfile      string `json:"lanxin_profile"`
	LanxinCallbackAddr string `json:"lanxin_callback_addr"`
}

// ViewFromConfig 把运行配置转成网页视图。path 仅用于展示/保存定位。
func ViewFromConfig(c *Config, path string) View {
	v := View{Path: path}
	if c == nil {
		return v
	}
	v.Listen = c.Server.Listen
	v.SyncIntervalSeconds = int(c.Sync.Interval / time.Second)
	v.SyncOverlapSeconds = int(c.Sync.Overlap / time.Second)
	v.SyncConcurrency = c.Sync.Concurrency
	v.BootstrapDays = c.Sync.BootstrapDays
	v.DSN = c.Store.DSN
	v.RetentionDays = c.Store.RetentionDays
	v.PendingMaxAgeHour = int(c.Pending.MaxAge / time.Hour)
	v.LLMBaseURL = c.LLM.BaseURL
	v.LLMModel = c.LLM.Model
	v.LLMAPIKeyEnv = c.LLM.APIKeyEnv
	v.LLMAPIKeyConfigured = os.Getenv(c.LLM.APIKeyEnv) != ""
	v.LLMIncludePrivate = c.LLM.IncludePrivate
	v.LLMDailyCallBudget = c.LLM.DailyCallBudget
	v.LLMAllowDomains = append([]string(nil), c.LLM.AllowDomains...)
	v.MCPAllowSend = c.Mcp.AllowSend
	v.MCPSendAllowlist = append([]string(nil), c.Mcp.SendAllowlist...)
	v.LanxinStatePath = c.Lanxin.StatePath
	v.LanxinProfile = c.Lanxin.Profile
	v.LanxinCallbackAddr = c.Lanxin.CallbackAddr
	return v
}

// ConfigFromView 把网页表单还原成配置对象；所有时间都按秒/小时输入。
func ConfigFromView(v View) *Config {
	return &Config{
		Server: Server{Listen: strings.TrimSpace(v.Listen)},
		Sync: Sync{
			Interval:      time.Duration(v.SyncIntervalSeconds) * time.Second,
			Overlap:       time.Duration(v.SyncOverlapSeconds) * time.Second,
			Concurrency:   v.SyncConcurrency,
			BootstrapDays: v.BootstrapDays,
		},
		Store: Store{DSN: strings.TrimSpace(v.DSN), RetentionDays: v.RetentionDays},
		Pending: Pending{
			MaxAge: time.Duration(v.PendingMaxAgeHour) * time.Hour,
		},
		LLM: LLM{
			BaseURL:         strings.TrimSpace(v.LLMBaseURL),
			Model:           strings.TrimSpace(v.LLMModel),
			APIKeyEnv:       strings.TrimSpace(v.LLMAPIKeyEnv),
			IncludePrivate:  v.LLMIncludePrivate,
			DailyCallBudget: v.LLMDailyCallBudget,
			AllowDomains:    cleanList(v.LLMAllowDomains),
		},
		Mcp: Mcp{
			AllowSend:     v.MCPAllowSend,
			SendAllowlist: cleanList(v.MCPSendAllowlist),
		},
		Lanxin: Lanxin{
			StatePath:    strings.TrimSpace(v.LanxinStatePath),
			Profile:      strings.TrimSpace(v.LanxinProfile),
			CallbackAddr: strings.TrimSpace(v.LanxinCallbackAddr),
		},
	}
}

func cleanList(in []string) []string {
	out := make([]string, 0, len(in))
	seen := make(map[string]struct{}, len(in))
	for _, s := range in {
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		if _, ok := seen[s]; ok {
			continue
		}
		seen[s] = struct{}{}
		out = append(out, s)
	}
	return out
}

// Validate 在写盘前做完整校验：范围、监听地址、URL、路径与列表项。
func Validate(c *Config) error {
	if c == nil {
		return fmt.Errorf("配置为空")
	}
	if strings.TrimSpace(c.Server.Listen) == "" {
		return fmt.Errorf("监听地址不能为空")
	}
	host, port, err := net.SplitHostPort(c.Server.Listen)
	if err != nil {
		return fmt.Errorf("监听地址必须是 host:port（如 127.0.0.1:8787）: %v", err)
	}
	if host != "" && net.ParseIP(host) == nil && !validHostname(host) {
		return fmt.Errorf("监听地址的主机名不合法: %s", host)
	}
	portNum, perr := strconv.Atoi(port)
	if perr != nil || portNum < 1 || portNum > 65535 {
		return fmt.Errorf("监听端口必须在 1-65535 之间")
	}
	if c.Sync.Interval < 30*time.Second || c.Sync.Interval > 10*time.Minute {
		return fmt.Errorf("同步间隔必须在 30 秒到 10 分钟之间")
	}
	if c.Sync.Overlap < 0 || c.Sync.Overlap > 5*time.Minute {
		return fmt.Errorf("同步重叠窗口必须在 0 到 5 分钟之间")
	}
	if c.Sync.Concurrency < 1 || c.Sync.Concurrency > 8 {
		return fmt.Errorf("同步并发必须在 1-8 之间")
	}
	if c.Sync.BootstrapDays < 1 || c.Sync.BootstrapDays > 90 {
		return fmt.Errorf("首次回看天数必须在 1-90 之间")
	}
	if c.Lanxin.CallbackAddr != "" {
		host, port, cerr := net.SplitHostPort(c.Lanxin.CallbackAddr)
		if cerr != nil {
			return fmt.Errorf("lanxin.callback_addr 必须是 host:port（如 127.0.0.1:8765）: %v", cerr)
		}
		_ = host
		portNum, perr := strconv.Atoi(port)
		if perr != nil || portNum < 1 || portNum > 65535 {
			return fmt.Errorf("lanxin.callback_addr 端口必须在 1-65535 之间")
		}
	}
	// LLM 可选：配置了 base_url 时必须有 model（网关必需参数）；只配 key
	// 不配 base_url 视为未开启。
	if strings.TrimSpace(c.LLM.BaseURL) != "" {
		if u, cerr := url.Parse(strings.TrimSpace(c.LLM.BaseURL)); cerr != nil ||
			(u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return fmt.Errorf("llm.base_url 必须是 http(s) 地址")
		}
		if strings.TrimSpace(c.LLM.Model) == "" {
			return fmt.Errorf("配置了 llm.base_url 时必须同时配置 llm.model")
		}
	}
	if c.Store.DSN == "" {
		return fmt.Errorf("数据库路径不能为空")
	}
	if !filepath.IsAbs(ExpandHome(c.Store.DSN)) {
		return fmt.Errorf("数据库路径必须是绝对路径或 ~/ 开头")
	}
	if c.Store.RetentionDays < 1 || c.Store.RetentionDays > 365 {
		return fmt.Errorf("消息保留天数必须在 1-365 之间")
	}
	if c.Pending.MaxAge < time.Hour || c.Pending.MaxAge > 30*24*time.Hour {
		return fmt.Errorf("待回复有效期必须在 1-720 小时之间")
	}
	if !validEnvName(c.LLM.APIKeyEnv) {
		return fmt.Errorf("LLM key 环境变量名不合法")
	}
	if c.LLM.DailyCallBudget < 0 || c.LLM.DailyCallBudget > 10000 {
		return fmt.Errorf("LLM 每日调用预算必须在 0-10000 之间")
	}
	for _, d := range c.LLM.AllowDomains {
		if !validDomain(d) {
			return fmt.Errorf("LLM 域名不合法: %s", d)
		}
	}
	for _, cid := range c.Mcp.SendAllowlist {
		if strings.TrimSpace(cid) == "" {
			return fmt.Errorf("MCP 发送白名单不能包含空项")
		}
	}
	if c.Lanxin.StatePath != "" && !filepath.IsAbs(ExpandHome(c.Lanxin.StatePath)) {
		return fmt.Errorf("蓝信凭证路径必须是绝对路径或 ~/ 开头")
	}
	if c.Lanxin.Profile == "" {
		return fmt.Errorf("蓝信 profile 不能为空")
	}
	// 兜底：结构体 tag 的范围校验（上面的显式检查负责给出中文提示）。
	if err := oekitconfig.ValidateTags(c); err != nil {
		return fmt.Errorf("配置范围不合法: %w", err)
	}
	return nil
}

func validHostname(s string) bool {
	if strings.ContainsAny(s, " /\\") {
		return false
	}
	for _, r := range s {
		if r == ':' || r == 0 {
			return false
		}
	}
	return true
}

func validEnvName(s string) bool {
	if s == "" {
		return false
	}
	for i, r := range s {
		if r == '_' || (r >= 'A' && r <= 'Z') || (r >= 'a' && r <= 'z') || (i > 0 && r >= '0' && r <= '9') {
			continue
		}
		return false
	}
	return true
}

func validDomain(s string) bool {
	s = strings.TrimSpace(s)
	if s == "" || strings.ContainsAny(s, "/\\ ") {
		return false
	}
	if strings.Contains(s, "://") {
		return false
	}
	return true
}

const configHeader = `# 蓝信关注看板配置（由设置页维护）。
# 保存会重写本文件，手写注释会丢失；LLM key 只从环境变量读取，不写在这里。
`

// Save 校验后原子写入 config.yaml（0600）。先写同目录临时文件并用 Load
// 严格回读，确认能再次解析后才 rename，避免写坏正在使用的配置。
func Save(path string, c *Config) error {
	if strings.TrimSpace(path) == "" {
		return fmt.Errorf("配置文件路径为空")
	}
	if err := Validate(c); err != nil {
		return err
	}
	b, err := yaml.Marshal(c)
	if err != nil {
		return fmt.Errorf("序列化配置失败: %w", err)
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("创建配置目录失败: %w", err)
	}
	// 原子写收敛到 fsutil：临时文件（写/刷盘/权限）由统一原语完成；
	// 这里只保留「rename 前严格回读校验」这一步。
	tmp, cleanup, err := fsutil.WriteTemp(dir, ".config-*.yaml", []byte(configHeader+string(b)), 0o600)
	if err != nil {
		return fmt.Errorf("写入临时配置失败: %w", err)
	}
	defer cleanup()
	if _, err := Load(tmp); err != nil {
		return fmt.Errorf("配置回读校验失败: %w", err)
	}
	if err := fsutil.RenameReplace(tmp, path); err != nil {
		return fmt.Errorf("替换配置文件失败: %w", err)
	}
	return nil
}
