package syncer

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/oekit/logx"
	bizerr "github.com/oekit/pkg/errors"

	"lanxin-board/internal/appconf"
	"lanxin-board/internal/events"
	"lanxin-board/internal/lanxinsource"
	"lanxin-board/internal/rules"
	"lanxin-board/internal/store"
)

// TestMain 静默 gormx 的 SQL INFO 日志，保持测试输出干净；Error 级别仍可见。
func TestMain(m *testing.M) {
	logx.SetDefault(logx.Nop())
	os.Exit(m.Run())
}

type fakeSrc struct {
	mu             sync.Mutex
	chats          []lanxinsource.Chat
	msgs           map[string][]lanxinsource.Message
	fail           map[string]bool
	listErr        error
	listErrs       []error // 依次返回的一次性 ListChats 错误（先于 listErr）
	listSince      []time.Time
	msgSince       []time.Time
	msgSinceByChat map[string][]time.Time
}

func (f *fakeSrc) Me(context.Context) (lanxinsource.MeInfo, error) {
	return lanxinsource.MeInfo{StaffID: "s1", Name: "测试用户"}, nil
}
func (f *fakeSrc) AuthStatus() lanxinsource.AuthStatus { return lanxinsource.AuthStatus{} }
func (f *fakeSrc) ListChats(_ context.Context, since time.Time) ([]lanxinsource.Chat, error) {
	f.mu.Lock()
	f.listSince = append(f.listSince, since)
	if len(f.listErrs) > 0 {
		err := f.listErrs[0]
		f.listErrs = f.listErrs[1:]
		f.mu.Unlock()
		return nil, err
	}
	f.mu.Unlock()
	if f.listErr != nil {
		return nil, f.listErr
	}
	return f.chats, nil
}
func (f *fakeSrc) MessagesSince(_ context.Context, c lanxinsource.Chat, since time.Time) ([]lanxinsource.Message, error) {
	f.mu.Lock()
	f.msgSince = append(f.msgSince, since)
	if f.msgSinceByChat == nil {
		f.msgSinceByChat = map[string][]time.Time{}
	}
	f.msgSinceByChat[c.ID] = append(f.msgSinceByChat[c.ID], since)
	f.mu.Unlock()
	if f.fail[c.ID] {
		return nil, context.DeadlineExceeded
	}
	return f.msgs[c.ID], nil
}
func (f *fakeSrc) SendText(context.Context, string, string, bool) (string, error) { return "m", nil }
func (f *fakeSrc) Revoke(context.Context, string, bool) error                     { return nil }

// windows 返回 ListChats / MessagesSince 观测到的 since 参数快照。
func (f *fakeSrc) windows() (list, msgs []time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]time.Time(nil), f.listSince...), append([]time.Time(nil), f.msgSince...)
}

// sinceByChat 返回某个会话每次被拉取时传入的 since（按调用顺序）。
func (f *fakeSrc) sinceByChat(chatID string) []time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]time.Time(nil), f.msgSinceByChat[chatID]...)
}

func newStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "s.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Migrate(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close(context.Background()) })
	return st
}

func newSyncerWith(t *testing.T, src *fakeSrc, eng RuleEngine) (*Syncer, *store.Store) {
	t.Helper()
	st := newStore(t)
	cfg := appconf.Sync{Interval: 2 * time.Minute, Overlap: 90 * time.Second, Concurrency: 4, BootstrapDays: 7}
	return New(src, st, eng, events.New(), cfg), st
}

func newSyncer(t *testing.T, src *fakeSrc) (*Syncer, *store.Store) {
	t.Helper()
	eng, err := rules.Default("测试用户")
	if err != nil {
		t.Fatal(err)
	}
	return newSyncerWith(t, src, eng)
}

// flakyRules 让指定 key 的 HandleMessage 失败一次，用于验证规则失败重放。
type flakyRules struct {
	inner   RuleEngine
	failKey string
	failed  bool
}

func (f *flakyRules) HandleMessage(ctx context.Context, st rules.ItemStore, m store.Message) ([]string, error) {
	if m.Key == f.failKey && !f.failed {
		f.failed = true
		return nil, errors.New("rules boom")
	}
	return f.inner.HandleMessage(ctx, st, m)
}

func (f *flakyRules) RefreshPending(ctx context.Context, st rules.ItemStore, chatID, chatName string, last store.Message, now time.Time) ([]string, error) {
	return f.inner.RefreshPending(ctx, st, chatID, chatName, last, now)
}

