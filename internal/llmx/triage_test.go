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

	"lanxin-board/internal/appconf"
)

func sampleTriageInput() TriageInput {
	return TriageInput{Items: []TriageItem{
		{ID: "pending:1", ChatName: "王杰东", Title: "王杰东 问方案",
			Snippet: "王杰东：这个方案可以吗？请王杰东确认", LastSeen: time.Date(2026, 12, 6, 10, 0, 0, 0, time.Local)},
		{ID: "pending:2", ChatName: "项目群", Title: "发布窗口", IsGroup: true,
			Snippet: "项目群：明天几点发版", LastSeen: time.Date(2026, 12, 6, 9, 0, 0, 0, time.Local)},
	}}
}

func TestTriageSuccessFencedJSONPseudonymsAndValidation(t *testing.T) {
	var gotSystem, gotUser string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var req chatRequest
		if err := json.Unmarshal(raw, &req); err != nil {
			t.Fatalf("request body: %v", err)
		}
		if len(req.Messages) != 2 {
			t.Fatalf("messages=%d", len(req.Messages))
		}
		gotSystem = req.Messages[0].Content
		gotUser = req.Messages[1].Content
		// 散文 + 围栏 + 未知 ID + 非法枚举 + 重复 ID + 超长理由。
		longReason := strings.Repeat("因", 80)
		writeChatResponse(t, w, "好的，分诊如下：\n```json\n["+
			`{"item_id":"pending:1","verdict":"needs_reply","reason":"`+longReason+`"},`+
			`{"item_id":"pending:2","verdict":"fyi","reason":"知会即可"},`+
			`{"item_id":"pending:unknown","verdict":"needs_reply","reason":"未知条目"},`+
			`{"item_id":"pending:1","verdict":"fyi","reason":"重复项应丢弃"},`+
			`{"item_id":"pending:2","verdict":"maybe","reason":"非法枚举"}`+
			"]\n```")
	}))
	defer ts.Close()

	in := sampleTriageInput()
	// 摘要超长：必须截到 500 字再外送。
	in.Items[0].Snippet = strings.Repeat("啊", 600)
	c := newTestClient(t, ts.URL)
	verdicts, err := c.Triage(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	if gotSystem != TriageSystemPrompt {
		t.Fatalf("system=%q", gotSystem)
	}
	for _, raw := range []string{"王杰东", "项目群"} {
		if strings.Contains(gotUser, raw) {
			t.Fatalf("raw name %q leaked:\n%s", raw, gotUser)
		}
	}
	if !strings.Contains(gotUser, "同事A") || !strings.Contains(gotUser, "群A") {
		t.Fatalf("placeholders missing:\n%s", gotUser)
	}
	if !strings.Contains(gotUser, "item_id=pending:1") || !strings.Contains(gotUser, "item_id=pending:2") {
		t.Fatalf("item ids missing:\n%s", gotUser)
	}
	if !strings.Contains(gotUser, strings.Repeat("啊", 500)) ||
		strings.Contains(gotUser, strings.Repeat("啊", 501)) {
		t.Fatalf("snippet not truncated to 500 runes:\n%s", gotUser)
	}

	if len(verdicts) != 2 {
		t.Fatalf("verdicts=%+v", verdicts)
	}
	if verdicts[0].ItemID != "pending:1" || verdicts[0].Verdict != "needs_reply" {
		t.Fatalf("first=%+v", verdicts[0])
	}
	if n := len([]rune(verdicts[0].Reason)); n != triageReasonRunes {
		t.Fatalf("reason runes=%d, want %d: %q", n, triageReasonRunes, verdicts[0].Reason)
	}
	if verdicts[1].ItemID != "pending:2" || verdicts[1].Verdict != "fyi" {
		t.Fatalf("second=%+v（非法枚举/重复项应被丢弃）", verdicts[1])
	}
}

func TestTriageRetries429ThenSucceeds(t *testing.T) {
	var calls int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := atomic.AddInt32(&calls, 1)
		if n == 1 {
			w.Header().Set("Retry-After", "0")
			http.Error(w, "rate limited", http.StatusTooManyRequests)
			return
		}
		writeChatResponse(t, w, `[{"item_id":"pending:1","verdict":"closed","reason":"已结束"}]`)
	}))
	defer ts.Close()

	c := newTestClient(t, ts.URL)
	verdicts, err := c.Triage(context.Background(), sampleTriageInput())
	if err != nil {
		t.Fatal(err)
	}
	if calls != 2 {
		t.Fatalf("calls=%d, want 2", calls)
	}
	if len(verdicts) != 1 || verdicts[0].ItemID != "pending:1" || verdicts[0].Verdict != "closed" {
		t.Fatalf("verdicts=%+v", verdicts)
	}
}

