package service

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"lanxin-board/internal/appconf"
	"lanxin-board/internal/audit"
	"lanxin-board/internal/events"
	"lanxin-board/internal/llmx"
	"lanxin-board/internal/rules"
	"lanxin-board/internal/store"
	"lanxin-board/internal/syncer"
)

func newDigestService(t *testing.T, llmCfg appconf.LLM, client *llmx.Client) (*Service, *store.Store) {
	t.Helper()
	// 默认 key env 固定为空；LLM 用例通过 Deps.LLM 显式注入。
	t.Setenv("LANXIN_BOARD_LLM_KEY", "")
	st, err := store.Open(filepath.Join(t.TempDir(), "digest.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Migrate(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close(context.Background()) })
	eng, _ := rules.Default("测试用户")
	syn := syncer.New(nopSrc{}, st, eng, events.New(), appconf.Sync{BootstrapDays: 7})
	al, err := audit.New(filepath.Join(t.TempDir(), "audit.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	cfg := &appconf.Config{Sync: appconf.Sync{BootstrapDays: 7}, LLM: llmCfg}
	svc := New(Deps{Store: st, Syncer: syn, Hub: events.New(), Audit: al,
		Lanxin: &fakeLanxin{}, Cfg: cfg, LLM: client})
	return svc, st
}

func newFakeLLMClient(t *testing.T, baseURL, model string, budget int) *llmx.Client {
	t.Helper()
	t.Setenv("LANXIN_BOARD_TEST_LLM_KEY", "test-key")
	c, err := llmx.New(appconf.LLM{
		BaseURL:         baseURL,
		Model:           model,
		APIKeyEnv:       "LANXIN_BOARD_TEST_LLM_KEY",
		AllowDomains:    []string{"127.0.0.1"},
		DailyCallBudget: budget,
	})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func seedDigestItem(t *testing.T, st *store.Store, id, kind, chat, title, snippet string, group bool, at time.Time) {
	t.Helper()
	err := st.UpsertItem(context.Background(), store.Item{
		ID: id, Kind: kind, ChatID: id, ChatName: chat, Title: title, Snippet: snippet,
		IsGroup: group, Severity: "normal", Count: 1,
		FirstSeen: at, LastSeen: at, State: store.StateNew, MsgKeys: []string{id},
	})
	if err != nil {
		t.Fatal(err)
	}
}

func writeFakeChat(t *testing.T, w http.ResponseWriter, markdown string) {
	t.Helper()
	content, _ := json.Marshal(map[string]string{"markdown": markdown})
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"choices": []any{map[string]any{"message": map[string]any{"content": string(content)}}},
	})
}

func TestDigestDisabledFallback(t *testing.T) {
	svc, st := newDigestService(t, appconf.LLM{}, nil)
	now := time.Now()
	seedDigestItem(t, st, "alert:1", "alert", "项目群", "磁盘不足", "pipeline 1 失败", true, now)
	seedDigestItem(t, st, "pending:1", "pending", "王杰东", "方案", "还在吗", false, now.Add(-time.Minute))

	res, err := svc.Digest(context.Background(), true)
	if err != nil {
		t.Fatal(err)
	}
	if res.LLMUsed || res.LLMStatus != digestStatusDisabled {
		t.Fatalf("result=%+v", res)
	}
	for _, want := range []string{"（规则摘要：LLM 未启用）", "需要关注：1 条", "需要回复：1 条", "项目群", "王杰东"} {
		if !strings.Contains(res.Markdown, want) {
			t.Fatalf("markdown missing %q:\n%s", want, res.Markdown)
		}
	}
}

func TestDigestLLMSuccessAndPseudonymization(t *testing.T) {
	var calls int32
	var mu sync.Mutex
	var captured string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&calls, 1)
		raw, _ := io.ReadAll(r.Body)
		mu.Lock()
		captured = string(raw)
		mu.Unlock()
		writeFakeChat(t, w, "## 要处理\n- 已汇总")
	}))
	defer ts.Close()

	client := newFakeLLMClient(t, ts.URL, "fake-model", 10)
	svc, st := newDigestService(t, appconf.LLM{Model: "fake-model", IncludePrivate: true}, client)
	now := time.Now()
	seedDigestItem(t, st, "pending:1", "pending", "王杰东", "王杰东 问方案", "王杰东：这个方案可以吗？", false, now)
	seedDigestItem(t, st, "alert:1", "alert", "项目群", "磁盘不足", "pipeline 1 失败", true, now.Add(-time.Minute))

	res, err := svc.Digest(context.Background(), true)
	if err != nil {
		t.Fatal(err)
	}
	if !res.LLMUsed || res.LLMStatus != digestStatusOK || res.Model != "fake-model" {
		t.Fatalf("result=%+v", res)
	}
	if res.Markdown != "## 要处理\n- 已汇总" {
		t.Fatalf("markdown=%q", res.Markdown)
	}
	if calls != 1 {
		t.Fatalf("calls=%d", calls)
	}

	mu.Lock()
	body := captured
	mu.Unlock()
	for _, raw := range []string{"王杰东", "项目群"} {
		if strings.Contains(body, raw) {
			t.Fatalf("raw name %q leaked in request:\n%s", raw, body)
		}
	}
	if !strings.Contains(body, "同事A") || !strings.Contains(body, "群A") {
		t.Fatalf("pseudonyms missing:\n%s", body)
	}

	// LLM 成稿落 digests 表，键与缓存键一致。
	open, err := st.ListItems(context.Background(), "", store.StateNew, 1000)
	if err != nil {
		t.Fatal(err)
	}
	key := digestCacheKey(llmx.DigestInput{
		Items: toDigestItems(open), IncludePrivate: true,
	}.Selected(), "fake-model", digestPromptVersion)
	d, err := st.GetDigest(context.Background(), key)
	if err != nil {
		t.Fatal(err)
	}
	if d == nil || d.Content != res.Markdown || d.Model != "fake-model" {
		t.Fatalf("persisted digest=%+v", d)
	}
}