func (f *flakyRules) ExpirePending(ctx context.Context, st rules.ItemStore, now time.Time) ([]string, error) {
	return f.inner.ExpirePending(ctx, st, now)
}

// recordingRules 记录 HandleMessage 收到消息的 SendTime 顺序，用于验证
// syncer 在入批前按时间升序排序。
type recordingRules struct {
	inner RuleEngine
	mu    sync.Mutex
	times []time.Time
}

func (r *recordingRules) HandleMessage(ctx context.Context, st rules.ItemStore, m store.Message) ([]string, error) {
	r.mu.Lock()
	r.times = append(r.times, m.SendTime)
	r.mu.Unlock()
	return r.inner.HandleMessage(ctx, st, m)
}

func (r *recordingRules) RefreshPending(ctx context.Context, st rules.ItemStore, chatID, chatName string, last store.Message, now time.Time) ([]string, error) {
	return r.inner.RefreshPending(ctx, st, chatID, chatName, last, now)
}

func (r *recordingRules) ExpirePending(ctx context.Context, st rules.ItemStore, now time.Time) ([]string, error) {
	return r.inner.ExpirePending(ctx, st, now)
}

func (r *recordingRules) seen() []time.Time {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]time.Time(nil), r.times...)
}

func TestTickInsertsDedupesAndAdvancesCursor(t *testing.T) {
	now := time.Now()
	src := &fakeSrc{
		chats: []lanxinsource.Chat{{ID: "g1", Name: "告警群", IsGroup: true}},
		msgs: map[string][]lanxinsource.Message{"g1": {{
			Key: "k1", ChatID: "g1", ChatName: "告警群", IsGroup: true,
			Sender: "流水线通知", SendTime: now.Add(-time.Minute), Type: "text",
			Text: "❌ 失败 pipelines/999",
		}}},
	}
	s, st := newSyncer(t, src)
	res, err := s.Tick(context.Background(), time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if res.Messages != 1 || res.ChatsActive != 1 || res.ItemChanges == 0 {
		t.Fatalf("tick=%+v", res)
	}
	if _, err := s.Tick(context.Background(), time.Time{}); err != nil {
		t.Fatal(err)
	}
	var count int64
	st.DB().Table("messages").Count(&count)
	if count != 1 {
		t.Fatalf("dup insert: %d", count)
	}
	cursor, _ := st.MetaGet(context.Background(), MetaCursor)
	if cursor == "" {
		t.Fatal("cursor not persisted")
	}
}

func TestTickPartialFailureContinues(t *testing.T) {
	src := &fakeSrc{
		chats: []lanxinsource.Chat{
			{ID: "g1", Name: "a", IsGroup: true},
			{ID: "g2", Name: "b", IsGroup: true},
		},
		msgs: map[string][]lanxinsource.Message{"g2": {{
			Key: "k2", ChatID: "g2", ChatName: "b", IsGroup: true,
			Sender: "流水线通知", SendTime: time.Now(), Type: "text", Text: "✅ success pipelines/1",
		}}},
		fail: map[string]bool{"g1": true},
	}
	s, _ := newSyncer(t, src)
	res, err := s.Tick(context.Background(), time.Time{})
	if err != nil {
		t.Fatalf("partial failure must not fail tick: %v", err)
	}
	if res.Errors != 1 || res.Messages != 1 {
		t.Fatalf("tick=%+v", res)
	}
}

func TestTickBootstrapWindowCap(t *testing.T) {
	src := &fakeSrc{chats: nil, msgs: map[string][]lanxinsource.Message{}}
	s, st := newSyncer(t, src)
	old := time.Now().AddDate(0, 0, -30).Format(time.RFC3339Nano)
	_ = st.MetaSet(context.Background(), MetaCursor, old)
	if _, err := s.Tick(context.Background(), time.Time{}); err != nil {
		t.Fatal(err)
	}
	l := s.lastWindowStart
	if time.Since(l) > 8*24*time.Hour {
		t.Fatalf("bootstrap window not capped to 7d: %v", time.Since(l))
	}
}

// TestTickDoesNotReprocessStoredMessages 覆盖 overlap 窗口的重复拉取：
// 同一消息再次出现时不得重建/复活条目，也不得让 Count 虚增。
func TestTickDoesNotReprocessStoredMessages(t *testing.T) {
	now := time.Now()
	src := &fakeSrc{
		chats: []lanxinsource.Chat{{ID: "g1", Name: "告警群", IsGroup: true}},
		msgs: map[string][]lanxinsource.Message{"g1": {{
			Key: "k1", ChatID: "g1", ChatName: "告警群", IsGroup: true,
			Sender: "流水线通知", SendTime: now.Add(-time.Minute), Type: "text",
			Text: "❌ 失败 pipelines/999",
		}}},
	}
	s, st := newSyncer(t, src)
	ctx := context.Background()
	first, err := s.Tick(ctx, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if first.ItemChanges == 0 {
		t.Fatalf("first tick created no item: %+v", first)
	}
	const id = "alert:pipeline:999"
	if ok, err := st.SetItemState(ctx, id, store.StateDismissed, "user:dismiss", now); err != nil || !ok {
		t.Fatalf("dismiss ok=%v err=%v", ok, err)
	}
	res, err := s.Tick(ctx, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if res.Messages != 0 || res.ItemChanges != 0 {
		t.Fatalf("second tick reprocessed stored messages: %+v", res)
	}
	it, err := st.GetItem(ctx, id)
	if err != nil || it == nil {
		t.Fatalf("item=%v err=%v", it, err)
	}
	if it.State != store.StateDismissed || it.Count != 1 {
		t.Fatalf("dismissed alert changed: state=%q count=%d", it.State, it.Count)
	}
}

// TestTickEmitsOneStateEventOnlyWhenChanged 固定 state 事件契约：有变化发一条，
// 无变化不发。
func TestTickEmitsOneStateEventOnlyWhenChanged(t *testing.T) {
	now := time.Now()
	src := &fakeSrc{
		chats: []lanxinsource.Chat{{ID: "g1", Name: "告警群", IsGroup: true}},
		msgs: map[string][]lanxinsource.Message{"g1": {{
			Key: "k1", ChatID: "g1", ChatName: "告警群", IsGroup: true,
			Sender: "流水线通知", SendTime: now.Add(-time.Minute), Type: "text",
			Text: "❌ 失败 pipelines/999",
		}}},
	}
	s, _ := newSyncer(t, src)
	ch, cancel := s.hub.Subscribe()
	defer cancel()
	ctx := context.Background()
	if _, err := s.Tick(ctx, time.Time{}); err != nil {
		t.Fatal(err)
	}
	select {
	case ev := <-ch:
		if ev.Type != "state" {
			t.Fatalf("event type = %q, want state", ev.Type)
		}
		var payload struct {
			At          string `json:"at"`
			Messages    int    `json:"messages"`
			ItemChanges int    `json:"itemChanges"`
		}
		if err := json.Unmarshal([]byte(ev.Data), &payload); err != nil {
			t.Fatalf("payload %q: %v", ev.Data, err)
		}
		if payload.At == "" || payload.Messages != 1 || payload.ItemChanges == 0 {
			t.Fatalf("payload = %+v", payload)
		}
	case <-time.After(time.Second):
		t.Fatal("no state event after change")
	}
	if _, err := s.Tick(ctx, time.Time{}); err != nil {
		t.Fatal(err)
	}
	select {
	case ev := <-ch:
		t.Fatalf("state event on unchanged tick: %+v", ev)
	case <-time.After(100 * time.Millisecond):
	}
}

func TestTickWindowUsesCursorOverlap(t *testing.T) {
	src := &fakeSrc{
		chats: []lanxinsource.Chat{{ID: "g1", Name: "a", IsGroup: true}},
		msgs:  map[string][]lanxinsource.Message{},
	}
	s, st := newSyncer(t, src)
	ctx := context.Background()
	cursor := time.Now().Add(-10 * time.Minute)
	if err := st.MetaSet(ctx, MetaCursor, cursor.Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Tick(ctx, time.Time{}); err != nil {
		t.Fatal(err)
	}
	want := cursor.Add(-90 * time.Second)
	list, per := src.windows()
	if len(list) != 1 || !list[0].Equal(want) {
		t.Fatalf("ListChats since = %v, want %v", list, want)
	}
	if len(per) != 1 || !per[0].Equal(want) {
		t.Fatalf("MessagesSince since = %v, want %v", per, want)
	}
	advanced, err := st.MetaGet(ctx, MetaCursor)
	if err != nil {
		t.Fatal(err)
	}
	got, err := time.Parse(time.RFC3339Nano, advanced)
	if err != nil {
		t.Fatalf("cursor %q: %v", advanced, err)
	}
	if !got.After(cursor) || time.Since(got) > 5*time.Second {
		t.Fatalf("cursor not advanced to tick start: %v", got)
	}
}

// TestTickRetriesFailedChatWithEarlierWindow 覆盖失败会话的缺口补偿：失败时
// 记下窗口（游标同时停在缺口起点），下轮即使该会话已不在活跃列表，也要
// 显式并入并用记录下的 since 补拉一次，成功后清除重试记录。
func TestTickRetriesFailedChatWithEarlierWindow(t *testing.T) {
	now := time.Now()
	oldSend := now.Add(-10 * time.Minute) // 远早于 90s overlap
	src := &fakeSrc{
		chats: []lanxinsource.Chat{
			{ID: "g1", Name: "a", IsGroup: true},
			{ID: "g2", Name: "b", IsGroup: true},
		},
		msgs: map[string][]lanxinsource.Message{
			"g1": {{
				Key: "old1", ChatID: "g1", ChatName: "a", IsGroup: true,
				Sender: "流水线通知", SendTime: oldSend, Type: "text", Text: "❌ 失败 pipelines/77",
			}},
			"g2": {{
				Key: "k2", ChatID: "g2", ChatName: "b", IsGroup: true,
				Sender: "流水线通知", SendTime: now, Type: "text", Text: "✅ success pipelines/1",
			}},
		},
		fail: map[string]bool{"g1": true},
	}
	s, st := newSyncer(t, src)
	ctx := context.Background()
	first, err := s.Tick(ctx, time.Time{})
	if err != nil {
		t.Fatalf("partial failure must not fail tick: %v", err)
	}
	if first.Errors != 1 || first.Messages != 1 {
		t.Fatalf("first tick=%+v", first)
	}
	firstWindow := s.lastWindowStart
	retrySince, ok := s.retry["g1"]
	if !ok {
		t.Fatal("failed chat not recorded for retry")
	}
	// M4：重试起点被夹到 bootstrap 下限（now-bootstrap_days），不会比失败
	// 窗口更早（overlap 边距可被上限裁掉），也不会无限增长。
	if retrySince.Before(firstWindow) {
		t.Fatalf("retry since %v older than failed window %v", retrySince, firstWindow)
	}
	if age := time.Since(retrySince); age > 7*24*time.Hour+time.Minute {
		t.Fatalf("retry since not clamped to bootstrap: age=%v", age)
	}

	// g1 恢复；模拟它因期间无新消息而掉出活跃窗口（重试集合必须显式并入）。
	src.chats = []lanxinsource.Chat{{ID: "g2", Name: "b", IsGroup: true}}
	src.fail = nil
	second, err := s.Tick(ctx, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if second.Errors != 0 || second.Messages != 1 {
		t.Fatalf("second tick=%+v", second)
	}
	if len(s.retry) != 0 {
		t.Fatalf("retry set not cleared after success: %v", s.retry)
	}
	calls := src.sinceByChat("g1")
	if len(calls) != 2 {
		t.Fatalf("g1 fetch since calls=%v, want 2 calls", calls)
	}
	// 第 1 轮失败后游标停在缺口起点，第 2 轮窗口整体从该点（≈bootstrap
	// 下限）重放；组 plan 时按当前 floor 再夹一次，所以允许晚几毫秒。
	// 只要补拉起点没有明显晚于记录的重试起点，就覆盖了缺口。
	if calls[1].After(retrySince.Add(time.Second)) {
		t.Fatalf("retry fetch since %v does not reach recorded gap %v", calls[1], retrySince)
	}
	if age := time.Since(calls[1]); age > 7*24*time.Hour+time.Minute {
		t.Fatalf("retry window not capped to bootstrap: age=%v", age)
	}
	var n int64
	st.DB().Table("messages").Where("key = ?", "old1").Count(&n)
	if n != 1 {
		t.Fatalf("old message rows=%d, want exactly 1", n)
	}
}

// TestTickAllChatsFailedReturnsBizError 固定「全部会话失败」的错误契约。
func TestTickAllChatsFailedReturnsBizError(t *testing.T) {
	src := &fakeSrc{
		chats: []lanxinsource.Chat{{ID: "g1", Name: "a", IsGroup: true}},
		fail:  map[string]bool{"g1": true},
	}
	s, _ := newSyncer(t, src)
	res, err := s.Tick(context.Background(), time.Time{})
	if err == nil {
		t.Fatal("want biz error when all chats fail")
	}
	be, ok := bizerr.AsBizError(err)
	if !ok {
		t.Fatalf("error type = %T, want *BizError", err)
	}
	if be.BizCode != 50201 || be.HTTPCode != 502 {
		t.Fatalf("bizCode=%d httpCode=%d, want 50201/502", be.BizCode, be.HTTPCode)
	}
	if res.Errors != 1 {
		t.Fatalf("tick=%+v", res)
	}
	if _, ok := s.retry["g1"]; !ok {
		t.Fatal("failed chat not recorded for retry")
	}
}

func TestTickReturnsErrorWhenListChatsFails(t *testing.T) {
	src := &fakeSrc{listErr: errors.New("listing failed")}
	s, st := newSyncer(t, src)
	if _, err := s.Tick(context.Background(), time.Time{}); err == nil {
		t.Fatal("want error from ListChats failure")
	}
	if v, _ := st.MetaGet(context.Background(), MetaCursor); v != "" {
		t.Fatalf("cursor moved on ListChats failure: %q", v)
	}
}

// TestTickReplaysMessagesWhoseRulesFailed 覆盖「规则失败不拖累同批消息」：
// 第 1 条 HandleMessage 失败后其余消息继续处理，失败消息入库但规则未生效；
// 下一轮即使没有新消息，也要从内存重放集补齐规则，且条目不重复。
func TestTickReplaysMessagesWhoseRulesFailed(t *testing.T) {
	now := time.Now()
	msg := func(key, text string) lanxinsource.Message {
		return lanxinsource.Message{
			Key: key, ChatID: "g1", ChatName: "告警群", IsGroup: true,
			Sender: "流水线通知", SendTime: now.Add(-time.Minute), Type: "text", Text: text,
		}
	}
	src := &fakeSrc{
		chats: []lanxinsource.Chat{{ID: "g1", Name: "告警群", IsGroup: true}},
		msgs: map[string][]lanxinsource.Message{"g1": {
			msg("a1", "❌ 失败 pipelines/11"),
			msg("a2", "❌ 失败 pipelines/22"),
		}},
	}
	eng, err := rules.Default("测试用户")
	if err != nil {
		t.Fatal(err)
	}
	s, st := newSyncerWith(t, src, &flakyRules{inner: eng, failKey: "a1"})
	ctx := context.Background()

	first, err := s.Tick(ctx, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if first.Messages != 2 || first.Errors != 1 {
		t.Fatalf("first tick=%+v", first)
	}
	if it, _ := st.GetItem(ctx, "alert:pipeline:22"); it == nil {
		t.Fatal("second message of the batch was not processed")
	}
	if it, _ := st.GetItem(ctx, "alert:pipeline:11"); it != nil {
		t.Fatal("failed message rules applied unexpectedly")
	}
	if _, ok := s.pendingRules["a1"]; !ok {
		t.Fatal("failed message not recorded for replay")
	}

	second, err := s.Tick(ctx, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if second.Messages != 0 || second.Errors != 0 || second.ItemChanges != 1 {
		t.Fatalf("second tick=%+v", second)
	}
	if len(s.pendingRules) != 0 {
		t.Fatalf("pending rules not cleared: %v", s.pendingRules)
	}
	for _, id := range []string{"alert:pipeline:11", "alert:pipeline:22"} {
		it, err := st.GetItem(ctx, id)
		if err != nil || it == nil {
			t.Fatalf("%s missing: %v", id, err)
		}
		if it.Count != 1 {
			t.Fatalf("%s count=%d, want 1", id, it.Count)
		}
	}
}

// TestTickPrivateChatCreatesPending 覆盖私聊 RefreshPending 路径。
func TestTickPrivateChatCreatesPending(t *testing.T) {
	now := time.Now()
	src := &fakeSrc{
		chats: []lanxinsource.Chat{{ID: "p1", Name: "同事", IsGroup: false}},
		msgs: map[string][]lanxinsource.Message{"p1": {{
			Key: "pk1", ChatID: "p1", ChatName: "同事", IsGroup: false,
			Sender: "同事", SendTime: now.Add(-time.Minute), Type: "text",
			Text: "这个需求什么时候能给",
		}}},
	}
	s, st := newSyncer(t, src)
	ctx := context.Background()
	res, err := s.Tick(ctx, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if res.ItemChanges != 1 {
		t.Fatalf("tick=%+v", res)
	}
	it, err := st.GetItem(ctx, "pending:pk1")
	if err != nil || it == nil {
		t.Fatalf("pending item missing: %v", err)
	}
	if it.Kind != "pending" || it.State != store.StateNew {
		t.Fatalf("item kind=%q state=%q, want pending/new", it.Kind, it.State)
	}
}

// TestTickExpiresPendingWithNoActiveChats 覆盖「零活跃会话也会跑过期清扫」。
func TestTickExpiresPendingWithNoActiveChats(t *testing.T) {
	s, st := newSyncer(t, &fakeSrc{msgs: map[string][]lanxinsource.Message{}})
	ctx := context.Background()
	old := time.Now().Add(-80 * time.Hour) // 超过默认 max_age 72h
	it := store.Item{
		ID: "pending:old1", Kind: "pending", ChatID: "p1", ChatName: "同事",
		Title: "同事", Snippet: "hi", Severity: "normal", Count: 1,
		FirstSeen: old, LastSeen: old, State: store.StateNew, MsgKeys: []string{"old1"},
	}
	if err := st.UpsertItem(ctx, it); err != nil {
		t.Fatal(err)
	}
	res, err := s.Tick(ctx, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if res.ChatsActive != 0 || res.ItemChanges != 1 {
		t.Fatalf("tick=%+v", res)
	}
	got, err := st.GetItem(ctx, "pending:old1")
	if err != nil || got == nil {
		t.Fatalf("item missing: %v", err)
	}
	if got.State != store.StateExpired {
		t.Fatalf("state=%q, want expired", got.State)
	}
}

// TestRetrySinceClampedToBootstrapFloor 固定重试窗口的 bootstrap 下限。
func TestRetrySinceClampedToBootstrapFloor(t *testing.T) {
	s, _ := newSyncer(t, &fakeSrc{msgs: map[string][]lanxinsource.Message{}})
	now := time.Now()
	floor := now.Add(-7 * 24 * time.Hour)
	old := now.Add(-30 * 24 * time.Hour)
	s.recordRetry("g1", old, floor)
	if got := s.retry["g1"]; !got.Equal(floor) {
		t.Fatalf("retry since=%v, want floor %v", got, floor)
	}
	// 更早的失败不会把已记录的起点改得更早（保持下限内最早）。
	s.recordRetry("g1", now.Add(-40*24*time.Hour), floor)
	if got := s.retry["g1"]; !got.Equal(floor) {
		t.Fatalf("retry since after older failure=%v, want floor %v", got, floor)
	}
	// 历史遗留的超限条目在组 plan 时也要被夹到当前 floor。
	delete(s.retry, "g1")
	s.retry["g2"] = old
	plan := s.buildPlan(nil, now.Add(-90*time.Second), floor)
	if len(plan) != 1 || !plan[0].since.Equal(floor) {
		t.Fatalf("plan=%+v, want g2 since=%v", plan, floor)
	}
}

// TestTickEmptyChatWindowDoesNotAdvanceCursor 覆盖真实网关的空窗口怪癖：
// chats/fetch 在窗口内无活跃会话时返回 errCode 63001（见
// lanxinsource.ErrEmptyChatWindow）。Tick 必须按空结果继续本轮：不报错、
// 不前移游标，上轮失败会话的补拉与过期清扫照常执行；下次有活跃会话时
// 恢复正常拉取并推进游标。
func TestTickEmptyChatWindowDoesNotAdvanceCursor(t *testing.T) {
	ctx := context.Background()
	now := time.Now()
	src := &fakeSrc{
		chats: []lanxinsource.Chat{
			{ID: "g1", Name: "告警群", IsGroup: true},
			{ID: "g2", Name: "闲聊群", IsGroup: true},
		},
		msgs: map[string][]lanxinsource.Message{"g1": {{
			Key: "k1", ChatID: "g1", ChatName: "告警群", IsGroup: true,
			Sender: "流水线通知", SendTime: now.Add(-time.Minute), Type: "text",
			Text: "❌ 失败 pipelines/999",
		}}},
	}
	s, st := newSyncer(t, src)

	// 第 1 轮：会话拉取失败 → 登记重试集合，游标前移。
	src.fail = map[string]bool{"g1": true}
	if _, err := s.Tick(ctx, time.Time{}); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.retry["g1"]; !ok {
		t.Fatal("failed chat not recorded for retry")
	}
	cursor1, err := st.MetaGet(ctx, MetaCursor)
	if err != nil || cursor1 == "" {
		t.Fatalf("cursor after first tick = %q, %v", cursor1, err)
	}

	// 过期条目：空窗口轮也必须照常清扫。
	old := now.Add(-80 * time.Hour) // 超过默认 max_age 72h
	it := store.Item{
		ID: "pending:old1", Kind: "pending", ChatID: "p1", ChatName: "同事",
		Title: "同事", Snippet: "hi", Severity: "normal", Count: 1,
		FirstSeen: old, LastSeen: old, State: store.StateNew, MsgKeys: []string{"old1"},
	}
	if err := st.UpsertItem(ctx, it); err != nil {
		t.Fatal(err)
	}

	// 第 2 轮：空窗口。按空结果处理，不报错、不前移游标。
	src.fail = nil
	src.listErrs = []error{lanxinsource.ErrEmptyChatWindow}
	res, err := s.Tick(ctx, time.Time{})
	if err != nil {
		t.Fatalf("空窗口必须返回 nil 错误: %v", err)
	}
	if res.ChatsActive != 0 {
		t.Fatalf("空窗口不得报告活跃会话: %+v", res)
	}
	cursor2, _ := st.MetaGet(ctx, MetaCursor)
	if cursor2 != cursor1 {
		t.Fatalf("空窗口前移了游标: %q -> %q", cursor1, cursor2)
	}
	// 过期清扫照常执行。
	got, err := st.GetItem(ctx, "pending:old1")
	if err != nil || got == nil {
		t.Fatalf("item missing: %v", err)
	}
	if got.State != store.StateExpired {
		t.Fatalf("state=%q, want expired", got.State)
	}
	// 上轮失败会话的重试补拍照常执行：消息入库、重试清除。
	if len(s.retry) != 0 {
		t.Fatalf("retry not applied during empty window: %v", s.retry)
	}
	var k1 int64
	st.DB().Table("messages").Where("key = ?", "k1").Count(&k1)
	if k1 != 1 {
		t.Fatalf("retried message rows=%d, want 1", k1)
	}

	// 第 3 轮：窗口内恢复活跃会话 → 正常拉取并前移游标。
	res3, err := s.Tick(ctx, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if res3.ChatsActive != 2 {
		t.Fatalf("third tick=%+v", res3)
	}
	cursor3, err := st.MetaGet(ctx, MetaCursor)
	if err != nil || cursor3 == "" {
		t.Fatalf("cursor after recovery = %q, %v", cursor3, err)
	}
	t1, err1 := time.Parse(time.RFC3339Nano, cursor1)
	t3, err3 := time.Parse(time.RFC3339Nano, cursor3)
	if err1 != nil || err3 != nil {
		t.Fatalf("cursor parse: %v / %v", err1, err3)
	}
	if !t3.After(t1) {
		t.Fatalf("cursor not advanced after recovery: %v -> %v", t1, t3)
	}
}

// TestTickOtherListChatsErrorIs502 覆盖「信息不同的 63001」：不是空窗口，
// syncer 必须立即上抛 502 且不前移游标。
func TestTickOtherListChatsErrorIs502(t *testing.T) {
	apiErr := bizerr.NewBizErrorWithStatus(50201, 502, "蓝信接口失败: chats/fetch (errCode=63001) 权限不足")
	src := &fakeSrc{msgs: map[string][]lanxinsource.Message{}, listErrs: []error{apiErr}}
	s, st := newSyncer(t, src)
	res, err := s.Tick(context.Background(), time.Time{})
	if err == nil {
		t.Fatal("want error for non-empty-window 63001")
	}
	be, ok := bizerr.AsBizError(err)
	if !ok || be.BizCode != 50201 || be.HTTPCode != 502 {
		t.Fatalf("error = %v, want 50201/502 BizError", err)
	}
	if res.ChatsActive != 0 {
		t.Fatalf("tick=%+v", res)
	}
	if v, _ := st.MetaGet(context.Background(), MetaCursor); v != "" {
		t.Fatalf("cursor moved on ListChats failure: %q", v)
	}
}

// TestTickProcessesChatMessagesOldestFirst 固定 C1：网关按新→旧返回时，
// 入批前必须按 SendTime 升序处理——本人回复（T3）不得先于 @我（T2）处理，
// 否则 @我 会在回复之后才创建、永远停留在 new。
func TestTickProcessesChatMessagesOldestFirst(t *testing.T) {
	base := time.Now().Add(-time.Hour)
	mentionAt, selfAt := base, base.Add(time.Minute)
	src := &fakeSrc{
		chats: []lanxinsource.Chat{{ID: "g1", Name: "告警群", IsGroup: true}},
		// 实测顺序：新→旧（本人回复在前、@我 在后）。
		msgs: map[string][]lanxinsource.Message{"g1": {
			{
				Key: "mk-self", ChatID: "g1", ChatName: "告警群", IsGroup: true,
				Sender: "测试用户", SenderIsMe: true, SendTime: selfAt, Type: "text", Text: "已处理",
			},
			{
				Key: "mk-mention", ChatID: "g1", ChatName: "告警群", IsGroup: true,
				Sender: "李山峰", SendTime: mentionAt, Type: "text", Text: "@测试用户 帮忙看下",
			},
		}},
	}
	eng, err := rules.Default("测试用户")
	if err != nil {
		t.Fatal(err)
	}
	rec := &recordingRules{inner: eng}
	s, st := newSyncerWith(t, src, rec)
	ctx := context.Background()
	if _, err := s.Tick(ctx, time.Time{}); err != nil {
		t.Fatal(err)
	}
	got := rec.seen()
	if len(got) != 2 || !got[0].Equal(mentionAt) || !got[1].Equal(selfAt) {
		t.Fatalf("HandleMessage order=%v, want [%v %v]", got, mentionAt, selfAt)
	}
	it, err := st.GetItem(ctx, "mention:mk-mention")
	if err != nil || it == nil {
		t.Fatalf("mention item missing: %v", err)
	}
	if it.State != store.StateResolved {
		t.Fatalf("mention state=%q, want resolved（排序后本人回复应化解它）", it.State)
	}
}

// TestTickCursorNeverPassesFailedChatGap 固定游标的数据安全属性：有会话
// 拉取失败时游标停在最早的重试起点（受 bootstrap 下限约束），而不是 now；
// 失败清除后的下一轮从该点（或更早的常规窗口）重新拉取，重启也不丢缺口。
func TestTickCursorNeverPassesFailedChatGap(t *testing.T) {
	ctx := context.Background()
	now := time.Now()
	src := &fakeSrc{
		chats: []lanxinsource.Chat{
			{ID: "g1", Name: "a", IsGroup: true},
			{ID: "g2", Name: "b", IsGroup: true},
		},
		msgs: map[string][]lanxinsource.Message{
			"g1": {{
				Key: "gap1", ChatID: "g1", ChatName: "a", IsGroup: true,
				Sender: "流水线通知", SendTime: now.Add(-time.Minute), Type: "text", Text: "❌ 失败 pipelines/88",
			}},
			"g2": {{
				Key: "ok2", ChatID: "g2", ChatName: "b", IsGroup: true,
				Sender: "流水线通知", SendTime: now.Add(-time.Minute), Type: "text", Text: "✅ success pipelines/1",
			}},
		},
		fail: map[string]bool{"g1": true},
	}
	s, st := newSyncer(t, src)
	first, err := s.Tick(ctx, time.Time{})
	if err != nil {
		t.Fatalf("partial failure must not fail tick: %v", err)
	}
	if first.Errors != 1 {
		t.Fatalf("first tick=%+v", first)
	}
	retrySince, ok := s.retry["g1"]
	if !ok {
		t.Fatal("failed chat not recorded for retry")
	}
	raw, err := st.MetaGet(ctx, MetaCursor)
	if err != nil || raw == "" {
		t.Fatalf("cursor after partial failure = %q, %v", raw, err)
	}
	cursor, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		t.Fatalf("cursor %q: %v", raw, err)
	}
	if !cursor.Equal(retrySince) {
		t.Fatalf("cursor=%v, want failed chat's since %v（不得越过缺口）", cursor, retrySince)
	}
	if age := time.Since(cursor); age > 7*24*time.Hour+time.Minute {
		t.Fatalf("cursor not clamped to bootstrap floor: age=%v", age)
	}

	// 失败清除后，下一轮必须从缺口起点（或更早的常规窗口）重新拉取。
	src.fail = nil
	if _, err := s.Tick(ctx, time.Time{}); err != nil {
		t.Fatal(err)
	}
	calls := src.sinceByChat("g1")
	if len(calls) != 2 {
		t.Fatalf("g1 fetch since calls=%v, want 2", calls)
	}
	if calls[1].After(retrySince) {
		t.Fatalf("follow-up fetch since %v did not reach the failed gap %v", calls[1], retrySince)
	}
}
