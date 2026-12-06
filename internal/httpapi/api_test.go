package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	app "github.com/cloudwego/hertz/pkg/app"
	"github.com/cloudwego/hertz/pkg/app/server"
	"github.com/cloudwego/hertz/pkg/common/ut"

	"lanxin-board/internal/appconf"
	"lanxin-board/internal/audit"
	"lanxin-board/internal/events"
	"lanxin-board/internal/lanxinsource"
	"lanxin-board/internal/rules"
	"lanxin-board/internal/service"
	"lanxin-board/internal/store"
	"lanxin-board/internal/syncer"
)

const (
	testToken = "test-token"
	testHost  = "example.com:8787"
)

type nopLangxin struct{}

func (nopLangxin) SendText(context.Context, string, string, bool) (string, error) { return "m1", nil }
func (nopLangxin) Revoke(context.Context, string, bool) error                     { return nil }
func (nopLangxin) AuthStatus() lanxinsource.AuthStatus                            { return lanxinsource.AuthStatus{} }

type nopSrc struct{}

func (nopSrc) Me(context.Context) (lanxinsource.MeInfo, error) {
	return lanxinsource.MeInfo{Name: "张易"}, nil
}
func (nopSrc) AuthStatus() lanxinsource.AuthStatus { return lanxinsource.AuthStatus{} }
func (nopSrc) ListChats(context.Context, time.Time) ([]lanxinsource.Chat, error) {
	return nil, nil
}
func (nopSrc) MessagesSince(context.Context, lanxinsource.Chat, time.Time) ([]lanxinsource.Message, error) {
	return nil, nil
}
func (nopSrc) SendText(context.Context, string, string, bool) (string, error) { return "", nil }
func (nopSrc) Revoke(context.Context, string, bool) error                     { return nil }

func newTestAPI(t *testing.T) (*API, *server.Hertz) {
	t.Helper()
	return newTestAPIWithReauth(t, nil)
}

func newTestAPIWithReauth(t *testing.T, reauth func(context.Context) error) (*API, *server.Hertz) {
	t.Helper()
	return newTestAPIWithToken(t, testToken, reauth)
}

func newTestAPIWithToken(t *testing.T, token string, reauth func(context.Context) error) (*API, *server.Hertz) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "api.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Migrate(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close(context.Background()) })
	eng, _ := rules.Default("张易")
	hub := events.New()
	syn := syncer.New(nopSrc{}, st, eng, hub, appconf.Sync{BootstrapDays: 7})
	al, _ := audit.New(filepath.Join(t.TempDir(), "a.jsonl"))
	svc := service.New(service.Deps{Store: st, Syncer: syn, Hub: hub, Audit: al,
		Lanxin: nopLangxin{}, Cfg: &appconf.Config{}})
	api := New(svc, token, hub, "test", testHost, reauth)
	h := server.New()
	api.Register(h)
	return api, h
}

// doReq 发请求并补上 Host 头：ut.PerformRequest 的相对 URL 不带 Host，
// 而 Host 校验是 API 的 fail-closed 前置条件（真实 HTTP/1.1 必带 Host）。
func doReq(h *server.Hertz, method, path string, body *ut.Body, headers ...ut.Header) *ut.ResponseRecorder {
	all := make([]ut.Header, 0, len(headers)+1)
	all = append(all, ut.Header{Key: "Host", Value: testHost})
	all = append(all, headers...)
	return ut.PerformRequest(h.Engine, method, path, body, all...)
}

func jsonReq(h *server.Hertz, method, path, body string, headers ...ut.Header) *ut.ResponseRecorder {
	all := make([]ut.Header, 0, len(headers)+1)
	all = append(all, ut.Header{Key: "Content-Type", Value: "application/json"})
	all = append(all, headers...)
	return doReq(h, method, path, &ut.Body{Len: len(body), Body: strings.NewReader(body)}, all...)
}