func TestTriageMalformedAndEmpty(t *testing.T) {
	cases := []struct {
		name    string
		content string
		wantErr bool
	}{
		{name: "纯文本", content: "这不是 JSON", wantErr: true},
		// jsonrepair 的宽容链会从对象包装里抽出内层数组；这不影响安全
		// （仍只接受合法 verdict + 已知 item_id），因此不视为协议错误。
		{name: "对象包装", content: `{"verdicts":[]}`, wantErr: false},
		{name: "空数组", content: `[]`, wantErr: false},
		{name: "全部非法项", content: `[{"item_id":"pending:1","verdict":"unknown","reason":"x"}]`, wantErr: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				writeChatResponse(t, w, tc.content)
			}))
			defer ts.Close()
			c := newTestClient(t, ts.URL)
			verdicts, err := c.Triage(context.Background(), sampleTriageInput())
			if tc.wantErr {
				if !errors.Is(err, ErrInvalidResponse) {
					t.Fatalf("err=%v, want ErrInvalidResponse", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if len(verdicts) != 0 {
				t.Fatalf("verdicts=%+v, want empty", verdicts)
			}
		})
	}
}

func TestSuggestSuccessFencedJSONPseudonymsAndNormalization(t *testing.T) {
	var gotUser string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var req chatRequest
		if err := json.Unmarshal(raw, &req); err != nil {
			t.Fatalf("request body: %v", err)
		}
		if req.Messages[0].Content != SuggestSystemPrompt {
			t.Fatalf("system=%q", req.Messages[0].Content)
		}
		gotUser = req.Messages[1].Content
		long := strings.Repeat("好", 400)
		writeChatResponse(t, w, "以下是草稿：\n```json\n"+
			`{"suggestions":["  收到，我稍后看  ","收到，我稍后看","",  "`+long+`","第四条"]}`+
			"\n```")
	}))
	defer ts.Close()

	item := TriageItem{ID: "pending:1", ChatName: "王杰东", Title: "王杰东 问方案",
		Snippet: "王杰东：这个方案可以吗？", LastSeen: time.Now()}
	c := newTestClient(t, ts.URL)
	suggestions, err := c.Suggest(context.Background(), item)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(gotUser, "王杰东") {
		t.Fatalf("raw name leaked:\n%s", gotUser)
	}
	if !strings.Contains(gotUser, "同事A") {
		t.Fatalf("placeholder missing:\n%s", gotUser)
	}
	if len(suggestions) != 3 {
		t.Fatalf("suggestions=%d: %v", len(suggestions), suggestions)
	}
	if suggestions[0] != "收到，我稍后看" {
		t.Fatalf("trim/dedupe failed: %v", suggestions)
	}
	if n := len([]rune(suggestions[1])); n != suggestRunes {
		t.Fatalf("long suggestion runes=%d, want %d", n, suggestRunes)
	}
	if suggestions[2] != "第四条" {
		t.Fatalf("unexpected order: %v", suggestions)
	}
}

func TestSuggestEmptyOrMalformed(t *testing.T) {
	cases := []string{
		`{"suggestions":[]}`,
		`{"suggestions":["  ",""]}`,
		`{"suggestions":"not-array"}`,
		`不是 JSON`,
		``,
	}
	for _, content := range cases {
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			writeChatResponse(t, w, content)
		}))
		c := newTestClient(t, ts.URL)
		_, err := c.Suggest(context.Background(), TriageItem{ID: "pending:1", ChatName: "王杰东"})
		ts.Close()
		if content == "" {
			// 空响应在 chat 层归为 ErrEmptyResponse（仍是明确错误）。
			if !errors.Is(err, ErrEmptyResponse) {
				t.Fatalf("content=%q err=%v, want ErrEmptyResponse", content, err)
			}
			continue
		}
		if !errors.Is(err, ErrInvalidResponse) {
			t.Fatalf("content=%q err=%v, want ErrInvalidResponse", content, err)
		}
	}
}

func TestTriageSuggestDisabledWithoutKey(t *testing.T) {
	t.Setenv("LANXIN_BOARD_TEST_LLM_KEY", "")
	c, err := New(appconf.LLM{
		BaseURL:      "http://127.0.0.1:1",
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
	if _, err := c.Triage(context.Background(), sampleTriageInput()); !errors.Is(err, ErrDisabled) {
		t.Fatalf("triage err=%v, want ErrDisabled", err)
	}
	if _, err := c.Suggest(context.Background(), TriageItem{ID: "pending:1"}); !errors.Is(err, ErrDisabled) {
		t.Fatalf("suggest err=%v, want ErrDisabled", err)
	}
}

func TestDisabledWithoutBaseURL(t *testing.T) {
	t.Setenv("LANXIN_BOARD_TEST_LLM_KEY", "some-key")
	c, err := New(appconf.LLM{APIKeyEnv: "LANXIN_BOARD_TEST_LLM_KEY"})
	if err != nil {
		t.Fatal(err)
	}
	if c.Enabled() {
		t.Fatal("client without base_url must be disabled")
	}
	if _, err := c.Digest(context.Background(), sampleInput()); !errors.Is(err, ErrDisabled) {
		t.Fatalf("digest err=%v, want ErrDisabled", err)
	}
}
