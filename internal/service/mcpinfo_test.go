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
	if len(info.Tools) != 19 || info.Tools[18].Name != "lanxin_reply" {
		t.Fatalf("tools=%+v", info.Tools)
	}
	for _, tool := range info.Tools {
		if tool.Description == "" {
			t.Fatalf("tool %q missing description", tool.Name)
		}
	}
	if len(info.Resources) != 4 {
		t.Fatalf("resources=%+v", info.Resources)
	}
	if info.Resources[0].URI != "lanxin://board/overview" ||
		info.Resources[1].URI != "lanxin://board/pending" ||
		info.Resources[2].URI != "lanxin://board/attention" ||
		info.Resources[3].URI != "lanxin://board/digest-latest" {
		t.Fatalf("resource uris=%+v", info.Resources)
	}
	for _, res := range info.Resources {
		if res.Name == "" || res.Description == "" {
			t.Fatalf("resource metadata incomplete: %+v", res)
		}
	}
	if len(info.Prompts) != 4 || info.Prompts[0].Name != "lanxin-daily-brief" ||
		info.Prompts[1].Name != "lanxin-triage" || info.Prompts[2].Name != "lanxin-reply-draft" ||
		info.Prompts[3].Name != "lanxin-rule-builder" {
		t.Fatalf("prompts=%+v", info.Prompts)
	}
	for _, prompt := range info.Prompts {
		if prompt.Title == "" || prompt.Description == "" {
			t.Fatalf("prompt metadata incomplete: %+v", prompt)
		}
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
	if len(info.Tools) != 18 {
		t.Fatalf("tools=%d, want 18 (reply hidden)", len(info.Tools))
	}
	if len(info.Resources) != 4 {
		t.Fatalf("resources=%+v", info.Resources)
	}
	if len(info.Prompts) != 4 || info.Prompts[1].Name != "lanxin-triage" {
		t.Fatalf("prompts=%+v", info.Prompts)
	}
}
