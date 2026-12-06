package service

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"lanxin-board/internal/appconf"
	"lanxin-board/internal/audit"
	"lanxin-board/internal/events"
	"lanxin-board/internal/store"
)

// seedItem 造一条 new 条目；Title/Snippet 故意带可检索标记，用于断言
// 审计不落消息正文。
func seedItem(t *testing.T, st *store.Store, id, kind, chatID string, at time.Time) {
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

func TestDismissBatchOnlyAttentionInChat(t *testing.T) {
	svc, _, st := newService(t)
	ctx := context.Background()
	now := time.Now()
	seedItem(t, st, "alert:a1", "alert", "c1", now)
	seedItem(t, st, "mention:m1", "mention", "c1", now.Add(-time.Minute))
	seedItem(t, st, "pending:p1", "pending", "c1", now)
	seedItem(t, st, "alert:a2", "alert", "c2", now)

	// kinds 为空 → 默认 alert+mention；只影响 c1。
	n, err := svc.DismissBatch(ctx, "c1", nil, "ui")
	if err != nil || n != 2 {
		t.Fatalf("dismissed=%d err=%v", n, err)
	}
	for _, id := range []string{"alert:a1", "mention:m1"} {
		it, err := st.GetItem(ctx, id)
		if err != nil || it == nil {
			t.Fatalf("get %s: %+v err=%v", id, it, err)
		}
		if it.State != store.StateDismissed || it.StateReason != "user:batch" {
			t.Fatalf("%s state=%s reason=%s", id, it.State, it.StateReason)
		}
	}
	// pending 必须保留：批量忽略只清关注，不吞待回复。
	if it, _ := st.GetItem(ctx, "pending:p1"); it.State != store.StateNew {
		t.Fatalf("pending state=%s", it.State)
	}
	// 其他会话不受影响。
	if it, _ := st.GetItem(ctx, "alert:a2"); it.State != store.StateNew {
		t.Fatalf("other chat state=%s", it.State)
	}

	// 幂等：第二次调用没有任何状态变化。
	if n, err = svc.DismissBatch(ctx, "c1", nil, ""); err != nil || n != 0 {
		t.Fatalf("second=%d err=%v", n, err)
	}
}

func TestDismissBatchKindsSelection(t *testing.T) {
	svc, _, st := newService(t)
	ctx := context.Background()
	now := time.Now()
	seedItem(t, st, "alert:a1", "alert", "c1", now)
	seedItem(t, st, "mention:m1", "mention", "c1", now)

	// 去重后的显式 kinds 只清 alert；空来源归一 ui。
	n, err := svc.DismissBatch(ctx, "c1", []string{"alert", "alert"}, "")
	if err != nil || n != 1 {
		t.Fatalf("dismissed=%d err=%v", n, err)
	}
	if it, _ := st.GetItem(ctx, "mention:m1"); it.State != store.StateNew {
		t.Fatalf("mention state=%s", it.State)
	}
}

func TestDismissBatchValidation(t *testing.T) {
	svc, _, st := newService(t)
	ctx := context.Background()
	seedItem(t, st, "pending:p1", "pending", "c1", time.Now())

	if _, err := svc.DismissBatch(ctx, "  ", nil, "ui"); err == nil {
		t.Fatal("empty chatID must be rejected")
	} else {
		assertBadRequest(t, err, "chatID")
	}
	// pending 与其他未知 kind 一律 400：本接口只清关注。
	for _, kinds := range [][]string{{"pending"}, {"bogus"}, {""}} {
		_, err := svc.DismissBatch(ctx, "c1", kinds, "ui")
		assertBadRequest(t, err, "alert/mention")
	}
	// 非法来源在触碰数据前就被拒绝。
	if _, err := svc.DismissBatch(ctx, "c1", nil, "robot"); err == nil {
		t.Fatal("unknown origin must be rejected")
	}
	// 校验失败不应改变任何状态。
	if it, _ := st.GetItem(ctx, "pending:p1"); it.State != store.StateNew {
		t.Fatalf("pending state=%s", it.State)
	}
}

func TestDismissBatchAuditAndIdempotent(t *testing.T) {
	svc, _, st, auditPath := newServiceWithAudit(t)
	ctx := context.Background()
	now := time.Now()
	seedItem(t, st, "alert:a1", "alert", "c1", now)
	seedItem(t, st, "mention:m1", "mention", "c1", now)

	if n, err := svc.DismissBatch(ctx, "c1", nil, "mcp"); err != nil || n != 2 {
		t.Fatalf("dismissed=%d err=%v", n, err)
	}
	evs := readAuditEvents(t, auditPath)
	if len(evs) != 1 {
		t.Fatalf("audit events=%d", len(evs))
	}
	ev := evs[0]
	if ev.Actor != "user" || ev.Action != "dismiss_batch" || ev.ChatID != "c1" {
		t.Fatalf("audit=%+v", ev)
	}
	if ev.Origin != "mcp" || ev.Result != "ok:2" {
		t.Fatalf("audit origin/result=%+v", ev)
	}
	// 审计只留会话 ID 与条数：不能出现正文/标题/消息指纹。
	if ev.TextHash != "" || ev.MsgID != "" || ev.ChatName != "" {
		t.Fatalf("audit leaked message fields: %+v", ev)
	}
	raw, err := os.ReadFile(auditPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "机密") {
		t.Fatalf("audit contains message content: %s", raw)
	}

	// 幂等调用仍写一条 ok:0（审计要能反映一次真实调用）。
	if n, err := svc.DismissBatch(ctx, "c1", nil, "ui"); err != nil || n != 0 {
		t.Fatalf("second=%d err=%v", n, err)
	}
	evs = readAuditEvents(t, auditPath)
	if len(evs) != 2 || evs[1].Result != "ok:0" || evs[1].Origin != "ui" {
		t.Fatalf("audit after idempotent call=%+v", evs)
	}
	if res, err := svc.VerifyAudit(); err != nil || !res.OK {
		t.Fatalf("audit verify=%+v err=%v", res, err)
	}
}

// TestDismissBatchEmitsState：仅在有变更时广播 state；重复调用不再推送，
// 避免前端无意义刷新。
func TestDismissBatchEmitsState(t *testing.T) {
	t.Setenv("LANXIN_BOARD_LLM_KEY", "")
	st, err := store.Open(filepath.Join(t.TempDir(), "hub.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Migrate(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close(context.Background()) })
	al, err := audit.New(filepath.Join(t.TempDir(), "audit.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	hub := events.New()
	svc := New(Deps{Store: st, Hub: hub, Audit: al, Lanxin: &fakeLanxin{},
		Cfg: &appconf.Config{}})

	ch, cancel := hub.Subscribe()
	defer cancel()
	seedItem(t, st, "alert:a1", "alert", "c1", time.Now())
	if n, err := svc.DismissBatch(context.Background(), "c1", nil, "ui"); err != nil || n != 1 {
		t.Fatalf("dismissed=%d err=%v", n, err)
	}
	select {
	case ev := <-ch:
		if ev.Type != "state" || string(ev.Data) != `{"reason":"dismiss_batch"}` {
			t.Fatalf("event type=%s data=%s", ev.Type, ev.Data)
		}
	default:
		t.Fatal("expected state event")
	}

	// 无变更不广播。
	if n, err := svc.DismissBatch(context.Background(), "c1", nil, "ui"); err != nil || n != 0 {
		t.Fatalf("second=%d err=%v", n, err)
	}
	select {
	case ev := <-ch:
		t.Fatalf("unexpected event: %+v", ev)
	default:
	}
}

func TestLatestDigestNoneAndOrdering(t *testing.T) {
	svc, st := newDigestService(t, appconf.LLM{}, nil)
	ctx := context.Background()

	got, err := svc.LatestDigest(ctx)
	if err != nil || got != nil {
		t.Fatalf("empty latest=%+v err=%v", got, err)
	}
	if svc.LLMEnabled() {
		t.Fatal("LLM should be disabled without key")
	}

	now := time.Now().Truncate(time.Second)
	// 先写新的再写旧的，证明按 created_at 而非插入顺序返回。
	if err := st.SaveDigest(ctx, store.Digest{
		ID: "new", Model: "m-new", Content: "## 新日报", CreatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.SaveDigest(ctx, store.Digest{
		ID: "old", Model: "m-old", Content: "## 旧日报", CreatedAt: now.Add(-time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	got, err = svc.LatestDigest(ctx)
	if err != nil || got == nil {
		t.Fatalf("latest=%+v err=%v", got, err)
	}
	if got.Markdown != "## 新日报" || got.Model != "m-new" || !got.GeneratedAt.Equal(now) {
		t.Fatalf("latest=%+v", got)
	}
}

func TestLLMEnabledReflectsClient(t *testing.T) {
	client := newFakeLLMClient(t, "http://127.0.0.1:1", "fake-model", 1)
	svc, _ := newDigestService(t, appconf.LLM{}, client)
	if !svc.LLMEnabled() {
		t.Fatal("LLMEnabled should be true when a key is configured")
	}
	// 无客户端（Env 为空）时构造出的客户端也是禁用态。
	plain, _ := newDigestService(t, appconf.LLM{}, nil)
	if plain.LLMEnabled() {
		t.Fatal("LLMEnabled should be false without key")
	}
}
