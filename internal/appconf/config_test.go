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
		cfg.Pending.MaxAge != 72*time.Hour || cfg.LLM.Model != "cec-ds-flash" ||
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
