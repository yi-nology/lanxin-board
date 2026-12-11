package service

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	bizerr "github.com/oekit/pkg/errors"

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
	// 测试环境必须与宿主机 LLM key 隔离：未显式注入时固定走禁用/规则摘要路径。
	t.Setenv("LANXIN_BOARD_LLM_KEY", "")
	st, err := store.Open(filepath.Join(t.TempDir(), "svc.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Migrate(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close(context.Background()) })
	eng, _ := rules.Default("测试用户")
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

// newServiceWithSource 用指定消息源构造 Service（并发/单飞语义测试用）。
func newServiceWithSource(t *testing.T, src lanxinsource.Source) (*Service, *fakeLanxin, *store.Store) {
	t.Helper()
	t.Setenv("LANXIN_BOARD_LLM_KEY", "")
	st, err := store.Open(filepath.Join(t.TempDir(), "svc.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Migrate(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close(context.Background()) })
	eng, _ := rules.Default("测试用户")
	syn := syncer.New(src, st, eng, events.New(), appconf.Sync{BootstrapDays: 7})
	al, err := audit.New(filepath.Join(t.TempDir(), "audit.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	fl := &fakeLanxin{}
	svc := New(Deps{Store: st, Syncer: syn, Hub: events.New(), Audit: al, Lanxin: fl,
		Cfg: &appconf.Config{Sync: appconf.Sync{BootstrapDays: 7}}})
	return svc, fl, st
}

// gateSrc 是可阻塞的消息源：ListChats 返回一个群聊；MessagesSince 先上报
// 进入、再等 gate 放行——用于确定性构造「leader 已在 Tick 中」的场景。
type gateSrc struct {
	nopSrc
	gate    chan struct{}
	entered chan struct{}
	list    atomic.Int32
}

func (g *gateSrc) ListChats(context.Context, time.Time) ([]lanxinsource.Chat, error) {
	g.list.Add(1)
	return []lanxinsource.Chat{{ID: "c1", Name: "c1", IsGroup: true}}, nil
}

func (g *gateSrc) MessagesSince(context.Context, lanxinsource.Chat, time.Time) ([]lanxinsource.Message, error) {
	if g.entered != nil {
		g.entered <- struct{}{}
	}
	<-g.gate
	return nil, nil
}

func TestScanCoalescesSameWindow(t *testing.T) {
	gate := make(chan struct{})
	src := &gateSrc{gate: gate, entered: make(chan struct{}, 1)}
	svc, _, _ := newServiceWithSource(t, src)
	type scanRes struct {
		res syncer.TickResult
		err error
	}
	done := make(chan scanRes, 2)
	go func() {
		r, err := svc.Scan(context.Background(), 0)
		done <- scanRes{r, err}
	}()
	<-src.entered // leader 已进入 Tick（键仍在 flight 表内）
	go func() {
		r, err := svc.Scan(context.Background(), 0)
		done <- scanRes{r, err}
	}()
	// singleflight 未暴露等待者计数；这里给 goroutine 调度留出确定的
	// settle 窗口，保证 waiter 已在 flight 等待队列里再放行 leader。
	// 若 waiter 仍晚于 close(gate) 启动，会退化成第二个 leader 并在
	// 下面的 ListChats 计数断言上暴露。
	time.Sleep(200 * time.Millisecond)
	close(gate)
	first := <-done
	second := <-done
	if first.err != nil || second.err != nil {
		t.Fatalf("err=%v/%v", first.err, second.err)
	}
	if first.res != second.res {
		t.Fatalf("results differ: %+v vs %+v", first.res, second.res)
	}
	if got := src.list.Load(); got != 1 {
		t.Fatalf("ListChats called %d times, want 1", got)
	}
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
	if err := svc.ItemAction(context.Background(), id, "dismiss", "ui"); err != nil {
		t.Fatal(err)
	}
	it, _ := st.GetItem(context.Background(), id)
	if it.State != store.StateDismissed {
		t.Fatalf("state=%s", it.State)
	}
	if err := svc.ItemAction(context.Background(), id, "reopen", "ui"); err != nil {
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
	if err := svc.ItemAction(context.Background(), id, "done", "ui"); err != nil {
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
	if ev.Origin != "ui" {
		t.Fatalf("默认来源必须是 ui: %+v", ev)
	}
	if res, err := svc.VerifyAudit(); err != nil || !res.OK {
		t.Fatalf("audit verify=%+v err=%v", res, err)
	}
}

// TestItemActionAuditOriginMCP：HTTP 层显式携带 mcp 时审计必须记录 mcp；
// 空来源（直接调用）归一为 ui，不允许出现第三种 origin。
func TestItemActionAuditOriginMCP(t *testing.T) {
	svc, _, st, auditPath := newServiceWithAudit(t)
	id := seedPending(t, st)
	ctx := context.Background()
	if err := svc.ItemAction(ctx, id, "dismiss", "mcp"); err != nil {
		t.Fatal(err)
	}
	if err := svc.ItemAction(ctx, id, "reopen", ""); err != nil {
		t.Fatal(err)
	}
	evs := readAuditEvents(t, auditPath)
	if len(evs) != 2 {
		t.Fatalf("audit events=%d, want 2", len(evs))
	}
	if evs[0].Origin != "mcp" || evs[0].Action != "dismiss" {
		t.Fatalf("mcp origin not recorded: %+v", evs[0])
	}
	if evs[1].Origin != "ui" || evs[1].Action != "reopen" {
		t.Fatalf("empty origin must normalize to ui: %+v", evs[1])
	}
	if err := svc.ItemAction(ctx, id, "dismiss", "robot"); err == nil {
		t.Fatal("unknown origin must be rejected")
	}
}

func TestReplyGroupRequiresConfirm(t *testing.T) {
	svc, fl, _ := newService(t)
	_, err := svc.Reply(context.Background(), ReplyReq{ChatID: "g1", IsGroup: true, Text: "hi"}, "ui")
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
	msgID, err := svc.Reply(context.Background(), ReplyReq{ChatID: "p1", ChatName: "王杰东", Text: "在的"}, "ui")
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

// TestReplyMCPOriginEnforcesDaemonConfig：MCP 进程内的工具/白名单是启动时
// 快照，daemon 必须在每次 mcp 来源的发送前按当前配置复核；ui 来源不受
// 白名单限制（网页由用户直接操作）。
func TestReplyMCPOriginEnforcesDaemonConfig(t *testing.T) {
	svc, fl, _ := newService(t)
	ctx := context.Background()
	req := ReplyReq{ChatID: "p1", ChatName: "王杰东", Text: "在的"}

	// allow_send=false：拒绝且不发送。
	_, err := svc.Reply(ctx, req, "mcp")
	assertForbidden(t, err, "mcp.allow_send")
	if len(fl.sent) != 0 {
		t.Fatalf("denied mcp reply must not send: %v", fl.sent)
	}

	// allow_send=true 但会话不在白名单：拒绝且不发送。
	svc.cfg.Mcp = appconf.Mcp{AllowSend: true, SendAllowlist: []string{"other-chat"}}
	_, err = svc.Reply(ctx, req, "mcp")
	assertForbidden(t, err, "mcp.send_allowlist")
	if len(fl.sent) != 0 {
		t.Fatalf("non-allowlisted mcp reply must not send: %v", fl.sent)
	}

	// ui 来源忽略白名单（配置仍为 allow_send=true/other-chat）。
	if _, err := svc.Reply(ctx, req, "ui"); err != nil {
		t.Fatal(err)
	}
	if len(fl.sent) != 1 {
		t.Fatalf("ui reply must send regardless of mcp allowlist: %v", fl.sent)
	}

	// 白名单精确命中后才允许 mcp 发送。
	svc.cfg.Mcp = appconf.Mcp{AllowSend: true, SendAllowlist: []string{"p1"}}
	if _, err := svc.Reply(ctx, req, "mcp"); err != nil {
		t.Fatal(err)
	}
	if len(fl.sent) != 2 {
		t.Fatalf("allowlisted mcp reply must send: %v", fl.sent)
	}
}

// TestReplyMCPOriginNilConfigFailsClosed：没有配置对象时 mcp 来源必须
// fail-closed 而不是 panic；ui 来源不读取 cfg，仍可发送。
func TestReplyMCPOriginNilConfigFailsClosed(t *testing.T) {
	svc, fl, _ := newService(t)
	svc.cfg = nil
	ctx := context.Background()
	req := ReplyReq{ChatID: "p1", Text: "在的"}
	_, err := svc.Reply(ctx, req, "mcp")
	assertForbidden(t, err, "mcp.allow_send")
	if len(fl.sent) != 0 {
		t.Fatal("nil cfg must not send for mcp origin")
	}
	if _, err := svc.Reply(ctx, req, "ui"); err != nil {
		t.Fatal(err)
	}
	if len(fl.sent) != 1 {
		t.Fatal("ui origin must not depend on cfg")
	}
}

// TestReplyAuditOrigin：失败（被拒绝）与成功路径都要记录来源。
func TestReplyAuditOrigin(t *testing.T) {
	svc, _, _, auditPath := newServiceWithAudit(t)
	ctx := context.Background()
	req := ReplyReq{ChatID: "p1", ChatName: "王杰东", Text: "在的"}

	// 拒绝路径（allow_send=false）。
	_, err := svc.Reply(ctx, req, "mcp")
	assertForbidden(t, err, "mcp.allow_send")
	evs := readAuditEvents(t, auditPath)
	if len(evs) != 1 || evs[0].Origin != "mcp" || evs[0].Result != "error" || evs[0].ErrCode != 403 {
		t.Fatalf("denied reply audit=%+v", evs)
	}

	// 成功路径。
	svc.cfg.Mcp = appconf.Mcp{AllowSend: true, SendAllowlist: []string{"p1"}}
	if _, err := svc.Reply(ctx, req, "mcp"); err != nil {
		t.Fatal(err)
	}
	evs = readAuditEvents(t, auditPath)
	if len(evs) != 2 || evs[1].Origin != "mcp" || evs[1].Result != "ok" || evs[1].MsgID == "" {
		t.Fatalf("success reply audit=%+v", evs)
	}
}

func TestRevokeAudits(t *testing.T) {
	svc, fl, _ := newService(t)
	if err := svc.Revoke(context.Background(), RevokeReq{MsgID: "msg-1", ChatID: "p1"}, "ui"); err != nil {
		t.Fatal(err)
	}
	if len(fl.revoke) != 1 || fl.revoke[0] != "msg-1" {
		t.Fatalf("revoke=%v", fl.revoke)
	}
}

func TestRevokeAuditOrigin(t *testing.T) {
	svc, _, _, auditPath := newServiceWithAudit(t)
	if err := svc.Revoke(context.Background(), RevokeReq{MsgID: "msg-1", ChatID: "p1"}, "mcp"); err != nil {
		t.Fatal(err)
	}
	evs := readAuditEvents(t, auditPath)
	if len(evs) != 1 || evs[0].Action != "revoke" || evs[0].Origin != "mcp" || evs[0].Result != "ok" {
		t.Fatalf("revoke audit=%+v", evs)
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
	if dto.Counts.Alert != 1 || dto.Counts.Mention != 1 || dto.Counts.Chats != 1 {
		t.Fatalf("per-kind counts=%+v", dto.Counts)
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

// TestSearchValidation：空/纯空白关键词与超长关键词必须 400；恰好 100 个
// 字符允许（无匹配返回空而不是报错）。
func TestSearchValidation(t *testing.T) {
	svc, _, _ := newService(t)
	ctx := context.Background()
	for _, q := range []string{"", "   ", "\t\n"} {
		_, err := svc.Search(ctx, q, 0, 0)
		assertBadRequest(t, err, "搜索关键词不能为空")
	}
	_, err := svc.Search(ctx, strings.Repeat("告", maxSearchQueryRune+1), 7, 50)
	assertBadRequest(t, err, "最多 100")
	if _, err := svc.Search(ctx, strings.Repeat("告", maxSearchQueryRune), 7, 50); err != nil {
		t.Fatalf("100 字符关键词不应报错: %v", err)
	}
	// 关键词先去空白再计长度/匹配。
	if _, err := svc.Search(ctx, "  告警  ", 7, 50); err != nil {
		t.Fatalf("带空白关键词不应报错: %v", err)
	}
}

// TestSearchDaysAndLimitClamp：days 默认 7/上限 30，limit 默认 50/上限 200，
// 返回值按发送时间倒序。
func TestSearchDaysAndLimitClamp(t *testing.T) {
	svc, _, st := newService(t)
	ctx := context.Background()
	now := time.Now()
	seed := []store.Message{
		{Key: "s1", ChatID: "c1", ChatName: "运维群", SendTime: now.Add(-1 * time.Hour), Type: "text", Text: "发布告警一", CreatedAt: now},
		{Key: "s2", ChatID: "c1", ChatName: "运维群", SendTime: now.Add(-2 * time.Hour), Type: "text", Text: "发布告警二", CreatedAt: now},
		{Key: "s3", ChatID: "c1", ChatName: "运维群", SendTime: now.Add(-3 * time.Hour), Type: "text", Text: "发布告警三", CreatedAt: now},
		{Key: "s9", ChatID: "c1", ChatName: "运维群", SendTime: now.Add(-9 * 24 * time.Hour), Type: "text", Text: "九天前告警", CreatedAt: now},
		{Key: "s29", ChatID: "c1", ChatName: "运维群", SendTime: now.Add(-29 * 24 * time.Hour), Type: "text", Text: "二十九天前告警", CreatedAt: now},
		{Key: "s31", ChatID: "c1", ChatName: "运维群", SendTime: now.Add(-31 * 24 * time.Hour), Type: "text", Text: "三十一天前告警", CreatedAt: now},
	}
	if _, err := st.InsertMessages(ctx, seed); err != nil {
		t.Fatal(err)
	}

	// 默认 days=7：只命中最近 3 条，且最新在前。
	got, err := svc.Search(ctx, "告警", 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 || got[0].Key != "s1" || got[2].Key != "s3" {
		t.Fatalf("默认窗口/倒序=%v", searchKeys(got))
	}
	// days 负数按默认 7 处理。
	if got, err = svc.Search(ctx, "告警", -5, 0); err != nil || len(got) != 3 {
		t.Fatalf("days=-5 应按默认 7: n=%d err=%v", len(got), err)
	}
	// limit 默认 50，显式 1 只返回 1 条。
	if got, err = svc.Search(ctx, "告警", 0, 1); err != nil || len(got) != 1 || got[0].Key != "s1" {
		t.Fatalf("limit=1: %v err=%v", searchKeys(got), err)
	}
	// days=99 夹到 30：包含 9/29 天前，排除 31 天前。
	if got, err = svc.Search(ctx, "告警", 99, 0); err != nil || len(got) != 5 {
		t.Fatalf("days=99 应夹到 30: n=%d err=%v", len(got), err)
	}
	// limit=999 夹到 200：数据量小，只验证全量返回。
	if got, err = svc.Search(ctx, "告警", 30, 999); err != nil || len(got) != 5 {
		t.Fatalf("limit=999 应夹到 200: n=%d err=%v", len(got), err)
	}
}

func searchKeys(msgs []store.Message) []string {
	out := make([]string, 0, len(msgs))
	for _, m := range msgs {
		out = append(out, m.Key)
	}
	return out
}

// assertBadRequest 断言 err 是 HTTP 400 的 BizError 且原因含 want。
func assertBadRequest(t *testing.T, err error, want string) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected 400 error containing %q", want)
	}
	be, ok := bizerr.AsBizError(err)
	if !ok {
		t.Fatalf("expected BizError, got %T: %v", err, err)
	}
	if be.HTTPCode != 400 {
		t.Fatalf("http code=%d, want 400: %v", be.HTTPCode, err)
	}
	if !strings.Contains(be.Message, want) {
		t.Fatalf("message %q does not contain %q", be.Message, want)
	}
}

// readAuditEvents 读取审计链的全部事件（测试断言来源/结果/错误码）。
func readAuditEvents(t *testing.T, path string) []audit.Event {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(raw)) == "" {
		return nil
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	evs := make([]audit.Event, 0, len(lines))
	for _, line := range lines {
		var ev audit.Event
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			t.Fatal(err)
		}
		evs = append(evs, ev)
	}
	return evs
}

// assertForbidden 断言 err 是 HTTP 403 的 BizError 且原因含 want。
func assertForbidden(t *testing.T, err error, want string) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected 403 error containing %q", want)
	}
	be, ok := bizerr.AsBizError(err)
	if !ok {
		t.Fatalf("expected BizError, got %T: %v", err, err)
	}
	if be.HTTPCode != 403 {
		t.Fatalf("http code=%d, want 403: %v", be.HTTPCode, err)
	}
	if !strings.Contains(be.Message, want) {
		t.Fatalf("message %q does not contain %q", be.Message, want)
	}
}

func TestActivityUsesRulesFilter(t *testing.T) {
	svc, _, st := newService(t)
	ctx := context.Background()
	now := time.Now().Truncate(time.Second)
	if _, err := st.InsertMessages(ctx, []store.Message{
		{Key: "a", ChatID: "c1", ChatName: "产品群", Sender: "同事", SendTime: now.Add(-time.Hour), Type: "text", Text: "心跳"},
		{Key: "b", ChatID: "c2", ChatName: "运维群", Sender: "bot", SendTime: now.Add(-time.Hour), Type: "text", Text: "有效"},
	}); err != nil {
		t.Fatal(err)
	}
	eng, err := rules.New(rules.Config{Activity: rules.ActivityRules{ExcludePatterns: []string{"心跳"}}}, "测试用户")
	if err != nil {
		t.Fatal(err)
	}
	svc.rules = eng
	msgs, err := svc.Activity(ctx, 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 1 || msgs[0].Key != "b" {
		t.Fatalf("activity=%+v", msgs)
	}
	if !svc.ActivityFiltered() {
		t.Fatal("ActivityFiltered=false")
	}
	stt, err := svc.State(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !stt.ActivityFiltered {
		t.Fatal("state.activity_filtered=false")
	}
}

func TestRulesFileReadSaveValidateAndReset(t *testing.T) {
	svc, _, _ := newService(t)
	path := svc.RulesFilePath()
	if path == "" {
		t.Fatal("empty rules path")
	}
	info, err := svc.Rules()
	if err != nil {
		t.Fatal(err)
	}
	if info.Exists || !strings.Contains(info.Content, "alert_patterns") {
		t.Fatalf("default rules info=%+v", info)
	}
	valid := "mute_chats: ['^噪音']\nactivity:\n  exclude_patterns: ['^心跳']\n"
	restart, err := svc.SaveRules(valid)
	if err != nil {
		t.Fatal(err)
	}
	if restart {
		t.Fatal("daemon service should hot-apply rules")
	}
	if !svc.ActivityFiltered() {
		t.Fatal("new rules not applied to service")
	}
	info, err = svc.Rules()
	if err != nil || !info.Exists || !strings.Contains(info.Content, "mute_chats") {
		t.Fatalf("saved rules=%+v err=%v", info, err)
	}
	before := info.Content
	if _, err := svc.SaveRules("mute_chats: ['[']\n"); err == nil {
		t.Fatal("invalid regex must fail")
	}
	info, _ = svc.Rules()
	if info.Content != before {
		t.Fatal("invalid save must not replace file")
	}
	if _, err := svc.SaveRules("  \n"); err != nil {
		t.Fatal(err)
	}
	info, _ = svc.Rules()
	if info.Exists || !strings.Contains(info.Content, "alert_patterns") {
		t.Fatalf("reset rules=%+v", info)
	}
}
