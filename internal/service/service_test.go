package service

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"lanxin-board/internal/appconf"
	"lanxin-board/internal/audit"
	"lanxin-board/internal/events"
	"lanxin-board/internal/lanxinsource"
	"lanxin-board/internal/rules"
	"lanxin-board/internal/store"
	"lanxin-board/internal/syncer"
)

type fakeLanxin struct {
	sent   []string
	revoke []string
	err    error
}

func (f *fakeLanxin) SendText(_ context.Context, chatID, text string, _ bool) (string, error) {
	if f.err != nil {
		return "", f.err
	}
	f.sent = append(f.sent, chatID+":"+text)
	return "msg-1", nil
}
func (f *fakeLanxin) Revoke(_ context.Context, msgID string, _ bool) error {
	f.revoke = append(f.revoke, msgID)
	return nil
}
func (f *fakeLanxin) AuthStatus() lanxinsource.AuthStatus {
	return lanxinsource.AuthStatus{StaffID: "s1"}
}

type nopSrc struct{}

func (nopSrc) Me(context.Context) (lanxinsource.MeInfo, error) { return lanxinsource.MeInfo{}, nil }
func (nopSrc) AuthStatus() lanxinsource.AuthStatus             { return lanxinsource.AuthStatus{} }
func (nopSrc) ListChats(context.Context, time.Time) ([]lanxinsource.Chat, error) {
	return nil, nil
}
func (nopSrc) MessagesSince(context.Context, lanxinsource.Chat, time.Time) ([]lanxinsource.Message, error) {
	return nil, nil
}
func (nopSrc) SendText(context.Context, string, string, bool) (string, error) { return "", nil }
func (nopSrc) Revoke(context.Context, string, bool) error                     { return nil }

func newService(t *testing.T) (*Service, *fakeLanxin, *store.Store) {
	t.Helper()
	svc, fl, st, _ := newServiceWithAudit(t)
	return svc, fl, st
}

func newServiceWithAudit(t *testing.T) (*Service, *fakeLanxin, *store.Store, string) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "svc.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Migrate(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close(context.Background()) })
	eng, _ := rules.Default("张易")
	syn := syncer.New(nopSrc{}, st, eng, events.New(), appconf.Sync{BootstrapDays: 7})
	auditPath := filepath.Join(t.TempDir(), "audit.jsonl")
	al, err := audit.New(auditPath)
	if err != nil {
		t.Fatal(err)
	}
	fl := &fakeLanxin{}
	svc := New(Deps{Store: st, Syncer: syn, Hub: events.New(), Audit: al, Lanxin: fl,
		Cfg: &appconf.Config{Sync: appconf.Sync{BootstrapDays: 7}}})
	return svc, fl, st, auditPath
}

