package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/oekit/pkg/cli"

	"lanxin-board/internal/appconf"
)

// TestAuthHelpShortCircuitsToUsage 钉住 review F：cli.ParseFlags 对帮助返回
// ExitOK 且标准库已打印 "Usage of auth:"，旧实现会继续执行默认的 status；
// 现在应打印真正的用法行并以 0 退出，且不读配置/授权库。
func TestAuthHelpShortCircuitsToUsage(t *testing.T) {
	for _, arg := range []string{"--help", "-h", "-help"} {
		var out, errb bytes.Buffer
		code := runAuth(context.Background(), []string{arg}, &out, &errb)
		if code != cli.ExitOK {
			t.Fatalf("auth %s: exit=%d, want %d", arg, code, cli.ExitOK)
		}
		if !strings.Contains(out.String(), "用法: lanxin-board auth") {
			t.Fatalf("auth %s stdout=%q", arg, out.String())
		}
		if errb.Len() != 0 {
			t.Fatalf("auth %s stderr=%q, want empty", arg, errb.String())
		}
	}
}

// TestDaemonHelpShortCircuitsToUsage：daemon -h/--help 必须打印用法并以 0
// 退出，且不得启动 daemon（不读配置、不建锁/数据库）。
func TestDaemonHelpShortCircuitsToUsage(t *testing.T) {
	for _, arg := range []string{"--help", "-h", "-help"} {
		var out, errb bytes.Buffer
		code := runDaemon(context.Background(), []string{arg}, &out, &errb)
		if code != cli.ExitOK {
			t.Fatalf("daemon %s: exit=%d, want %d", arg, code, cli.ExitOK)
		}
		if !strings.Contains(out.String(), "用法: lanxin-board daemon") {
			t.Fatalf("daemon %s stdout=%q", arg, out.String())
		}
		if errb.Len() != 0 {
			t.Fatalf("daemon %s stderr=%q, want empty", arg, errb.String())
		}
	}
}

// TestDaemonRejectsExtraArgs：daemon 不接受位置参数（否则很可能被误用为
// 子命令），必须是用法错误而不是静默忽略或启动。
func TestDaemonRejectsExtraArgs(t *testing.T) {
	var out, errb bytes.Buffer
	code := runDaemon(context.Background(), []string{"extra"}, &out, &errb)
	if code != cli.ExitUsage {
		t.Fatalf("exit=%d, want %d", code, cli.ExitUsage)
	}
	if !strings.Contains(errb.String(), "用法: lanxin-board daemon") {
		t.Fatalf("stderr=%q", errb.String())
	}
}

func TestAuditHelpShortCircuitsToUsage(t *testing.T) {
	for _, arg := range []string{"--help", "-h"} {
		var out, errb bytes.Buffer
		code := runAudit(context.Background(), []string{arg}, &out, &errb)
		if code != cli.ExitOK {
			t.Fatalf("audit %s: exit=%d, want %d", arg, code, cli.ExitOK)
		}
		if !strings.Contains(out.String(), "用法: lanxin-board audit verify") {
			t.Fatalf("audit %s stdout=%q", arg, out.String())
		}
		if errb.Len() != 0 {
			t.Fatalf("audit %s stderr=%q, want empty", arg, errb.String())
		}
	}
}

func TestMcpHelpShortCircuitsToUsage(t *testing.T) {
	for _, arg := range []string{"--help", "-h", "-help"} {
		var out, errb bytes.Buffer
		code := runMcp(context.Background(), []string{arg}, &out, &errb)
		if code != cli.ExitOK {
			t.Fatalf("mcp %s: exit=%d, want %d", arg, code, cli.ExitOK)
		}
		if !strings.Contains(out.String(), "用法: lanxin-board mcp") {
			t.Fatalf("mcp %s stdout=%q", arg, out.String())
		}
		if errb.Len() != 0 {
			t.Fatalf("mcp %s stderr=%q, want empty", arg, errb.String())
		}
	}
}

