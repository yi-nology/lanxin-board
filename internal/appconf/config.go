package appconf

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"

	oekitconfig "github.com/oekit/core/config"
)

type Config struct {
	Server  Server  `yaml:"server"`
	Sync    Sync    `yaml:"sync"`
	Store   Store   `yaml:"store"`
	Pending Pending `yaml:"pending"`
	LLM     LLM     `yaml:"llm"`
	Mcp     Mcp     `yaml:"mcp"`
	Lanxin  Lanxin  `yaml:"lanxin"`
}

type Server struct {
	// 注意：不加 require 标签——oekit/core 的 FillDefaults 永不填充 require 字段，
	// 而无 FieldSet 时 ValidateTags 又把 require 字段的零值判为错误；listen 有
	// 明确默认值，require 与 default 在此互斥。
	Listen string `yaml:"listen" default:"127.0.0.1:8787" env:"LANXIN_BOARD_LISTEN"`
}

type Sync struct {
	Interval      time.Duration `yaml:"interval" default:"120s" env:"LANXIN_BOARD_SYNC_INTERVAL" range:"[30s,10m]"`
	Overlap       time.Duration `yaml:"overlap" default:"90s" range:"[0s,5m]"`
	Concurrency   int           `yaml:"concurrency" default:"4" range:"[1,8]"`
	BootstrapDays int           `yaml:"bootstrap_days" default:"7" range:"[1,90]"`
}

type Store struct {
	DSN           string `yaml:"dsn" default:"~/.lanxin-board/data/board.db"`
	RetentionDays int    `yaml:"retention_days" default:"30" range:"[1,365]"`
}

type Pending struct {
	MaxAge time.Duration `yaml:"max_age" default:"72h" range:"[1h,720h]"`
}

type LLM struct {
	// base_url/model 不设内置默认（开源发布）：不配置即 LLM 关闭，看板走
	// 规则摘要，其余功能不受影响。
	BaseURL         string   `yaml:"base_url"`
	Model           string   `yaml:"model"`
	APIKeyEnv       string   `yaml:"api_key_env" default:"LANXIN_BOARD_LLM_KEY"`
	IncludePrivate  bool     `yaml:"include_private" default:"true"`
	DailyCallBudget int      `yaml:"daily_call_budget" default:"200" range:"[0,10000]"`
	// allow_domains 为空时自动放行 base_url 的主机名（urlguard SSRF 豁免
	// 跟随所配网关）；显式列表用于多网关/内网 IP 场景，与自动项合并生效。
	AllowDomains []string `yaml:"allow_domains"`
}

type Mcp struct {
	AllowSend     bool     `yaml:"allow_send" default:"false"`
	SendAllowlist []string `yaml:"send_allowlist"`
}

type Lanxin struct {
	StatePath string `yaml:"state_path"`
	Profile   string `yaml:"profile" default:"default"`
	// callback_addr 是浏览器授权的本地回调监听地址（http://<addr> 同时作为
	// OAuth redirect_uri）。空 = 沿用凭证库 redirect_uri 或默认 127.0.0.1:8765；
	// 显式配置可改端口/绑定（需与蓝信开放平台登记的 redirect 一致）。
	CallbackAddr string `yaml:"callback_addr"`
}

// Load 读取配置文件（不存在则全默认）。
//
// 优先级：yaml 显式值（含显式零值 false/0/""）> env > default。
//
// 文件存在时 LoadFile 内部已按 FieldSetFromYAML 依次执行
// ApplyEnv → FillDefaults → ValidateTags（见 core/config 的 applyTagPasses），
// 显式 yaml 零值因此被保留。此处**不得再用无 FieldSet 的 pass 重跑**：
// FillDefaults 对零值无 FieldSet 时会用 default 覆盖显式零值。
// 文件不存在时才在此接线 ApplyEnv → FillDefaults → ValidateTags。
func Load(path string) (*Config, error) {
	cfg := Config{}
	if _, err := os.Stat(path); err == nil {
		if err := oekitconfig.LoadFile(path, &cfg, oekitconfig.WithStrict()); err != nil {
			return nil, err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	} else {
		if err := oekitconfig.ApplyEnv(&cfg); err != nil {
			return nil, err
		}
		if err := oekitconfig.FillDefaults(&cfg); err != nil {
			return nil, err
		}
		if err := oekitconfig.ValidateTags(&cfg); err != nil {
			return nil, err
		}
	}
	cfg.Store.DSN = ExpandHome(cfg.Store.DSN)
	cfg.Lanxin.StatePath = ExpandHome(cfg.Lanxin.StatePath)
	return &cfg, nil
}

// BoardTokenPath 返回 daemon 写入 board-token 的路径：store.dsn 指向
// <dir>/data/board.db 时 token 位于 <dir>/board-token。MCP 客户端与 daemon
// 必须使用同一算法，避免两处各自拼路径导致读不到 token。
func BoardTokenPath(dsn string) string {
	return filepath.Join(filepath.Dir(filepath.Dir(dsn)), "board-token")
}

// ExpandHome 展开 ~ / ~/ 前缀；其他路径原样返回。
func ExpandHome(p string) string {
	if p == "" || p[0] != '~' {
		return p
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return p
	}
	if p == "~" {
		return home
	}
	if strings.HasPrefix(p, "~/") {
		return filepath.Join(home, p[2:])
	}
	return p
}
