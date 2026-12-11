package rules

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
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

func (f *fakeStore) OpenItemsForChatKinds(_ context.Context, chatID string, kinds []string) ([]store.Item, error) {
	allowed := make(map[string]struct{}, len(kinds))
	for _, k := range kinds {
		allowed[k] = struct{}{}
	}
	var out []store.Item
	for _, it := range f.items {
		if it.ChatID != chatID || it.State != store.StateNew {
			continue
		}
		if _, ok := allowed[it.Kind]; !ok {
			continue
		}
		out = append(out, it)
	}
	return out, nil
}

func (f *fakeStore) ListPendingBefore(_ context.Context, before time.Time, limit int) ([]store.Item, error) {
	if limit <= 0 || limit > 1000 {
		limit = 500
	}
	var out []store.Item
	for _, it := range f.items {
		if it.Kind == "pending" && it.State == store.StateNew && it.LastSeen.Before(before) {
			out = append(out, it)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].LastSeen.Before(out[j].LastSeen) })
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func testEngine(t *testing.T) *Engine {
	t.Helper()
	e, err := Default("测试用户")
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
	_, _ = e.HandleMessage(ctx, st, msg("g1", true, false, "李山峰", "@测试用户 本周禅道日志还没填完"))
	if _, ok := st.items["mention:k-@测试用户 本周禅道日志还没填完"]; !ok {
		t.Fatal("mention item missing")
	}
	// @测试用户文 不应命中
	_, _ = e.HandleMessage(ctx, st, msg("g1", true, false, "李山峰", "@测试用户文 你好"))
	if len(st.items) != 1 {
		t.Fatalf("false positive mention: %d items", len(st.items))
	}
}