func TestMcpRejectsExtraArgs(t *testing.T) {
	var out, errb bytes.Buffer
	code := runMcp(context.Background(), []string{"extra"}, &out, &errb)
	if code != cli.ExitUsage {
		t.Fatalf("exit=%d, want %d", code, cli.ExitUsage)
	}
	if out.Len() != 0 {
		t.Fatalf("stdout must stay empty for mcp: %q", out.String())
	}
	if !strings.Contains(errb.String(), "用法: lanxin-board mcp") {
		t.Fatalf("stderr=%q", errb.String())
	}
}

func TestRemainingDays(t *testing.T) {
	if got := remainingDays(time.Time{}); got != 0 {
		t.Fatalf("零值时间 remainingDays=%d, want 0", got)
	}
	if got := remainingDays(time.Now().Add(-time.Hour)); got != 0 {
		t.Fatalf("已过期 remainingDays=%d, want 0", got)
	}
	if got := remainingDays(time.Now().Add(36 * time.Hour)); got != 1 {
		t.Fatalf("36h remainingDays=%d, want 1", got)
	}
	// 留出执行耗时余量，避免 72h 恰好落在浮点边界上（71.9999h/24 取整为 2）。
	if got := remainingDays(time.Now().Add(73 * time.Hour)); got != 3 {
		t.Fatalf("73h remainingDays=%d, want 3", got)
	}
}

func TestDoctorHelpShortCircuitsToUsage(t *testing.T) {
	for _, arg := range []string{"--help", "-h", "-help"} {
		var out, errb bytes.Buffer
		code := runDoctor(context.Background(), []string{arg}, &out, &errb)
		if code != cli.ExitOK {
			t.Fatalf("doctor %s: exit=%d, want %d", arg, code, cli.ExitOK)
		}
		if !strings.Contains(out.String(), "用法: lanxin-board doctor") {
			t.Fatalf("doctor %s stdout=%q", arg, out.String())
		}
	}
}

