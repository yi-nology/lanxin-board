package mcpserver

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"lanxin-board/internal/appconf"
)

func TestResourceInfos(t *testing.T) {
	infos := ResourceInfos()
	if len(infos) != 4 {
		t.Fatalf("resources=%d, want 4", len(infos))
	}
	wantURIs := []string{resourceOverviewURI, resourcePendingURI, resourceAttentionURI, resourceDigestURI}
	for i, uri := range wantURIs {
		if infos[i].URI != uri {
			t.Fatalf("infos[%d].URI=%q, want %q", i, infos[i].URI, uri)
		}
	}
	for _, info := range infos {
		if info.Name == "" || info.Description == "" {
			t.Fatalf("resource metadata incomplete: %+v", info)
		}
	}
}

func TestResourcesListedAndRead(t *testing.T) {
	fd := newFakeDaemon(t)
	cfg := newTestConfig(t, fd, appconf.Mcp{})
	cs := connectClient(t, cfg)
	defer cs.Close()
	ctx := context.Background()

	var resources []*mcp.Resource
	for r, err := range cs.Resources(ctx, nil) {
		if err != nil {
			t.Fatal(err)
		}
		resources = append(resources, r)
	}
	if len(resources) != 4 {
		t.Fatalf("resources=%d, want 4", len(resources))
	}
	uris := map[string]bool{}
	for _, r := range resources {
		uris[r.URI] = true
		if r.MIMEType != resourceMIMEJSON {
			t.Fatalf("resource %q mime=%q", r.URI, r.MIMEType)
		}
		if r.Description == "" {
			t.Fatalf("resource %q missing description", r.URI)
		}
	}
	if !uris[resourceOverviewURI] || !uris[resourcePendingURI] ||
		!uris[resourceAttentionURI] || !uris[resourceDigestURI] {
		t.Fatalf("resource uris=%v", uris)
	}

	// overview：最小化 JSON，计数来自 /api/state，且不含员工身份。
	overview := readResourceText(t, cs, resourceOverviewURI)
	if strings.Contains(overview, "staff_id") || strings.Contains(overview, `"name"`) {
		t.Fatalf("staff identity leaked into overview: %s", overview)
	}
	var ov struct {
		Counts struct {
			Attention int `json:"attention"`
			Pending   int `json:"pending"`
		} `json:"counts"`
		Auth struct {
			NeedsAuth          bool      `json:"needs_auth"`
			RefreshTokenExpiry time.Time `json:"refresh_token_expiry"`
		} `json:"auth"`
		Sync struct {
			LastTick time.Time `json:"lastTick"`
			LastErr  string    `json:"lastErr"`
		} `json:"sync"`
	}
	if err := json.Unmarshal([]byte(overview), &ov); err != nil {
		t.Fatalf("overview not JSON: %v\n%s", err, overview)
	}
	if ov.Counts.Attention != 3 || ov.Counts.Pending != 2 {
		t.Fatalf("counts=%+v", ov.Counts)
	}
	if ov.Auth.NeedsAuth || ov.Auth.RefreshTokenExpiry.IsZero() {
		t.Fatalf("auth=%+v", ov.Auth)
	}
	if ov.Sync.LastTick.IsZero() {
		t.Fatalf("sync=%+v", ov.Sync)
	}
}

func TestPendingResourceWrapsAndLimits(t *testing.T) {
	fd := newFakeDaemon(t)
	cfg := newTestConfig(t, fd, appconf.Mcp{})
	cs := connectClient(t, cfg)
	defer cs.Close()

	text := readResourceText(t, cs, resourcePendingURI)
	if !strings.Contains(text, untrustedBegin) || !strings.Contains(text, untrustedNotice) {
		t.Fatalf("pending resource not wrapped:\n%s", text)
	}
	if strings.Contains(text, "sender") {
		t.Fatalf("pending resource must not expose sender:\n%s", text)
	}
	var doc struct {
		Items []struct {
			ID       string    `json:"id"`
			ChatID   string    `json:"chatID"`
			ChatName string    `json:"chatName"`
			IsGroup  bool      `json:"isGroup"`
			Title    string    `json:"title"`
			Snippet  string    `json:"snippet"`
			LastSeen time.Time `json:"lastSeen"`
		} `json:"items"`
	}
	if err := json.Unmarshal([]byte(text), &doc); err != nil {
		t.Fatalf("pending not JSON: %v\n%s", err, text)
	}
	if len(doc.Items) != 1 || doc.Items[0].ID != "p1" || doc.Items[0].ChatID != "c-pending" ||
		!doc.Items[0].IsGroup || doc.Items[0].LastSeen.IsZero() {
		t.Fatalf("items=%+v", doc.Items)
	}
	for name, field := range map[string]string{
		"chatName": doc.Items[0].ChatName,
		"title":    doc.Items[0].Title,
		"snippet":  doc.Items[0].Snippet,
	} {
		if !strings.Contains(field, untrustedBegin) {
			t.Fatalf("%s not wrapped: %q", name, field)
		}
	}
	// daemon 请求路径与工具一致。
	req := fd.lastRequest(t)
	if req.Path != "/api/items" || !strings.Contains(req.Query, "kind=pending") ||
		!strings.Contains(req.Query, "state=new") {
		t.Fatalf("request=%+v", req)
	}

	// 超过 20 条时按资源上限截断。
	items := make([]map[string]any, 0, 25)
	for i := 0; i < 25; i++ {
		items = append(items, map[string]any{
			"id": "p" + strings.Repeat("x", i+1), "kind": "pending", "chat_id": "c",
			"chat_name": "群", "is_group": true, "title": "t", "snippet": "s",
			"last_seen": "2026-12-03T10:00:00Z",
		})
	}
	fd.setItems("pending", items)
	limited := readResourceText(t, cs, resourcePendingURI)
	if err := json.Unmarshal([]byte(limited), &doc); err != nil {
		t.Fatalf("limited not JSON: %v", err)
	}
	if len(doc.Items) != resourcePendingLimit {
		t.Fatalf("items=%d, want %d", len(doc.Items), resourcePendingLimit)
	}
}