func TestDigestExcludesPrivateWhenConfigured(t *testing.T) {
	var mu sync.Mutex
	var captured string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		mu.Lock()
		captured = string(raw)
		mu.Unlock()
		writeFakeChat(t, w, "## 知会\n- 群聊")
	}))
	defer ts.Close()

	client := newFakeLLMClient(t, ts.URL, "fake-model", 10)
	svc, st := newDigestService(t, appconf.LLM{Model: "fake-model", IncludePrivate: false}, client)
	now := time.Now()
	seedDigestItem(t, st, "pending:1", "pending", "王杰东", "私聊标题", "私聊机密内容", false, now)
	seedDigestItem(t, st, "alert:1", "alert", "项目群", "公开告警", "公开摘要", true, now.Add(-time.Minute))

	res, err := svc.Digest(context.Background(), true)
	if err != nil {
		t.Fatal(err)
	}
	if !res.LLMUsed {
		t.Fatalf("result=%+v", res)
	}
	mu.Lock()
	body := captured
	mu.Unlock()
	for _, raw := range []string{"王杰东", "私聊标题", "私聊机密内容"} {
		if strings.Contains(body, raw) {
			t.Fatalf("private content %q leaked:\n%s", raw, body)
		}
	}
	if !strings.Contains(body, "项目群") && !strings.Contains(body, "群A") {
		t.Fatalf("group item missing:\n%s", body)
	}
}

func TestDigestCacheAndForce(t *testing.T) {
	var calls int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&calls, 1)
		writeFakeChat(t, w, "## 今日总结\n- 版本1")
	}))
	defer ts.Close()

	client := newFakeLLMClient(t, ts.URL, "fake-model", 10)
	svc, st := newDigestService(t, appconf.LLM{Model: "fake-model", IncludePrivate: true}, client)
	now := time.Now()
	seedDigestItem(t, st, "pending:1", "pending", "王杰东", "方案", "还在吗", false, now)

	first, err := svc.Digest(context.Background(), false)
	if err != nil {
		t.Fatal(err)
	}
	if first.Cached || calls != 1 {
		t.Fatalf("first cached=%v calls=%d", first.Cached, calls)
	}
	second, err := svc.Digest(context.Background(), false)
	if err != nil {
		t.Fatal(err)
	}
	if !second.Cached || calls != 1 {
		t.Fatalf("cache hit fail: cached=%v calls=%d", second.Cached, calls)
	}

	forced, err := svc.Digest(context.Background(), true)
	if err != nil {
		t.Fatal(err)
	}
	if forced.Cached || calls != 2 {
		t.Fatalf("force fail: cached=%v calls=%d", forced.Cached, calls)
	}

	// 条目集合变化 → 缓存键变化，下一次非 force 请求会真实调用。
	seedDigestItem(t, st, "pending:2", "pending", "王杰东", "新消息", "再问一次", false, now.Add(time.Minute))
	if _, err := svc.Digest(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	if calls != 3 {
		t.Fatalf("item change should invalidate cache, calls=%d", calls)
	}
}

func TestDigestBudget(t *testing.T) {
	var calls int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&calls, 1)
		writeFakeChat(t, w, "## 今日总结\n- 预算内")
	}))
	defer ts.Close()

	client := newFakeLLMClient(t, ts.URL, "fake-model", 1)
	svc, st := newDigestService(t, appconf.LLM{Model: "fake-model", IncludePrivate: true, DailyCallBudget: 1}, client)
	seedDigestItem(t, st, "pending:1", "pending", "王杰东", "方案", "还在吗", false, time.Now())

	first, err := svc.Digest(context.Background(), true)
	if err != nil {
		t.Fatal(err)
	}
	if !first.LLMUsed || calls != 1 {
		t.Fatalf("first=%+v calls=%d", first, calls)
	}
	second, err := svc.Digest(context.Background(), true)
	if err != nil {
		t.Fatal(err)
	}
	if second.LLMUsed || second.LLMStatus != digestStatusBudget || calls != 1 {
		t.Fatalf("budget fallback=%+v calls=%d", second, calls)
	}
	if !strings.Contains(second.Markdown, "（规则摘要：预算已用完）") {
		t.Fatalf("markdown=%s", second.Markdown)
	}
	key := digestBudgetKeyPrefix + time.Now().Format("2006-01-02")
	if v, err := st.MetaGet(context.Background(), key); err != nil || v != "1" {
		t.Fatalf("budget meta=%q err=%v", v, err)
	}
}

func TestDigestErrorFallback(t *testing.T) {
	var calls int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&calls, 1)
		http.Error(w, "bad request", http.StatusBadRequest)
	}))
	defer ts.Close()

	client := newFakeLLMClient(t, ts.URL, "fake-model", 10)
	svc, st := newDigestService(t, appconf.LLM{Model: "fake-model", IncludePrivate: true}, client)
	seedDigestItem(t, st, "alert:1", "alert", "项目群", "磁盘不足", "失败", true, time.Now())

	res, err := svc.Digest(context.Background(), true)
	if err != nil {
		t.Fatal(err)
	}
	if res.LLMUsed || res.LLMStatus != digestStatusError || calls != 1 {
		t.Fatalf("result=%+v calls=%d", res, calls)
	}
	if !strings.Contains(res.Markdown, "（规则摘要：调用失败）") {
		t.Fatalf("markdown=%s", res.Markdown)
	}
}
