package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	app "github.com/cloudwego/hertz/pkg/app"
	"github.com/cloudwego/hertz/pkg/app/server"
	"github.com/cloudwego/hertz/pkg/common/ut"

	"lanxin-board/internal/appconf"
	"lanxin-board/internal/audit"
	"lanxin-board/internal/events"
	"lanxin-board/internal/lanxinsource"
	"lanxin-board/internal/llmx"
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
	return lanxinsource.MeInfo{Name: "测试用户"}, nil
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
	return newTestAPIWithConfig(t, token, reauth, appconf.Mcp{})
}

// newTestAPIWithConfig 允许按需覆盖 mcp.allow_send/send_allowlist，验证
// daemon 侧对 X-Board-Origin: mcp 的二次校验。
func newTestAPIWithConfig(t *testing.T, token string, reauth ReauthFunc, mcpCfg appconf.Mcp) (*API, *server.Hertz) {
	t.Helper()
	api, h, _, _ := newTestAPIStack(t, token, reauth, mcpCfg)
	return api, h
}

// newTestAPIStack 额外返回 store 与审计文件路径，供端到端断言审计来源。
func newTestAPIStack(t *testing.T, token string, reauth ReauthFunc, mcpCfg appconf.Mcp) (*API, *server.Hertz, *store.Store, string) {
	t.Helper()
	return newTestAPIStackWithCfg(t, token, reauth, &appconf.Config{Mcp: mcpCfg}, nil)
}

// newTestAPIStackWithCfg 允许覆盖完整配置并注入 LLM 客户端（日报用例）。
func newTestAPIStackWithCfg(t *testing.T, token string, reauth ReauthFunc, cfg *appconf.Config, llmClient *llmx.Client) (*API, *server.Hertz, *store.Store, string) {
	t.Helper()
	// 与宿主机 key 隔离：未显式注入 LLM 时固定走禁用/规则摘要路径。
	t.Setenv("LANXIN_BOARD_LLM_KEY", "")
	// 测试不读取真实通知中心；验证码来源由 otp 包单测覆盖。
	t.Setenv("LANXIN_BOARD_NOTIFY_DB", filepath.Join(t.TempDir(), "missing-notifications.db"))
	dbPath := filepath.Join(t.TempDir(), "api.db")
	st, err := store.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if cfg != nil && cfg.Store.DSN == "" {
		cfg.Store.DSN = dbPath
	}
	if err := st.Migrate(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close(context.Background()) })
	eng, _ := rules.Default("测试用户")
	hub := events.New()
	syn := syncer.New(nopSrc{}, st, eng, hub, appconf.Sync{BootstrapDays: 7})
	auditPath := filepath.Join(t.TempDir(), "a.jsonl")
	al, err := audit.New(auditPath)
	if err != nil {
		t.Fatal(err)
	}
	svc := service.New(service.Deps{Store: st, Syncer: syn, Hub: hub, Audit: al,
		Lanxin: nopLangxin{}, Cfg: cfg, LLM: llmClient, Rules: eng,
		ConfigPath: filepath.Join(t.TempDir(), "config.yaml")})
	api := New(svc, token, hub, "test", testHost, reauth)
	h := server.New()
	api.Register(h)
	return api, h, st, auditPath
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

func TestContactSearchUnsupportedSource(t *testing.T) {
	_, h := newTestAPI(t)
	w := doReq(h, http.MethodGet, "/api/contacts/search?q=%E5%BC%A0", nil,
		ut.Header{Key: "X-Board-Token", Value: testToken})
	if w.Code != 400 || !strings.Contains(w.Body.String(), "不支持通讯录搜索") {
		t.Fatalf("contact search: code=%d body=%s", w.Code, w.Body.String())
	}
}

func TestAppMessagesAPIEmptyShape(t *testing.T) {
	_, h := newTestAPI(t)
	w := doReq(h, http.MethodGet, "/api/app-messages", nil,
		ut.Header{Key: "X-Board-Token", Value: testToken})
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"messages":[]`) ||
		!strings.Contains(w.Body.String(), `"apps":[]`) {
		t.Fatalf("app messages: code=%d body=%s", w.Code, w.Body.String())
	}
}

func TestCodesAPIEmptyShape(t *testing.T) {
	_, h := newTestAPI(t)
	w := doReq(h, http.MethodGet, "/api/codes", nil,
		ut.Header{Key: "X-Board-Token", Value: testToken})
	if w.Code != 200 {
		t.Fatalf("codes: code=%d body=%s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), `"codes":[]`) {
		t.Fatalf("codes must be an empty array, got %s", w.Body.String())
	}
}

func TestConfigAPIReadsWritesAndHidesKey(t *testing.T) {
	_, h := newTestAPI(t)
	t.Setenv("LANXIN_BOARD_LLM_KEY", "secret-config-value")

	w := doReq(h, http.MethodGet, "/api/config", nil,
		ut.Header{Key: "X-Board-Token", Value: testToken})
	if w.Code != 200 {
		t.Fatalf("get config: code=%d body=%s", w.Code, w.Body.String())
	}
	if strings.Contains(w.Body.String(), "secret-config-value") {
		t.Fatal("config API leaked the LLM key")
	}
	var env struct {
		Code int             `json:"code"`
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
		t.Fatal(err)
	}
	var view map[string]any
	if err := json.Unmarshal(env.Data, &view); err != nil {
		t.Fatal(err)
	}
	if view["llm_api_key_configured"] != true {
		t.Fatalf("llm key configured flag=%v", view["llm_api_key_configured"])
	}
	if view["sync_interval_seconds"] != float64(120) {
		t.Fatalf("default interval=%v", view["sync_interval_seconds"])
	}
	path, _ := view["config_path"].(string)
	if path == "" {
		t.Fatal("config_path empty")
	}

	view["sync_interval_seconds"] = 45
	body, _ := json.Marshal(view)
	w = jsonReq(h, http.MethodPut, "/api/config", string(body),
		ut.Header{Key: "X-Board-Token", Value: testToken})
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"restart_required":true`) {
		t.Fatalf("put config: code=%d body=%s", w.Code, w.Body.String())
	}
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Fatalf("config perm=%o, want 600", st.Mode().Perm())
	}
	cfg, err := appconf.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Sync.Interval != 45*time.Second {
		t.Fatalf("saved interval=%v", cfg.Sync.Interval)
	}

	view["sync_interval_seconds"] = 5
	body, _ = json.Marshal(view)
	w = jsonReq(h, http.MethodPut, "/api/config", string(body),
		ut.Header{Key: "X-Board-Token", Value: testToken})
	if w.Code != 400 {
		t.Fatalf("invalid config: code=%d body=%s", w.Code, w.Body.String())
	}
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

