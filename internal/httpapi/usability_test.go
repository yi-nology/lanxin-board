package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/cloudwego/hertz/pkg/common/ut"

	"lanxin-board/internal/appconf"
	"lanxin-board/internal/audit"
	"lanxin-board/internal/store"
)

// seedAPIItem 造一条 new 条目；Title/Snippet 带可检索标记，用于断言审计
// 不落正文。
func seedAPIItem(t *testing.T, st *store.Store, id, kind, chatID string, at time.Time) {
	t.Helper()
	err := st.UpsertItem(context.Background(), store.Item{
		ID: id, Kind: kind, ChatID: chatID, ChatName: "会话" + chatID,
		Title: "机密标题XYZ", Snippet: "机密正文XYZ", Severity: "normal", Count: 1,
		FirstSeen: at, LastSeen: at, State: store.StateNew, MsgKeys: []string{id},
	})
	if err != nil {
		t.Fatal(err)
	}
}

type dismissBatchResp struct {
	Code int `json:"code"`
	Data struct {
		Dismissed int `json:"dismissed"`
	} `json:"data"`
}

func TestDismissBatchEndpointAuthAndValidation(t *testing.T) {
	_, h := newTestAPI(t)
	// 未带 token：401（认证先于任何参数校验）。
	w := jsonReq(h, http.MethodPost, "/api/items/dismiss-batch", `{"chatID":"c1"}`)
	if w.Code != 401 {
		t.Fatalf("no token: code=%d body=%s", w.Code, w.Body.String())
	}
	// 非法来源头由统一中间件拒绝。
	w = jsonReq(h, http.MethodPost, "/api/items/dismiss-batch", `{"chatID":"c1"}`,
		ut.Header{Key: "X-Board-Token", Value: testToken},
		ut.Header{Key: "X-Board-Origin", Value: "robot"})
	if w.Code != 400 {
		t.Fatalf("bad origin: code=%d body=%s", w.Code, w.Body.String())
	}
	// chatID 必填；非法 JSON 与未知 kind 都是 400。
	for _, body := range []string{`{}`, `{"chatID":`, `{"chatID":"c1","kinds":["pending"]}`} {
		w = jsonReq(h, http.MethodPost, "/api/items/dismiss-batch", body,
			ut.Header{Key: "X-Board-Token", Value: testToken})
		if w.Code != 400 {
			t.Fatalf("body=%s code=%d resp=%s", body, w.Code, w.Body.String())
		}
	}
}

func TestDismissBatchEndpointDismissesAndAudits(t *testing.T) {
	_, h, st, auditPath := newTestAPIStack(t, testToken, nil, appconf.Mcp{})
	now := time.Now()
	seedAPIItem(t, st, "alert:a1", "alert", "c1", now)
	seedAPIItem(t, st, "mention:m1", "mention", "c1", now)
	seedAPIItem(t, st, "pending:p1", "pending", "c1", now)
	seedAPIItem(t, st, "alert:a2", "alert", "c2", now)

	w := jsonReq(h, http.MethodPost, "/api/items/dismiss-batch", `{"chatID":"c1"}`,
		ut.Header{Key: "X-Board-Token", Value: testToken},
		ut.Header{Key: "X-Board-Origin", Value: "mcp"})
	if w.Code != 200 {
		t.Fatalf("code=%d body=%s", w.Code, w.Body.String())
	}
	var resp dismissBatchResp
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Code != 0 || resp.Data.Dismissed != 2 {
		t.Fatalf("resp=%+v body=%s", resp, w.Body.String())
	}
	// pending 保留、其他会话不受影响。
	if it, _ := st.GetItem(context.Background(), "pending:p1"); it.State != store.StateNew {
		t.Fatalf("pending state=%s", it.State)
	}
	if it, _ := st.GetItem(context.Background(), "alert:a2"); it.State != store.StateNew {
		t.Fatalf("other chat state=%s", it.State)
	}

	// 第二次（默认 ui 来源）幂等返回 0。
	w = jsonReq(h, http.MethodPost, "/api/items/dismiss-batch", `{"chatID":"c1"}`,
		ut.Header{Key: "X-Board-Token", Value: testToken})
	if w.Code != 200 {
		t.Fatalf("second code=%d body=%s", w.Code, w.Body.String())
	}
	resp = dismissBatchResp{}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Data.Dismissed != 0 {
		t.Fatalf("second resp=%+v", resp)
	}

	raw, err := os.ReadFile(auditPath)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(lines) != 2 {
		t.Fatalf("audit lines=%d: %s", len(lines), raw)
	}
	var first, second audit.Event
	if err := json.Unmarshal([]byte(lines[0]), &first); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(lines[1]), &second); err != nil {
		t.Fatal(err)
	}
	if first.Action != "dismiss_batch" || first.Origin != "mcp" || first.ChatID != "c1" || first.Result != "ok:2" {
		t.Fatalf("first audit=%+v", first)
	}
	if second.Action != "dismiss_batch" || second.Origin != "ui" || second.Result != "ok:0" {
		t.Fatalf("second audit=%+v", second)
	}
	if strings.Contains(string(raw), "机密") {
		t.Fatalf("audit contains message content: %s", raw)
	}
}

