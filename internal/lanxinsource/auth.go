package lanxinsource

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os/exec"
	"runtime"
	"sync"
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

// ErrLoginCancelled 表示用户/上层主动取消了等待中的授权流程。
var ErrLoginCancelled = errors.New("授权已取消")

// LoginFlow 是一次本地回调授权流程：Start 后浏览器打开 AuthURL，回调
// localhost:8765 收到 code，Wait 负责兑换 token。Close 可中止等待。
type LoginFlow struct {
	src    *sdkSource
	url    string
	srv    *http.Server
	ln     net.Listener
	result chan string
	done   chan struct{}
	once   sync.Once
}

// StartLoginFlow 绑定本地回调端口并返回流程；端口被占用时给出可操作错误。
func StartLoginFlow(ctx context.Context, cfg appconf.Lanxin) (*LoginFlow, error) {
	_ = ctx
	src, err := New(cfg)
	if err != nil {
		return nil, err
	}
	redirect := src.RedirectURI()
	state := uidgen.RandomHex(16)
	authURL := src.AuthorizeURLWith(redirect, state)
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
	ln, err := net.Listen("tcp", "127.0.0.1:8765")
	if err != nil {
		return nil, fmt.Errorf("监听 127.0.0.1:8765 失败（是否已有登录流程在跑）: %w", err)
	}
	flow := &LoginFlow{
		src: src, url: authURL, ln: ln,
		srv: &http.Server{Handler: mux}, result: result, done: make(chan struct{}),
	}
	async.GoSafe(func() { _ = flow.srv.Serve(flow.ln) })
	return flow, nil
}

// AuthURL 是本流程的蓝信授权地址。
func (f *LoginFlow) AuthURL() string { return f.url }

// Exchange 用手动输入/回调拿到的 code 兑换 token（与 CLI auth code 一致）。
func (f *LoginFlow) Exchange(ctx context.Context, code string) error {
	return f.src.Exchange(ctx, code)
}

// Wait 阻塞等待回调或手动 code，然后兑换 token。ctx 取消/Close/超时都会返回。
func (f *LoginFlow) Wait(ctx context.Context) error {
	select {
	case code := <-f.result:
		return f.src.Exchange(ctx, code)
	case <-f.done:
		return ErrLoginCancelled
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(5 * time.Minute):
		return bizerr.NewBizErrorWithStatus(40102, 408, "等待授权超时（5 分钟）")
	}
}

// Close 停止本地回调服务；幂等。
func (f *LoginFlow) Close() {
	f.once.Do(func() {
		close(f.done)
		_ = f.srv.Shutdown(context.Background())
	})
}

// LoginLocalCallback 是 CLI 的交互式授权：打印 URL、尝试打开浏览器、等待回调。
func LoginLocalCallback(ctx context.Context, cfg appconf.Lanxin, out io.Writer) error {
	flow, err := StartLoginFlow(ctx, cfg)
	if err != nil {
		return err
	}
	defer flow.Close()
	fmt.Fprintf(out, "请在浏览器打开并授权：\n%s\n", flow.AuthURL())
	openBrowser(flow.AuthURL())
	return flow.Wait(ctx)
}

// openBrowser 尽力在 macOS 上打开授权页；失败不影响流程（URL 已打印到 out）。
func openBrowser(url string) {
	if runtime.GOOS != "darwin" {
		return
	}
	_ = exec.Command("open", url).Start()
}