// TestOriginHeaderValidation：X-Board-Origin 只允许 ui|mcp；其他非空值（含
// 大小写变体）在写操作上必须 400，不能带着规范外来源进入审计。
func TestOriginHeaderValidation(t *testing.T) {
	_, h := newTestAPI(t)
	cases := []struct {
		name string
		path string
		body string
	}{
		{"item action", "/api/items/x/dismiss", `{}`},
		{"reply", "/api/reply", `{"chatID":"g1","text":"hi"}`},
		{"revoke", "/api/revoke", `{"msgID":"m1"}`},
	}
	for _, tc := range cases {
		for _, origin := range []string{"robot", "MCP", " ui "} {
			w := jsonReq(h, http.MethodPost, tc.path, tc.body,
				ut.Header{Key: "X-Board-Token", Value: testToken},
				ut.Header{Key: "X-Board-Origin", Value: origin})
			if w.Code != 400 {
				t.Fatalf("%s origin=%q: code=%d body=%s", tc.name, origin, w.Code, w.Body.String())
			}
		}
	}
	// 读接口同样拒绝规范外来源（统一在鉴权中间件校验）。
	w := doReq(h, http.MethodGet, "/api/state", nil,
		ut.Header{Key: "X-Board-Token", Value: testToken},
		ut.Header{Key: "X-Board-Origin", Value: "robot"})
	if w.Code != 400 {
		t.Fatalf("state with invalid origin: code=%d body=%s", w.Code, w.Body.String())
	}
}

// TestOriginHeaderRecordedInAudit：端到端验证头解析 → service → 审计来源。
// 显式 mcp 记录 mcp；未带头（网页）记录 ui。
func TestOriginHeaderRecordedInAudit(t *testing.T) {
	_, h, st, auditPath := newTestAPIStack(t, testToken, nil, appconf.Mcp{})
	now := time.Now()
	if err := st.UpsertItem(context.Background(), store.Item{
		ID: "pending:k1", Kind: "pending", ChatID: "c1", ChatName: "王杰东",
		Title: "t", Severity: "normal", Count: 1,
		FirstSeen: now, LastSeen: now, State: store.StateNew, MsgKeys: []string{"k1"},
	}); err != nil {
		t.Fatal(err)
	}
	w := jsonReq(h, http.MethodPost, "/api/items/pending:k1/dismiss", `{}`,
		ut.Header{Key: "X-Board-Token", Value: testToken},
		ut.Header{Key: "X-Board-Origin", Value: "mcp"})
	if w.Code != 200 {
		t.Fatalf("dismiss: code=%d body=%s", w.Code, w.Body.String())
	}
	w = jsonReq(h, http.MethodPost, "/api/items/pending:k1/reopen", `{}`,
		ut.Header{Key: "X-Board-Token", Value: testToken})
	if w.Code != 200 {
		t.Fatalf("reopen: code=%d body=%s", w.Code, w.Body.String())
	}

	raw, err := os.ReadFile(auditPath)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(lines) != 2 {
		t.Fatalf("audit lines=%d, want 2: %s", len(lines), raw)
	}
	var first, second audit.Event
	if err := json.Unmarshal([]byte(lines[0]), &first); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(lines[1]), &second); err != nil {
		t.Fatal(err)
	}
	if first.Action != "dismiss" || first.Origin != "mcp" {
		t.Fatalf("mcp header audit=%+v", first)
	}
	if second.Action != "reopen" || second.Origin != "ui" {
		t.Fatalf("absent header audit=%+v", second)
	}
}