func TestUnknownResourceURIErrors(t *testing.T) {
	fd := newFakeDaemon(t)
	cfg := newTestConfig(t, fd, appconf.Mcp{})
	cs := connectClient(t, cfg)
	defer cs.Close()
	if _, err := cs.ReadResource(context.Background(), &mcp.ReadResourceParams{
		URI: "lanxin://board/unknown",
	}); err == nil {
		t.Fatal("unknown URI must fail")
	}

	b, _ := newTestBoard(t, appconf.Mcp{})
	_, err := b.readResource(context.Background(), &mcp.ReadResourceRequest{
		Params: &mcp.ReadResourceParams{URI: "lanxin://board/unknown"},
	})
	if err == nil || !strings.Contains(err.Error(), "未知资源 URI") {
		t.Fatalf("handler err=%v", err)
	}
}

func readResourceText(t *testing.T, cs *mcp.ClientSession, uri string) string {
	t.Helper()
	res, err := cs.ReadResource(context.Background(), &mcp.ReadResourceParams{URI: uri})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Contents) != 1 {
		t.Fatalf("contents=%d, want 1", len(res.Contents))
	}
	c := res.Contents[0]
	if c.URI != uri || c.MIMEType != resourceMIMEJSON {
		t.Fatalf("content uri=%q mime=%q", c.URI, c.MIMEType)
	}
	return c.Text
}

func TestAttentionResourceWrapsAndSorts(t *testing.T) {
	fd := newFakeDaemon(t)
	cfg := newTestConfig(t, fd, appconf.Mcp{})
	cs := connectClient(t, cfg)
	defer cs.Close()

	text := readResourceText(t, cs, resourceAttentionURI)
	if !strings.Contains(text, untrustedBegin) || !strings.Contains(text, untrustedNotice) {
		t.Fatalf("attention resource not wrapped:\n%s", text)
	}
	if strings.Contains(text, `"sender"`) {
		t.Fatalf("attention resource must not expose sender:\n%s", text)
	}
	var doc struct {
		Items []struct {
			ID       string    `json:"id"`
			Kind     string    `json:"kind"`
			ChatName string    `json:"chatName"`
			Title    string    `json:"title"`
			LastSeen time.Time `json:"lastSeen"`
		} `json:"items"`
	}
	if err := json.Unmarshal([]byte(text), &doc); err != nil {
		t.Fatalf("attention not JSON: %v\n%s", err, text)
	}
	if len(doc.Items) != 2 {
		t.Fatalf("items=%+v", doc.Items)
	}
	// fake daemon 的 mention 时间（12-02）早于 alert（12-01）？按实际时间倒序：
	// alert 是 12-01，mention 是 12-02，因此 mention 在前。
	if doc.Items[0].Kind != "mention" || doc.Items[1].Kind != "alert" {
		t.Fatalf("order=%+v", doc.Items)
	}
	for _, it := range doc.Items {
		if !strings.Contains(it.ChatName, untrustedBegin) || !strings.Contains(it.Title, untrustedBegin) {
			t.Fatalf("item text not wrapped: %+v", it)
		}
	}
}

func TestDigestLatestResource(t *testing.T) {
	fd := newFakeDaemon(t)
	cfg := newTestConfig(t, fd, appconf.Mcp{})
	cs := connectClient(t, cfg)
	defer cs.Close()

	text := readResourceText(t, cs, resourceDigestURI)
	var doc struct {
		Found       bool      `json:"found"`
		Markdown    string    `json:"markdown"`
		Model       string    `json:"model"`
		GeneratedAt time.Time `json:"generated_at"`
		LLMEnabled  bool      `json:"llm_enabled"`
	}
	if err := json.Unmarshal([]byte(text), &doc); err != nil {
		t.Fatalf("digest not JSON: %v\n%s", err, text)
	}
	if !doc.Found || !strings.Contains(doc.Markdown, "昨日总结") || doc.Model != "rules" || doc.LLMEnabled {
		t.Fatalf("digest=%+v", doc)
	}
	if doc.GeneratedAt.IsZero() {
		t.Fatal("generated_at missing")
	}
}