func seedPending(t *testing.T, st *store.Store) string {
	t.Helper()
	id := "pending:k1"
	err := st.UpsertItem(context.Background(), store.Item{
		ID: id, Kind: "pending", ChatID: "p1", ChatName: "王杰东", Title: "王杰东",
		Snippet: "还在吗", Severity: "normal", Count: 1,
		FirstSeen: time.Now(), LastSeen: time.Now(), State: store.StateNew, MsgKeys: []string{"k1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func TestItemActionTransitions(t *testing.T) {
	svc, _, st := newService(t)
	id := seedPending(t, st)
	if err := svc.ItemAction(context.Background(), id, "dismiss"); err != nil {
		t.Fatal(err)
	}
	it, _ := st.GetItem(context.Background(), id)
	if it.State != store.StateDismissed {
		t.Fatalf("state=%s", it.State)
	}
	if err := svc.ItemAction(context.Background(), id, "reopen"); err != nil {
		t.Fatal(err)
	}
	it, _ = st.GetItem(context.Background(), id)
	if it.State != store.StateNew {
		t.Fatalf("reopen state=%s", it.State)
	}
}

// TestItemActionAuditCarriesChatInfo：条目操作的审计事件必须带会话 ID/名称，
// 便于事后追溯；链仍可校验。
func TestItemActionAuditCarriesChatInfo(t *testing.T) {
	svc, _, st, auditPath := newServiceWithAudit(t)
	id := seedPending(t, st)
	if err := svc.ItemAction(context.Background(), id, "done"); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(auditPath)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(lines) != 1 {
		t.Fatalf("audit lines=%d, want 1", len(lines))
	}
	var ev audit.Event
	if err := json.Unmarshal([]byte(lines[0]), &ev); err != nil {
		t.Fatal(err)
	}
	if ev.Action != "done" || ev.ChatID != "p1" || ev.ChatName != "王杰东" || ev.MsgID != id {
		t.Fatalf("审计事件缺少会话信息: %+v", ev)
	}
	if res, err := svc.VerifyAudit(); err != nil || !res.OK {
		t.Fatalf("audit verify=%+v err=%v", res, err)
	}
}

func TestReplyGroupRequiresConfirm(t *testing.T) {
	svc, fl, _ := newService(t)
	_, err := svc.Reply(context.Background(), ReplyReq{ChatID: "g1", IsGroup: true, Text: "hi"})
	if err == nil {
		t.Fatal("group reply without confirm must fail")
	}
	if len(fl.sent) != 0 {
		t.Fatal("must not send before confirm")
	}
}

func TestReplyMarksItemDoneAndAudits(t *testing.T) {
	svc, fl, st := newService(t)
	id := seedPending(t, st)
	msgID, err := svc.Reply(context.Background(), ReplyReq{ChatID: "p1", ChatName: "王杰东", Text: "在的"})
	if err != nil {
		t.Fatal(err)
	}
	if msgID != "msg-1" || len(fl.sent) != 1 {
		t.Fatalf("msgID=%s sent=%v", msgID, fl.sent)
	}
	it, _ := st.GetItem(context.Background(), id)
	if it.State != store.StateDone || it.StateReason != "auto:replied" {
		t.Fatalf("item=%+v", it)
	}
	res, err := svc.VerifyAudit()
	if err != nil || !res.OK {
		t.Fatalf("audit verify=%+v err=%v", res, err)
	}
}

func TestRevokeAudits(t *testing.T) {
	svc, fl, _ := newService(t)
	if err := svc.Revoke(context.Background(), RevokeReq{MsgID: "msg-1", ChatID: "p1"}); err != nil {
		t.Fatal(err)
	}
	if len(fl.revoke) != 1 || fl.revoke[0] != "msg-1" {
		t.Fatalf("revoke=%v", fl.revoke)
	}
}

func TestScanMutexRejectsConcurrent(t *testing.T) {
	svc, _, _ := newService(t)
	svc.scanMu.Lock()
	_, err := svc.Scan(context.Background(), 0)
	svc.scanMu.Unlock()
	if err == nil {
		t.Fatal("expected busy error while scan in progress")
	}
}

func TestStateCountsOnlyOpenItems(t *testing.T) {
	svc, _, st := newService(t)
	ctx := context.Background()
	now := time.Now()
	seed := func(id, kind, state string) {
		t.Helper()
		if err := st.UpsertItem(ctx, store.Item{
			ID: id, Kind: kind, ChatID: "c1", Title: id, Severity: "normal", Count: 1,
			FirstSeen: now, LastSeen: now, State: state, MsgKeys: []string{},
		}); err != nil {
			t.Fatal(err)
		}
	}
	seed("alert:a1", "alert", store.StateNew)
	seed("mention:m1", "mention", store.StateNew)
	seed("pending:p1", "pending", store.StateNew)
	seed("pending:p2", "pending", store.StateDismissed)

	dto, err := svc.State(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if dto.Counts.Attention != 2 || dto.Counts.Pending != 1 {
		t.Fatalf("counts=%+v", dto.Counts)
	}
	if len(dto.Items) != 3 {
		t.Fatalf("open items=%d, want 3", len(dto.Items))
	}
	if dto.Auth.StaffID != "s1" {
		t.Fatalf("auth=%+v", dto.Auth)
	}
}

func TestSyncStatusTracksNoteTick(t *testing.T) {
	svc, _, _ := newService(t)
	if st := svc.SyncStatus(); !st.LastTick.IsZero() || st.LastErr != "" {
		t.Fatalf("initial=%+v", st)
	}
	svc.NoteTick(syncer.TickResult{}, errors.New("boom"))
	st := svc.SyncStatus()
	if st.LastTick.IsZero() || st.LastErr != "boom" {
		t.Fatalf("after error=%+v", st)
	}
	svc.NoteTick(syncer.TickResult{}, nil)
	if st := svc.SyncStatus(); st.LastErr != "" {
		t.Fatalf("after success=%+v", st)
	}
}

func TestPruneUsesRetentionDays(t *testing.T) {
	svc, _, st := newService(t)
	svc.cfg.Store.RetentionDays = 1
	ctx := context.Background()
	old := time.Now().Add(-48 * time.Hour)
	if err := st.UpsertItem(ctx, store.Item{
		ID: "done:old", Kind: "pending", State: store.StateDone,
		FirstSeen: old, LastSeen: old, MsgKeys: []string{},
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.UpsertItem(ctx, store.Item{
		ID: "pending:new", Kind: "pending", State: store.StateNew,
		FirstSeen: time.Now(), LastSeen: time.Now(), MsgKeys: []string{},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.InsertMessages(ctx, []store.Message{
		{Key: "old-msg", ChatID: "c1", SendTime: old, CreatedAt: old},
	}); err != nil {
		t.Fatal(err)
	}

	if err := svc.Prune(ctx); err != nil {
		t.Fatal(err)
	}
	if it, _ := st.GetItem(ctx, "done:old"); it != nil {
		t.Fatal("old done item must be pruned")
	}
	if it, _ := st.GetItem(ctx, "pending:new"); it == nil {
		t.Fatal("open item must be kept")
	}
	msgs, err := st.Activity(ctx, old.Add(-time.Hour), 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 0 {
		t.Fatalf("old messages must be pruned, got %d", len(msgs))
	}
}