func TestRulesInitShowValidate(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.yaml")
	cfg := "store:\n  dsn: \"" + filepath.Join(dir, "data", "board.db") + "\"\n"
	if err := os.WriteFile(cfgPath, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("LANXIN_BOARD_CONFIG", cfgPath)
	run := func(args ...string) (int, string, string) {
		var out, errb bytes.Buffer
		code := runRules(context.Background(), args, &out, &errb)
		return code, out.String(), errb.String()
	}
	if code, _, errText := run("init"); code != cli.ExitOK {
		t.Fatalf("init: code=%d err=%s", code, errText)
	}
	rulesPath := filepath.Join(dir, "rules.yaml")
	raw, err := os.ReadFile(rulesPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "alert_patterns") || !strings.Contains(string(raw), "activity:") {
		t.Fatalf("default rules missing schema:\n%s", raw)
	}
	if code, out, errText := run("validate"); code != cli.ExitOK || !strings.Contains(out, "规则有效") {
		t.Fatalf("validate: code=%d out=%s err=%s", code, out, errText)
	}
	if code, out, _ := run("show"); code != cli.ExitOK || !strings.Contains(out, "mute_chats") {
		t.Fatalf("show: code=%d out=%s", code, out)
	}
	if code, _, _ := run("init"); code == cli.ExitOK {
		t.Fatal("second init must not overwrite")
	}
}

// TestAuthInitNonInteractive：flags 全给时 auth init 必须非交互写库并打印
// 下一步指引；不弹交互提示（无 stdin 消费）。
func TestAuthInitNonInteractive(t *testing.T) {
	dir := t.TempDir()
	statePath := filepath.Join(dir, "credentials.json")
	cfgYAML := "store:\n  dsn: \"" + filepath.Join(dir, "data", "board.db") + "\"\n" +
		"lanxin:\n  state_path: \"" + statePath + "\"\n"
	cfgFile := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(cfgFile, []byte(cfgYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("LANXIN_BOARD_CONFIG", cfgFile)
	var out, errb bytes.Buffer
	code := runAuth(context.Background(), []string{
		"init",
		"--app-id", "app-1",
		"--app-secret", "sec-1",
		"--api-gateway-url", "https://gw.example/v1",
		"--passport-url", "https://pp.example",
	}, &out, &errb)
	if code != cli.ExitOK {
		t.Fatalf("exit=%d stderr=%s", code, errb.String())
	}
	raw, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatalf("credentials file: %v", err)
	}
	if !strings.Contains(string(raw), "app-1") {
		t.Fatalf("app_id not written:\n%s", raw)
	}
	if !strings.Contains(out.String(), "auth login") {
		t.Fatalf("stdout missing next step: %s", out.String())
	}
	if !strings.Contains(out.String(), "auth login") {
		t.Fatalf("stdout missing next step: %s", out.String())
	}
}

// TestAuthInitInteractivePrompts：无 flags 时逐项从 stdin 读取并写库。
func TestAuthInitInteractivePrompts(t *testing.T) {
	dir := t.TempDir()
	statePath := filepath.Join(dir, "credentials.json")
	cfgYAML := "lanxin:\n  state_path: \"" + statePath + "\"\n"
	cfgFile := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(cfgFile, []byte(cfgYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("LANXIN_BOARD_CONFIG", cfgFile)
	cfg, err := appconf.Load(cfgFile)
	if err != nil {
		t.Fatal(err)
	}
	var out, errb bytes.Buffer
	stdin := strings.NewReader("app-i\nsec-i\nhttps://gw.example/v1\nhttps://pp.example\n")
	code := runAuthInit([]string{}, cfg, &out, &errb, stdin)
	if code != cli.ExitOK {
		t.Fatalf("exit=%d stderr=%s", code, errb.String())
	}
	raw, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"app-i", "https://gw.example/v1", "https://pp.example"} {
		if !strings.Contains(string(raw), want) {
			t.Fatalf("missing %q in:\n%s", want, raw)
		}
	}
}

// TestAuthInitMissingFieldsFails：必填项缺失且 stdin EOF → 明确失败并列出
// 缺项，不写文件（脚本/向导可据此终止）。
func TestAuthInitMissingFieldsFails(t *testing.T) {
	dir := t.TempDir()
	statePath := filepath.Join(dir, "credentials.json")
	cfgYAML := "lanxin:\n  state_path: \"" + statePath + "\"\n"
	cfgFile := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(cfgFile, []byte(cfgYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("LANXIN_BOARD_CONFIG", cfgFile)
	cfg, err := appconf.Load(cfgFile)
	if err != nil {
		t.Fatal(err)
	}
	var out, errb bytes.Buffer
	code := runAuthInit([]string{"--app-id", "a"}, cfg, &out, &errb, strings.NewReader(""))
	if code != cli.ExitError {
		t.Fatalf("exit=%d, want error", code)
	}
	if !strings.Contains(errb.String(), "缺少必填项") {
		t.Fatalf("stderr=%q", errb.String())
	}
	if _, serr := os.Stat(statePath); !os.IsNotExist(serr) {
		t.Fatal("must not write credentials on missing fields")
	}
}

// TestAuthInitHelpShowsInitUsage：auth init --help 必须打印 init 自己的
// 用法（含 flags），而不是整个 auth 的用法行。
func TestAuthInitHelpShowsInitUsage(t *testing.T) {
	var out, errb bytes.Buffer
	code := runAuth(context.Background(), []string{"init", "--help"}, &out, &errb)
	if code != cli.ExitOK {
		t.Fatalf("exit=%d", code)
	}
	if !strings.Contains(out.String(), "--app-id") {
		t.Fatalf("stdout=%q, want init usage with flags", out.String())
	}
}
