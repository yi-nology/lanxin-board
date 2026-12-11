package store

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/oekit/gormx/migrate"
)

func newStore(t *testing.T) *Store {
	t.Helper()
	st, err := Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Migrate(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close(context.Background()) })
	return st
}

func TestMigrateIdempotent(t *testing.T) {
	st := newStore(t)
	if err := st.Migrate(context.Background()); err != nil {
		t.Fatalf("second migrate should be a no-op, got %v", err)
	}
}

// TestMigrateV2FreshSchema 验证全新库一次跑完 V1+V2：三列存在、默认值正确，
// 且 LLM 字段可读写。
func TestMigrateV2FreshSchema(t *testing.T) {
	st := newStore(t)
	ctx := context.Background()
	for _, col := range []string{"llm_verdict", "llm_reason", "llm_suggestions"} {
		if !st.db.Migrator().HasColumn(&Item{}, col) {
			t.Fatalf("fresh schema missing column %s", col)
		}
	}
	now := time.Now()
	it := Item{
		ID: "pending:v2", Kind: "pending", ChatID: "c1", State: StateNew,
		FirstSeen: now, LastSeen: now,
		LLMVerdict: "needs_reply", LLMReason: "对方在等确认",
		LLMSuggestions: []string{"收到，我看下", "稍后回复你"},
	}
	if err := st.UpsertItem(ctx, it); err != nil {
		t.Fatal(err)
	}
	got, err := st.GetItem(ctx, it.ID)
	if err != nil || got == nil {
		t.Fatalf("get=%+v err=%v", got, err)
	}
	if got.LLMVerdict != it.LLMVerdict || got.LLMReason != it.LLMReason {
		t.Fatalf("verdict/reason=%q/%q", got.LLMVerdict, got.LLMReason)
	}
	if len(got.LLMSuggestions) != 2 || got.LLMSuggestions[0] != "收到，我看下" {
		t.Fatalf("suggestions=%v", got.LLMSuggestions)
	}
}

