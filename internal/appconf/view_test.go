package appconf

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func testConfig(t *testing.T) *Config {
	t.Helper()
	cfg, err := Load(filepath.Join(t.TempDir(), "missing.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func TestViewRoundTripKeepsAllFields(t *testing.T) {
	cfg := testConfig(t)
	cfg.Server.Listen = "127.0.0.1:9797"
	cfg.Sync.Interval = 45 * time.Second
	cfg.Sync.Overlap = 30 * time.Second
	cfg.Sync.Concurrency = 3
	cfg.Sync.BootstrapDays = 14
	cfg.Store.DSN = "~/custom/board.db"
	cfg.Store.RetentionDays = 90
	cfg.Pending.MaxAge = 24 * time.Hour
	cfg.LLM.BaseURL = "https://llm.example/v1"
	cfg.LLM.Model = "m1"
	cfg.LLM.APIKeyEnv = "CUSTOM_LLM_KEY"
	cfg.LLM.IncludePrivate = false
	cfg.LLM.DailyCallBudget = 7
	cfg.LLM.AllowDomains = []string{"example.com", "internal.example"}
	cfg.Mcp.AllowSend = true
	cfg.Mcp.SendAllowlist = []string{"chat-1"}
	cfg.Lanxin.StatePath = "~/state.json"
	cfg.Lanxin.Profile = "work"

	v := ViewFromConfig(cfg, "/tmp/config.yaml")
	got := ConfigFromView(v)
	if got.Server.Listen != cfg.Server.Listen ||
		got.Sync.Interval != cfg.Sync.Interval ||
		got.Sync.Overlap != cfg.Sync.Overlap ||
		got.Sync.Concurrency != cfg.Sync.Concurrency ||
		got.Sync.BootstrapDays != cfg.Sync.BootstrapDays ||
		got.Store.DSN != cfg.Store.DSN ||
		got.Store.RetentionDays != cfg.Store.RetentionDays ||
		got.Pending.MaxAge != cfg.Pending.MaxAge ||
		got.LLM.BaseURL != cfg.LLM.BaseURL ||
		got.LLM.Model != cfg.LLM.Model ||
		got.LLM.APIKeyEnv != cfg.LLM.APIKeyEnv ||
		got.LLM.IncludePrivate != cfg.LLM.IncludePrivate ||
		got.LLM.DailyCallBudget != cfg.LLM.DailyCallBudget ||
		got.Mcp.AllowSend != cfg.Mcp.AllowSend ||
		got.Lanxin.StatePath != cfg.Lanxin.StatePath ||
		got.Lanxin.Profile != cfg.Lanxin.Profile {
		t.Fatalf("round trip mismatch:\n got=%+v\nwant=%+v", got, cfg)
	}
	if strings.Join(got.LLM.AllowDomains, ",") != "example.com,internal.example" {
		t.Fatalf("allow domains=%v", got.LLM.AllowDomains)
	}
	if strings.Join(got.Mcp.SendAllowlist, ",") != "chat-1" {
		t.Fatalf("send allowlist=%v", got.Mcp.SendAllowlist)
	}
}

func TestViewNeverExposesAPIKey(t *testing.T) {
	cfg := testConfig(t)
	cfg.LLM.APIKeyEnv = "TEST_LANXIN_BOARD_VIEW_KEY"
	t.Setenv(cfg.LLM.APIKeyEnv, "super-secret-value")
	v := ViewFromConfig(cfg, "/tmp/config.yaml")
	if !v.LLMAPIKeyConfigured {
		t.Fatal("api key configured flag should be true")
	}
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "super-secret-value") {
		t.Fatalf("view leaked api key: %s", b)
	}
}

func TestValidateRejectsUnsafeValues(t *testing.T) {
	tests := []struct {
		name string
		edit func(*Config)
		want string
	}{
		{"listen empty", func(c *Config) { c.Server.Listen = "" }, "监听地址"},
		{"listen no port", func(c *Config) { c.Server.Listen = "127.0.0.1" }, "host:port"},
		{"listen port range", func(c *Config) { c.Server.Listen = "127.0.0.1:70000" }, "1-65535"},
		{"interval too small", func(c *Config) { c.Sync.Interval = 5 * time.Second }, "同步间隔"},
		{"relative dsn", func(c *Config) { c.Store.DSN = "data/board.db" }, "数据库路径"},
		{"bad llm url", func(c *Config) { c.LLM.BaseURL = "ftp://x/y" }, "http(s)"},
		{"empty model", func(c *Config) { c.LLM.BaseURL = "https://llm.example/v1"; c.LLM.Model = "" }, "llm.model"},
		{"bad env", func(c *Config) { c.LLM.APIKeyEnv = "1-BAD" }, "环境变量"},
		{"bad domain", func(c *Config) { c.LLM.AllowDomains = []string{"https://x/y"} }, "域名"},
		{"relative state", func(c *Config) { c.Lanxin.StatePath = "state.json" }, "凭证路径"},
		{"empty profile", func(c *Config) { c.Lanxin.Profile = "" }, "profile"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg := testConfig(t)
			tc.edit(cfg)
			err := Validate(cfg)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err=%v, want contains %q", err, tc.want)
			}
		})
	}
}

func TestSaveWritesPrivateConfigAndPreservesOnFailure(t *testing.T) {
	cfg := testConfig(t)
	path := filepath.Join(t.TempDir(), "nested", "config.yaml")
	if err := Save(path, cfg); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Fatalf("perm=%o, want 600", st.Mode().Perm())
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), configHeader) {
		t.Fatal("missing generated header")
	}
	if _, err := Load(path); err != nil {
		t.Fatalf("saved config cannot be loaded: %v", err)
	}

	before := string(b)
	bad := testConfig(t)
	bad.Server.Listen = "broken"
	if err := Save(path, bad); err == nil {
		t.Fatal("invalid config should not save")
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != before {
		t.Fatal("invalid save must not touch existing config")
	}
}
