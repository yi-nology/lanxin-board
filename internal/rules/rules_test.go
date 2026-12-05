package rules

import (
	"context"
	"strings"
	"testing"
	"time"

	"lanxin-board/internal/store"
)

type fakeStore struct {
	items map[string]store.Item
}

func newFake() *fakeStore { return &fakeStore{items: map[string]store.Item{}} }

func (f *fakeStore) GetItem(_ context.Context, id string) (*store.Item, error) {
	it, ok := f.items[id]
	if !ok {
		return nil, nil
	}
	return &it, nil
}
func (f *fakeStore) UpsertItem(_ context.Context, it store.Item) error {
	f.items[it.ID] = it
	return nil
}
func (f *fakeStore) ListItems(_ context.Context, kind, state string, _ int) ([]store.Item, error) {
	var out []store.Item
	for _, it := range f.items {
		if (kind == "" || it.Kind == kind) && (state == "" || it.State == state) {
			out = append(out, it)
		}
	}
	return out, nil
}
func (f *fakeStore) SetItemState(_ context.Context, id, state, reason string, now time.Time) (bool, error) {
	it, ok := f.items[id]
	if !ok || it.State == state {
		return false, nil
	}
	it.State, it.StateReason, it.UpdatedAt = state, reason, now
	f.items[id] = it
	return true, nil
}

func testEngine(t *testing.T) *Engine {
	t.Helper()
	e, err := Default("张易")
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func msg(chatID string, isGroup, me bool, sender, text string) store.Message {
	return store.Message{
		Key: "k-" + text, ChatID: chatID, ChatName: chatID, IsGroup: isGroup,
		Sender: sender, SenderIsMe: me, Text: text, Type: "text",
		SendTime: time.Date(2026, 12, 5, 14, 0, 0, 0, time.Local),
	}
}

func TestAlertCorrelationAndResolve(t *testing.T) {
	e := testEngine(t)
	st := newFake()
	ctx := context.Background()
	if _, err := e.HandleMessage(ctx, st, msg("g1", true, false, "流水线通知",
		"❌ 失败 pipelines/28363")); err != nil {
		t.Fatal(err)
	}
	it := st.items["alert:pipeline:28363"]
	if it.Kind != "alert" || it.Count != 1 || it.State != "new" {
		t.Fatalf("item=%+v", it)
	}
	// 同流水线再次失败 → 只计数
	if _, err := e.HandleMessage(ctx, st, msg("g1", true, false, "流水线通知",
		"❌ 又失败 pipelines/28363")); err != nil {
		t.Fatal(err)
	}
	if st.items["alert:pipeline:28363"].Count != 2 {
		t.Fatalf("count=%d", st.items["alert:pipeline:28363"].Count)
	}
	// 成功消息 → 自动化解
	if _, err := e.HandleMessage(ctx, st, msg("g1", true, false, "流水线通知",
		"✅ success pipelines/28363")); err != nil {
		t.Fatal(err)
	}
	if st.items["alert:pipeline:28363"].State != store.StateResolved {
		t.Fatalf("state=%s", st.items["alert:pipeline:28363"].State)
	}
	// 再次失败 → 重新打开
	if _, err := e.HandleMessage(ctx, st, msg("g1", true, false, "流水线通知",
		"❌ 失败 pipelines/28363")); err != nil {
		t.Fatal(err)
	}
	if st.items["alert:pipeline:28363"].State != store.StateNew {
		t.Fatalf("reopen state=%s", st.items["alert:pipeline:28363"].State)
	}
}

func TestMentionBoundary(t *testing.T) {
	e := testEngine(t)
	st := newFake()
	ctx := context.Background()
	_, _ = e.HandleMessage(ctx, st, msg("g1", true, false, "李山峰", "@张易 本周禅道日志还没填完"))
	if _, ok := st.items["mention:k-@张易 本周禅道日志还没填完"]; !ok {
		t.Fatal("mention item missing")
	}
	// @张易文 不应命中
	_, _ = e.HandleMessage(ctx, st, msg("g1", true, false, "李山峰", "@张易文 你好"))
	if len(st.items) != 1 {
		t.Fatalf("false positive mention: %d items", len(st.items))
	}
}

func TestMentionResolvedWhenIReplied(t *testing.T) {
	e := testEngine(t)
	st := newFake()
	ctx := context.Background()
	_, _ = e.HandleMessage(ctx, st, msg("g1", true, false, "李山峰", "@张易 催一下"))
	_, _ = e.HandleMessage(ctx, st, msg("g1", true, true, "张易", "已填"))
	for _, it := range st.items {
		if it.Kind == "mention" && it.State != store.StateResolved {
			t.Fatalf("mention state=%s", it.State)
		}
	}
}

func TestPendingClosureHeuristics(t *testing.T) {
	e := testEngine(t)
	now := time.Date(2026, 12, 5, 15, 0, 0, 0, time.Local)
	cases := []struct {
		text string
		want bool // true = 生成待回复条目
	}{
		{"办公网直接贴token是没用的吧", true},
		{"好的", false},
		{"[强][强]", false},
		{"https://example.com/doc", false},
		{"", false},
	}
	for _, c := range cases {
		st := newFake()
		m := msg("p1", false, false, "王杰东", c.text)
		m.SendTime = now.Add(-time.Hour)
		_, err := e.RefreshPending(context.Background(), st, "p1", "王杰东", m, now)
		if err != nil {
			t.Fatal(err)
		}
		got := len(st.items) > 0
		if got != c.want {
			t.Fatalf("text=%q got=%v want=%v", c.text, got, c.want)
		}
	}
}

func TestPendingExpiredByAge(t *testing.T) {
	e := testEngine(t)
	now := time.Date(2026, 12, 5, 15, 0, 0, 0, time.Local)
	st := newFake()
	m := msg("p1", false, false, "王杰东", "还在吗")
	m.SendTime = now.Add(-100 * time.Hour)
	if _, err := e.RefreshPending(context.Background(), st, "p1", "王杰东", m, now); err != nil {
		t.Fatal(err)
	}
	if len(st.items) != 0 {
		t.Fatalf("stale pending should not be created: %+v", st.items)
	}
	// 已存在的待回复条目过期清扫
	id := "pending:old"
	st.items[id] = store.Item{ID: id, Kind: "pending", ChatID: "p1", State: store.StateNew,
		LastSeen: now.Add(-100 * time.Hour)}
	if _, err := e.ExpirePending(context.Background(), st, now); err != nil {
		t.Fatal(err)
	}
	if st.items[id].State != store.StateExpired {
		t.Fatalf("state=%s", st.items[id].State)
	}
}

func TestSnippetHeadline(t *testing.T) {
	e := testEngine(t)
	st := newFake()
	long := strings.Repeat("行\n", 100) + "尾部"
	_, _ = e.HandleMessage(context.Background(), st, msg("g1", true, false, "流水线通知", "❌ "+long))
	for _, it := range st.items {
		if strings.Contains(it.Snippet, "\n\n\n") || len([]rune(it.Snippet)) > 220 {
			t.Fatalf("snippet not normalized: %q", it.Snippet)
		}
	}
}