// TestMigrateUpgradesV1Database 模拟线上 V1 库升级：只执行 V1 建表并写入
// 一条旧数据，再调用 Migrate；旧行不得丢失，新列按默认值补齐，随后可写。
func TestMigrateUpgradesV1Database(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "v1.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close(context.Background()) })
	ctx := context.Background()

	stmts, err := migrate.SplitStatements(initSQL)
	if err != nil {
		t.Fatal(err)
	}
	for _, stmt := range stmts {
		if strings.TrimSpace(stmt) == "" {
			continue
		}
		if err := st.db.WithContext(ctx).Exec(stmt).Error; err != nil {
			t.Fatalf("执行 V1: %v", err)
		}
	}
	now := time.Now()
	if err := st.db.WithContext(ctx).Exec(
		`INSERT INTO items (id, kind, chat_id, chat_name, is_group, title, snippet,
		 severity, correlation_key, count, first_seen, last_seen, state, state_reason,
		 msg_keys, updated_at) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		"pending:legacy", "pending", "c1", "王杰东", 0, "旧标题", "旧正文",
		"normal", "", 1, now, now, StateNew, "", `["m1"]`, now,
	).Error; err != nil {
		t.Fatalf("插入 V1 行: %v", err)
	}

	if err := st.Migrate(ctx); err != nil {
		t.Fatalf("升级 V1 库失败: %v", err)
	}
	if err := st.Migrate(ctx); err != nil {
		t.Fatalf("重复 Migrate 应幂等: %v", err)
	}

	got, err := st.GetItem(ctx, "pending:legacy")
	if err != nil || got == nil {
		t.Fatalf("升级后丢失旧行: %+v err=%v", got, err)
	}
	if got.Title != "旧标题" || got.ChatName != "王杰东" || got.State != StateNew {
		t.Fatalf("升级改动了旧数据: %+v", got)
	}
	if got.LLMVerdict != "" || got.LLMReason != "" || len(got.LLMSuggestions) != 0 {
		t.Fatalf("新列默认值异常: %+v", got)
	}
	var rawSuggestions string
	if err := st.db.WithContext(ctx).Raw(
		`SELECT llm_suggestions FROM items WHERE id = ?`, "pending:legacy").Scan(&rawSuggestions).Error; err != nil {
		t.Fatal(err)
	}
	if rawSuggestions != "[]" {
		t.Fatalf("llm_suggestions default=%q, want []", rawSuggestions)
	}

	// 升级后 Upsert 走全字段 Save：nil 建议归一为 []，其他字段保持。
	got.LLMVerdict = "fyi"
	got.LLMReason = "知会即可"
	if err := st.UpsertItem(ctx, *got); err != nil {
		t.Fatal(err)
	}
	after, _ := st.GetItem(ctx, got.ID)
	if after.LLMVerdict != "fyi" || after.LLMReason != "知会即可" || after.Title != "旧标题" {
		t.Fatalf("升级后写入异常: %+v", after)
	}
}

func TestInsertMessagesDedup(t *testing.T) {
	st := newStore(t)
	ctx := context.Background()
	now := time.Now()
	msgs := []Message{
		{Key: "k1", ChatID: "c1", ChatName: "甲", Sender: "乙", SendTime: now, Type: "text", Text: "hi", CreatedAt: now},
		{Key: "k2", ChatID: "c1", ChatName: "甲", Sender: "乙", SendTime: now, Type: "text", Text: "yo", CreatedAt: now},
	}
	n, err := st.InsertMessages(ctx, msgs)
	if err != nil || n != 2 {
		t.Fatalf("insert n=%d err=%v", n, err)
	}
	if n, err = st.InsertMessages(ctx, msgs); err != nil || n != 0 {
		t.Fatalf("dedupe n=%d err=%v", n, err)
	}
}

func TestItemLifecycle(t *testing.T) {
	st := newStore(t)
	ctx := context.Background()
	now := time.Now()
	it := Item{ID: "alert:pipeline:1", Kind: "alert", ChatID: "g1", Title: "t", Snippet: "s",
		Severity: "high", CorrelationKey: "pipeline:1", Count: 1,
		FirstSeen: now, LastSeen: now, State: "new", MsgKeys: []string{"m1"}}
	if err := st.UpsertItem(ctx, it); err != nil {
		t.Fatal(err)
	}
	got, err := st.GetItem(ctx, it.ID)
	if err != nil || got == nil || got.Count != 1 || len(got.MsgKeys) != 1 {
		t.Fatalf("get=%+v err=%v", got, err)
	}
	it.Count = 2
	it.MsgKeys = append(it.MsgKeys, "m2")
	if err := st.UpsertItem(ctx, it); err != nil {
		t.Fatal(err)
	}
	got, _ = st.GetItem(ctx, it.ID)
	if got.Count != 2 || len(got.MsgKeys) != 2 {
		t.Fatalf("upsert lost fields: %+v", got)
	}
	ok, err := st.SetItemState(ctx, it.ID, "resolved", "auto:resolved", now)
	if err != nil || !ok {
		t.Fatalf("set state ok=%v err=%v", ok, err)
	}
	items, err := st.ListItems(ctx, "alert", "resolved", 10)
	if err != nil || len(items) != 1 {
		t.Fatalf("list=%d err=%v", len(items), err)
	}
	if missing, _ := st.GetItem(ctx, "nope"); missing != nil {
		t.Fatal("missing item should be nil,nil")
	}
}

func TestCountItemsByKindCoversAllKinds(t *testing.T) {
	st := newStore(t)
	ctx := context.Background()
	now := time.Now()
	seed := []Item{
		{ID: "alert:a1", Kind: "alert", ChatID: "c1", State: StateNew, FirstSeen: now, LastSeen: now},
		{ID: "alert:a2", Kind: "alert", ChatID: "c2", State: StateNew, FirstSeen: now, LastSeen: now},
		{ID: "mention:m1", Kind: "mention", ChatID: "c1", State: StateNew, FirstSeen: now, LastSeen: now},
		{ID: "pending:p1", Kind: "pending", ChatID: "c3", State: StateNew, FirstSeen: now, LastSeen: now},
		{ID: "alert:a-done", Kind: "alert", ChatID: "c1", State: StateDone, FirstSeen: now, LastSeen: now},
	}
	for _, it := range seed {
		if err := st.UpsertItem(ctx, it); err != nil {
			t.Fatal(err)
		}
	}
	got, err := st.CountItemsByKind(ctx, StateNew)
	if err != nil {
		t.Fatal(err)
	}
	if got["alert"] != 2 || got["mention"] != 1 || got["pending"] != 1 || got["follow"] != 0 || got["app"] != 0 {
		t.Fatalf("byKind=%v", got)
	}
	if _, err := st.CountItemsByKind(ctx, ""); err != nil {
		t.Fatalf("no-state filter: %v", err)
	}
}

func TestParseAddColumn(t *testing.T) {
	cases := []struct {
		stmt   string
		table  string
		col    string
		wantOK bool
	}{
		{"ALTER TABLE items ADD COLUMN llm_verdict TEXT NOT NULL DEFAULT ''", "items", "llm_verdict", true},
		{`ALTER TABLE "items" ADD COLUMN "llm_reason" TEXT`, "items", "llm_reason", true},
		{"CREATE INDEX idx_a ON items(kind)", "", "", false},
		{"UPDATE items SET kind='x'", "", "", false},
	}
	for _, tc := range cases {
		tb, col, ok := parseAddColumn(tc.stmt)
		if ok != tc.wantOK || (ok && (tb != tc.table || col != tc.col)) {
			t.Fatalf("parse(%q) = (%q,%q,%v), want (%q,%q,%v)", tc.stmt, tb, col, ok, tc.table, tc.col, tc.wantOK)
		}
	}
}

func TestColumnExistsAfterMigrate(t *testing.T) {
	st := newStore(t)
	ctx := context.Background()
	if err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if ok, err := columnExists(st.DB().WithContext(ctx), "items", "llm_verdict"); err != nil || !ok {
		t.Fatalf("llm_verdict exists=%v err=%v", ok, err)
	}
	if ok, err := columnExists(st.DB().WithContext(ctx), "items", "no_such_col"); err != nil || ok {
		t.Fatalf("missing col exists=%v err=%v", ok, err)
	}
}

func TestListItemsPageOffset(t *testing.T) {
	st := newStore(t)
	ctx := context.Background()
	now := time.Now()
	for i := 0; i < 3; i++ {
		it := Item{ID: fmt.Sprintf("alert:p%d", i), Kind: "alert", ChatID: "c1", State: StateNew,
			FirstSeen: now.Add(-time.Duration(i) * time.Minute), LastSeen: now.Add(-time.Duration(i) * time.Minute)}
		if err := st.UpsertItem(ctx, it); err != nil {
			t.Fatal(err)
		}
	}
	first, err := st.ListItemsPage(ctx, "alert", StateNew, 2, 0)
	if err != nil || len(first) != 2 {
		t.Fatalf("first page len=%d err=%v", len(first), err)
	}
	second, err := st.ListItemsPage(ctx, "alert", StateNew, 2, 2)
	if err != nil || len(second) != 1 {
		t.Fatalf("second page len=%d err=%v", len(second), err)
	}
	if first[0].ID == second[0].ID || first[1].ID == second[0].ID {
		t.Fatalf("pages overlap: %v / %v", first, second)
	}
}

func TestOpenItemsForChatKinds(t *testing.T) {
	st := newStore(t)
	ctx := context.Background()
	now := time.Now()
	seed := []Item{
		{ID: "pending:c1:new", Kind: "pending", ChatID: "c1", State: StateNew, FirstSeen: now, LastSeen: now},
		{ID: "mention:c1:new", Kind: "mention", ChatID: "c1", State: StateNew, FirstSeen: now, LastSeen: now},
		{ID: "alert:c1:new", Kind: "alert", ChatID: "c1", State: StateNew, FirstSeen: now, LastSeen: now},
		{ID: "pending:c1:done", Kind: "pending", ChatID: "c1", State: StateDone, FirstSeen: now, LastSeen: now},
		{ID: "pending:c2:new", Kind: "pending", ChatID: "c2", State: StateNew, FirstSeen: now, LastSeen: now},
		{ID: "mention:c2:new", Kind: "mention", ChatID: "c2", State: StateNew, FirstSeen: now, LastSeen: now},
	}
	for _, it := range seed {
		if err := st.UpsertItem(ctx, it); err != nil {
			t.Fatal(err)
		}
	}
	got, err := st.OpenItemsForChatKinds(ctx, "c1", []string{"pending", "mention"})
	if err != nil {
		t.Fatal(err)
	}
	ids := make(map[string]bool, len(got))
	for _, it := range got {
		ids[it.ID] = true
	}
	if len(got) != 2 || !ids["pending:c1:new"] || !ids["mention:c1:new"] {
		t.Fatalf("got %d rows: %+v", len(got), got)
	}
}

func TestListPendingBefore(t *testing.T) {
	st := newStore(t)
	ctx := context.Background()
	now := time.Now().Truncate(time.Second)
	cutoff := now.Add(-time.Hour)
	seed := []Item{
		{ID: "pending:old1", Kind: "pending", ChatID: "c1", State: StateNew,
			FirstSeen: now.Add(-4 * time.Hour), LastSeen: now.Add(-3 * time.Hour)},
		{ID: "pending:old2", Kind: "pending", ChatID: "c1", State: StateNew,
			FirstSeen: now.Add(-3 * time.Hour), LastSeen: now.Add(-2 * time.Hour)},
		{ID: "pending:old3", Kind: "pending", ChatID: "c1", State: StateNew,
			FirstSeen: now.Add(-2 * time.Hour), LastSeen: now.Add(-90 * time.Minute)},
		{ID: "pending:fresh", Kind: "pending", ChatID: "c1", State: StateNew,
			FirstSeen: now, LastSeen: now.Add(-30 * time.Minute)},
		{ID: "alert:old", Kind: "alert", ChatID: "c1", State: StateNew,
			FirstSeen: now.Add(-3 * time.Hour), LastSeen: now.Add(-2 * time.Hour)},
		{ID: "pending:done", Kind: "pending", ChatID: "c1", State: StateDone,
			FirstSeen: now.Add(-3 * time.Hour), LastSeen: now.Add(-2 * time.Hour)},
	}
	for _, it := range seed {
		if err := st.UpsertItem(ctx, it); err != nil {
			t.Fatal(err)
		}
	}
	got, err := st.ListPendingBefore(ctx, cutoff, 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("limit not honored: %d rows: %+v", len(got), got)
	}
	if got[0].ID != "pending:old1" || got[1].ID != "pending:old2" {
		t.Fatalf("unexpected rows/order: %+v", got)
	}
	all, err := st.ListPendingBefore(ctx, cutoff, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 3 {
		t.Fatalf("got %d rows: %+v", len(all), all)
	}
	for _, it := range all {
		if it.Kind != "pending" || it.State != StateNew || !it.LastSeen.Before(cutoff) {
			t.Fatalf("unexpected row: %+v", it)
		}
	}
}

// TestCountItemsNotCappedByListLimit 固定「计数不得随列表分页冻结」：写入
// 超过 500 条 new 条目后，ListItems 仍只返回 500 条页面切片，而 CountItems
// 必须返回真实总数（COUNT(*) 下推）。
func TestCountItemsNotCappedByListLimit(t *testing.T) {
	st := newStore(t)
	ctx := context.Background()
	now := time.Now()
	const total = 620
	for i := 0; i < total; i++ {
		it := Item{
			ID: fmt.Sprintf("pending:%04d", i), Kind: "pending", ChatID: "c1",
			State: StateNew, FirstSeen: now, LastSeen: now.Add(time.Duration(i) * time.Second),
		}
		if err := st.UpsertItem(ctx, it); err != nil {
			t.Fatal(err)
		}
	}
	// 过滤条件必须生效：不同 kind/state 不计入。
	if err := st.UpsertItem(ctx, Item{
		ID: "alert:a1", Kind: "alert", ChatID: "c1", State: StateNew,
		FirstSeen: now, LastSeen: now,
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.UpsertItem(ctx, Item{
		ID: "pending:done", Kind: "pending", ChatID: "c1", State: StateDone,
		FirstSeen: now, LastSeen: now,
	}); err != nil {
		t.Fatal(err)
	}

	n, err := st.CountItems(ctx, "pending", StateNew)
	if err != nil {
		t.Fatal(err)
	}
	if n != total {
		t.Fatalf("CountItems(pending,new)=%d, want %d（不得被 500 上限截断）", n, total)
	}
	all, err := st.CountItems(ctx, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if all != total+2 {
		t.Fatalf("CountItems(全部)=%d, want %d", all, total+2)
	}

	list, err := st.ListItems(ctx, "pending", StateNew, 500)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 500 {
		t.Fatalf("ListItems=%d, want 500 页面切片", len(list))
	}
}

// seedSearchMessages 写入固定时间/正文的合成消息；时间基准取整秒，
// since 边界比较不受纳秒误差影响。
func seedSearchMessages(t *testing.T, st *Store, now time.Time) {
	t.Helper()
	msgs := []Message{
		{Key: "m1", ChatID: "c1", ChatName: "运维群", Sender: "甲", SendTime: now.Add(-1 * time.Hour), Type: "text", Text: "生产环境告警：磁盘不足", CreatedAt: now},
		{Key: "m2", ChatID: "c1", ChatName: "运维群", Sender: "乙", SendTime: now.Add(-2 * time.Hour), Type: "text", Text: "Deploy FAILED on node-1", CreatedAt: now},
		{Key: "m3", ChatID: "c2", ChatName: "产品群", Sender: "丙", SendTime: now.Add(-3 * time.Hour), Type: "text", Text: "进度 100% 完成", CreatedAt: now},
		{Key: "m4", ChatID: "c2", ChatName: "产品群", Sender: "丁", SendTime: now.Add(-4 * time.Hour), Type: "text", Text: "字段 a_b 与 axb 是两回事", CreatedAt: now},
		{Key: "m5", ChatID: "c3", ChatName: "旧群", Sender: "戊", SendTime: now.AddDate(0, 0, -10), Type: "text", Text: "十天前的告警", CreatedAt: now},
	}
	if _, err := st.InsertMessages(context.Background(), msgs); err != nil {
		t.Fatal(err)
	}
}

func TestSearchMessagesMatchAndNoMatch(t *testing.T) {
	st := newStore(t)
	ctx := context.Background()
	now := time.Now().Truncate(time.Second)
	seedSearchMessages(t, st, now)

	got, err := st.SearchMessages(ctx, "告警", now.AddDate(0, 0, -7), 50)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Key != "m1" {
		t.Fatalf("匹配结果=%+v，期望仅 m1", keys(got))
	}
	if empty, err := st.SearchMessages(ctx, "不存在的关键词", now.AddDate(0, 0, -7), 50); err != nil || len(empty) != 0 {
		t.Fatalf("无匹配应返回空: n=%d err=%v", len(empty), err)
	}
	// 空 query 由 service 校验；store 直接返回 nil,nil。
	if nilRes, err := st.SearchMessages(ctx, "   ", now, 50); err != nil || nilRes != nil {
		t.Fatalf("空 query 应返回 nil,nil: %v %v", nilRes, err)
	}
}

func TestSearchMessagesASCIIInsensitive(t *testing.T) {
	st := newStore(t)
	ctx := context.Background()
	now := time.Now().Truncate(time.Second)
	seedSearchMessages(t, st, now)

	for _, q := range []string{"deploy failed", "DEPLOY FAILED", "FaIlEd"} {
		got, err := st.SearchMessages(ctx, q, now.AddDate(0, 0, -7), 50)
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != 1 || got[0].Key != "m2" {
			t.Fatalf("q=%q 结果=%v，期望仅 m2", q, keys(got))
		}
	}
}

// TestSearchMessagesWildcardsLiteral 固定 instr 语义：% 和 _ 都是普通字符，
// 不能像 LIKE 那样把整库都匹配出来。
func TestSearchMessagesWildcardsLiteral(t *testing.T) {
	st := newStore(t)
	ctx := context.Background()
	now := time.Now().Truncate(time.Second)
	seedSearchMessages(t, st, now)

	got, err := st.SearchMessages(ctx, "%", now.AddDate(0, 0, -7), 50)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Key != "m3" {
		t.Fatalf("%% 应只匹配含字面 %% 的 m3: %v", keys(got))
	}
	got, err = st.SearchMessages(ctx, "a_b", now.AddDate(0, 0, -7), 50)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Key != "m4" {
		t.Fatalf("_ 应只匹配字面 a_b（不得把 axb 当成通配）: %v", keys(got))
	}
	got, err = st.SearchMessages(ctx, "a_b 与 axb", now.AddDate(0, 0, -7), 50)
	if err != nil || len(got) != 1 || got[0].Key != "m4" {
		t.Fatalf("组合查询=%v err=%v", keys(got), err)
	}
}

func TestSearchMessagesSinceCutoffAndOrder(t *testing.T) {
	st := newStore(t)
	ctx := context.Background()
	now := time.Now().Truncate(time.Second)
	seedSearchMessages(t, st, now)

	// 7 天窗口排除 10 天前的 m5；30 天窗口包含它。
	got, err := st.SearchMessages(ctx, "告警", now.AddDate(0, 0, -30), 50)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Key != "m1" || got[1].Key != "m5" {
		t.Fatalf("30 天窗口/倒序=%v，期望 [m1 m5]", keys(got))
	}
	// 严格晚于 since 的才会出现：since 取 m1 时间点之后 1 秒，m1 被排除。
	got, err = st.SearchMessages(ctx, "告警", now.Add(-1*time.Hour+time.Second), 50)
	if err != nil || len(got) != 0 {
		t.Fatalf("since 边界未生效: %v err=%v", keys(got), err)
	}
}

func TestSearchMessagesLimitClamp(t *testing.T) {
	st := newStore(t)
	ctx := context.Background()
	now := time.Now().Truncate(time.Second)
	seedSearchMessages(t, st, now)

	// 正文里没有“群”字：搜索只针对 messages.text，不搜会话名。
	got, err := st.SearchMessages(ctx, "运维群", now.AddDate(0, 0, -7), 50)
	if err != nil || len(got) != 0 {
		t.Fatalf("搜索不应命中会话名: %v err=%v", keys(got), err)
	}
	// “告警”在 30 天窗口内命中 m1/m5；limit=1 只返回最新一条。
	got, err = st.SearchMessages(ctx, "告警", now.AddDate(0, 0, -30), 1)
	if err != nil || len(got) != 1 || got[0].Key != "m1" {
		t.Fatalf("limit=1 结果=%v err=%v", keys(got), err)
	}
	// limit<=0 夹到 1，而不是返回全量。
	got, err = st.SearchMessages(ctx, "告警", now.AddDate(0, 0, -30), 0)
	if err != nil || len(got) != 1 || got[0].Key != "m1" {
		t.Fatalf("limit=0 应夹到 1: %v err=%v", keys(got), err)
	}
	// limit > 200 夹到 200：这里只有少量数据，只验证不报错且全量返回。
	got, err = st.SearchMessages(ctx, "告警", now.AddDate(0, 0, -30), 999)
	if err != nil || len(got) != 2 {
		t.Fatalf("limit=999 结果=%v err=%v", keys(got), err)
	}
}

func keys(msgs []Message) []string {
	out := make([]string, 0, len(msgs))
	for _, m := range msgs {
		out = append(out, m.Key)
	}
	return out
}

func TestMetaAndPrune(t *testing.T) {
	st := newStore(t)
	ctx := context.Background()
	if err := st.MetaSet(ctx, "cursor", "x"); err != nil {
		t.Fatal(err)
	}
	if v, err := st.MetaGet(ctx, "cursor"); err != nil || v != "x" {
		t.Fatalf("meta=%q err=%v", v, err)
	}
	old := time.Now().AddDate(0, 0, -40)
	msgs := []Message{{Key: "old", ChatID: "c", SendTime: old, Text: "x", CreatedAt: old}}
	if _, err := st.InsertMessages(ctx, msgs); err != nil {
		t.Fatal(err)
	}
	n, err := st.PruneMessages(ctx, time.Now().AddDate(0, 0, -30))
	if err != nil || n != 1 {
		t.Fatalf("prune n=%d err=%v", n, err)
	}
}

func TestDigestSaveAndGet(t *testing.T) {
	st := newStore(t)
	ctx := context.Background()
	now := time.Now().Truncate(time.Second)

	if got, err := st.GetDigest(ctx, "missing"); err != nil || got != nil {
		t.Fatalf("missing digest=%+v err=%v", got, err)
	}
	d := Digest{ID: "key-1", ScopeHash: "key-1", Model: "m1", Content: "## 第一版", CreatedAt: now}
	if err := st.SaveDigest(ctx, d); err != nil {
		t.Fatal(err)
	}
	got, err := st.GetDigest(ctx, d.ID)
	if err != nil || got == nil {
		t.Fatalf("get=%+v err=%v", got, err)
	}
	if got.Content != d.Content || got.Model != d.Model || got.ScopeHash != d.ScopeHash || !got.CreatedAt.Equal(now) {
		t.Fatalf("digest=%+v", got)
	}

	// 同一 id 覆盖：重新生成日报时按主键更新，而不是插入第二行。
	d.Content = "## 第二版"
	d.CreatedAt = now.Add(time.Minute)
	if err := st.SaveDigest(ctx, d); err != nil {
		t.Fatal(err)
	}
	got, _ = st.GetDigest(ctx, d.ID)
	if got.Content != "## 第二版" {
		t.Fatalf("content=%q", got.Content)
	}
	var count int64
	if err := st.db.WithContext(ctx).Model(&Digest{}).Where("id = ?", d.ID).Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("digest rows=%d", count)
	}
}

func TestLatestDigestEmptyAndOrdering(t *testing.T) {
	st := newStore(t)
	ctx := context.Background()

	// 从未生成日报：nil, nil（不当作错误）。
	got, err := st.LatestDigest(ctx)
	if err != nil || got != nil {
		t.Fatalf("empty latest=%+v err=%v", got, err)
	}

	now := time.Now().Truncate(time.Second)
	// 故意先写旧的后写新的，验证不是按插入顺序返回最后一行。
	if err := st.SaveDigest(ctx, Digest{
		ID: "old", ScopeHash: "old", Model: "m-old", Content: "## 旧日报",
		CreatedAt: now.Add(-2 * time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.SaveDigest(ctx, Digest{
		ID: "new", ScopeHash: "new", Model: "m-new", Content: "## 新日报",
		CreatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}

	got, err = st.LatestDigest(ctx)
	if err != nil || got == nil {
		t.Fatalf("latest=%+v err=%v", got, err)
	}
	if got.ID != "new" || got.Content != "## 新日报" || got.Model != "m-new" {
		t.Fatalf("latest=%+v", got)
	}
	if !got.CreatedAt.Equal(now) {
		t.Fatalf("created_at=%v want %v", got.CreatedAt, now)
	}
}

func TestRecentChatsAndChatMessages(t *testing.T) {
	st := newStore(t)
	ctx := context.Background()
	now := time.Now().Truncate(time.Second)
	seedSearchMessages(t, st, now)

	chats, err := st.RecentChats(ctx, now.AddDate(0, 0, -7), 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(chats) != 2 {
		t.Fatalf("chats=%+v, want 2（c3 在 7 天前之外）", chats)
	}
	if chats[0].ChatID != "c1" || chats[0].MessageCount != 2 || chats[0].ChatName != "运维群" {
		t.Fatalf("first chat=%+v", chats[0])
	}
	if !chats[0].LastMessage.Equal(now.Add(-1 * time.Hour)) {
		t.Fatalf("last=%v, want %v", chats[0].LastMessage, now.Add(-time.Hour))
	}
	if chats[0].LastText != "生产环境告警：磁盘不足" {
		t.Fatalf("last_text=%q", chats[0].LastText)
	}
	if chats[1].ChatID != "c2" || chats[1].MessageCount != 2 {
		t.Fatalf("second chat=%+v", chats[1])
	}

	msgs, err := st.ChatMessages(ctx, "c1", now.AddDate(0, 0, -7), 10)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(keys(msgs), ","); got != "m1,m2" {
		t.Fatalf("c1 messages=%s, want m1,m2（倒序）", got)
	}

	before, err := st.ChatMessagesBefore(ctx, "c1", now.Add(-90*time.Minute), 10)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(keys(before), ","); got != "m2" {
		t.Fatalf("before=%s, want m2", got)
	}
	if empty, err := st.ChatMessages(ctx, "  ", now, 10); err != nil || empty != nil {
		t.Fatalf("empty chatID should be nil,nil: %v %v", empty, err)
	}
}
