// Package doctor 检查本机安装状态：配置、目录权限、数据库/token、蓝信授权、
// daemon 健康与 LLM 环境。只读检查，不创建文件、不发起蓝信请求、不打印密钥。
package doctor

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"lanxin-board/internal/appconf"
	"lanxin-board/internal/lanxinsource"
)

type Status string

const (
	StatusOK   Status = "ok"
	StatusWarn Status = "warn"
	StatusFail Status = "fail"
)

type Check struct {
	Name   string `json:"name"`
	Status Status `json:"status"`
	Detail string `json:"detail"`
}

type Report struct {
	ConfigPath string  `json:"config_path"`
	Checks     []Check `json:"checks"`
}

func (r Report) Failed() bool {
	for _, c := range r.Checks {
		if c.Status == StatusFail {
			return true
		}
	}
	return false
}

// Deps 允许 CLI 注入授权状态与 HTTP 客户端，测试无需真实 SDK/网络。
type Deps struct {
	ConfigPath string
	Cfg        *appconf.Config
	AuthStatus func() (lanxinsource.AuthStatus, error)
	HTTPClient *http.Client
	Getenv     func(string) string
}

// Run 执行全部检查。缺失数据库/token 只算 warn（daemon 首次启动会创建）；
// 配置/凭证/显式 HTTP 错误算 fail。
func Run(ctx context.Context, d Deps) Report {
	report := Report{ConfigPath: d.ConfigPath}
	cfg := d.Cfg
	if cfg == nil {
		report.Checks = append(report.Checks, Check{"config", StatusFail, "配置为空"})
		return report
	}
	report.Checks = append(report.Checks, Check{"config", StatusOK,
		fmt.Sprintf("%s（监听 %s）", d.ConfigPath, cfg.Server.Listen)})

	dataDir := filepath.Dir(filepath.Dir(cfg.Store.DSN))
	report.Checks = append(report.Checks, dirCheck("data_dir", dataDir))
	report.Checks = append(report.Checks, fileCheck("database", cfg.Store.DSN, false))
	tokenPath := appconf.BoardTokenPath(cfg.Store.DSN)
	report.Checks = append(report.Checks, fileCheck("board_token", tokenPath, false))

	statePath, err := lanxinsource.StatePath(cfg.Lanxin.StatePath)
	if err != nil {
		report.Checks = append(report.Checks, Check{"lanxin_credentials", StatusFail, err.Error()})
	} else {
		report.Checks = append(report.Checks, credentialCheck(statePath))
	}

	if d.AuthStatus == nil {
		report.Checks = append(report.Checks, Check{"auth", StatusWarn, "未检查（未提供授权状态）"})
	} else if st, err := d.AuthStatus(); err != nil {
		// 常见于首次安装尚无凭证库；提示用户执行 auth login，而不是把
		// doctor 本身判为失败。
		report.Checks = append(report.Checks, Check{"auth", StatusWarn, "无法读取授权状态：" + err.Error()})
	} else if st.NeedsAuth {
		report.Checks = append(report.Checks, Check{"auth", StatusWarn,
			fmt.Sprintf("需要重新授权（refresh 到期 %s）", fmtTime(st.RefreshTokenExpiry))})
	} else {
		report.Checks = append(report.Checks, Check{"auth", StatusOK,
			fmt.Sprintf("已授权（refresh 到期 %s，剩余 %d 天）", fmtTime(st.RefreshTokenExpiry), remainingDays(st.RefreshTokenExpiry))})
	}

	daemonChk := daemonCheck(ctx, d, tokenPath)
	report.Checks = append(report.Checks, daemonChk)
	report.Checks = append(report.Checks, portCheck(d, daemonChk.Status == StatusOK))
	report.Checks = append(report.Checks, llmCheck(d.Getenv, cfg.LLM.APIKeyEnv))
	report.Checks = append(report.Checks, Check{"mcp", StatusOK,
		fmt.Sprintf("配置命令：%s mcp；board-token：%s", executable(), tokenPath)})
	return report
}

func dirCheck(name, path string) Check {
	st, err := os.Stat(path)
	if os.IsNotExist(err) {
		return Check{name, StatusWarn, path + " 尚不存在（daemon 首次启动会创建）"}
	}
	if err != nil {
		return Check{name, StatusFail, err.Error()}
	}
	if !st.IsDir() {
		return Check{name, StatusFail, path + " 不是目录"}
	}
	if st.Mode().Perm()&0o077 != 0 {
		return Check{name, StatusWarn, fmt.Sprintf("%s 权限 %04o，建议 0700", path, st.Mode().Perm())}
	}
	return Check{name, StatusOK, path + "（0700）"}
}