// TestMCPOriginEnforcedByDaemonConfig：daemon 按当前配置复核 mcp 来源的
// reply；ui（缺省头）不受 mcp 白名单约束。
func TestMCPOriginEnforcedByDaemonConfig(t *testing.T) {
	// allow_send=false：mcp 来源 403，ui 缺省来源仍放行。
	_, h := newTestAPIWithConfig(t, testToken, nil, appconf.Mcp{AllowSend: false})
	w := jsonReq(h, http.MethodPost, "/api/reply", `{"chatID":"g1","text":"hi"}`,
		ut.Header{Key: "X-Board-Token", Value: testToken},
		ut.Header{Key: "X-Board-Origin", Value: "mcp"})
	if w.Code != 403 || !strings.Contains(w.Body.String(), "mcp.allow_send") {
		t.Fatalf("allow_send=false: code=%d body=%s", w.Code, w.Body.String())
	}
	w = jsonReq(h, http.MethodPost, "/api/reply", `{"chatID":"g1","text":"hi"}`,
		ut.Header{Key: "X-Board-Token", Value: testToken})
	if w.Code != 200 {
		t.Fatalf("ui default origin must ignore allow_send: code=%d body=%s", w.Code, w.Body.String())
	}

	// allow_send=true 但会话不在白名单：mcp 来源 403，ui 仍放行。
	_, h = newTestAPIWithConfig(t, testToken, nil,
		appconf.Mcp{AllowSend: true, SendAllowlist: []string{"other-chat"}})
	w = jsonReq(h, http.MethodPost, "/api/reply", `{"chatID":"g1","text":"hi"}`,
		ut.Header{Key: "X-Board-Token", Value: testToken},
		ut.Header{Key: "X-Board-Origin", Value: "mcp"})
	if w.Code != 403 || !strings.Contains(w.Body.String(), "mcp.send_allowlist") {
		t.Fatalf("non-allowlisted chat: code=%d body=%s", w.Code, w.Body.String())
	}
	w = jsonReq(h, http.MethodPost, "/api/reply", `{"chatID":"g1","text":"hi"}`,
		ut.Header{Key: "X-Board-Token", Value: testToken})
	if w.Code != 200 {
		t.Fatalf("ui default origin must ignore mcp allowlist: code=%d body=%s", w.Code, w.Body.String())
	}

	// 精确命中白名单：mcp 来源放行。
	_, h = newTestAPIWithConfig(t, testToken, nil,
		appconf.Mcp{AllowSend: true, SendAllowlist: []string{"g1"}})
	w = jsonReq(h, http.MethodPost, "/api/reply", `{"chatID":"g1","text":"hi"}`,
		ut.Header{Key: "X-Board-Token", Value: testToken},
		ut.Header{Key: "X-Board-Origin", Value: "mcp"})
	if w.Code != 200 {
		t.Fatalf("allowlisted mcp origin: code=%d body=%s", w.Code, w.Body.String())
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

// TestSearchRequiresTokenAndValidates：/api/search 与其它 /api 路由一样需要
// board token；空 q、非整数 days/limit 都返回 400。
func TestSearchRequiresTokenAndValidates(t *testing.T) {
	_, h := newTestAPI(t)
	w := doReq(h, http.MethodGet, "/api/search?q=%E5%91%8A%E8%AD%A6", nil)
	if w.Code != 401 {
		t.Fatalf("no token: code=%d body=%s", w.Code, w.Body.String())
	}
	w = doReq(h, http.MethodGet, "/api/search?q=", nil,
		ut.Header{Key: "X-Board-Token", Value: testToken})
	if w.Code != 400 {
		t.Fatalf("empty q: code=%d body=%s", w.Code, w.Body.String())
	}
	w = doReq(h, http.MethodGet, "/api/search?q=%E5%91%8A%E8%AD%A6&days=abc", nil,
		ut.Header{Key: "X-Board-Token", Value: testToken})
	if w.Code != 400 {
		t.Fatalf("invalid days: code=%d body=%s", w.Code, w.Body.String())
	}
	w = doReq(h, http.MethodGet, "/api/search?q=%E5%91%8A%E8%AD%A6&limit=x", nil,
		ut.Header{Key: "X-Board-Token", Value: testToken})
	if w.Code != 400 {
		t.Fatalf("invalid limit: code=%d body=%s", w.Code, w.Body.String())
	}
}

// TestSearchReturnsSnakeCaseMessages：搜索结果复用 store.Message 的
// snake_case JSON，Web/MCP 都按该字段名解析。
func TestSearchReturnsSnakeCaseMessages(t *testing.T) {
	_, h, st, _ := newTestAPIStack(t, testToken, nil, appconf.Mcp{})
	now := time.Now()
	if _, err := st.InsertMessages(context.Background(), []store.Message{
		{Key: "k-old", ChatID: "c1", ChatName: "运维群", Sender: "甲", SendTime: now.Add(-2 * time.Hour), Type: "text", Text: "旧告警", CreatedAt: now},
		{Key: "k-new", ChatID: "c1", ChatName: "运维群", Sender: "乙", SendTime: now.Add(-1 * time.Hour), Type: "text", Text: "新告警", CreatedAt: now},
		{Key: "k-other", ChatID: "c2", ChatName: "产品群", Sender: "丙", SendTime: now.Add(-1 * time.Hour), Type: "text", Text: "无关消息", CreatedAt: now},
	}); err != nil {
		t.Fatal(err)
	}
	w := doReq(h, http.MethodGet,
		"/api/search?q="+url.QueryEscape("告警")+"&days=7&limit=10", nil,
		ut.Header{Key: "X-Board-Token", Value: testToken})
	if w.Code != 200 {
		t.Fatalf("code=%d body=%s", w.Code, w.Body.String())
	}
	var resp struct {
		Code int `json:"code"`
		Data []struct {
			Key      string    `json:"key"`
			ChatID   string    `json:"chat_id"`
			ChatName string    `json:"chat_name"`
			SendTime time.Time `json:"send_time"`
			Text     string    `json:"text"`
		} `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal: %v body=%s", err, w.Body.String())
	}
	if resp.Code != 0 || len(resp.Data) != 2 {
		t.Fatalf("code=%d n=%d body=%s", resp.Code, len(resp.Data), w.Body.String())
	}
	if resp.Data[0].Key != "k-new" || resp.Data[1].Key != "k-old" {
		t.Fatalf("order=%q,%q", resp.Data[0].Key, resp.Data[1].Key)
	}
	if resp.Data[0].ChatID != "c1" || resp.Data[0].ChatName != "运维群" || resp.Data[0].Text != "新告警" {
		t.Fatalf("snake_case fields missing: %+v", resp.Data[0])
	}
	if resp.Data[0].SendTime.IsZero() {
		t.Fatalf("send_time missing: %+v", resp.Data[0])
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
			Prompts []struct {
				Name        string `json:"name"`
				Title       string `json:"title"`
				Description string `json:"description"`
			} `json:"prompts"`
			Resources []struct {
				Name        string `json:"name"`
				URI         string `json:"uri"`
				Description string `json:"description"`
			} `json:"resources"`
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
	if len(resp.Data.Tools) != 18 {
		t.Fatalf("tools=%d, want 18 (reply hidden): %+v", len(resp.Data.Tools), resp.Data.Tools)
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
	if len(resp.Data.Prompts) != 4 || resp.Data.Prompts[0].Name != "lanxin-daily-brief" ||
		resp.Data.Prompts[1].Name != "lanxin-triage" || resp.Data.Prompts[2].Name != "lanxin-reply-draft" ||
		resp.Data.Prompts[3].Name != "lanxin-rule-builder" {
		t.Fatalf("prompts=%+v", resp.Data.Prompts)
	}
	for _, prompt := range resp.Data.Prompts {
		if prompt.Title == "" || prompt.Description == "" {
			t.Fatalf("prompt metadata incomplete: %+v", prompt)
		}
	}
	if len(resp.Data.Resources) != 4 {
		t.Fatalf("resources=%+v", resp.Data.Resources)
	}
	if resp.Data.Resources[0].URI != "lanxin://board/overview" ||
		resp.Data.Resources[1].URI != "lanxin://board/pending" ||
		resp.Data.Resources[2].URI != "lanxin://board/attention" ||
		resp.Data.Resources[3].URI != "lanxin://board/digest-latest" {
		t.Fatalf("resource uris=%+v", resp.Data.Resources)
	}
	for _, res := range resp.Data.Resources {
		if res.Name == "" || res.Description == "" {
			t.Fatalf("resource metadata incomplete: %+v", res)
		}
	}
}

// TestLLMStatusRequiresTokenAndDisabled：未配置 key 时接口仍可用，
// enabled=false、used_today=0；未带 token 一律 401。
func TestLLMStatusRequiresTokenAndDisabled(t *testing.T) {
	_, h := newTestAPI(t)
	if w := doReq(h, http.MethodGet, "/api/llm/status", nil); w.Code != 401 {
		t.Fatalf("no token: code=%d body=%s", w.Code, w.Body.String())
	}
	w := doReq(h, http.MethodGet, "/api/llm/status", nil,
		ut.Header{Key: "X-Board-Token", Value: testToken})
	if w.Code != 200 {
		t.Fatalf("code=%d body=%s", w.Code, w.Body.String())
	}
	var resp struct {
		Code int `json:"code"`
		Data struct {
			Enabled         bool   `json:"enabled"`
			Model           string `json:"model"`
			BaseURL         string `json:"base_url"`
			DailyCallBudget int    `json:"daily_call_budget"`
			UsedToday       int    `json:"used_today"`
		} `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal: %v body=%s", err, w.Body.String())
	}
	if resp.Code != 0 {
		t.Fatalf("envelope code=%d", resp.Code)
	}
	if resp.Data.Enabled {
		t.Fatalf("enabled=true without key: %+v", resp.Data)
	}
	if resp.Data.UsedToday != 0 {
		t.Fatalf("used_today=%d, want 0", resp.Data.UsedToday)
	}
	// 未启用时如实返回空 model/base_url（不回填占位默认值）。
	if resp.Data.Model != "" || resp.Data.BaseURL != "" {
		t.Fatalf("disabled status should not carry model/base_url: %+v", resp.Data)
	}
	// 响应体不能出现 API key（含字段名）。
	if strings.Contains(w.Body.String(), "api_key") || strings.Contains(w.Body.String(), "LANXIN_BOARD_LLM_KEY") {
		t.Fatalf("key material leaked: %s", w.Body.String())
	}
}

// TestLLMStatusReadsTodayBudget：used_today 读取日报预算的同一 meta 键。
func TestLLMStatusReadsTodayBudget(t *testing.T) {
	_, h, st, _ := newTestAPIStack(t, testToken, nil, appconf.Mcp{})
	key := "llm_calls:" + time.Now().Format("2006-01-02")
	if err := st.MetaSet(context.Background(), key, "3"); err != nil {
		t.Fatal(err)
	}
	w := doReq(h, http.MethodGet, "/api/llm/status", nil,
		ut.Header{Key: "X-Board-Token", Value: testToken})
	if w.Code != 200 {
		t.Fatalf("code=%d body=%s", w.Code, w.Body.String())
	}
	var resp struct {
		Data struct {
			UsedToday int `json:"used_today"`
		} `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal: %v body=%s", err, w.Body.String())
	}
	if resp.Data.UsedToday != 3 {
		t.Fatalf("used_today=%d, want 3", resp.Data.UsedToday)
	}
}

// newTestAPIWithLLM 构造一个启用 LLM 的 API 栈（httptest 假网关）。
func newTestAPIWithLLM(t *testing.T, baseURL, model string, budget int) (*server.Hertz, *store.Store) {
	t.Helper()
	h, st, _ := newTestAPIWithLLMStack(t, baseURL, model, budget)
	return h, st
}

// newTestAPIWithLLMStack 额外返回审计文件路径，用于断言分诊/建议回复
// 不会写入 reply 审计（即没有消息外发）。
func newTestAPIWithLLMStack(t *testing.T, baseURL, model string, budget int) (*server.Hertz, *store.Store, string) {
	t.Helper()
	t.Setenv("LANXIN_BOARD_TEST_LLM_KEY", "test-key")
	client, err := llmx.New(appconf.LLM{
		BaseURL:         baseURL,
		Model:           model,
		APIKeyEnv:       "LANXIN_BOARD_TEST_LLM_KEY",
		AllowDomains:    []string{"127.0.0.1"},
		DailyCallBudget: budget,
	})
	if err != nil {
		t.Fatal(err)
	}
	cfg := &appconf.Config{
		Mcp: appconf.Mcp{},
		LLM: appconf.LLM{Model: model, IncludePrivate: true, DailyCallBudget: budget},
	}
	_, h, st, auditPath := newTestAPIStackWithCfg(t, testToken, nil, cfg, client)
	return h, st, auditPath
}

func postDigestForTest(h *server.Hertz, body string) *ut.ResponseRecorder {
	return jsonReq(h, http.MethodPost, "/api/digest", body,
		ut.Header{Key: "X-Board-Token", Value: testToken})
}

type digestResp struct {
	Code int                  `json:"code"`
	Data service.DigestResult `json:"data"`
}

func TestDigestEndpointAuthAndInvalidBody(t *testing.T) {
	_, h := newTestAPI(t)
	w := jsonReq(h, http.MethodPost, "/api/digest", `{"force":true}`)
	if w.Code != 401 {
		t.Fatalf("no token: code=%d body=%s", w.Code, w.Body.String())
	}
	w = postDigestForTest(h, `{"force":`)
	if w.Code != 400 {
		t.Fatalf("invalid body: code=%d body=%s", w.Code, w.Body.String())
	}
}

func TestDigestEndpointDisabledFallback(t *testing.T) {
	_, h, st, _ := newTestAPIStack(t, testToken, nil, appconf.Mcp{})
	now := time.Now()
	err := st.UpsertItem(context.Background(), store.Item{
		ID: "pending:1", Kind: "pending", ChatID: "p1", ChatName: "王杰东",
		Title: "方案", Snippet: "还在吗", State: store.StateNew,
		FirstSeen: now, LastSeen: now, MsgKeys: []string{"k1"},
	})
	if err != nil {
		t.Fatal(err)
	}

	w := postDigestForTest(h, `{"force":true}`)
	if w.Code != 200 {
		t.Fatalf("code=%d body=%s", w.Code, w.Body.String())
	}
	var resp digestResp
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Code != 0 {
		t.Fatalf("body=%s", w.Body.String())
	}
	if resp.Data.LLMUsed || resp.Data.LLMStatus != "disabled" {
		t.Fatalf("data=%+v", resp.Data)
	}
	if !strings.Contains(resp.Data.Markdown, "（规则摘要：LLM 未启用）") {
		t.Fatalf("markdown=%s", resp.Data.Markdown)
	}
	if !strings.Contains(resp.Data.Markdown, "王杰东") {
		t.Fatalf("rule digest missing item: %s", resp.Data.Markdown)
	}
}

func TestDigestEndpointLLMCacheAndForce(t *testing.T) {
	var calls int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&calls, 1)
		content, _ := json.Marshal(map[string]string{"markdown": "# 今日总结\n- 来自假 LLM"})
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []any{map[string]any{"message": map[string]any{"content": string(content)}}},
		})
	}))
	defer ts.Close()

	h, st := newTestAPIWithLLM(t, ts.URL, "fake-model", 10)
	now := time.Now()
	if err := st.UpsertItem(context.Background(), store.Item{
		ID: "alert:1", Kind: "alert", ChatID: "g1", ChatName: "项目群",
		Title: "磁盘不足", Snippet: "pipeline 失败", IsGroup: true, State: store.StateNew,
		FirstSeen: now, LastSeen: now, MsgKeys: []string{"k1"},
	}); err != nil {
		t.Fatal(err)
	}

	first := postDigestForTest(h, `{"force":false}`)
	if first.Code != 200 {
		t.Fatalf("first code=%d body=%s", first.Code, first.Body.String())
	}
	var r1 digestResp
	if err := json.Unmarshal(first.Body.Bytes(), &r1); err != nil {
		t.Fatal(err)
	}
	if !r1.Data.LLMUsed || r1.Data.LLMStatus != "ok" || r1.Data.Cached || calls != 1 {
		t.Fatalf("first=%+v calls=%d", r1.Data, calls)
	}

	second := postDigestForTest(h, `{"force":false}`)
	var r2 digestResp
	if err := json.Unmarshal(second.Body.Bytes(), &r2); err != nil {
		t.Fatal(err)
	}
	if !r2.Data.Cached || calls != 1 {
		t.Fatalf("second=%+v calls=%d", r2.Data, calls)
	}

	third := postDigestForTest(h, `{"force":true}`)
	var r3 digestResp
	if err := json.Unmarshal(third.Body.Bytes(), &r3); err != nil {
		t.Fatal(err)
	}
	if r3.Data.Cached || calls != 2 || r3.Data.LLMStatus != "ok" {
		t.Fatalf("third=%+v calls=%d", r3.Data, calls)
	}
}

func postTriageForTest(h *server.Hertz) *ut.ResponseRecorder {
	return jsonReq(h, http.MethodPost, "/api/triage", `{}`,
		ut.Header{Key: "X-Board-Token", Value: testToken})
}

type triageResp struct {
	Code int                  `json:"code"`
	Data service.TriageResult `json:"data"`
}

// TestTriageEndpointAuthAndDisabled：两个新端点都要求 board token；未配置
// LLM 时 /api/triage 必须显式 503 并给出原因，而不是静默返回 0。
func TestTriageEndpointAuthAndDisabled(t *testing.T) {
	_, h, st, _ := newTestAPIStack(t, testToken, nil, appconf.Mcp{})
	now := time.Now()
	if err := st.UpsertItem(context.Background(), store.Item{
		ID: "pending:1", Kind: "pending", ChatID: "p1", ChatName: "王杰东",
		Title: "方案", Snippet: "还在吗", State: store.StateNew,
		FirstSeen: now, LastSeen: now, MsgKeys: []string{"k1"},
	}); err != nil {
		t.Fatal(err)
	}

	// 未带 token：401（含 suggest 路由）。
	if w := jsonReq(h, http.MethodPost, "/api/triage", `{}`); w.Code != 401 {
		t.Fatalf("triage no token: code=%d body=%s", w.Code, w.Body.String())
	}
	if w := jsonReq(h, http.MethodPost, "/api/items/pending:1/suggest", ""); w.Code != 401 {
		t.Fatalf("suggest no token: code=%d body=%s", w.Code, w.Body.String())
	}

	w := postTriageForTest(h)
	if w.Code != 503 {
		t.Fatalf("disabled triage: code=%d body=%s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "LLM 未配置") {
		t.Fatalf("503 必须说明原因: %s", w.Body.String())
	}
}

// TestTriageEndpointSuccessAdvisory：假网关返回两条结论；接口返回计数，
// 条目只写 advisory 字段，状态不变，审计中没有 reply（无消息外发）。
func TestTriageEndpointSuccessAdvisory(t *testing.T) {
	var calls int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&calls, 1)
		content := `[
			{"item_id":"pending:1","verdict":"needs_reply","reason":"需要确认"},
			{"item_id":"pending:2","verdict":"closed","reason":"已完成"}
		]`
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []any{map[string]any{"message": map[string]any{"content": content}}},
		})
	}))
	defer ts.Close()

	h, st, auditPath := newTestAPIWithLLMStack(t, ts.URL, "fake-model", 10)
	now := time.Now()
	for i, id := range []string{"pending:1", "pending:2"} {
		if err := st.UpsertItem(context.Background(), store.Item{
			ID: id, Kind: "pending", ChatID: id, ChatName: "同事" + id,
			Title: "标题", Snippet: "正文", State: store.StateNew,
			FirstSeen: now, LastSeen: now.Add(-time.Duration(i) * time.Minute),
			MsgKeys: []string{"k" + id},
		}); err != nil {
			t.Fatal(err)
		}
	}

	w := postTriageForTest(h)
	if w.Code != 200 {
		t.Fatalf("code=%d body=%s", w.Code, w.Body.String())
	}
	var resp triageResp
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Code != 0 {
		t.Fatalf("envelope=%s", w.Body.String())
	}
	if resp.Data.Triaged != 2 || resp.Data.NeedsReply != 1 || resp.Data.Closed != 1 ||
		resp.Data.FYI != 0 || resp.Data.Model != "fake-model" {
		t.Fatalf("data=%+v", resp.Data)
	}
	if calls != 1 {
		t.Fatalf("calls=%d", calls)
	}

	first, _ := st.GetItem(context.Background(), "pending:1")
	second, _ := st.GetItem(context.Background(), "pending:2")
	if first.LLMVerdict != "needs_reply" || second.LLMVerdict != "closed" {
		t.Fatalf("verdicts=%q/%q", first.LLMVerdict, second.LLMVerdict)
	}
	if first.State != store.StateNew || second.State != store.StateNew {
		t.Fatalf("state changed: %s/%s", first.State, second.State)
	}

	auditBody, err := os.ReadFile(auditPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(auditBody), `"action":"reply"`) {
		t.Fatalf("triage must not send messages, audit=%s", auditBody)
	}
}

type suggestResp struct {
	Code int `json:"code"`
	Data struct {
		Suggestions []string `json:"suggestions"`
	} `json:"data"`
}

// TestSuggestEndpointSuccessCacheAndAudit：建议回复成功返回、第二次命中
// 内存缓存（上游只调用一次）、结果持久化到条目，且没有 reply 审计。
func TestSuggestEndpointSuccessCacheAndAudit(t *testing.T) {
	var calls int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&calls, 1)
		content := `{"suggestions":["收到，我看一下","稍后回复你"]}`
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []any{map[string]any{"message": map[string]any{"content": content}}},
		})
	}))
	defer ts.Close()

	h, st, auditPath := newTestAPIWithLLMStack(t, ts.URL, "fake-model", 10)
	now := time.Now()
	if err := st.UpsertItem(context.Background(), store.Item{
		ID: "pending:1", Kind: "pending", ChatID: "p1", ChatName: "王杰东",
		Title: "方案", Snippet: "还在吗", State: store.StateNew,
		FirstSeen: now, LastSeen: now, MsgKeys: []string{"k1"},
	}); err != nil {
		t.Fatal(err)
	}

	post := func() *ut.ResponseRecorder {
		return jsonReq(h, http.MethodPost, "/api/items/pending:1/suggest", "",
			ut.Header{Key: "X-Board-Token", Value: testToken})
	}
	w := post()
	if w.Code != 200 {
		t.Fatalf("code=%d body=%s", w.Code, w.Body.String())
	}
	var resp suggestResp
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Code != 0 || len(resp.Data.Suggestions) != 2 ||
		resp.Data.Suggestions[0] != "收到，我看一下" {
		t.Fatalf("resp=%+v body=%s", resp, w.Body.String())
	}
	if calls != 1 {
		t.Fatalf("calls=%d", calls)
	}
	got, _ := st.GetItem(context.Background(), "pending:1")
	if len(got.LLMSuggestions) != 2 || got.LLMSuggestions[1] != "稍后回复你" {
		t.Fatalf("persisted=%v", got.LLMSuggestions)
	}
	if got.State != store.StateNew {
		t.Fatalf("state=%s", got.State)
	}

	w = post()
	if w.Code != 200 {
		t.Fatalf("second code=%d body=%s", w.Code, w.Body.String())
	}
	if calls != 1 {
		t.Fatalf("cache miss: calls=%d", calls)
	}

	auditBody, err := os.ReadFile(auditPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(auditBody), `"action":"reply"`) {
		t.Fatalf("suggest must not send messages, audit=%s", auditBody)
	}
}

// TestSuggestEndpointValidation：不存在 404、非 pending 400，均由 service
// 映射为 BizError；响应不包含消息正文。
func TestSuggestEndpointValidation(t *testing.T) {
	_, h, st, _ := newTestAPIStack(t, testToken, nil, appconf.Mcp{})
	now := time.Now()
	if err := st.UpsertItem(context.Background(), store.Item{
		ID: "alert:1", Kind: "alert", ChatID: "g1", ChatName: "项目群",
		Title: "告警", Snippet: "失败", State: store.StateNew,
		FirstSeen: now, LastSeen: now, MsgKeys: []string{"k1"},
	}); err != nil {
		t.Fatal(err)
	}
	post := func(id string) *ut.ResponseRecorder {
		return jsonReq(h, http.MethodPost, "/api/items/"+id+"/suggest", "",
			ut.Header{Key: "X-Board-Token", Value: testToken})
	}
	if w := post("missing"); w.Code != 404 {
		t.Fatalf("missing: code=%d body=%s", w.Code, w.Body.String())
	}
	if w := post("alert:1"); w.Code != 400 {
		t.Fatalf("non-pending: code=%d body=%s", w.Code, w.Body.String())
	}
}

func TestChatRoutesAndItemContext(t *testing.T) {
	_, h, st, _ := newTestAPIStack(t, testToken, nil, appconf.Mcp{})
	ctx := context.Background()
	now := time.Now().Truncate(time.Second)
	if _, err := st.InsertMessages(ctx, []store.Message{
		{Key: "k1", ChatID: "c1", ChatName: "产品群", IsGroup: true, Sender: "甲", SendTime: now.Add(-2 * time.Hour), Type: "text", Text: "第一句"},
		{Key: "k2", ChatID: "c1", ChatName: "产品群", IsGroup: true, Sender: "乙", SendTime: now.Add(-1 * time.Hour), Type: "text", Text: "第二句"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.UpsertItem(ctx, store.Item{
		ID: "pending:c1", Kind: "pending", ChatID: "c1", ChatName: "产品群", IsGroup: true,
		Title: "产品群", Snippet: "第二句", State: store.StateNew,
		FirstSeen: now.Add(-2 * time.Hour), LastSeen: now.Add(-1 * time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	token := ut.Header{Key: "X-Board-Token", Value: testToken}

	w := doReq(h, http.MethodGet, "/api/chats?days=7&limit=10", nil, token)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"chat_id":"c1"`) ||
		!strings.Contains(w.Body.String(), `"message_count":2`) {
		t.Fatalf("chats: code=%d body=%s", w.Code, w.Body.String())
	}

	w = doReq(h, http.MethodGet, "/api/chats/c1/messages?days=7&limit=10", nil, token)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"key":"k2"`) {
		t.Fatalf("chat messages: code=%d body=%s", w.Code, w.Body.String())
	}

	w = doReq(h, http.MethodGet, "/api/items/pending:c1/context?limit=10", nil, token)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"messages"`) ||
		!strings.Contains(w.Body.String(), `"key":"k1"`) {
		t.Fatalf("item context: code=%d body=%s", w.Code, w.Body.String())
	}

	w = doReq(h, http.MethodGet, "/api/items/missing/context", nil, token)
	if w.Code != 404 {
		t.Fatalf("missing context: code=%d body=%s", w.Code, w.Body.String())
	}
}

func TestRulesAPIGetPutValidateReset(t *testing.T) {
	_, h, _, _ := newTestAPIStack(t, testToken, nil, appconf.Mcp{})
	token := ut.Header{Key: "X-Board-Token", Value: testToken}

	w := doReq(h, http.MethodGet, "/api/rules", nil, token)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "alert_patterns") {
		t.Fatalf("default rules: code=%d body=%s", w.Code, w.Body.String())
	}
	valid := `{"content":"mute_chats: ['^噪音']\nactivity:\n  exclude_patterns: ['^心跳']\n"}`
	w = jsonReq(h, http.MethodPut, "/api/rules", valid, token)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"saved":true`) ||
		!strings.Contains(w.Body.String(), `"restart_required":false`) {
		t.Fatalf("save rules: code=%d body=%s", w.Code, w.Body.String())
	}
	w = doReq(h, http.MethodGet, "/api/rules", nil, token)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "mute_chats") ||
		!strings.Contains(w.Body.String(), `"exists":true`) {
		t.Fatalf("saved rules: code=%d body=%s", w.Code, w.Body.String())
	}
	w = jsonReq(h, http.MethodPut, "/api/rules", `{"content":"mute_chats: ['[']\n"}`, token)
	if w.Code != 400 {
		t.Fatalf("invalid rules: code=%d body=%s", w.Code, w.Body.String())
	}
	w = jsonReq(h, http.MethodPut, "/api/rules", `{"content":""}`, token)
	if w.Code != 200 {
		t.Fatalf("reset rules: code=%d body=%s", w.Code, w.Body.String())
	}
	w = doReq(h, http.MethodGet, "/api/rules", nil, token)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"exists":false`) {
		t.Fatalf("reset rules readback: code=%d body=%s", w.Code, w.Body.String())
	}
	w = doReq(h, http.MethodGet, "/api/rules/presets", nil, token)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"id":"ops"`) ||
		!strings.Contains(w.Body.String(), `"id":"release"`) {
		t.Fatalf("rule presets: code=%d body=%s", w.Code, w.Body.String())
	}
}

func TestRulesFormAPI(t *testing.T) {
	_, h, _, _ := newTestAPIStack(t, testToken, nil, appconf.Mcp{})
	token := ut.Header{Key: "X-Board-Token", Value: testToken}

	w := doReq(h, http.MethodGet, "/api/rules/form", nil, token)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"mute_chats"`) ||
		!strings.Contains(w.Body.String(), `"pending"`) || !strings.Contains(w.Body.String(), `"follow_chat_members"`) {
		t.Fatalf("rules form: code=%d body=%s", w.Code, w.Body.String())
	}
	body := `{"mute_chats":["^噪音"],"follow_senders":["张总"],"follow_chats":["^重要群$"],"follow_chat_members":[{"chat":"^客户群$","members":["王总"]}],"follow_apps":["流水线机器人"],"pending":{"sender_deny":["^noreply$"],"text_deny":["广告"]},"activity":{"exclude_patterns":["^心跳"]}}`
	w = jsonReq(h, http.MethodPut, "/api/rules/form", body, token)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"saved":true`) {
		t.Fatalf("save form: code=%d body=%s", w.Code, w.Body.String())
	}
	w = doReq(h, http.MethodGet, "/api/rules", nil, token)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "mute_chats") ||
		!strings.Contains(w.Body.String(), "心跳") || !strings.Contains(w.Body.String(), "follow_chat_members") ||
		!strings.Contains(w.Body.String(), "王总") || !strings.Contains(w.Body.String(), "流水线机器人") {
		t.Fatalf("form yaml readback: code=%d body=%s", w.Code, w.Body.String())
	}
	w = jsonReq(h, http.MethodPut, "/api/rules/form", `{"mute_chats":["["]}`, token)
	if w.Code != 400 {
		t.Fatalf("invalid form: code=%d body=%s", w.Code, w.Body.String())
	}
	// 清理：恢复默认，避免测试间共享目录残留（每个测试独立 temp，仍保持语义明确）。
	w = jsonReq(h, http.MethodPut, "/api/rules", `{"content":""}`, token)
	if w.Code != 200 {
		t.Fatalf("reset rules: code=%d body=%s", w.Code, w.Body.String())
	}
}

func TestStaticAssetsAreNotCached(t *testing.T) {
	_, h := newTestAPI(t)
	w := doReq(h, http.MethodGet, "/app.js", nil)
	if w.Code != 200 {
		t.Fatalf("app.js code=%d", w.Code)
	}
	if got := w.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("Cache-Control=%q, want no-store", got)
	}
}
