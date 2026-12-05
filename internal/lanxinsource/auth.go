package lanxinsource

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"os/exec"
	"runtime"
	"time"

	"github.com/oekit/authx/uidgen"
	async "github.com/oekit/concurrency/async"
	bizerr "github.com/oekit/pkg/errors"

	"lanxin-board/internal/appconf"
)

const (
	oauthScope         = "basic_userinfor"
	defaultRedirectURI = "http://localhost:8765"
)

// RedirectURI 返回凭证库里配置的回调地址（默认 http://localhost:8765）。
func (s *sdkSource) RedirectURI() string {
	if s.store == nil {
		return defaultRedirectURI
	}
	creds, err := s.store.LoadCredentials()
	if err != nil || creds["redirect_uri"] == "" {
		return defaultRedirectURI
	}
	return creds["redirect_uri"]
}

// AuthorizeURL 构造授权 URL（redirect 取凭证库 redirect_uri）。
func (s *sdkSource) AuthorizeURL(state string) string {
	return s.AuthorizeURLWith(s.RedirectURI(), state)
}

// AuthorizeURLWith 构造授权 URL（state 由调用方生成并与回调核对）。
func (s *sdkSource) AuthorizeURLWith(redirectURI, state string) string {
	client, _, _ := s.snapshot()
	return client.BuildAuthorizeURL(redirectURI, oauthScope, state)
}

// Exchange 用授权码换取用户 token 并写回凭证库（SDK SetUserTokens）。
func (s *sdkSource) Exchange(ctx context.Context, code string) error {
	client, _, _ := s.snapshot()
	res, err := client.ExchangeCode(ctx, code, s.RedirectURI())
	if err != nil {
		return wrap("oauth/user_token", err)
	}
	if !res.Success {
		return wrapResult("oauth/user_token", res.Error, res.ErrCode)
	}
	if res.UserToken == "" || res.RefreshToken == "" {
		return bizerr.NewBizErrorWithStatus(50202, 502, "授权响应缺少 token")
	}
	client.SetUserTokens(res.UserToken, res.RefreshToken, res.ExpiresIn, res.StaffID, res.RefreshExpiresIn)
	return nil
}

// LoginLocalCallback 起本地 :8765 收 code → Exchange。需用户浏览器完成授权。
func LoginLocalCallback(ctx context.Context, cfg appconf.Lanxin, out io.Writer) error {
	src, err := New(cfg)
	if err != nil {
		return err
	}
	redirect := src.RedirectURI()
	addr := "127.0.0.1:8765"
	state := uidgen.RandomHex(16)
	authURL := src.AuthorizeURLWith(redirect, state)
	fmt.Fprintf(out, "请在浏览器打开并授权：\n%s\n", authURL)
	openBrowser(authURL)

	mux := http.NewServeMux()
	result := make(chan string, 1)
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("state") != state {
			http.Error(w, "state 不匹配", http.StatusBadRequest)
			return
		}
		code := r.URL.Query().Get("code")
		if code == "" {
			http.Error(w, "缺少 code", http.StatusBadRequest)
			return
		}
		fmt.Fprintln(w, "授权完成，可以关闭本页")
		select {
		case result <- code:
		default:
		}
	})
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return fmt.Errorf("监听 %s 失败（是否已有登录流程在跑）: %w", addr, err)
	}
	srv := &http.Server{Handler: mux}
	// 回调服务是本地短生命周期 goroutine：用 async.GoSafe 统一收编 panic
	// （daemon 已把 async 的 panic 汇报接入 logx），避免裸 goroutine 打死进程
	// 或静默崩溃。Serve 在 Shutdown 后返回 ErrServerClosed，按原语义忽略。
	async.GoSafe(func() { _ = srv.Serve(ln) })
	defer srv.Shutdown(context.Background())

	select {
	case code := <-result:
		return src.Exchange(ctx, code)
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(5 * time.Minute):
		return bizerr.NewBizErrorWithStatus(40102, 408, "等待授权超时（5 分钟）")
	}
}

// openBrowser 尽力在 macOS 上打开授权页；失败不影响流程（URL 已打印到 out）。
func openBrowser(url string) {
	if runtime.GOOS != "darwin" {
		return
	}
	_ = exec.Command("open", url).Start()
}
