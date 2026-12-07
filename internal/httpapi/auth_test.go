package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cloudwego/hertz/pkg/app/server"
	"github.com/cloudwego/hertz/pkg/common/ut"

	"lanxin-board/internal/appconf"
)

type fakeAuthFlow struct {
	url         string
	wait        chan error
	exchangeErr error
	mu          sync.Mutex
	code        string
	closed      bool
}

func (f *fakeAuthFlow) AuthURL() string { return f.url }
func (f *fakeAuthFlow) Wait(context.Context) error {
	return <-f.wait
}
func (f *fakeAuthFlow) Exchange(_ context.Context, code string) error {
	f.mu.Lock()
	f.code = code
	f.mu.Unlock()
	return f.exchangeErr
}
func (f *fakeAuthFlow) Close() {
	f.mu.Lock()
	f.closed = true
	f.mu.Unlock()
	select {
	case f.wait <- errors.New("closed"):
	default:
	}
}

func authTestStack(t *testing.T) (*server.Hertz, *fakeAuthFlow, *[]error) {
	t.Helper()
	api, h, _, _ := newTestAPIStack(t, testToken, nil, appconf.Mcp{})
	flow := &fakeAuthFlow{url: "https://passport.example.com/oauth2/authorize?state=st", wait: make(chan error, 1)}
	var results []error
	var mu sync.Mutex
	api.SetAuthHooks(AuthHooks{
		Start:    func(context.Context) (AuthFlow, error) { return flow, nil },
		Exchange: func(context.Context, string) error { return nil },
		Result: func(err error) {
			mu.Lock()
			results = append(results, err)
			mu.Unlock()
		},
	})
	return h, flow, &results
}

func waitAuth(t *testing.T, h *server.Hertz, want string) map[string]any {
	t.Helper()
	token := ut.Header{Key: "X-Board-Token", Value: testToken}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		w := doReq(h, http.MethodGet, "/api/auth/login/status", nil, token)
		if w.Code != 200 {
			t.Fatalf("status code=%d body=%s", w.Code, w.Body.String())
		}
		data := decodeData(t, w.Body.Bytes())
		if data["state"] == want {
			return data
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("auth state did not become %q", want)
	return nil
}

func TestAuthLoginCallbackFlow(t *testing.T) {
	h, flow, results := authTestStack(t)
	token := ut.Header{Key: "X-Board-Token", Value: testToken}
	w := jsonReq(h, http.MethodPost, "/api/auth/login/start", `{}`, token)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"auth_url"`) {
		t.Fatalf("start: code=%d body=%s", w.Code, w.Body.String())
	}
	waitAuth(t, h, "pending")
	flow.wait <- nil
	waitAuth(t, h, "ok")
	if len(*results) != 1 || (*results)[0] != nil {
		t.Fatalf("results=%v", *results)
	}
}

func TestAuthLoginManualCode(t *testing.T) {
	h, flow, results := authTestStack(t)
	token := ut.Header{Key: "X-Board-Token", Value: testToken}
	if w := jsonReq(h, http.MethodPost, "/api/auth/login/start", `{}`, token); w.Code != 200 {
		t.Fatalf("start code=%d", w.Code)
	}
	w := jsonReq(h, http.MethodPost, "/api/auth/login/code", `{"code":" code-1 "}`, token)
	if w.Code != 200 {
		t.Fatalf("code: %d %s", w.Code, w.Body.String())
	}
	flow.mu.Lock()
	code := flow.code
	closed := flow.closed
	flow.mu.Unlock()
	if code != "code-1" || !closed {
		t.Fatalf("code=%q closed=%v", code, closed)
	}
	waitAuth(t, h, "ok")
	if len(*results) != 1 || (*results)[0] != nil {
		t.Fatalf("results=%v", *results)
	}
}

func TestAuthLoginCancelAndMissingHooks(t *testing.T) {
	h, _, _ := authTestStack(t)
	token := ut.Header{Key: "X-Board-Token", Value: testToken}
	if w := jsonReq(h, http.MethodPost, "/api/auth/login/start", `{}`, token); w.Code != 200 {
		t.Fatalf("start code=%d", w.Code)
	}
	if w := jsonReq(h, http.MethodPost, "/api/auth/login/cancel", `{}`, token); w.Code != 200 {
		t.Fatalf("cancel code=%d", w.Code)
	}
	if data := waitAuth(t, h, "cancelled"); data["state"] != "cancelled" {
		t.Fatalf("data=%v", data)
	}

	api, h2, _, _ := newTestAPIStack(t, testToken, nil, appconf.Mcp{})
	_ = api
	w := jsonReq(h2, http.MethodPost, "/api/auth/login/start", `{}`, token)
	if w.Code != 503 {
		t.Fatalf("missing hooks: code=%d body=%s", w.Code, w.Body.String())
	}
}

func decodeData(t *testing.T, body []byte) map[string]any {
	t.Helper()
	var env struct {
		Data map[string]any `json:"data"`
	}
	if err := json.Unmarshal(body, &env); err != nil {
		t.Fatalf("decode %s: %v", body, err)
	}
	return env.Data
}
