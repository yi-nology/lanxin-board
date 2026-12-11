package llmx

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/oekit/concurrency/breaker"

	"lanxin-board/internal/appconf"
)

// newTestClient 构造指向 httptest 的客户端，并把退避缩短到毫秒级。
// 生产退避由 New 固定为 1s/4s，测试只验证重试语义，不等待真实窗口。
func newTestClient(t *testing.T, baseURL string) *Client {
	t.Helper()
	t.Setenv("LANXIN_BOARD_TEST_LLM_KEY", "test-key")
	c, err := New(appconf.LLM{
		BaseURL:         baseURL,
		Model:           "test-model",
		APIKeyEnv:       "LANXIN_BOARD_TEST_LLM_KEY",
		AllowDomains:    []string{"127.0.0.1"},
		DailyCallBudget: 10,
	})
	if err != nil {
		t.Fatal(err)
	}
	c.retryCfg.Delay = time.Millisecond
	c.retryCfg.MaxDelay = time.Millisecond
	c.retryCfg.JitterRatio = 0
	return c
}

func writeChatResponse(t *testing.T, w http.ResponseWriter, content string) {
	t.Helper()
	w.Header().Set("Content-Type", "application/json")
	err := json.NewEncoder(w).Encode(map[string]any{
		"choices": []any{map[string]any{"message": map[string]any{"content": content}}},
	})
	if err != nil {
		t.Errorf("encode response: %v", err)
	}
}

func sampleInput() DigestInput {
	return DigestInput{
		Attention:      1,
		Pending:        1,
		IncludePrivate: true,
		Items: []DigestItem{
			{ID: "pending:p1", Kind: "pending", ChatName: "王杰东", Title: "王杰东 问",
				Snippet: "王杰东说：这个方案可以吗？", LastSeen: time.Date(2026, 12, 6, 10, 0, 0, 0, time.Local)},
			{ID: "alert:g1", Kind: "alert", ChatName: "项目群", Title: "磁盘不足",
				Snippet: "pipeline 123 失败", IsGroup: true, LastSeen: time.Date(2026, 12, 6, 9, 0, 0, 0, time.Local)},
		},
	}
}

func TestDigestSuccessFencedJSONAndPseudonyms(t *testing.T) {
	var gotAuth, gotUser, gotModel string
	var gotMaxTokens int
	var gotTemp float64
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		raw, _ := io.ReadAll(r.Body)
		var req chatRequest
		if err := json.Unmarshal(raw, &req); err != nil {
			t.Errorf("request body: %v", err)
		}
		gotModel = req.Model
		gotMaxTokens = req.MaxTokens
		gotTemp = req.Temperature
		if len(req.Messages) != 2 {
			t.Fatalf("messages=%d", len(req.Messages))
		}
		if req.Messages[0].Role != "system" || req.Messages[0].Content != SystemPrompt {
			t.Fatalf("system message = %+v", req.Messages[0])
		}
		gotUser = req.Messages[1].Content
		writeChatResponse(t, w, "好的，以下是日报：\n```json\n{\"markdown\":\"## 要处理\\n- 群A：磁盘不足\"}\n```")
	}))
	defer ts.Close()

	c := newTestClient(t, ts.URL)
	md, err := c.Digest(context.Background(), sampleInput())
	if err != nil {
		t.Fatal(err)
	}
	if md != "## 要处理\n- 群A：磁盘不足" {
		t.Fatalf("markdown=%q", md)
	}
	if gotAuth != "Bearer test-key" {
		t.Fatalf("authorization=%q", gotAuth)
	}
	if gotModel != "test-model" || gotMaxTokens != 900 || gotTemp != 0.2 {
		t.Fatalf("model=%q max_tokens=%d temp=%v", gotModel, gotMaxTokens, gotTemp)
	}
	for _, raw := range []string{"王杰东", "项目群"} {
		if strings.Contains(gotUser, raw) {
			t.Fatalf("raw name %q leaked in user prompt:\n%s", raw, gotUser)
		}
	}
	if !strings.Contains(gotUser, "同事A") || !strings.Contains(gotUser, "群A") {
		t.Fatalf("placeholders missing:\n%s", gotUser)
	}
}

func TestDigestRetries429ThenSucceeds(t *testing.T) {
	var calls int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := atomic.AddInt32(&calls, 1)
		if r.Header.Get("Authorization") != "Bearer test-key" {
			t.Errorf("attempt %d missing auth", n)
		}
		if n == 1 {
			w.Header().Set("Retry-After", "0")
			http.Error(w, "rate limited", http.StatusTooManyRequests)
			return
		}
		writeChatResponse(t, w, `{"markdown":"## 知会\n- 已恢复"}`)
	}))
	defer ts.Close()

	c := newTestClient(t, ts.URL)
	md, err := c.Digest(context.Background(), sampleInput())
	if err != nil {
		t.Fatal(err)
	}
	if md != "## 知会\n- 已恢复" {
		t.Fatalf("markdown=%q", md)
	}
	if calls != 2 {
		t.Fatalf("calls=%d, want 2", calls)
	}
}

func TestCircuitBreakerOpensAfterConsecutiveFailures(t *testing.T) {
	var calls int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&calls, 1)
		http.Error(w, "boom", http.StatusInternalServerError)
	}))
	defer ts.Close()

	c := newTestClient(t, ts.URL)
	// 阈值降到 2 次逻辑请求（每次内部 3 次重试），避免测试等满 5 轮。
	c.br = breaker.NewBreaker("test-llm", breaker.WithConsecutiveFailures(2))

	for i := 0; i < 2; i++ {
		if _, err := c.Digest(context.Background(), sampleInput()); err == nil {
			t.Fatalf("call %d: expected upstream error", i)
		}
	}
	before := atomic.LoadInt32(&calls)
	_, err := c.Digest(context.Background(), sampleInput())
	if !errors.Is(err, breaker.ErrCircuitOpen) {
		t.Fatalf("err=%v, want circuit open", err)
	}
	if got := atomic.LoadInt32(&calls); got != before {
		t.Fatalf("open circuit still hit upstream: %d -> %d", before, got)
	}
}

func TestDigestMalformedContent(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeChatResponse(t, w, "这不是 JSON，也没有 markdown")
	}))
	defer ts.Close()

	c := newTestClient(t, ts.URL)
	if _, err := c.Digest(context.Background(), sampleInput()); !errors.Is(err, ErrInvalidResponse) {
		t.Fatalf("err=%v, want ErrInvalidResponse", err)
	}
}

func TestDigestDisabledWithoutKey(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("disabled client must not call the network")
	}))
	defer ts.Close()

	t.Setenv("LANXIN_BOARD_TEST_LLM_KEY", "")
	c, err := New(appconf.LLM{
		BaseURL:      ts.URL,
		Model:        "test-model",
		APIKeyEnv:    "LANXIN_BOARD_TEST_LLM_KEY",
		AllowDomains: []string{"127.0.0.1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if c.Enabled() {
		t.Fatal("client should be disabled without key")
	}
	if _, err := c.Digest(context.Background(), sampleInput()); !errors.Is(err, ErrDisabled) {
		t.Fatalf("err=%v, want ErrDisabled", err)
	}
}
