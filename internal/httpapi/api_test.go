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
	api := New(svc, testToken, hub, "test", testHost, reauth)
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

// TestTokenViaQuery 覆盖 EventSource 的鉴权路径：浏览器不能给 SSE 带自定义头，
// token 只能经 ?k= 传递。
func TestTokenViaQuery(t *testing.T) {
	_, h := newTestAPI(t)
	w := doReq(h, http.MethodGet, "/api/state?k="+testToken, nil)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"code":0`) {
		t.Fatalf("query token: code=%d body=%s", w.Code, w.Body.String())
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
	allowed := map[string]struct{}{"example.com": {}, "example.com:8787": {}}
	if hostAllowed("evil.com", allowed) {
		t.Fatal("evil host allowed")
	}
	if !hostAllowed("example.com:8787", allowed) {
		t.Fatal("valid host rejected")
	}
	if originAllowed("http://evil.com", allowed) {
		t.Fatal("evil origin allowed")
	}
	if !originAllowed("http://example.com", allowed) {
		t.Fatal("same-origin rejected")
	}
	if hostAllowed("", allowed) {
		t.Fatal("empty host allowed")
	}
	if originAllowed("null", allowed) {
		t.Fatal("null origin allowed")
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