type latestDigestEnvelope struct {
	Code int              `json:"code"`
	Data latestDigestResp `json:"data"`
}

func TestLatestDigestEndpointEmptyAndPopulated(t *testing.T) {
	_, h, st, _ := newTestAPIStack(t, testToken, nil, appconf.Mcp{})

	// 认证必填。
	w := doReq(h, http.MethodGet, "/api/digest/latest", nil)
	if w.Code != 401 {
		t.Fatalf("no token: code=%d body=%s", w.Code, w.Body.String())
	}

	// 从未生成：200 + found=false，digest 为 null，LLM 未启用。
	w = doReq(h, http.MethodGet, "/api/digest/latest", nil,
		ut.Header{Key: "X-Board-Token", Value: testToken})
	if w.Code != 200 {
		t.Fatalf("empty: code=%d body=%s", w.Code, w.Body.String())
	}
	var resp latestDigestEnvelope
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Code != 0 || resp.Data.Found || resp.Data.LLMEnabled {
		t.Fatalf("empty resp=%+v body=%s", resp, w.Body.String())
	}
	// 固定形状：空日报返回零值对象而不是 null，前端无需判空。
	if resp.Data.Digest.Markdown != "" || resp.Data.Digest.Model != "" {
		t.Fatalf("empty digest=%+v", resp.Data.Digest)
	}

	// 持久化一份日报后返回最新内容。
	now := time.Now().Truncate(time.Second)
	if err := st.SaveDigest(context.Background(), store.Digest{
		ID: "k1", Model: "fake-model", Content: "# 今日总结\n- 来自日报", CreatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	w = doReq(h, http.MethodGet, "/api/digest/latest", nil,
		ut.Header{Key: "X-Board-Token", Value: testToken})
	if w.Code != 200 {
		t.Fatalf("populated: code=%d body=%s", w.Code, w.Body.String())
	}
	resp = latestDigestEnvelope{}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if !resp.Data.Found {
		t.Fatalf("resp=%+v body=%s", resp, w.Body.String())
	}
	d := resp.Data.Digest
	if d.Markdown != "# 今日总结\n- 来自日报" || d.Model != "fake-model" || !d.GeneratedAt.Equal(now) {
		t.Fatalf("digest=%+v", d)
	}
}

// TestLatestDigestEndpointLLMEnabled：注入启用 key 的客户端后 llm_enabled=true。
func TestLatestDigestEndpointLLMEnabled(t *testing.T) {
	h, _ := newTestAPIWithLLM(t, "http://127.0.0.1:1", "fake-model", 1)
	w := doReq(h, http.MethodGet, "/api/digest/latest", nil,
		ut.Header{Key: "X-Board-Token", Value: testToken})
	if w.Code != 200 {
		t.Fatalf("code=%d body=%s", w.Code, w.Body.String())
	}
	var resp latestDigestEnvelope
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if !resp.Data.LLMEnabled || resp.Data.Found {
		t.Fatalf("resp=%+v", resp)
	}
}