func TestAuthMatrix(t *testing.T) {
	_, h := newTestAPI(t)
	w := doReq(h, http.MethodGet, "/api/state", nil)
	if w.Code != 401 {
		t.Fatalf("no token: code=%d body=%s", w.Code, w.Body.String())
	}
	w = doReq(h, http.MethodGet, "/api/state", nil,
		ut.Header{Key: "X-Board-Token", Value: "wrong"})
	if w.Code != 401 {
		t.Fatalf("wrong token: code=%d", w.Code)
	}
	w = doReq(h, http.MethodGet, "/api/state", nil,
		ut.Header{Key: "X-Board-Token", Value: testToken})
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"code":0`) {
		t.Fatalf("valid token: code=%d body=%s", w.Code, w.Body.String())
	}
}

// TestQueryTokenOnlyForEvents 覆盖 EventSource 的鉴权路径：浏览器不能给 SSE
// 带自定义头，只有 /api/events 接受 ?k=；普通 API 必须用 X-Board-Token，
// 避免 token 出现在普通请求 URL/日志/浏览器历史里。
func TestQueryTokenOnlyForEvents(t *testing.T) {
	api, h := newTestAPI(t)
	w := doReq(h, http.MethodGet, "/api/state?k="+testToken, nil)
	if w.Code != 401 {
		t.Fatalf("非 SSE 路由必须拒绝 query token: code=%d body=%s", w.Code, w.Body.String())
	}

	// 真实 SSE 会阻塞到连接断开；用同一鉴权中间件 + 轻量替身路由验证
	// /api/events?k= 能通过鉴权（不会被 401）。
	mh := server.New()
	mh.GET("/api/events", api.authMW(), func(_ context.Context, c *app.RequestContext) {
		c.String(200, "sse-auth-ok")
	})
	w = doReq(mh, http.MethodGet, "/api/events?k="+testToken, nil)
	if w.Code != 200 {
		t.Fatalf("/api/events?k= 应通过鉴权: code=%d body=%s", w.Code, w.Body.String())
	}
	w = doReq(mh, http.MethodGet, "/api/events?k=wrong", nil)
	if w.Code != 401 {
		t.Fatalf("错误 query token 必须 401: code=%d", w.Code)
	}
}

func TestAuthRejectsBadHostAndCrossOrigin(t *testing.T) {
	_, h := newTestAPI(t)
	w := ut.PerformRequest(h.Engine, http.MethodGet, "/api/state", nil,
		ut.Header{Key: "Host", Value: "evil.com"},
		ut.Header{Key: "X-Board-Token", Value: testToken})
	if w.Code != 403 {
		t.Fatalf("evil host: code=%d body=%s", w.Code, w.Body.String())
	}
	w = doReq(h, http.MethodGet, "/api/state", nil,
		ut.Header{Key: "Origin", Value: "http://evil.com"},
		ut.Header{Key: "X-Board-Token", Value: testToken})
	if w.Code != 403 {
		t.Fatalf("cross origin: code=%d body=%s", w.Code, w.Body.String())
	}
	w = doReq(h, http.MethodGet, "/api/state", nil,
		ut.Header{Key: "Origin", Value: "http://" + testHost},
		ut.Header{Key: "X-Board-Token", Value: testToken})
	if w.Code != 200 {
		t.Fatalf("same origin: code=%d body=%s", w.Code, w.Body.String())
	}
	// 同主机不同端口 = 不同源：不得因主机名相同而放行。
	w = doReq(h, http.MethodGet, "/api/state", nil,
		ut.Header{Key: "Origin", Value: "http://example.com:9999"},
		ut.Header{Key: "X-Board-Token", Value: testToken})
	if w.Code != 403 {
		t.Fatalf("cross-port origin must be rejected: code=%d body=%s", w.Code, w.Body.String())
	}
}

func TestGroupReplyRequiresConfirm(t *testing.T) {
	_, h := newTestAPI(t)
	w := jsonReq(h, http.MethodPost, "/api/reply", `{"chatID":"g1","isGroup":true,"text":"hi"}`,
		ut.Header{Key: "X-Board-Token", Value: testToken})
	if w.Code != 400 {
		t.Fatalf("code=%d body=%s", w.Code, w.Body.String())
	}
}

func TestReplyRejectsNonJSONContentType(t *testing.T) {
	_, h := newTestAPI(t)
	body := []byte(`{}`)
	w := doReq(h, http.MethodPost, "/api/reply",
		&ut.Body{Len: len(body), Body: bytes.NewReader(body)},
		ut.Header{Key: "Content-Type", Value: "text/plain"},
		ut.Header{Key: "X-Board-Token", Value: testToken})
	if w.Code != 400 && w.Code != 415 {
		t.Fatalf("code=%d", w.Code)
	}
}

func TestHostAndOriginGuards(t *testing.T) {
	hosts := hostAllowlist(testHost)
	if hostAllowed("evil.com", hosts) {
		t.Fatal("evil host allowed")
	}
	if !hostAllowed("example.com:8787", hosts) {
		t.Fatal("valid host rejected")
	}
	if hostAllowed("", hosts) {
		t.Fatal("empty host allowed")
	}

	origins := originAllowlist(testHost)
	if originAllowed("http://evil.com:8787", origins) {
		t.Fatal("evil origin allowed")
	}
	if !originAllowed("http://example.com:8787", origins) {
		t.Fatal("same origin rejected")
	}
	// 完整源比较：同主机不同端口必须拒绝。
	if originAllowed("http://example.com:9999", origins) {
		t.Fatal("cross-port origin allowed")
	}
	// 未写端口按 scheme 默认端口归一（80），不是本服务的 8787。
	if originAllowed("http://example.com", origins) {
		t.Fatal("default-port origin must not match a non-80 listener")
	}
	if !originAllowed("http://127.0.0.1:8787", origins) {
		t.Fatal("loopback same-origin rejected")
	}
	if originAllowed("null", origins) {
		t.Fatal("null origin allowed")
	}
	if originAllowed("http://example.com:8787/evil", origins) {
		t.Fatal("origin with path allowed")
	}
}

// TestEmptyConfiguredTokenRejectsEveryRequest 钉住 fail-closed：token 未配置
// 时任何请求都必须 401（ConstantTimeCompare("","") == 1 不得成为放行条件）。
func TestEmptyConfiguredTokenRejectsEveryRequest(t *testing.T) {
	_, h := newTestAPIWithToken(t, "", nil)
	for _, tok := range []string{"", "anything"} {
		w := doReq(h, http.MethodGet, "/api/state", nil,
			ut.Header{Key: "X-Board-Token", Value: tok})
		if w.Code != 401 {
			t.Fatalf("token=%q 空配置必须 401: code=%d body=%s", tok, w.Code, w.Body.String())
		}
	}
}

// TestPageSecurityHeaders 页面响应带防点击劫持头（同时保证中间件不破坏
// 静态页/SSE）。
func TestPageSecurityHeaders(t *testing.T) {
	_, h := newTestAPI(t)
	w := doReq(h, http.MethodGet, "/", nil)
	if w.Code != 200 {
		t.Fatalf("code=%d body=%s", w.Code, w.Body.String())
	}
	if got := w.Header().Get("X-Frame-Options"); got != "DENY" {
		t.Fatalf("X-Frame-Options=%q, want DENY", got)
	}
	if got := w.Header().Get("Content-Security-Policy"); got != "frame-ancestors 'none'" {
		t.Fatalf("Content-Security-Policy=%q", got)
	}
}

func TestAllowedHostsIncludeLoopback(t *testing.T) {
	api, _ := newTestAPI(t)
	for _, want := range []string{
		"example.com:8787",
		"example.com",
		"127.0.0.1:8787",
		"localhost:8787",
	} {
		if _, ok := api.allowed[want]; !ok {
			t.Fatalf("allowed missing %q: %v", want, api.allowed)
		}
	}
	if !hostAllowed("127.0.0.1:8787", api.allowed) {
		t.Fatal("loopback host rejected")
	}
}

func TestHealthReturnsOekitVersions(t *testing.T) {
	_, h := newTestAPI(t)
	w := doReq(h, http.MethodGet, "/api/health", nil,
		ut.Header{Key: "X-Board-Token", Value: testToken})
	if w.Code != 200 {
		t.Fatalf("code=%d body=%s", w.Code, w.Body.String())
	}
	var resp struct {
		Code int `json:"code"`
		Data struct {
			Version       string            `json:"version"`
			OekitModules  int               `json:"oekit_modules"`
			OekitVersions map[string]string `json:"oekit_versions"`
		} `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal: %v body=%s", err, w.Body.String())
	}
	if resp.Code != 0 || resp.Data.Version != "test" {
		t.Fatalf("unexpected envelope: %+v", resp)
	}
	if resp.Data.OekitModules == 0 || len(resp.Data.OekitVersions) == 0 {
		t.Fatalf("oekit versions missing: %+v", resp.Data)
	}
}