func TestMentionResolvedWhenIReplied(t *testing.T) {
	e := testEngine(t)
	st := newFake()
	ctx := context.Background()
	_, _ = e.HandleMessage(ctx, st, msg("g1", true, false, "李山峰", "@测试用户 催一下"))
	_, _ = e.HandleMessage(ctx, st, msg("g1", true, true, "测试用户", "已填"))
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

func TestAlertFallbackUsesMessageID(t *testing.T) {
	e := testEngine(t)
	st := newFake()
	m := msg("g1", true, false, "流水线通知", "❌ 部署失败，请查看")
	if _, err := e.HandleMessage(context.Background(), st, m); err != nil {
		t.Fatal(err)
	}
	id := "alert:msg:" + m.Key
	it, ok := st.items[id]
	if !ok {
		t.Fatalf("fallback id %q missing, items=%v", id, st.items)
	}
	if it.Kind != "alert" {
		t.Fatalf("item=%+v", it)
	}
	// 无流水线关联键时使用内容哈希作为归并键，供窗口内重复归并。
	if want := "hash:" + contentHash(m.Text); it.CorrelationKey != want {
		t.Fatalf("correlation_key=%q want=%q", it.CorrelationKey, want)
	}
	if len(st.items) != 1 {
		t.Fatalf("unexpected extra items: %v", st.items)
	}
}

// alertMsg 构造一条 key/时间可控的群聊消息，供内容哈希归并窗口测试使用。
func alertMsg(key, sender, text string, at time.Time) store.Message {
	return store.Message{
		Key: key, ChatID: "g1", ChatName: "g1", IsGroup: true,
		Sender: sender, Text: text, Type: "text", SendTime: at,
	}
}

func TestAlertContentHashDedupeWithinWindow(t *testing.T) {
	e := testEngine(t)
	st := newFake()
	ctx := context.Background()
	base := time.Date(2026, 12, 5, 14, 0, 0, 0, time.Local)

	if _, err := e.HandleMessage(ctx, st, alertMsg("m1", "流水线通知", "❌ 失败 pod", base)); err != nil {
		t.Fatal(err)
	}
	if len(st.items) != 1 {
		t.Fatalf("items=%v", st.items)
	}
	var firstID string
	for id := range st.items {
		firstID = id
	}
	// 5 分钟后同一内容、不同消息 key → 归并到同一条目，仅计数。
	if _, err := e.HandleMessage(ctx, st, alertMsg("m2", "流水线通知", "❌ 失败 pod", base.Add(5*time.Minute))); err != nil {
		t.Fatal(err)
	}
	if len(st.items) != 1 {
		t.Fatalf("duplicate created a new item: %v", st.items)
	}
	it, ok := st.items[firstID]
	if !ok {
		t.Fatalf("first item %q disappeared: %v", firstID, st.items)
	}
	if it.Count != 2 {
		t.Fatalf("count=%d", it.Count)
	}
	if want := "hash:" + contentHash("❌ 失败 pod"); it.CorrelationKey != want {
		t.Fatalf("correlation_key=%q want=%q", it.CorrelationKey, want)
	}
	if !it.LastSeen.Equal(base.Add(5 * time.Minute)) {
		t.Fatalf("last_seen=%v", it.LastSeen)
	}
	if len(it.MsgKeys) != 2 {
		t.Fatalf("msg_keys=%v", it.MsgKeys)
	}
}

func TestAlertContentHashOutsideWindowCreatesNewItem(t *testing.T) {
	e := testEngine(t)
	st := newFake()
	ctx := context.Background()
	base := time.Date(2026, 12, 5, 14, 0, 0, 0, time.Local)

	if _, err := e.HandleMessage(ctx, st, alertMsg("m1", "流水线通知", "❌ 失败 pod", base)); err != nil {
		t.Fatal(err)
	}
	if _, err := e.HandleMessage(ctx, st, alertMsg("m2", "流水线通知", "❌ 失败 pod", base.Add(11*time.Minute))); err != nil {
		t.Fatal(err)
	}
	if len(st.items) != 2 {
		t.Fatalf("want 2 items (outside 10m window), got %d: %v", len(st.items), st.items)
	}
	for id, it := range st.items {
		if it.Count != 1 {
			t.Fatalf("%s count=%d", id, it.Count)
		}
	}
	if _, ok := st.items["alert:msg:m2"]; !ok {
		t.Fatalf("second item should use its message key: %v", st.items)
	}
}

func TestAlertContentHashIgnoresWhitespace(t *testing.T) {
	e := testEngine(t)
	st := newFake()
	ctx := context.Background()
	base := time.Date(2026, 12, 5, 14, 0, 0, 0, time.Local)

	if _, err := e.HandleMessage(ctx, st, alertMsg("m1", "流水线通知", "❌ 失败  pod", base)); err != nil {
		t.Fatal(err)
	}
	if _, err := e.HandleMessage(ctx, st, alertMsg("m2", "流水线通知", "❌ 失败\npod", base.Add(time.Minute))); err != nil {
		t.Fatal(err)
	}
	if len(st.items) != 1 {
		t.Fatalf("whitespace variants should merge: %v", st.items)
	}
	for id, it := range st.items {
		if it.Count != 2 {
			t.Fatalf("%s count=%d", id, it.Count)
		}
	}
}

func TestPipelineAlertsKeepPipelineCorrelation(t *testing.T) {
	e := testEngine(t)
	st := newFake()
	ctx := context.Background()
	base := time.Date(2026, 12, 5, 14, 0, 0, 0, time.Local)

	text := "❌ 失败 pipelines/42"
	if _, err := e.HandleMessage(ctx, st, alertMsg("m1", "流水线通知", text, base)); err != nil {
		t.Fatal(err)
	}
	if _, err := e.HandleMessage(ctx, st, alertMsg("m2", "流水线通知", text, base.Add(5*time.Minute))); err != nil {
		t.Fatal(err)
	}
	if len(st.items) != 1 {
		t.Fatalf("items=%v", st.items)
	}
	it := st.items["alert:pipeline:42"]
	if it.CorrelationKey != "pipeline:42" || it.Count != 2 {
		t.Fatalf("item=%+v", it)
	}
}

func TestNonAlertDoesNotTouchHashItems(t *testing.T) {
	e := testEngine(t)
	st := newFake()
	ctx := context.Background()
	base := time.Date(2026, 12, 5, 14, 0, 0, 0, time.Local)

	if _, err := e.HandleMessage(ctx, st, alertMsg("m1", "流水线通知", "❌ 失败 pod", base)); err != nil {
		t.Fatal(err)
	}
	changed, err := e.HandleMessage(ctx, st, alertMsg("m2", "李山峰", "今晚吃什么", base.Add(time.Minute)))
	if err != nil {
		t.Fatal(err)
	}
	if len(changed) != 0 {
		t.Fatalf("changed=%v", changed)
	}
	if len(st.items) != 1 {
		t.Fatalf("non-alert created/merged items: %v", st.items)
	}
	for id, it := range st.items {
		if it.Count != 1 {
			t.Fatalf("%s count=%d", id, it.Count)
		}
	}
}

func TestLoadMissingFileUsesDefaults(t *testing.T) {
	e, err := Load(filepath.Join(t.TempDir(), "rules.yaml"), "测试用户")
	if err != nil {
		t.Fatal(err)
	}
	st := newFake()
	ctx := context.Background()
	base := time.Date(2026, 12, 5, 14, 0, 0, 0, time.Local)
	if _, err := e.HandleMessage(ctx, st, alertMsg("m1", "流水线通知", "❌ 失败 pipelines/9", base)); err != nil {
		t.Fatal(err)
	}
	if _, ok := st.items["alert:pipeline:9"]; !ok {
		t.Fatalf("default pipeline rule missing: %v", st.items)
	}
	if _, err := e.HandleMessage(ctx, st, alertMsg("m2", "流水线通知", "✅ success pipelines/9", base.Add(time.Minute))); err != nil {
		t.Fatal(err)
	}
	if got := st.items["alert:pipeline:9"].State; got != store.StateResolved {
		t.Fatalf("default resolve rule missing: state=%s", got)
	}
}

func TestLoadUserFileOverridesWholeList(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rules.yaml")
	if err := os.WriteFile(path, []byte("alert_patterns: [\"自定义告警\"]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	e, err := Load(path, "测试用户")
	if err != nil {
		t.Fatal(err)
	}
	base := time.Date(2026, 12, 5, 14, 0, 0, 0, time.Local)
	ctx := context.Background()

	st := newFake()
	if _, err := e.HandleMessage(ctx, st, alertMsg("m1", "路人", "自定义告警 磁盘满", base)); err != nil {
		t.Fatal(err)
	}
	if len(st.items) != 1 {
		t.Fatalf("custom alert pattern not applied: %v", st.items)
	}
	// 整值覆盖：默认的「失败」不再命中告警。
	if _, err := e.HandleMessage(ctx, st, alertMsg("m2", "路人", "❌ 失败 部署", base.Add(time.Minute))); err != nil {
		t.Fatal(err)
	}
	if len(st.items) != 1 {
		t.Fatalf("default alert pattern should be overridden: %v", st.items)
	}

	// 未出现的键保留默认：流水线关联与化解规则仍生效。
	st2 := newFake()
	if _, err := e.HandleMessage(ctx, st2, alertMsg("b1", "流水线通知", "❌ 失败 pipelines/7", base)); err != nil {
		t.Fatal(err)
	}
	if _, err := e.HandleMessage(ctx, st2, alertMsg("b2", "流水线通知", "✅ success pipelines/7", base.Add(time.Minute))); err != nil {
		t.Fatal(err)
	}
	it, ok := st2.items["alert:pipeline:7"]
	if !ok || it.State != store.StateResolved {
		t.Fatalf("default correlation/resolve not kept: %+v", st2.items)
	}
}

func TestLoadRejectsUnknownKey(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rules.yaml")
	if err := os.WriteFile(path, []byte("alert_patterns: [\"x\"]\nunknown_key: 1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := Load(path, "测试用户")
	if err == nil {
		t.Fatal("expected error for unknown key")
	}
	if !strings.Contains(err.Error(), path) {
		t.Fatalf("error should name path %q: %v", path, err)
	}
}

// TestLoadWithMaxAgePrecedence 固定待回复时效优先级：config.yaml 的
// pending.max_age（非零）> rules.yaml max_age；零值表示未配置、回退规则文件。
func TestLoadWithMaxAgePrecedence(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rules.yaml")
	if err := os.WriteFile(path, []byte("max_age: 1h\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 5, 15, 0, 0, 0, time.Local)
	m := msg("p1", false, false, "王杰东", "还在吗")
	m.SendTime = now.Add(-2 * time.Hour)

	// 非零 config 值覆盖规则文件：2 小时前的消息落在 10h 窗口内 → 生成条目。
	e, err := LoadWithMaxAge(path, "测试用户", 10*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if e.maxAge != 10*time.Hour {
		t.Fatalf("engine maxAge=%v, want 10h", e.maxAge)
	}
	st := newFake()
	changed, err := e.RefreshPending(context.Background(), st, "p1", "王杰东", m, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(changed) != 1 {
		t.Fatalf("config max_age 未生效: changed=%v items=%v", changed, st.items)
	}

	// 零值回退到 rules.yaml 的 1h：2 小时前的消息已过期 → 不生成。
	e2, err := LoadWithMaxAge(path, "测试用户", 0)
	if err != nil {
		t.Fatal(err)
	}
	if e2.maxAge != time.Hour {
		t.Fatalf("zero config maxAge must fall back to rules.yaml 1h, got %v", e2.maxAge)
	}
	st2 := newFake()
	changed, err = e2.RefreshPending(context.Background(), st2, "p1", "王杰东", m, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(changed) != 0 || len(st2.items) != 0 {
		t.Fatalf("rules.yaml fallback max_age 未生效: changed=%v items=%v", changed, st2.items)
	}

	// Load 保持原语义：只取 rules.yaml。
	e3, err := Load(path, "测试用户")
	if err != nil {
		t.Fatal(err)
	}
	if e3.maxAge != time.Hour {
		t.Fatalf("Load maxAge=%v, want 1h", e3.maxAge)
	}
}

func TestSuccessNoticeNeverCreatesAlert(t *testing.T) {
	e := testEngine(t)
	ctx := context.Background()
	// 告警机器人发出的纯成功通知（无关联 id / 有关联 id 但无既有告警）
	// 都不得创建条目，也不得计数。
	for _, text := range []string{"✅ success 全部完成", "✅ success pipelines/99999"} {
		st := newFake()
		if _, err := e.HandleMessage(ctx, st, msg("g1", true, false, "流水线通知", text)); err != nil {
			t.Fatal(err)
		}
		if len(st.items) != 0 {
			t.Fatalf("text=%q created items: %v", text, st.items)
		}
	}
}

func TestSuccessNoticeDoesNotBumpExistingAlert(t *testing.T) {
	e := testEngine(t)
	st := newFake()
	ctx := context.Background()
	for _, text := range []string{"❌ 失败 pipelines/28363", "❌ 又失败 pipelines/28363"} {
		if _, err := e.HandleMessage(ctx, st, msg("g1", true, false, "流水线通知", text)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := e.HandleMessage(ctx, st, msg("g1", true, false, "流水线通知", "✅ success pipelines/28363")); err != nil {
		t.Fatal(err)
	}
	it := st.items["alert:pipeline:28363"]
	if it.Count != 2 {
		t.Fatalf("success bumped count: %d", it.Count)
	}
	if len(it.MsgKeys) != 2 {
		t.Fatalf("success appended msg key: %d", len(it.MsgKeys))
	}
	if it.State != store.StateResolved {
		t.Fatalf("state=%s", it.State)
	}
}

func TestAlertBumpPreservesTitleAndCapsKeys(t *testing.T) {
	e := testEngine(t)
	st := newFake()
	ctx := context.Background()
	first := "❌ 失败 pipelines/28363"
	if _, err := e.HandleMessage(ctx, st, msg("g1", true, false, "流水线通知", first)); err != nil {
		t.Fatal(err)
	}
	firstTitle := st.items["alert:pipeline:28363"].Title
	if firstTitle == "" {
		t.Fatal("empty title")
	}
	for i := 0; i < 24; i++ {
		text := fmt.Sprintf("❌ 又失败 pipelines/28363 #%d", i)
		if _, err := e.HandleMessage(ctx, st, msg("g1", true, false, "流水线通知", text)); err != nil {
			t.Fatal(err)
		}
	}
	it := st.items["alert:pipeline:28363"]
	if it.Title != firstTitle {
		t.Fatalf("title changed: %q -> %q", firstTitle, it.Title)
	}
	if it.Count != 25 {
		t.Fatalf("count=%d", it.Count)
	}
	if len(it.MsgKeys) != maxAlertMsgKeys {
		t.Fatalf("msg_keys len=%d", len(it.MsgKeys))
	}
	wantLast := "k-" + fmt.Sprintf("❌ 又失败 pipelines/28363 #%d", 23)
	if it.MsgKeys[len(it.MsgKeys)-1] != wantLast {
		t.Fatalf("last key=%q want=%q", it.MsgKeys[len(it.MsgKeys)-1], wantLast)
	}
	if !strings.Contains(it.Snippet, "#23") {
		t.Fatalf("snippet not updated: %q", it.Snippet)
	}
}

func TestReplySweepOnlySameChatOpenKinds(t *testing.T) {
	e := testEngine(t)
	st := newFake()
	now := time.Date(2026, 12, 5, 15, 0, 0, 0, time.Local)
	st.items["mention:p1"] = store.Item{ID: "mention:p1", Kind: "mention", ChatID: "p1", State: store.StateNew, LastSeen: now}
	st.items["pending:p1"] = store.Item{ID: "pending:p1", Kind: "pending", ChatID: "p1", State: store.StateNew, LastSeen: now}
	st.items["mention:p2"] = store.Item{ID: "mention:p2", Kind: "mention", ChatID: "p2", State: store.StateNew, LastSeen: now}
	st.items["pending:p2"] = store.Item{ID: "pending:p2", Kind: "pending", ChatID: "p2", State: store.StateNew, LastSeen: now}
	st.items["alert:p1"] = store.Item{ID: "alert:p1", Kind: "alert", ChatID: "p1", State: store.StateNew, LastSeen: now}
	// 其他会话大量 new 条目不得挤掉 p1 的目标（旧实现先 limit 500 再过滤）。
	for i := 0; i < 600; i++ {
		id := fmt.Sprintf("mention:other-%d", i)
		st.items[id] = store.Item{ID: id, Kind: "mention", ChatID: "other", State: store.StateNew, LastSeen: now}
	}
	m := msg("p1", false, true, "测试用户", "已回复")
	m.SendTime = now // 同一秒视为已回复；本人的旧消息不得化解更新的条目
	if _, err := e.HandleMessage(context.Background(), st, m); err != nil {
		t.Fatal(err)
	}
	if got := st.items["mention:p1"].State; got != store.StateResolved {
		t.Fatalf("p1 mention state=%s", got)
	}
	if got := st.items["pending:p1"].State; got != store.StateDone {
		t.Fatalf("p1 pending state=%s", got)
	}
	for _, id := range []string{"mention:p2", "pending:p2", "alert:p1"} {
		if got := st.items[id].State; got != store.StateNew {
			t.Fatalf("%s state=%s", id, got)
		}
	}
}

func TestExpirePendingDrainsBacklog(t *testing.T) {
	e := testEngine(t)
	st := newFake()
	now := time.Date(2026, 12, 5, 15, 0, 0, 0, time.Local)
	for i := 0; i < 600; i++ {
		id := fmt.Sprintf("pending:old-%d", i)
		st.items[id] = store.Item{ID: id, Kind: "pending", ChatID: "p1", State: store.StateNew,
			LastSeen: now.Add(-100 * time.Hour)}
	}
	fresh := "pending:fresh"
	st.items[fresh] = store.Item{ID: fresh, Kind: "pending", ChatID: "p1", State: store.StateNew, LastSeen: now}
	staleAlert := "alert:old"
	st.items[staleAlert] = store.Item{ID: staleAlert, Kind: "alert", ChatID: "p1", State: store.StateNew,
		LastSeen: now.Add(-100 * time.Hour)}
	changed, err := e.ExpirePending(context.Background(), st, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(changed) != 600 {
		t.Fatalf("changed=%d", len(changed))
	}
	for i := 0; i < 600; i++ {
		if got := st.items[fmt.Sprintf("pending:old-%d", i)].State; got != store.StateExpired {
			t.Fatalf("pending old-%d state=%s", i, got)
		}
	}
	if got := st.items[fresh].State; got != store.StateNew {
		t.Fatalf("fresh state=%s", got)
	}
	if got := st.items[staleAlert].State; got != store.StateNew {
		t.Fatalf("alert state=%s", got)
	}
}

func TestRefreshPendingIdempotentAndTerminalStates(t *testing.T) {
	e := testEngine(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 5, 15, 0, 0, 0, time.Local)
	m := msg("p1", false, false, "王杰东", "这个怎么处理")
	m.SendTime = now.Add(-time.Hour)

	st := newFake()
	changed, err := e.RefreshPending(ctx, st, "p1", "王杰东", m, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(changed) != 1 || changed[0] != "pending:"+m.Key {
		t.Fatalf("changed=%v", changed)
	}
	created := st.items["pending:"+m.Key]
	changed, err = e.RefreshPending(ctx, st, "p1", "王杰东", m, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(changed) != 0 {
		t.Fatalf("second refresh changed=%v", changed)
	}
	if got := st.items["pending:"+m.Key]; got.State != created.State || !got.LastSeen.Equal(created.LastSeen) {
		t.Fatalf("item mutated: %+v vs %+v", got, created)
	}

	// 既有终态条目不复活、不返回 ID。
	for _, state := range []string{store.StateDone, store.StateDismissed, store.StateResolved, store.StateExpired} {
		st := newFake()
		id := "pending:" + m.Key
		st.items[id] = store.Item{ID: id, Kind: "pending", ChatID: "p1", State: state, LastSeen: m.SendTime}
		changed, err := e.RefreshPending(ctx, st, "p1", "王杰东", m, now)
		if err != nil {
			t.Fatal(err)
		}
		if len(changed) != 0 {
			t.Fatalf("state=%s changed=%v", state, changed)
		}
		if got := st.items[id].State; got != state {
			t.Fatalf("state=%s mutated to %s", state, got)
		}
	}
}

func TestMentionBoundaryUsesCJKPunctuation(t *testing.T) {
	e := testEngine(t)
	ctx := context.Background()
	for _, text := range []string{"@测试用户\u3000你好", "@测试用户；你好", "@测试用户.你好"} {
		st := newFake()
		if _, err := e.HandleMessage(ctx, st, msg("g1", true, false, "李山峰", text)); err != nil {
			t.Fatal(err)
		}
		if len(st.items) != 1 {
			t.Fatalf("text=%q items=%d", text, len(st.items))
		}
	}
}

func TestNewRejectsCorrelationPatternWithoutCaptureGroup(t *testing.T) {
	_, err := New(Config{CorrelationPatterns: []string{`pipelines/\d+`}}, "测试用户")
	if err == nil {
		t.Fatal("expected error")
	}
	if !strings.Contains(err.Error(), "捕获组") {
		t.Fatalf("err=%v", err)
	}
}

func TestHeadlineFallsBackWhenFirstLineBlank(t *testing.T) {
	if got := headline("\n\n❌  失败\n更多"); got != "❌ 失败 更多" {
		t.Fatalf("headline=%q", got)
	}
}

func TestRefreshPendingSkipsNonText(t *testing.T) {
	e := testEngine(t)
	now := time.Date(2026, 12, 5, 15, 0, 0, 0, time.Local)
	st := newFake()
	m := msg("p1", false, false, "王杰东", "图片")
	m.Type = "image"
	m.SendTime = now.Add(-time.Hour)
	changed, err := e.RefreshPending(context.Background(), st, "p1", "王杰东", m, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(changed) != 0 || len(st.items) != 0 {
		t.Fatalf("changed=%v items=%v", changed, st.items)
	}
}

func TestResolveOnlyStillCreatesMention(t *testing.T) {
	e := testEngine(t)
	ctx := context.Background()

	// 含化解用词（“通过”）的 @我 消息仍须生成 mention 条目；resolveOnly
	// 只应阻止告警 upsert。
	m := msg("g1", true, false, "李山峰", "@测试用户 审批通过了吗")
	st := newFake()
	if _, err := e.HandleMessage(ctx, st, m); err != nil {
		t.Fatal(err)
	}
	if len(st.items) != 1 {
		t.Fatalf("want exactly 1 mention item, got %d: %v", len(st.items), st.items)
	}
	if _, ok := st.items["mention:"+m.Key]; !ok {
		t.Fatalf("mention item missing: %v", st.items)
	}

	// 纯成功通知仍不得创建告警。
	st2 := newFake()
	if _, err := e.HandleMessage(ctx, st2, msg("g1", true, false, "流水线通知", "✅ success pipelines/1")); err != nil {
		t.Fatal(err)
	}
	if len(st2.items) != 0 {
		t.Fatalf("success notice created items: %v", st2.items)
	}
}

// TestSelfMessageMustNotBeOlderThanItemToResolve 固定 C1：旧消息晚到时不得
// 化解/处理在其之后出现的条目；同一秒仍按「已回复」处理（既有语义）。
func TestSelfMessageMustNotBeOlderThanItemToResolve(t *testing.T) {
	e := testEngine(t)
	st := newFake()
	ctx := context.Background()
	t2 := time.Date(2026, 12, 5, 14, 0, 2, 0, time.Local)
	t1 := t2.Add(-time.Minute)

	mention := msg("g1", true, false, "李山峰", "@测试用户 看下这个")
	mention.Key, mention.SendTime = "m-mention", t2
	if _, err := e.HandleMessage(ctx, st, mention); err != nil {
		t.Fatal(err)
	}
	incoming := msg("p1", false, false, "王杰东", "这个怎么处理")
	incoming.Key, incoming.SendTime = "m-pending-in", t2
	if _, err := e.RefreshPending(ctx, st, "p1", "王杰东", incoming, t2.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}

	// 更早的本人消息（T1）晚到：mention/pending 都必须保持 new。
	oldMentionReply := msg("g1", true, true, "测试用户", "已回")
	oldMentionReply.Key, oldMentionReply.SendTime = "m-self-g1-old", t1
	if _, err := e.HandleMessage(ctx, st, oldMentionReply); err != nil {
		t.Fatal(err)
	}
	oldPendingReply := msg("p1", false, true, "测试用户", "晚点回")
	oldPendingReply.Key, oldPendingReply.SendTime = "m-self-p1-old", t1
	if _, err := e.HandleMessage(ctx, st, oldPendingReply); err != nil {
		t.Fatal(err)
	}
	if got := st.items["mention:m-mention"].State; got != store.StateNew {
		t.Fatalf("older self message resolved mention: state=%s", got)
	}
	if got := st.items["pending:m-pending-in"].State; got != store.StateNew {
		t.Fatalf("older self message closed pending: state=%s", got)
	}

	// 同一秒的本人消息仍视为已回复。
	sameMentionReply := msg("g1", true, true, "测试用户", "处理了")
	sameMentionReply.Key, sameMentionReply.SendTime = "m-self-g1-same", t2
	if _, err := e.HandleMessage(ctx, st, sameMentionReply); err != nil {
		t.Fatal(err)
	}
	samePendingReply := msg("p1", false, true, "测试用户", "回了")
	samePendingReply.Key, samePendingReply.SendTime = "m-self-p1-same", t2
	if _, err := e.HandleMessage(ctx, st, samePendingReply); err != nil {
		t.Fatal(err)
	}
	if got := st.items["mention:m-mention"].State; got != store.StateResolved {
		t.Fatalf("same-second self message did not resolve mention: state=%s", got)
	}
	if got := st.items["pending:m-pending-in"].State; got != store.StateDone {
		t.Fatalf("same-second self message did not close pending: state=%s", got)
	}
}

// TestAlertMergeOrderIndependent 固定 C1：告警归并取真正的最早/最晚时间，
// 摘要只跟随最新消息；按 T3、T1、T2 乱序到达也不得出现 first_seen > last_seen。
func TestAlertMergeOrderIndependent(t *testing.T) {
	e := testEngine(t)
	st := newFake()
	ctx := context.Background()
	t1 := time.Date(2026, 12, 5, 14, 0, 0, 0, time.Local)
	t2, t3 := t1.Add(time.Minute), t1.Add(2*time.Minute)

	for _, m := range []store.Message{
		alertMsg("m3", "流水线通知", "❌ 失败 pipelines/555 最新", t3),
		alertMsg("m1", "流水线通知", "❌ 失败 pipelines/555 最早", t1),
		alertMsg("m2", "流水线通知", "❌ 失败 pipelines/555 中间", t2),
	} {
		if _, err := e.HandleMessage(ctx, st, m); err != nil {
			t.Fatal(err)
		}
	}
	it, ok := st.items["alert:pipeline:555"]
	if !ok {
		t.Fatalf("alert item missing: %v", st.items)
	}
	if it.Count != 3 {
		t.Fatalf("count=%d, want 3", it.Count)
	}
	if !it.FirstSeen.Equal(t1) {
		t.Fatalf("first_seen=%v, want %v", it.FirstSeen, t1)
	}
	if !it.LastSeen.Equal(t3) {
		t.Fatalf("last_seen=%v, want %v", it.LastSeen, t3)
	}
	if it.FirstSeen.After(it.LastSeen) {
		t.Fatalf("first_seen %v after last_seen %v", it.FirstSeen, it.LastSeen)
	}
	if !strings.Contains(it.Snippet, "最新") {
		t.Fatalf("snippet=%q, want 最新", it.Snippet)
	}
	if strings.Contains(it.Snippet, "最早") || strings.Contains(it.Snippet, "中间") {
		t.Fatalf("旧消息覆盖了新摘要: %q", it.Snippet)
	}
}

// TestAlertDoneReopensOnNewMessage 固定 C1 补充项：已处理（done）的告警
// 收到同流水线的新告警消息时重新打开为 new/auto:reopened，并计数。
func TestAlertDoneReopensOnNewMessage(t *testing.T) {
	e := testEngine(t)
	st := newFake()
	ctx := context.Background()
	base := time.Date(2026, 12, 5, 14, 0, 0, 0, time.Local)
	const id = "alert:pipeline:556"

	if _, err := e.HandleMessage(ctx, st, alertMsg("a1", "流水线通知", "❌ 失败 pipelines/556", base)); err != nil {
		t.Fatal(err)
	}
	if ok, err := st.SetItemState(ctx, id, store.StateDone, "user:done", base); err != nil || !ok {
		t.Fatalf("mark done ok=%v err=%v", ok, err)
	}
	if _, err := e.HandleMessage(ctx, st, alertMsg("a2", "流水线通知", "❌ 又失败 pipelines/556", base.Add(time.Minute))); err != nil {
		t.Fatal(err)
	}
	it := st.items[id]
	if it.State != store.StateNew || it.StateReason != "auto:reopened" {
		t.Fatalf("state=%q reason=%q, want new/auto:reopened", it.State, it.StateReason)
	}
	if it.Count != 2 {
		t.Fatalf("count=%d, want 2", it.Count)
	}
}

// TestAlertDoneIgnoresOlderReopenMessage：已处理（done）的告警收到经重试/
// 补拉窗口晚到的更旧同流水线消息时保持 done，不得被打回 new；只有不早于
// 已见最新消息（LastSeen）的新告警才重开。
func TestAlertDoneIgnoresOlderReopenMessage(t *testing.T) {
	e := testEngine(t)
	st := newFake()
	ctx := context.Background()
	base := time.Date(2026, 12, 5, 14, 0, 0, 0, time.Local)
	const id = "alert:pipeline:557"

	if _, err := e.HandleMessage(ctx, st, alertMsg("b1", "流水线通知", "❌ 失败 pipelines/557", base)); err != nil {
		t.Fatal(err)
	}
	if ok, err := st.SetItemState(ctx, id, store.StateDone, "user:done", base); err != nil || !ok {
		t.Fatalf("mark done ok=%v err=%v", ok, err)
	}
	// 更旧的消息晚到：保持 done，但仍计数（不丢消息）。
	if _, err := e.HandleMessage(ctx, st, alertMsg("b0", "流水线通知", "❌ 旧失败 pipelines/557", base.Add(-time.Minute))); err != nil {
		t.Fatal(err)
	}
	it := st.items[id]
	if it.State != store.StateDone || it.StateReason != "user:done" {
		t.Fatalf("older message reopened alert: state=%q reason=%q, want done/user:done", it.State, it.StateReason)
	}
	if it.Count != 2 {
		t.Fatalf("count=%d, want 2 (older message still merged)", it.Count)
	}
	if !it.LastSeen.Equal(base) {
		t.Fatalf("last_seen=%v, want %v", it.LastSeen, base)
	}
	// 新消息 → 重开为 new/auto:reopened。
	if _, err := e.HandleMessage(ctx, st, alertMsg("b2", "流水线通知", "❌ 又失败 pipelines/557", base.Add(time.Minute))); err != nil {
		t.Fatal(err)
	}
	it = st.items[id]
	if it.State != store.StateNew || it.StateReason != "auto:reopened" {
		t.Fatalf("newer message did not reopen: state=%q reason=%q", it.State, it.StateReason)
	}
	if it.Count != 3 {
		t.Fatalf("count=%d, want 3", it.Count)
	}
}

func TestAttentionMuteAndChatScope(t *testing.T) {
	ctx := context.Background()
	cfg := Config{
		AlertPatterns:    []string{"告警"},
		MuteChats:        []string{"^muted"},
		MuteSenders:      []string{"^bot$"},
		MutePatterns:     []string{"忽略"},
		AlertChatAllow:   []string{"^ops"},
		AlertChatDeny:    []string{"^ops-deny"},
		MentionChatAllow: []string{"^ops"},
	}
	e, err := New(cfg, "测试用户")
	if err != nil {
		t.Fatal(err)
	}
	st := newFake()
	cases := []struct {
		name string
		m    store.Message
		want int
	}{
		{"muted chat", msg("muted-1", true, false, "同事", "告警：磁盘"), 0},
		{"muted sender", msg("ops-1", true, false, "bot", "告警：磁盘"), 0},
		{"muted text", msg("ops-1", true, false, "同事", "告警：忽略这条"), 0},
		{"outside allow", msg("other-1", true, false, "同事", "告警：磁盘"), 0},
		{"deny wins", msg("ops-deny", true, false, "同事", "告警：磁盘"), 0},
		{"allowed", msg("ops-2", true, false, "同事", "告警：磁盘"), 1},
	}
	for _, tc := range cases {
		before := len(st.items)
		changed, err := e.HandleMessage(ctx, st, tc.m)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if got := len(changed); got != tc.want {
			t.Fatalf("%s: changed=%d want %d items=%+v", tc.name, got, tc.want, st.items)
		}
		if tc.want == 0 && len(st.items) != before {
			t.Fatalf("%s: unexpected item created", tc.name)
		}
	}

	// @我同样受 mute 与 mention 会话范围约束。
	if changed, _ := e.HandleMessage(ctx, st, msg("other-2", true, false, "同事", "@测试用户 看下")); len(changed) != 0 {
		t.Fatalf("mention outside allow list created: %v", changed)
	}
}

func TestPendingSenderAndTextDeny(t *testing.T) {
	ctx := context.Background()
	e, err := New(Config{
		ClosePatterns: []string{"^收到$"},
		Pending:       PendingRules{SenderDeny: []string{"^noreply$"}, TextDeny: []string{"广告"}},
	}, "测试用户")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.Local)
	mk := func(sender, text string) store.Message {
		return store.Message{Key: "k-" + text, ChatID: "c1", ChatName: "c1",
			Sender: sender, Type: "text", Text: text, SendTime: now.Add(-time.Hour)}
	}
	for _, tc := range []struct {
		name string
		last store.Message
	}{
		{"sender", mk("noreply", "请确认")},
		{"text", mk("同事", "这是广告")},
		{"close", mk("同事", "收到")},
		{"mine", func() store.Message { m := mk("我", "请确认"); m.SenderIsMe = true; return m }()},
	} {
		st := newFake()
		changed, err := e.RefreshPending(ctx, st, "c1", "c1", tc.last, now)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if len(changed) != 0 {
			t.Fatalf("%s: should not create pending: %v", tc.name, changed)
		}
	}
	st := newFake()
	changed, err := e.RefreshPending(ctx, st, "c1", "c1", mk("同事", "请确认上线时间"), now)
	if err != nil || len(changed) != 1 {
		t.Fatalf("normal pending changed=%v err=%v", changed, err)
	}
}

func TestActivityFilter(t *testing.T) {
	e, err := New(Config{
		Activity: ActivityRules{
			ExcludeChats:    []string{"^alert-group$"},
			ExcludeSenders:  []string{"^bot$"},
			ExcludePatterns: []string{"心跳"},
		},
	}, "测试用户")
	if err != nil {
		t.Fatal(err)
	}
	if !e.HasActivityFilter() {
		t.Fatal("HasActivityFilter=false")
	}
	msgs := []store.Message{
		{Key: "1", ChatID: "alert-group", ChatName: "告警群", Sender: "甲", Text: "正常"},
		{Key: "2", ChatID: "chat", ChatName: "产品群", Sender: "bot", Text: "正常"},
		{Key: "3", ChatID: "chat", ChatName: "产品群", Sender: "甲", Text: "心跳"},
		{Key: "4", ChatID: "chat", ChatName: "产品群", Sender: "甲", Text: "有效消息"},
	}
	got := e.FilterActivity(msgs)
	if len(got) != 1 || got[0].Key != "4" {
		t.Fatalf("filtered=%+v", got)
	}
	// 不修改输入切片。
	if len(msgs) != 4 {
		t.Fatalf("input mutated: %d", len(msgs))
	}
}

func TestInvalidFilterRegex(t *testing.T) {
	if _, err := New(Config{MuteChats: []string{"["}}, "测试用户"); err == nil ||
		!strings.Contains(err.Error(), "mute_chats") {
		t.Fatalf("invalid regex err=%v", err)
	}
}

func TestExampleRulesLoad(t *testing.T) {
	files, err := filepath.Glob(filepath.Join("..", "..", "examples", "rules", "*.yaml"))
	if err != nil || len(files) == 0 {
		t.Fatalf("example rules not found: %v %v", files, err)
	}
	for _, f := range files {
		if _, err := Load(f, "测试用户"); err != nil {
			t.Fatalf("%s: %v", f, err)
		}
	}
}

func TestPresetsAreValid(t *testing.T) {
	presets := Presets()
	if len(presets) != 3 {
		t.Fatalf("presets=%+v", presets)
	}
	dir := t.TempDir()
	for _, p := range presets {
		if p.ID == "" || p.Title == "" || p.Content == "" {
			t.Fatalf("incomplete preset=%+v", p)
		}
		path := filepath.Join(dir, p.ID+".yaml")
		if err := os.WriteFile(path, []byte(p.Content), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := Load(path, "测试用户"); err != nil {
			t.Fatalf("preset %s: %v", p.ID, err)
		}
	}
}

func TestFormPreservesAdvancedConfig(t *testing.T) {
	cfg := Config{
		AlertPatterns: []string{"告警"}, ResolvePatterns: []string{"恢复"},
		ClosePatterns: []string{"^收到$"}, MaxAge: "48h",
		CorrelationPatterns: []string{"release/(\\d+)"}, CorrelationPrefix: "release:",
		MuteChats:         []string{"^噪音"},
		FollowChats:       []string{"^重要群$"},
		FollowChatMembers: []FollowMemberRule{{Chat: "^客户群$", Members: []string{"王总"}}},
		FollowApps:        []string{"流水线机器人"},
	}
	form := FormFromConfig(cfg)
	if len(form.FollowChats) != 1 || len(form.FollowChatMembers) != 1 || len(form.FollowApps) != 1 {
		t.Fatalf("follow form fields missing: %+v", form)
	}
	form.FollowChatMembers = []FollowMemberRule{{Chat: "^客户群$", Members: []string{"李总"}}}
	form.AlertPatterns = []string{"失败"}
	form.Activity.ExcludePatterns = []string{"^心跳"}
	form.Apply(&cfg)
	if len(cfg.AlertPatterns) != 1 || cfg.AlertPatterns[0] != "失败" {
		t.Fatalf("form field not applied: %+v", cfg.AlertPatterns)
	}
	if cfg.MaxAge != "48h" || len(cfg.CorrelationPatterns) != 1 ||
		len(cfg.ResolvePatterns) != 1 || len(cfg.ClosePatterns) != 1 {
		t.Fatalf("advanced fields lost: %+v", cfg)
	}
	if len(cfg.Activity.ExcludePatterns) != 1 || cfg.Activity.ExcludePatterns[0] != "^心跳" {
		t.Fatalf("nested form field: %+v", cfg.Activity)
	}
	if len(cfg.FollowChatMembers) != 1 || cfg.FollowChatMembers[0].Members[0] != "李总" ||
		len(cfg.FollowApps) != 1 || cfg.FollowApps[0] != "流水线机器人" {
		t.Fatalf("follow form fields: %+v apps=%v", cfg.FollowChatMembers, cfg.FollowApps)
	}
	b, err := MarshalConfig(cfg)
	if err != nil || !strings.Contains(string(b), "max_age: 48h") {
		t.Fatalf("marshal=%s err=%v", b, err)
	}
}

func TestFollowSendersChatsAndMembers(t *testing.T) {
	cfg, err := defaultConfig()
	if err != nil {
		t.Fatal(err)
	}
	cfg.FollowSenders = []string{"李总"}
	cfg.FollowChats = []string{"重要群"}
	cfg.FollowChatMembers = []FollowMemberRule{{Chat: "客户群", Members: []string{"王总"}}}
	e, err := New(cfg, "测试用户")
	if err != nil {
		t.Fatal(err)
	}
	st := newFake()
	ctx := context.Background()

	m := msg("g1", true, false, "李总", "普通聊天内容")
	m.ChatName = "普通群"
	m.Key = "follow-sender"
	if _, err := e.HandleMessage(ctx, st, m); err != nil {
		t.Fatal(err)
	}
	it := st.items["follow:follow-sender"]
	if it.Kind != "follow" || it.State != store.StateNew || !strings.Contains(it.Title, "李总") {
		t.Fatalf("sender follow item=%+v", it)
	}

	m = msg("g2", true, false, "路人", "群里的普通发言")
	m.ChatName = "重要群"
	m.Key = "follow-chat"
	if _, err := e.HandleMessage(ctx, st, m); err != nil {
		t.Fatal(err)
	}
	if _, ok := st.items["follow:follow-chat"]; !ok {
		t.Fatal("follow_chats should create follow item")
	}

	m = msg("g3", true, false, "王总", "客户群里的发言")
	m.ChatName = "客户群"
	m.Key = "follow-member"
	if _, err := e.HandleMessage(ctx, st, m); err != nil {
		t.Fatal(err)
	}
	if _, ok := st.items["follow:follow-member"]; !ok {
		t.Fatal("follow_chat_members should create follow item")
	}
	m.Key = "follow-member-other"
	m.Sender = "路人甲"
	if _, err := e.HandleMessage(ctx, st, m); err != nil {
		t.Fatal(err)
	}
	if _, ok := st.items["follow:follow-member-other"]; ok {
		t.Fatal("non-followed member should not create follow item")
	}

	// 已由告警规则命中的消息不重复创建 follow。
	m = msg("g1", true, false, "李总", "❌ 失败 部署")
	m.ChatName = "普通群"
	m.Key = "follow-alert"
	if _, err := e.HandleMessage(ctx, st, m); err != nil {
		t.Fatal(err)
	}
	if _, ok := st.items["follow:follow-alert"]; ok {
		t.Fatal("alert message should not also create follow item")
	}

	// 本人回复后 follow 条目完成。
	self := msg("g3", true, true, "测试用户", "收到")
	self.ChatName = "客户群"
	self.Key = "follow-self"
	self.SendTime = m.SendTime.Add(time.Minute)
	if _, err := e.HandleMessage(ctx, st, self); err != nil {
		t.Fatal(err)
	}
	if st.items["follow:follow-member"].State != store.StateDone {
		t.Fatalf("follow item state=%s, want done", st.items["follow:follow-member"].State)
	}
}

func TestFollowAppsCreateAppItems(t *testing.T) {
	cfg, err := defaultConfig()
	if err != nil {
		t.Fatal(err)
	}
	cfg.FollowApps = []string{"流水线机器人"}
	e, err := New(cfg, "测试用户")
	if err != nil {
		t.Fatal(err)
	}
	st := newFake()
	ctx := context.Background()
	m := msg("g1", true, false, "流水线机器人", "构建完成，耗时 2 分钟")
	m.ChatName = "构建通知"
	m.Key = "app-1"
	if _, err := e.HandleMessage(ctx, st, m); err != nil {
		t.Fatal(err)
	}
	it := st.items["app:app-1"]
	if it.Kind != "app" || !strings.Contains(it.Title, "流水线机器人") {
		t.Fatalf("app item=%+v", it)
	}

	// 关注应用的消息即使命中告警词，也只生成 app 条目，不再生成 alert。
	m = msg("g1", true, false, "流水线机器人", "❌ 失败 部署")
	m.ChatName = "构建通知"
	m.Key = "app-alert"
	if _, err := e.HandleMessage(ctx, st, m); err != nil {
		t.Fatal(err)
	}
	if _, ok := st.items["app:app-alert"]; !ok {
		t.Fatal("app message should create app item")
	}
	if len(st.items) != 2 {
		t.Fatalf("unexpected duplicate items: %+v", st.items)
	}

	// 本人回复后 app 条目完成。
	self := msg("g1", true, true, "测试用户", "收到")
	self.ChatName = "构建通知"
	self.Key = "app-self"
	self.SendTime = m.SendTime.Add(time.Minute)
	if _, err := e.HandleMessage(ctx, st, self); err != nil {
		t.Fatal(err)
	}
	if st.items["app:app-1"].State != store.StateDone {
		t.Fatalf("app state=%s", st.items["app:app-1"].State)
	}
}
