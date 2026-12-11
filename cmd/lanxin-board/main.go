package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/oekit/pkg/cli"

	"lanxin-board/internal/appconf"
	"lanxin-board/internal/audit"
	"lanxin-board/internal/daemon"
	"lanxin-board/internal/doctor"
	"lanxin-board/internal/lanxinsource"
	"lanxin-board/internal/mcpserver"
	"lanxin-board/internal/rules"
)

var version = "dev"

func configPath() string {
	return appconf.Path()
}

func main() {
	app := &cli.App{
		Name:    "lanxin-board",
		Version: version,
		Default: "daemon",
		Commands: []cli.Command{
			{Name: "daemon", Summary: "常驻：同步 + 规则 + 本地看板", Run: runDaemon},
			{Name: "auth", Summary: "蓝信授权 init/login/code/status", Run: runAuth},
			{Name: "doctor", Summary: "检查安装、授权、daemon 与 LLM 环境", Run: runDoctor},
			{Name: "rules", Summary: "查看/校验/初始化关注规则", Run: runRules},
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

// runDoctor 只读检查安装环境；不创建文件、不发起蓝信请求、不打印密钥。
func runDoctor(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if wantsHelp(args) {
		fmt.Fprintln(stdout, "用法: lanxin-board doctor [-json]")
		return cli.ExitOK
	}
	fs := cli.NewFlagSet("doctor", stderr)
	asJSON := fs.Bool("json", false, "以 JSON 输出检查结果")
	rest, code := cli.ParseFlags(fs, args)
	if code != cli.ExitOK {
		return code
	}
	if len(rest) > 0 {
		fmt.Fprintln(stderr, "用法: lanxin-board doctor [-json]")
		return cli.ExitUsage
	}
	cfg, err := appconf.Load(configPath())
	if err != nil {
		report := doctor.Report{ConfigPath: configPath(), Checks: []doctor.Check{{
			Name: "config", Status: doctor.StatusFail, Detail: err.Error(),
		}}}
		if *asJSON {
			_ = json.NewEncoder(stdout).Encode(report)
		} else {
			fmt.Fprintln(stderr, "配置加载失败:", err)
		}
		return cli.ExitError
	}
	deps := doctor.Deps{
		ConfigPath: configPath(),
		Cfg:        cfg,
		HTTPClient: &http.Client{Timeout: 3 * time.Second},
		Getenv:     os.Getenv,
	}
	if src, serr := lanxinsource.New(cfg.Lanxin); serr != nil {
		deps.AuthStatus = func() (lanxinsource.AuthStatus, error) { return lanxinsource.AuthStatus{}, serr }
	} else {
		deps.AuthStatus = func() (lanxinsource.AuthStatus, error) { return src.AuthStatus(), nil }
	}
	report := doctor.Run(ctx, deps)
	if *asJSON {
		if err := json.NewEncoder(stdout).Encode(report); err != nil {
			fmt.Fprintln(stderr, "输出失败:", err)
			return cli.ExitError
		}
	} else {
		fmt.Fprintf(stdout, "lanxin-board doctor\n配置: %s\n\n", report.ConfigPath)
		for _, c := range report.Checks {
			fmt.Fprintf(stdout, "[%-4s] %-18s %s\n", strings.ToUpper(string(c.Status)), c.Name, c.Detail)
		}
		if report.Failed() {
			fmt.Fprintln(stdout, "\n发现需要处理的问题；修复后重新运行 doctor。")
		} else {
			fmt.Fprintln(stdout, "\n检查完成；WARN 项不影响基本使用。")
		}
	}
	if report.Failed() {
		return cli.ExitError
	}
	return cli.ExitOK
}

// rulesFilePath 与 daemon 一致：rules.yaml 放在 data 目录的上一级。
func rulesFilePath(cfg *appconf.Config) string {
	return filepath.Join(filepath.Dir(appconf.BoardTokenPath(cfg.Store.DSN)), "rules.yaml")
}

// runRules 让关注规则成为可发现、可校验的配置：show/path/validate/init。
func runRules(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if wantsHelp(args) {
		fmt.Fprintln(stdout, "用法: lanxin-board rules [show | path | validate | init]")
		return cli.ExitOK
	}
	fs := cli.NewFlagSet("rules", stderr)
	rest, code := cli.ParseFlags(fs, args)
	if code != cli.ExitOK {
		return code
	}
	sub := "show"
	if len(rest) > 0 {
		sub = rest[0]
	}
	cfg, ok := loadCfg(stderr)
	if !ok {
		return cli.ExitError
	}
	path := rulesFilePath(cfg)
	switch sub {
	case "path":
		fmt.Fprintln(stdout, path)
		return cli.ExitOK
	case "show":
		if b, err := os.ReadFile(path); err == nil {
			_, _ = stdout.Write(b)
			if len(b) == 0 || b[len(b)-1] != '\n' {
				fmt.Fprintln(stdout)
			}
			return cli.ExitOK
		} else if !os.IsNotExist(err) {
			fmt.Fprintln(stderr, "读取规则失败:", err)
			return cli.ExitError
		}
		_, _ = stdout.Write(rules.DefaultYAML())
		return cli.ExitOK
	case "validate":
		if _, err := rules.LoadWithMaxAge(path, "我", cfg.Pending.MaxAge); err != nil {
			fmt.Fprintln(stderr, "规则无效:", err)
			return cli.ExitError
		}
		fmt.Fprintln(stdout, "规则有效:", path)
		return cli.ExitOK
	case "init":
		if _, err := os.Stat(path); err == nil {
			fmt.Fprintln(stderr, "规则文件已存在，未覆盖:", path)
			return cli.ExitError
		} else if !os.IsNotExist(err) {
			fmt.Fprintln(stderr, "读取规则文件失败:", err)
			return cli.ExitError
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			fmt.Fprintln(stderr, "创建目录失败:", err)
			return cli.ExitError
		}
		if err := os.WriteFile(path, rules.DefaultYAML(), 0o600); err != nil {
			fmt.Fprintln(stderr, "写入规则失败:", err)
			return cli.ExitError
		}
		fmt.Fprintln(stdout, "已写入默认规则:", path)
		return cli.ExitOK
	default:
		fmt.Fprintln(stderr, "用法: lanxin-board rules [show | path | validate | init]")
		return cli.ExitUsage
	}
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
	// init 有自己的用法与 flags，先分流（auth init --help 才能打印 init 用法）。
	if len(args) > 0 && args[0] == "init" {
		cfg, ok := loadCfg(stderr)
		if !ok {
			return cli.ExitError
		}
		return runAuthInit(args[1:], cfg, stdout, stderr, os.Stdin)
	}
	if wantsHelp(args) {
		fmt.Fprintln(stdout, "用法: lanxin-board auth [init | login | code <CODE> | status]")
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
	// 从 lansenger CLI 共享库一次性迁移到 board 自有凭证库（新库已有凭证时
	// no-op）。失败只告警，不掩盖后续初始化错误。
	if sub == "status" || sub == "code" {
		legacyPath, lerr := lanxinsource.LegacyStatePath()
		if lerr != nil {
			fmt.Fprintln(stderr, "确定旧版凭证库路径失败:", lerr)
			return cli.ExitError
		}
		migrated, merr := lanxinsource.MigrateLegacyState(statePath, legacyPath, cfg.Lanxin.Profile)
		if merr != nil {
			fmt.Fprintln(stderr, "旧凭证库迁移失败:", merr)
		} else if migrated {
			fmt.Fprintln(stdout, "已从 ~/.lansenger/sdk_state.json 迁移凭证；后续与 lansenger CLI 各自独立")
		}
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
	if res.Checked == 0 {
		fmt.Fprintln(stdout, "（尚无审计记录：通过看板或 MCP 发送过消息后才会产生审计链）")
	}
	if !res.OK {
		return cli.ExitError
	}
	return cli.ExitOK
}

// runAuthInit 处理 auth init：flags 齐全时非交互写库（AI 安装向导/脚本用），
// 缺项时从 stdin 逐项提示补齐。写入成功后打印下一步（auth login）并刷新备份。
func runAuthInit(rest []string, cfg *appconf.Config, stdout, stderr io.Writer, stdin io.Reader) int {
	if wantsHelp(rest) {
		fmt.Fprintln(stdout, "用法: lanxin-board auth init [--app-id <ID>] [--app-secret <SECRET>] [--api-gateway-url <URL>] [--passport-url <URL>] [--redirect-uri <URL>]")
		return cli.ExitOK
	}
	fs := cli.NewFlagSet("auth init", stderr)
	appID := fs.String("app-id", "", "管理员发放的应用 ID")
	appSecret := fs.String("app-secret", "", "管理员发放的应用 secret")
	gateway := fs.String("api-gateway-url", "", "蓝信 API 网关地址")
	passport := fs.String("passport-url", "", "蓝信 passport 地址")
	redirect := fs.String("redirect-uri", "", "OAuth 回调地址（默认 http://localhost:8765）")
	restInit, code := cli.ParseFlags(fs, rest)
	if code != cli.ExitOK {
		return code
	}
	if len(restInit) > 0 {
		fmt.Fprintln(stderr, "auth init 不接受位置参数")
		return cli.ExitUsage
	}
	in := lanxinsource.InitInput{
		AppID:         strings.TrimSpace(*appID),
		AppSecret:     strings.TrimSpace(*appSecret),
		APIGatewayURL: strings.TrimSpace(*gateway),
		PassportURL:   strings.TrimSpace(*passport),
		RedirectURI:   strings.TrimSpace(*redirect),
	}
	// 缺项时逐项提示（stdin EOF 即失败并列出缺项，供脚本/向导明确失败）。
	reader := bufio.NewReader(stdin)
	var missing []string
	prompt := func(label, hint string, dst *string) {
		if *dst != "" {
			return
		}
		fmt.Fprintf(stdout, "请输入 %s（%s）: ", label, hint)
		line, err := reader.ReadString('\n')
		if err != nil && line == "" {
			missing = append(missing, label)
			return
		}
		*dst = strings.TrimSpace(line)
	}
	for _, f := range []struct {
		label, hint string
		dst         *string
	}{
		{"app_id", "管理员发放", &in.AppID},
		{"app_secret", "管理员发放", &in.AppSecret},
		{"api_gateway_url", "私有化网关地址，管理员发放", &in.APIGatewayURL},
		{"passport_url", "passport 地址，管理员发放", &in.PassportURL},
	} {
		prompt(f.label, f.hint, f.dst)
	}
	if len(missing) > 0 {
		fmt.Fprintln(stderr, "缺少必填项（重新运行以补齐或改用 flags）:", strings.Join(missing, ", "))
		return cli.ExitError
	}
	sp, err := lanxinsource.InitCredentials(cfg.Lanxin, in)
	if err != nil {
		fmt.Fprintln(stderr, "写入 app 凭证失败:", err)
		return cli.ExitError
	}
	fmt.Fprintf(stdout, "app 凭证已写入 %s\n下一步: lanxin-board auth login（浏览器完成授权）\n", sp)
	backupCredentialsWarn(sp, credentialBackupPath(cfg), stderr)
	return cli.ExitOK
}
