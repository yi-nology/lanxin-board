package service

import (
	"path/filepath"
	"strings"
	"testing"

	"lanxin-board/internal/appconf"
)

func TestMcpInfo(t *testing.T) {
	dsn := filepath.Join(t.TempDir(), "home", "data", "board.db")
	cfg := &appconf.Config{
		Store: appconf.Store{DSN: dsn},
		Mcp: appconf.Mcp{
			AllowSend:     true,
			SendAllowlist: []string{"c1", "c2"},
		},
	}
	svc := New(Deps{Cfg: cfg})
	info := svc.McpInfo()

	if info.Command == "" {
		t.Fatal("command empty")
	}
	if len(info.Args) != 1 || info.Args[0] != "mcp" {
		t.Fatalf("args=%v", info.Args)
	}
	if !info.AllowSend || len(info.SendAllowlist) != 2 {
		t.Fatalf("allow=%v list=%v", info.AllowSend, info.SendAllowlist)
	}
	wantToken := filepath.Join(filepath.Dir(filepath.Dir(dsn)), "board-token")
	if info.TokenPath != wantToken {
		t.Fatalf("token_path=%q, want %q", info.TokenPath, wantToken)
	}
	if len(info.Tools) != 10 || info.Tools[9].Name != "lanxin_reply" {
		t.Fatalf("tools=%+v", info.Tools)
	}
	for _, tool := range info.Tools {
		if tool.Description == "" {
			t.Fatalf("tool %q missing description", tool.Name)
		}
	}
	if len(info.Prompts) != 1 || info.Prompts[0].Name != "lanxin-daily-brief" {
		t.Fatalf("prompts=%+v", info.Prompts)
	}
	if info.Prompts[0].Title == "" || info.Prompts[0].Description == "" {
		t.Fatalf("prompt metadata incomplete: %+v", info.Prompts[0])
	}

	// 返回的 allowlist 必须是副本：调用方修改不污染配置。
	info.SendAllowlist[0] = "mutated"
	if cfg.Mcp.SendAllowlist[0] != "c1" {
		t.Fatal("send_allowlist is not copied")
	}
}

func TestMcpInfoAllowSendOff(t *testing.T) {
	cfg := &appconf.Config{Store: appconf.Store{DSN: "/tmp/x/data/board.db"}}
	svc := New(Deps{Cfg: cfg})
	info := svc.McpInfo()
	if info.AllowSend {
		t.Fatal("allow_send must be false by default")
	}
	for _, tool := range info.Tools {
		if tool.Name == "lanxin_reply" {
			t.Fatal("reply must be hidden when allow_send=false")
		}
	}
	if !strings.HasSuffix(info.TokenPath, "board-token") {
		t.Fatalf("token_path=%q", info.TokenPath)
	}
	if len(info.Tools) != 9 {
		t.Fatalf("tools=%d, want 9 (reply hidden)", len(info.Tools))
	}
	if len(info.Prompts) != 1 || info.Prompts[0].Name != "lanxin-daily-brief" {
		t.Fatalf("prompts=%+v", info.Prompts)
	}
}
