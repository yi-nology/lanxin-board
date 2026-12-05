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
	BaseURL         string   `yaml:"base_url" default:"https://tokens.kylinos.cn/v1"`
	Model           string   `yaml:"model" default:"cec-ds-flash"`
	APIKeyEnv       string   `yaml:"api_key_env" default:"LANXIN_BOARD_LLM_KEY"`
	IncludePrivate  bool     `yaml:"include_private" default:"true"`
	DailyCallBudget int      `yaml:"daily_call_budget" default:"200" range:"[0,10000]"`
	AllowDomains    []string `yaml:"allow_domains" default:"kylinos.cn"`
}

type Mcp struct {
	AllowSend     bool     `yaml:"allow_send" default:"false"`
	SendAllowlist []string `yaml:"send_allowlist"`
}

type Lanxin struct {
	StatePath string `yaml:"state_path"`
	Profile   string `yaml:"profile" default:"default"`
}

// Load 读取配置文件（不存在则全默认），yaml > env > default。
func Load(path string) (*Config, error) {
	cfg := Config{}
	if _, err := os.Stat(path); err == nil {
		if err := oekitconfig.LoadFile(path, &cfg, oekitconfig.WithStrict()); err != nil {
			return nil, err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if err := oekitconfig.ApplyEnv(&cfg); err != nil {
		return nil, err
	}
	if err := oekitconfig.FillDefaults(&cfg); err != nil {
		return nil, err
	}
	if err := oekitconfig.ValidateTags(&cfg); err != nil {
		return nil, err
	}
	cfg.Store.DSN = ExpandHome(cfg.Store.DSN)
	cfg.Lanxin.StatePath = ExpandHome(cfg.Lanxin.StatePath)
	return &cfg, nil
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
