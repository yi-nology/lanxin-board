package service

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	bizerr "github.com/oekit/pkg/errors"

	"lanxin-board/internal/appconf"
	"lanxin-board/internal/audit"
	"lanxin-board/internal/events"
	"lanxin-board/internal/llmx"
	"lanxin-board/internal/rules"
	"lanxin-board/internal/store"
	"lanxin-board/internal/syncer"
)

// newTriageService 与 newDigestService 相同的装配，但额外返回 fakeLanxin，
// 用于断言分诊/建议回复绝不触发消息外发。
func newTriageService(t *testing.T, llmCfg appconf.LLM, client *llmx.Client) (*Service, *store.Store, *fakeLanxin) {
	t.Helper()
	t.Setenv("LANXIN_BOARD_LLM_KEY", "")
	st, err := store.Open(filepath.Join(t.TempDir(), "triage.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Migrate(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close(context.Background()) })
	eng, _ := rules.Default("测试用户")
	hub := events.New()
	syn := syncer.New(nopSrc{}, st, eng, hub, appconf.Sync{BootstrapDays: 7})
	al, err := audit.New(filepath.Join(t.TempDir(), "audit.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	fl := &fakeLanxin{}
	cfg := &appconf.Config{Sync: appconf.Sync{BootstrapDays: 7}, LLM: llmCfg}
	svc := New(Deps{Store: st, Syncer: syn, Hub: hub, Audit: al, Lanxin: fl, Cfg: cfg, LLM: client})
	return svc, st, fl
}

func writeFakeContent(t *testing.T, w http.ResponseWriter, content string) {
	t.Helper()
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"choices": []any{map[string]any{"message": map[string]any{"content": content}}},
	})
}

func wantBizStatus(t *testing.T, err error, httpCode int, msgPart string) {
	t.Helper()
	be, ok := bizerr.AsBizError(err)
	if !ok {
		t.Fatalf("err=%v, want BizError", err)
	}
	if be.HTTPCode != httpCode {
		t.Fatalf("http=%d, want %d (err=%v)", be.HTTPCode, httpCode, err)
	}
	if !strings.Contains(be.Message, msgPart) {
		t.Fatalf("message=%q, want contains %q", be.Message, msgPart)
	}
}

func TestTriageNoItemsWithoutLLM(t *testing.T) {
	svc, _, _ := newTriageService(t, appconf.LLM{}, nil)
	res, err := svc.Triage(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if res.Triaged != 0 || res.NeedsReply != 0 || res.FYI != 0 || res.Closed != 0 {
		t.Fatalf("result=%+v, want 全 0", res)
	}
	// 未配置 LLM 时如实返回空 model（不回填占位默认值）。
	if res.Model != "" {
		t.Fatalf("unconfigured triage should not carry model: %+v", res)
	}
}

func TestTriageDisabledReturns503(t *testing.T) {
	svc, st, _ := newTriageService(t, appconf.LLM{}, nil)
	seedDigestItem(t, st, "pending:1", "pending", "王杰东", "方案", "还在吗", false, time.Now())
	_, err := svc.Triage(context.Background())
	wantBizStatus(t, err, 503, "LLM 未配置")
	if be, _ := bizerr.AsBizError(err); be.BizCode != bizCodeLLMDisabled {
		t.Fatalf("biz code=%d", be.BizCode)
	}
}

func TestTriageBudgetExhaustedReturns429(t *testing.T) {
	var calls int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&calls, 1)
		writeFakeContent(t, w, `[]`)
	}))
	defer ts.Close()

	client := newFakeLLMClient(t, ts.URL, "fake-model", 1)
	svc, st, _ := newTriageService(t, appconf.LLM{Model: "fake-model", IncludePrivate: true, DailyCallBudget: 1}, client)
	seedDigestItem(t, st, "pending:1", "pending", "王杰东", "方案", "还在吗", false, time.Now())
	key := digestBudgetKeyPrefix + time.Now().Format("2006-01-02")
	if err := st.MetaSet(context.Background(), key, "1"); err != nil {
		t.Fatal(err)
	}

	_, err := svc.Triage(context.Background())
	wantBizStatus(t, err, 429, "预算")
	if be, _ := bizerr.AsBizError(err); be.BizCode != bizCodeLLMBudget {
		t.Fatalf("biz code=%d", be.BizCode)
	}
	if calls != 0 {
		t.Fatalf("budget exhausted should not call upstream, calls=%d", calls)
	}
}

