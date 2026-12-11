package appconf

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func writeFile(t *testing.T, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestLoadDefaultsWhenFileMissing(t *testing.T) {
	cfg, err := Load(filepath.Join(t.TempDir(), "nope.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Server.Listen != "127.0.0.1:8787" || cfg.Sync.Interval != 120*time.Second ||
		cfg.Sync.Overlap != 90*time.Second || cfg.Sync.Concurrency != 4 ||
		cfg.Sync.BootstrapDays != 7 || cfg.Store.RetentionDays != 30 ||
		cfg.Pending.MaxAge != 72*time.Hour || cfg.LLM.BaseURL != "" ||
		cfg.LLM.Model != "" || cfg.LLM.AllowDomains != nil ||
		cfg.LLM.IncludePrivate != true || cfg.Mcp.AllowSend != false {
		t.Fatalf("defaults wrong: %+v", cfg)
	}
}

func TestLoadStrictRejectsUnknownKey(t *testing.T) {
	p := writeFile(t, "server:\n  lissten: \"127.0.0.1:9999\"\n")
	if _, err := Load(p); err == nil {
		t.Fatal("expected unknown-key error")
	}
}

func TestLoadRangeViolation(t *testing.T) {
	p := writeFile(t, "sync:\n  interval: 5s\n")
	if _, err := Load(p); err == nil {
		t.Fatal("expected range violation for interval below 30s")
	}
}

func TestLoadEnvOverridesDefault(t *testing.T) {
	t.Setenv("LANXIN_BOARD_SYNC_INTERVAL", "3m")
	cfg, err := Load(filepath.Join(t.TempDir(), "nope.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Sync.Interval != 3*time.Minute {
		t.Fatalf("env override failed: %v", cfg.Sync.Interval)
	}
}

func TestExpandHome(t *testing.T) {
	home, _ := os.UserHomeDir()
	if got := ExpandHome("~/x/y.db"); got != filepath.Join(home, "x/y.db") {
		t.Fatalf("got %q", got)
	}
	if got := ExpandHome("/abs/path"); got != "/abs/path" {
		t.Fatalf("got %q", got)
	}
}

func TestLoadExplicitValuesSurvive(t *testing.T) {
	p := writeFile(t, "llm:\n  include_private: false\nmcp:\n  allow_send: true\nsync:\n  interval: 30s\n")
	cfg, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.LLM.IncludePrivate != false || cfg.Mcp.AllowSend != true || cfg.Sync.Interval != 30*time.Second {
		t.Fatalf("explicit yaml values overwritten: include_private=%v allow_send=%v interval=%v",
			cfg.LLM.IncludePrivate, cfg.Mcp.AllowSend, cfg.Sync.Interval)
	}
}

func TestLoadExplicitZeroBudgetSurvives(t *testing.T) {
	p := writeFile(t, "llm:\n  daily_call_budget: 0\n")
	cfg, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.LLM.DailyCallBudget != 0 {
		t.Fatalf("explicit zero overwritten by default: %d", cfg.LLM.DailyCallBudget)
	}
}

func TestLoadEnvFillsFieldAbsentFromFile(t *testing.T) {
	t.Setenv("LANXIN_BOARD_SYNC_INTERVAL", "3m")
	p := writeFile(t, "llm:\n  model: test-model\n")
	cfg, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Sync.Interval != 3*time.Minute {
		t.Fatalf("env did not fill field absent from file: %v", cfg.Sync.Interval)
	}
}

func TestBoardTokenPath(t *testing.T) {
	dsn := filepath.Join(t.TempDir(), "home", "data", "board.db")
	want := filepath.Join(filepath.Dir(filepath.Dir(dsn)), "board-token")
	if got := BoardTokenPath(dsn); got != want {
		t.Fatalf("BoardTokenPath=%q, want %q", got, want)
	}
	// 正常部署形态：~/.lanxin-board/data/board.db → ~/.lanxin-board/board-token
	if got := BoardTokenPath("/home/u/.lanxin-board/data/board.db"); got != "/home/u/.lanxin-board/board-token" {
		t.Fatalf("got %q", got)
	}
}