func fileCheck(name, path string, required bool) Check {
	st, err := os.Stat(path)
	if os.IsNotExist(err) {
		status := StatusWarn
		if required {
			status = StatusFail
		}
		return Check{name, status, path + " 尚不存在"}
	}
	if err != nil {
		return Check{name, StatusFail, err.Error()}
	}
	if st.IsDir() {
		return Check{name, StatusFail, path + " 是目录，期望文件"}
	}
	if st.Mode().Perm()&0o077 != 0 {
		return Check{name, StatusWarn, fmt.Sprintf("%s 权限 %04o，建议 0600", path, st.Mode().Perm())}
	}
	return Check{name, StatusOK, fmt.Sprintf("%s（%d 字节）", path, st.Size())}
}

func daemonCheck(ctx context.Context, d Deps, tokenPath string) Check {
	raw, err := os.ReadFile(tokenPath)
	if err != nil || strings.TrimSpace(string(raw)) == "" {
		return Check{"daemon", StatusWarn, "未运行或尚无 board-token（先执行 lanxin-board daemon）"}
	}
	token := strings.TrimSpace(string(raw))
	client := d.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: 3 * time.Second}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		"http://"+d.Cfg.Server.Listen+"/api/health", nil)
	if err != nil {
		return Check{"daemon", StatusFail, err.Error()}
	}
	req.Header.Set("X-Board-Token", token)
	resp, err := client.Do(req)
	if err != nil {
		return Check{"daemon", StatusWarn, "无法连接（" + err.Error() + "）"}
	}
	defer resp.Body.Close()
	var env struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
		Data    struct {
			Version string `json:"version"`
		} `json:"data"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&env)
	if resp.StatusCode != http.StatusOK || env.Code != 0 {
		return Check{"daemon", StatusFail, fmt.Sprintf("HTTP %d：%s", resp.StatusCode, env.Message)}
	}
	// 健康 envelope 必须带 version：同端口的其他服务（或旧版实例）可能也
	// 应答 /api/health 且 code=0，没有 version 就不能认作“本看板在跑”。
	if strings.TrimSpace(env.Data.Version) == "" {
		return Check{"daemon", StatusWarn,
			"端点有响应但不是本看板的健康格式（可能端口被其他服务占用，见 port 检查）"}
	}
	return Check{"daemon", StatusOK, fmt.Sprintf("运行中（版本 %s，%s）", env.Data.Version, d.Cfg.Server.Listen)}
}

// portCheck 检查 server.listen 端口是否可用：dial 通说明已有进程占用。
// 占用者是本看板自身（daemon 健康检查通过）时报 OK，否则提示改端口——
// 端口冲突是安装后启动失败最常见的原因，必须在 doctor 里提前暴露。
func portCheck(d Deps, daemonOK bool) Check {
	addr := d.Cfg.Server.Listen
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return Check{"port", StatusWarn, "监听地址非法: " + addr}
	}
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
	conn, err := net.DialTimeout("tcp", net.JoinHostPort(host, port), 700*time.Millisecond)
	if err != nil {
		return Check{"port", StatusOK, addr + " 可用"}
	}
	_ = conn.Close()
	if daemonOK {
		return Check{"port", StatusOK, addr + "（本看板实例占用）"}
	}
	return Check{"port", StatusWarn,
		addr + " 已被占用（其他服务或另一个看板实例）；lanxin-board daemon 启动会失败，请改 server.listen 换端口"}
}

func llmCheck(getenv func(string) string, keyEnv string) Check {
	if keyEnv == "" {
		keyEnv = "LANXIN_BOARD_LLM_KEY"
	}
	val := ""
	if getenv != nil {
		val = getenv(keyEnv)
	}
	if strings.TrimSpace(val) == "" {
		return Check{"llm", StatusWarn, keyEnv + " 未设置；AI 日报/分诊走规则或返回 503"}
	}
	return Check{"llm", StatusOK, keyEnv + " 已设置（值不显示）"}
}

func executable() string {
	p, err := os.Executable()
	if err != nil || p == "" {
		return "lanxin-board"
	}
	return p
}

func fmtTime(t time.Time) string {
	if t.IsZero() {
		return "未知"
	}
	return t.Local().Format("2006-01-02 15:04")
}

func remainingDays(t time.Time) int {
	if t.IsZero() {
		return 0
	}
	days := int(time.Until(t).Hours() / 24)
	if days < 0 {
		return 0
	}
	return days
}

// credentialCheck 检查 board 自有凭证库；缺失时指向 auth init（不再依赖
// lansenger CLI 前置安装）。
func credentialCheck(path string) Check {
	st, err := os.Stat(path)
	if os.IsNotExist(err) {
		return Check{"lanxin_credentials", StatusWarn,
			path + " 尚不存在；运行 lanxin-board auth init 写入管理员发放的 app 凭证"}
	}
	if err != nil {
		return Check{"lanxin_credentials", StatusFail, err.Error()}
	}
	if st.IsDir() {
		return Check{"lanxin_credentials", StatusFail, path + " 是目录，期望文件"}
	}
	if st.Mode().Perm()&0o077 != 0 {
		return Check{"lanxin_credentials", StatusWarn, fmt.Sprintf("%s 权限 %04o，建议 0600", path, st.Mode().Perm())}
	}
	return Check{"lanxin_credentials", StatusOK, path + "（0600）"}
}