func TestTriagePersistsVerdictsWithoutStateChange(t *testing.T) {
	var mu = make(chan string, 1)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		select {
		case mu <- string(raw):
		default:
		}
		writeFakeContent(t, w, `[
			{"item_id":"pending:1","verdict":"needs_reply","reason":"对方在等确认"},
			{"item_id":"pending:2","verdict":"fyi","reason":"知会即可"},
			{"item_id":"alert:9","verdict":"closed","reason":"未知条目应忽略"}
		]`)
	}))
	defer ts.Close()

	client := newFakeLLMClient(t, ts.URL, "fake-model", 10)
	svc, st, fl := newTriageService(t, appconf.LLM{Model: "fake-model", IncludePrivate: true}, client)
	now := time.Now()
	seedDigestItem(t, st, "pending:1", "pending", "王杰东", "王杰东 问方案", "王杰东：方案可以吗", false, now)
	seedDigestItem(t, st, "pending:2", "pending", "李雷", "发布窗口", "李雷：明天几点发版", false, now.Add(-time.Minute))
	seedDigestItem(t, st, "alert:9", "alert", "项目群", "磁盘不足", "pipeline 失败", true, now)

	res, err := svc.Triage(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if res.Triaged != 2 || res.NeedsReply != 1 || res.FYI != 1 || res.Closed != 0 || res.Model != "fake-model" {
		t.Fatalf("result=%+v", res)
	}

	first, _ := st.GetItem(context.Background(), "pending:1")
	second, _ := st.GetItem(context.Background(), "pending:2")
	if first.LLMVerdict != "needs_reply" || first.LLMReason != "对方在等确认" {
		t.Fatalf("pending:1 llm=%q/%q", first.LLMVerdict, first.LLMReason)
	}
	if second.LLMVerdict != "fyi" || second.LLMReason != "知会即可" {
		t.Fatalf("pending:2 llm=%q/%q", second.LLMVerdict, second.LLMReason)
	}
	// advisory：状态/原因/计数/消息键全部保持原样。
	for _, it := range []*store.Item{first, second} {
		if it.State != store.StateNew || it.StateReason != "" {
			t.Fatalf("%s state=%s reason=%q", it.ID, it.State, it.StateReason)
		}
		if it.Count != 1 || len(it.MsgKeys) != 1 {
			t.Fatalf("%s count=%d keys=%v", it.ID, it.Count, it.MsgKeys)
		}
	}
	// 未知 ID 的结论被忽略；alert 条目未被写入分诊结果。
	alert, _ := st.GetItem(context.Background(), "alert:9")
	if alert.LLMVerdict != "" {
		t.Fatalf("alert verdict=%q", alert.LLMVerdict)
	}
	// 未发送任何消息。
	if len(fl.sent) != 0 {
		t.Fatalf("triage must not send messages: %v", fl.sent)
	}
	// 1 次分诊只占 1 次预算。
	used, _ := st.MetaGet(context.Background(), digestBudgetKeyPrefix+time.Now().Format("2006-01-02"))
	if used != "1" {
		t.Fatalf("used today=%q, want 1", used)
	}
	// 出站请求化名，不含真实会话名。
	raw := <-mu
	for _, name := range []string{"王杰东", "李雷", "项目群"} {
		if strings.Contains(raw, name) {
			t.Fatalf("raw name %q leaked:\n%s", name, raw)
		}
	}
	if !strings.Contains(raw, "同事A") || !strings.Contains(raw, "同事B") {
		t.Fatalf("pseudonyms missing:\n%s", raw)
	}
}

func TestSuggestPersistsCachesAndNeverSends(t *testing.T) {
	var calls int32
	var mu = make(chan string, 1)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&calls, 1)
		raw, _ := io.ReadAll(r.Body)
		select {
		case mu <- string(raw):
		default:
		}
		writeFakeContent(t, w, `{"suggestions":["收到，我看一下","稍后回复你"]}`)
	}))
	defer ts.Close()

	client := newFakeLLMClient(t, ts.URL, "fake-model", 10)
	svc, st, fl := newTriageService(t, appconf.LLM{Model: "fake-model", IncludePrivate: true}, client)
	now := time.Now()
	seedDigestItem(t, st, "pending:1", "pending", "王杰东", "王杰东 问方案", "王杰东：方案可以吗", false, now)

	first, err := svc.Suggest(context.Background(), "pending:1")
	if err != nil {
		t.Fatal(err)
	}
	if len(first) != 2 || first[0] != "收到，我看一下" {
		t.Fatalf("suggestions=%v", first)
	}
	if calls != 1 {
		t.Fatalf("calls=%d", calls)
	}
	got, _ := st.GetItem(context.Background(), "pending:1")
	if len(got.LLMSuggestions) != 2 || got.LLMSuggestions[1] != "稍后回复你" {
		t.Fatalf("persisted=%v", got.LLMSuggestions)
	}
	if got.State != store.StateNew || len(fl.sent) != 0 {
		t.Fatalf("state=%s sent=%v（建议回复不得自动发送/改变状态）", got.State, fl.sent)
	}
	used, _ := st.MetaGet(context.Background(), digestBudgetKeyPrefix+time.Now().Format("2006-01-02"))
	if used != "1" {
		t.Fatalf("used=%q, want 1", used)
	}

	second, err := svc.Suggest(context.Background(), "pending:1")
	if err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatalf("cache miss: calls=%d", calls)
	}
	if len(second) != 2 || second[0] != first[0] {
		t.Fatalf("cached suggestions=%v", second)
	}

	raw := <-mu
	if strings.Contains(raw, "王杰东") {
		t.Fatalf("raw name leaked:\n%s", raw)
	}
	if !strings.Contains(raw, "同事A") {
		t.Fatalf("placeholder missing:\n%s", raw)
	}
}

