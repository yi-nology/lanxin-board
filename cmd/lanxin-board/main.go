package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/oekit/pkg/cli"

	"lanxin-board/internal/appconf"
	"lanxin-board/internal/audit"
	"lanxin-board/internal/daemon"
	"lanxin-board/internal/lanxinsource"
	"lanxin-board/internal/mcpserver"
)

var version = "dev"

func configPath() string {
	if p := os.Getenv("LANXIN_BOARD_CONFIG"); p != "" {
		return p
	}
	home, _ := os.UserHomeDir()
	return home + "/.lanxin-board/config.yaml"
}

func main() {
	app := &cli.App{
		Name:    "lanxin-board",
		Version: version,
		Default: "daemon",
		Commands: []cli.Command{
			{Name: "daemon", Summary: "常驻：同步 + 规则 + 本地看板", Run: runDaemon},
			{Name: "auth", Summary: "蓝信授权 login/code/status", Run: runAuth},
			{Name: "audit", Summary: "发送审计链 verify", Run: runAudit},
			{Name: "mcp", Summary: "MCP stdio 服务端（给 AI 客户端）", Run: runMcp},
		},
	}
	os.Exit(app.Run(context.Background(), os.Args[1:], os.Stdout, os.Stderr))
}

func loadCfg(stderr io.Writer) (*appconf.Config, bool) {
	cfg, err := appconf.Load(configPath())
	if err != nil {
		fmt.Fprintln(stderr, "配置加载失败:", err)
		return nil, false
	}
	return cfg, true
}

func runDaemon(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if wantsHelp(args) {
		fmt.Fprintln(stdout, "用法: lanxin-board daemon")
		return cli.ExitOK
	}
	fs := cli.NewFlagSet("daemon", stderr)
	rest, code := cli.ParseFlags(fs, args)
	if code != cli.ExitOK {
		return code
	}
	if len(rest) > 0 {
		fmt.Fprintln(stderr, "用法: lanxin-board daemon")
		return cli.ExitUsage
	}
	cfg, ok := loadCfg(stderr)
	if !ok {
		return cli.ExitError
	}
	if err := daemon.Run(ctx, cfg, version, stdout); err != nil {
		fmt.Fprintln(stderr, "daemon:", err)
		return cli.ExitError
	}
	return cli.ExitOK
}

// runMcp 启动 stdio MCP 服务端：不构造 lanxinsource，也不向 stdout 打印
// 任何内容（stdout 属于 MCP 协议通道）。
func runMcp(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if wantsHelp(args) {
		fmt.Fprintln(stdout, "用法: lanxin-board mcp")
		return cli.ExitOK
	}
	fs := cli.NewFlagSet("mcp", stderr)
	rest, code := cli.ParseFlags(fs, args)
	if code != cli.ExitOK {
		return code
	}
	if len(rest) > 0 {
		fmt.Fprintln(stderr, "用法: lanxin-board mcp")
		return cli.ExitUsage
	}
	cfg, ok := loadCfg(stderr)
	if !ok {
		return cli.ExitError
	}
	if err := mcpserver.Run(ctx, cfg, version); err != nil {
		fmt.Fprintln(stderr, "mcp:", err)
		return cli.ExitError
	}
	return cli.ExitOK
}

// credentialBackupPath 与 daemon 的备份位置一致：daemon 以 Dir(Dir(DSN))
// 放 board-token 与 credential-backup.json。
func credentialBackupPath(cfg *appconf.Config) string {
	return filepath.Join(filepath.Dir(filepath.Dir(cfg.Store.DSN)), "credential-backup.json")
}

// backupCredentialsWarn 在授权成功后刷新凭证备份；失败只告警，不改变
// 用户可见的授权结果。
func backupCredentialsWarn(statePath, backupPath string, stderr io.Writer) {
	if err := lanxinsource.BackupCredentials(statePath, backupPath); err != nil {
		fmt.Fprintln(stderr, "凭证备份写入失败:", err)
	}
}

// wantsHelp 报告参数中是否请求了帮助。cli.ParseFlags 对 -h/--help 返回
// ExitOK（标准库已把 "Usage of ..." 写到 stderr），调用方若继续执行就会
// 落到默认子命令；这里提前短路并打印真正的用法行。
func wantsHelp(args []string) bool {
	for _, a := range args {
		switch a {
		case "-h", "-help", "--help":
			return true
		}
	}
	return false
}

// remainingDays 把 refresh token 到期时间换算成剩余整天数（向下取整）；
// 已过期或零值时间（无 token）返回 0。
func remainingDays(expiry time.Time) int {
	days := int(time.Until(expiry).Hours() / 24)
	if days < 0 {
		return 0
	}
	return days
}

