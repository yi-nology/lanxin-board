package lanxinsource

// auth init 的落盘实现：把管理员发放的 app 凭证写入 board 自有凭证库。
// 交互与 flags 解析在 cmd 层；本层只做校验 + SDK SaveCredentials + 回读校验。

import (
	"fmt"
	"net/url"
	"strings"

	lansenger "github.com/lansenger-pm/lansenger-sdk-go"

	"lanxin-board/internal/appconf"
)

// defaultRedirectURI 与蓝信开放平台登记的本地回调默认一致。
const defaultRedirectURI = "http://localhost:8765"

// InitInput 是 auth init 的一组凭证输入；Validate 后由 InitCredentials 落盘。
type InitInput struct {
	AppID         string
	AppSecret     string
	APIGatewayURL string
	PassportURL   string
	RedirectURI   string
}

// validate 校验输入：app_id/app_secret 必填；gateway/passport 必须是带主机的
// http(s) URL；redirect 可空（落盘时补默认值）。
func (in InitInput) validate() error {
	if in.AppID == "" || in.AppSecret == "" {
		return fmt.Errorf("app_id 与 app_secret 必填")
	}
	if err := requireHTTPSHost(in.APIGatewayURL, "api_gateway_url"); err != nil {
		return err
	}
	return requireHTTPSHost(in.PassportURL, "passport_url")
}

// requireHTTPSHost 要求 URL 可解析、scheme 为 http/https 且有主机名。
func requireHTTPSHost(raw, field string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("%s 不是合法 URL: %w", field, err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("%s 必须是 http(s) URL，收到 %q", field, raw)
	}
	if u.Host == "" {
		return fmt.Errorf("%s 缺少主机名: %q", field, raw)
	}
	return nil
}

// InitCredentials 把 app 凭证写入 board 自有凭证库（默认
// ~/.lanxin-board/credentials.json，0600）。redirect 缺省补默认本地回调；
// 已有凭证时覆盖写入（显式 init 即显式覆盖）。写入后回读校验 app_id，
// 返回实际落盘路径。
func InitCredentials(cfg appconf.Lanxin, in InitInput) (string, error) {
	if err := in.validate(); err != nil {
		return "", err
	}
	statePath, err := StatePath(cfg.StatePath)
	if err != nil {
		return "", err
	}
	store, err := lansenger.NewCredentialStore(statePath, cfg.Profile)
	if err != nil {
		return "", fmt.Errorf("打开凭证库: %s", sanitize(err.Error()))
	}
	redirect := strings.TrimSpace(in.RedirectURI)
	if redirect == "" {
		redirect = defaultRedirectURI
	}
	if err := store.SaveCredentials(in.AppID, in.AppSecret, in.APIGatewayURL, in.PassportURL, redirect); err != nil {
		return "", fmt.Errorf("写入 app 凭证失败: %s", sanitize(err.Error()))
	}
	// 回读校验：确认写盘成功且 SDK 能读回（防半截文件/权限问题）。
	verify, err := lansenger.NewCredentialStore(statePath, cfg.Profile)
	if err != nil {
		return "", fmt.Errorf("回读凭证库: %s", sanitize(err.Error()))
	}
	creds, err := verify.LoadCredentials()
	if err != nil {
		return "", fmt.Errorf("回读凭证库: %s", sanitize(err.Error()))
	}
	if creds["app_id"] != in.AppID {
		return "", fmt.Errorf("回读校验失败：app_id 不一致")
	}
	return statePath, nil
}