func TestSuggestCacheKeyTracksLastSeen(t *testing.T) {
	var calls int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&calls, 1)
		writeFakeContent(t, w, `{"suggestions":["好的"]}`)
	}))
	defer ts.Close()

	client := newFakeLLMClient(t, ts.URL, "fake-model", 10)
	svc, st, _ := newTriageService(t, appconf.LLM{Model: "fake-model", IncludePrivate: true}, client)
	now := time.Now()
	seedDigestItem(t, st, "pending:1", "pending", "王杰东", "方案", "还在吗", false, now)

	if _, err := svc.Suggest(context.Background(), "pending:1"); err != nil {
		t.Fatal(err)
	}
	it, _ := st.GetItem(context.Background(), "pending:1")
	it.LastSeen = it.LastSeen.Add(time.Minute)
	if err := st.UpsertItem(context.Background(), *it); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Suggest(context.Background(), "pending:1"); err != nil {
		t.Fatal(err)
	}
	if calls != 2 {
		t.Fatalf("last_seen 变化后应换缓存键重新生成, calls=%d", calls)
	}
}

func TestSuggestValidationAndLLMErrors(t *testing.T) {
	svc, st, _ := newTriageService(t, appconf.LLM{}, nil)
	ctx := context.Background()
	now := time.Now()
	seedDigestItem(t, st, "alert:1", "alert", "项目群", "告警", "失败", true, now)
	seedDigestItem(t, st, "pending:done", "pending", "王杰东", "已处理", "谢谢", false, now)
	seedDigestItem(t, st, "pending:1", "pending", "王杰东", "待回复", "在吗", false, now)

	_, err := svc.Suggest(ctx, "missing")
	wantBizStatus(t, err, 404, "条目不存在")

	_, err = svc.Suggest(ctx, "alert:1")
	wantBizStatus(t, err, 400, "待回复")

	if _, err := st.SetItemState(ctx, "pending:done", store.StateDone, "user", now); err != nil {
		t.Fatal(err)
	}
	_, err = svc.Suggest(ctx, "pending:done")
	wantBizStatus(t, err, 400, "待回复")

	// 未配置 LLM：显式 503，不是静默空建议。
	_, err = svc.Suggest(ctx, "pending:1")
	wantBizStatus(t, err, 503, "LLM 未配置")
}

func TestSuggestBudgetExhaustedReturns429(t *testing.T) {
	var calls int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&calls, 1)
		writeFakeContent(t, w, `{"suggestions":["好的"]}`)
	}))
	defer ts.Close()

	client := newFakeLLMClient(t, ts.URL, "fake-model", 1)
	svc, st, _ := newTriageService(t, appconf.LLM{Model: "fake-model", IncludePrivate: true, DailyCallBudget: 1}, client)
	seedDigestItem(t, st, "pending:1", "pending", "王杰东", "方案", "在吗", false, time.Now())
	key := digestBudgetKeyPrefix + time.Now().Format("2006-01-02")
	if err := st.MetaSet(context.Background(), key, "1"); err != nil {
		t.Fatal(err)
	}
	_, err := svc.Suggest(context.Background(), "pending:1")
	wantBizStatus(t, err, 429, "预算")
	if calls != 0 {
		t.Fatalf("calls=%d", calls)
	}
}

// TestTriageSuggestRespectIncludePrivateFalse：spec §7.5 的隐私开关。私人
// 会话内容不得因分诊/建议回复绕过 include_private=false 外送。
func TestTriageSuggestRespectIncludePrivateFalse(t *testing.T) {
	var calls int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&calls, 1)
		writeFakeContent(t, w, `{"suggestions":["好的"]}`)
	}))
	defer ts.Close()

	client := newFakeLLMClient(t, ts.URL, "fake-model", 10)
	svc, st, _ := newTriageService(t, appconf.LLM{Model: "fake-model", IncludePrivate: false}, client)
	seedDigestItem(t, st, "pending:1", "pending", "王杰东", "方案", "机密内容", false, time.Now())

	_, err := svc.Triage(context.Background())
	wantBizStatus(t, err, 400, "include_private=false")
	_, err = svc.Suggest(context.Background(), "pending:1")
	wantBizStatus(t, err, 400, "include_private=false")
	if calls != 0 {
		t.Fatalf("include_private=false 不应外送，calls=%d", calls)
	}
}