func runAuth(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if wantsHelp(args) {
		fmt.Fprintln(stdout, "用法: lanxin-board auth [login | code <CODE> | status]")
		return cli.ExitOK
	}
	fs := cli.NewFlagSet("auth", stderr)
	cfg, ok := loadCfg(stderr)
	if !ok {
		return cli.ExitError
	}
	sub := "status"
	rest, code := cli.ParseFlags(fs, args)
	if code != cli.ExitOK {
		return code
	}
	if len(rest) > 0 {
		sub = rest[0]
	}
	// 构造 Source 前先按 daemon 的同一策略恢复凭证库：SDK 非原子写可能留下
	// 缺 app 凭证或 token 的状态文件，恢复失败不掩盖 New 的真实错误。
	statePath, err := lanxinsource.StatePath(cfg.Lanxin.StatePath)
	if err != nil {
		fmt.Fprintln(stderr, "确定蓝信凭证库路径失败:", err)
		return cli.ExitError
	}
	backupPath := credentialBackupPath(cfg)
	_ = os.MkdirAll(filepath.Dir(backupPath), 0o700)
	restored, rerr := lanxinsource.EnsureCredentialBackup(statePath, backupPath, cfg.Lanxin.Profile)
	if rerr != nil {
		fmt.Fprintln(stderr, "凭证备份恢复失败:", rerr)
	} else if restored {
		fmt.Fprintln(stderr, "凭证缺失，已从备份恢复")
	}
	src, err := lanxinsource.New(cfg.Lanxin)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return cli.ExitError
	}
	switch sub {
	case "login":
		if err := lanxinsource.LoginLocalCallback(ctx, cfg.Lanxin, stdout); err != nil {
			fmt.Fprintln(stderr, "授权失败:", err)
			return cli.ExitError
		}
		fmt.Fprintln(stdout, "授权成功")
		backupCredentialsWarn(statePath, backupPath, stderr)
		return cli.ExitOK
	case "code":
		if len(rest) < 2 {
			fmt.Fprintln(stderr, "用法: lanxin-board auth code <CODE>")
			return cli.ExitUsage
		}
		if err := src.Exchange(ctx, rest[1]); err != nil {
			fmt.Fprintln(stderr, "兑换失败:", err)
			return cli.ExitError
		}
		fmt.Fprintln(stdout, "授权成功")
		backupCredentialsWarn(statePath, backupPath, stderr)
		return cli.ExitOK
	case "status":
		st := src.AuthStatus()
		fmt.Fprintf(stdout, "staff=%s user_token_expiry=%s refresh_token_expiry=%s needs_auth=%v remaining_days=%d\n",
			st.StaffID, st.UserTokenExpiry.Format(time.RFC3339), st.RefreshTokenExpiry.Format(time.RFC3339), st.NeedsAuth, remainingDays(st.RefreshTokenExpiry))
		return cli.ExitOK
	default:
		fmt.Fprintln(stderr, "未知 auth 子命令:", sub)
		return cli.ExitUsage
	}
}

func runAudit(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if wantsHelp(args) {
		fmt.Fprintln(stdout, "用法: lanxin-board audit verify")
		return cli.ExitOK
	}
	fs := cli.NewFlagSet("audit", stderr)
	rest, code := cli.ParseFlags(fs, args)
	if code != cli.ExitOK {
		return code
	}
	if len(rest) == 0 || rest[0] != "verify" {
		fmt.Fprintln(stderr, "用法: lanxin-board audit verify")
		return cli.ExitUsage
	}
	// audit verify 需要实例化 service（复用其 VerifyAudit）——这里直接打开审计链文件。
	cfg, ok := loadCfg(stderr)
	if !ok {
		return cli.ExitError
	}
	p := filepath.Join(filepath.Dir(cfg.Store.DSN), "audit.jsonl")
	// audit.New 只 O_CREATE 不建目录：全新环境下先建 0700 目录。
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		fmt.Fprintln(stderr, err)
		return cli.ExitError
	}
	al, err := audit.New(p)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return cli.ExitError
	}
	defer al.Close()
	res, err := al.Verify()
	if err != nil {
		fmt.Fprintln(stderr, err)
		return cli.ExitError
	}
	fmt.Fprintf(stdout, "ok=%v checked=%d first_broken=%s reason=%s\n", res.OK, res.Checked, res.FirstBrokenID, res.Reason)
	if !res.OK {
		return cli.ExitError
	}
	return cli.ExitOK
}
