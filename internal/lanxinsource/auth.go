package lanxinsource

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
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
	oauthScope = "basic_userinfor"
	// defaultCallbackAddr 是 lanxin.callback_addr 未配置时的本地回调兜底：
	// 与蓝信开放平台登记的默认 redirect（localhost:8765）一致。
	defaultCallbackAddr = "127.0.0.1:8765"
)

// RedirectURI 返回 OAuth 回调地址。优先级：config.yaml 的
// lanxin.callback_addr > 凭证库 redirect_uri > 默认 127.0.0.1:8765。
func (s *sdkSource) RedirectURI() string {
	if s.callbackAddr != "" {
		return "http://" + s.callbackAddr
	}
	if s.store != nil {
		if creds, err := s.store.LoadCredentials(); err == nil && creds["redirect_uri"] != "" {
			return creds["redirect_uri"]
		}
	}
	return "http://" + defaultCallbackAddr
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
	// 回调监听地址跟随生效的 redirect_uri（callback_addr 可改端口/绑定）。
	listenAddr := redirectListenAddr(redirect)
	ln, err := net.Listen("tcp", listenAddr)
	if err != nil {
		return nil, fmt.Errorf("监听 %s 失败（是否已有登录流程在跑，或端口被占用；可在 config.yaml 调整 lanxin.callback_addr）: %w", listenAddr, err)
	}
	flow := &LoginFlow{
		src: src, url: authURL, ln: ln,
		srv: &http.Server{Handler: mux}, result: result, done: make(chan struct{}),
	}
	async.GoSafe(func() { _ = flow.srv.Serve(flow.ln) })
	return flow, nil
}

// redirectListenAddr 从 redirect URI 提取本地监听 host:port；只允许
// loopback/本机地址（redirect 指向远端时回调服务无法收到 code）。
func redirectListenAddr(redirect string) string {
	u, err := url.Parse(redirect)
	if err != nil || u.Host == "" {
		return defaultCallbackAddr
	}
	host := u.Hostname()
	port := u.Port()
	if host == "" || host == "localhost" {
		host = "127.0.0.1"
	}
	if port == "" {
		return net.JoinHostPort(host, "8765")
	}
	return net.JoinHostPort(host, port)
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
