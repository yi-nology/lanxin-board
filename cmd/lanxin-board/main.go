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