func TestReauthorizeStartsBackground(t *testing.T) {
	called := make(chan struct{}, 1)
	_, h := newTestAPIWithReauth(t, func(context.Context) error {
		called <- struct{}{}
		return nil
	})
	w := jsonReq(h, http.MethodPost, "/api/auth/reauthorize", `{}`,
		ut.Header{Key: "X-Board-Token", Value: testToken})
	if w.Code != 200 {
		t.Fatalf("code=%d body=%s", w.Code, w.Body.String())
	}
	var resp struct {
		Code int `json:"code"`
		Data struct {
			Started bool `json:"started"`
		} `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal: %v body=%s", err, w.Body.String())
	}
	if !resp.Data.Started {
		t.Fatalf("started=false body=%s", w.Body.String())
	}
	select {
	case <-called:
	case <-time.After(2 * time.Second):
		t.Fatal("reauth callback was not invoked")
	}
}

func TestReauthorizeNilCallbackIsSafe(t *testing.T) {
	_, h := newTestAPI(t)
	w := jsonReq(h, http.MethodPost, "/api/auth/reauthorize", `{}`,
		ut.Header{Key: "X-Board-Token", Value: testToken})
	if w.Code != 200 {
		t.Fatalf("code=%d body=%s", w.Code, w.Body.String())
	}
}

func TestStaticIndexServed(t *testing.T) {
	_, h := newTestAPI(t)
	w := doReq(h, http.MethodGet, "/", nil)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "lanxin-board") {
		t.Fatalf("code=%d body=%s", w.Code, w.Body.String())
	}
}

func TestEventsRequiresToken(t *testing.T) {
	_, h := newTestAPI(t)
	w := doReq(h, http.MethodGet, "/api/events", nil)
	if w.Code != 401 {
		t.Fatalf("code=%d body=%s", w.Code, w.Body.String())
	}
}

func TestMcpInfoRequiresTokenAndReturnsTools(t *testing.T) {
	_, h := newTestAPI(t)

	w := doReq(h, http.MethodGet, "/api/mcp/info", nil)
	if w.Code != 401 {
		t.Fatalf("no token: code=%d body=%s", w.Code, w.Body.String())
	}
	w = doReq(h, http.MethodGet, "/api/mcp/info", nil,
		ut.Header{Key: "X-Board-Token", Value: "wrong"})
	if w.Code != 401 {
		t.Fatalf("wrong token: code=%d body=%s", w.Code, w.Body.String())
	}

	w = doReq(h, http.MethodGet, "/api/mcp/info", nil,
		ut.Header{Key: "X-Board-Token", Value: testToken})
	if w.Code != 200 {
		t.Fatalf("code=%d body=%s", w.Code, w.Body.String())
	}
	var resp struct {
		Code int `json:"code"`
		Data struct {
			Command       string   `json:"command"`
			Args          []string `json:"args"`
			AllowSend     bool     `json:"allow_send"`
			SendAllowlist []string `json:"send_allowlist"`
			TokenPath     string   `json:"token_path"`
			Tools         []struct {
				Name        string `json:"name"`
				Description string `json:"description"`
				ReadOnly    bool   `json:"read_only"`
				Destructive bool   `json:"destructive"`
			} `json:"tools"`
		} `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal: %v body=%s", err, w.Body.String())
	}
	if resp.Code != 0 {
		t.Fatalf("envelope code=%d", resp.Code)
	}
	if resp.Data.Command == "" || len(resp.Data.Args) != 1 || resp.Data.Args[0] != "mcp" {
		t.Fatalf("command/args=%+v", resp.Data)
	}
	if resp.Data.AllowSend {
		t.Fatal("allow_send should default to false")
	}
	if !strings.HasSuffix(resp.Data.TokenPath, "board-token") {
		t.Fatalf("token_path=%q", resp.Data.TokenPath)
	}
	if len(resp.Data.Tools) != 7 {
		t.Fatalf("tools=%d, want 7 (reply hidden): %+v", len(resp.Data.Tools), resp.Data.Tools)
	}
	if resp.Data.Tools[0].Name != "lanxin_state" {
		t.Fatalf("first tool=%q", resp.Data.Tools[0].Name)
	}
	for _, tool := range resp.Data.Tools {
		if tool.Name == "lanxin_reply" {
			t.Fatal("lanxin_reply must not be exposed when allow_send=false")
		}
		if tool.Description == "" {
			t.Fatalf("tool %q missing description", tool.Name)
		}
	}
}
