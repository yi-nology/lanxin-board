// Package syncer 时间游标增量同步：先拉「活跃会话」，再只拉这些会话的新消息。
package syncer

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/oekit/concurrency/syncx"
	"github.com/oekit/logx"
	bizerr "github.com/oekit/pkg/errors"

	"lanxin-board/internal/appconf"
	"lanxin-board/internal/events"
	"lanxin-board/internal/lanxinsource"
	"lanxin-board/internal/rules"
	"lanxin-board/internal/store"
)

// MetaCursor 是全局时间游标在 meta 表中的键，值为 RFC3339Nano 时间。
const MetaCursor = "cursor"

// TickResult 是一轮同步的结果统计。
type TickResult struct {
	// Messages 是本轮新入库的消息数（库中已存在的重复消息不计）。
	Messages int
	// ChatsActive 是本轮 ListChats 返回的活跃会话数（含消息拉取失败的会话）。
	ChatsActive int
	// Errors 是本轮会话级消息拉取失败数。
	Errors int
	// ItemChanges 是本轮规则引擎实际改变状态的条目 ID 数。
	ItemChanges int
}

// Syncer 按全局时间游标做增量同步。单轮内部对会话并发拉取，但 Tick 本身
// 不是并发安全的：必须由调用方（周期循环/手动刷新）用进程内 mutex/单飞
// 串行化，见 Tick 文档。
type Syncer struct {
	src    lanxinsource.Source
	st     *store.Store
	eng    *rules.Engine
	hub    *events.Hub
	cfg    appconf.Sync
	logger logx.Logger

	// retry 记录拉取失败的会话及其实拉窗口起点（chatID → since）。游标每轮
	// 照常前移，若失败会话的缺口超过 overlap，仅靠 cursor 窗口会永久丢失；
	// 下轮用记录下的更早 since 显式补拉，成功后删除。
	//
	// 仅存内存、不持久化：进程重启由 bootstrap_days 回看兜底（游标落后超过
	// 上限时退化为一次 Bootstrap），因此无需落库。
	retry map[string]time.Time
	// chatMeta 缓存最近一次 ListChats 见过的会话元信息。失败会话下一轮可能
	// 已不在活跃窗口（无新消息），补拉时仍需正确的 Name/IsGroup 才能区分
	// 群聊/私聊（MessagesSince 的 staff/group 路由与 RefreshPending 都依赖）。
	chatMeta map[string]lanxinsource.Chat

	// lastWindowStart 是本轮消息窗口起点（cursor-overlap，受 bootstrap 下限
	// 约束），仅供测试断言窗口裁剪；生产逻辑只写不读。
	lastWindowStart time.Time
}

func New(src lanxinsource.Source, st *store.Store, eng *rules.Engine, hub *events.Hub, cfg appconf.Sync) *Syncer {
	return &Syncer{
		src: src, st: st, eng: eng, hub: hub, cfg: cfg, logger: logx.WithService("syncer"),
		retry:    map[string]time.Time{},
		chatMeta: map[string]lanxinsource.Chat{},
	}
}

// fetchJob 是一次会话消息拉取：活跃会话用本轮窗口；上轮失败的会话可能用
// 记录下的更早窗口补拉。
type fetchJob struct {
	chat  lanxinsource.Chat
	since time.Time
}

// buildPlan 合并「本轮活跃会话」与「上轮失败、尚未补上的会话」：同一会话只
// 拉一次并取更早的 since，避免前移后的游标窗口跳过失败缺口。重试会话可能
// 已不在活跃列表里（期间无新消息），因此要显式并入。
func (s *Syncer) buildPlan(chats []lanxinsource.Chat, windowStart time.Time) []fetchJob {
	plan := make([]fetchJob, 0, len(chats)+len(s.retry))
	active := make(map[string]struct{}, len(chats))
	for _, c := range chats {
		active[c.ID] = struct{}{}
		since := windowStart
		if rs, ok := s.retry[c.ID]; ok && rs.Before(since) {
			since = rs
		}
		plan = append(plan, fetchJob{chat: c, since: since})
	}
	for id, rs := range s.retry {
		if _, ok := active[id]; ok {
			continue
		}
		c, ok := s.chatMeta[id]
		if !ok {
			// 同进程内必先 ListChats 再失败才会登记 retry，元信息理应已缓存；
			// 缺失时按 ID 尽力补拉并告警（无法区分群聊/私聊）。
			c = lanxinsource.Chat{ID: id}
			s.logger.Warn("重试会话缺少元信息", "chat", id)
		}
		plan = append(plan, fetchJob{chat: c, since: rs})
	}
	return plan
}

// recordRetry 记录失败会话的补拉起点；同一会话多次失败保留最早的 since。
func (s *Syncer) recordRetry(chatID string, since time.Time) {
	if cur, ok := s.retry[chatID]; ok && !since.Before(cur) {
		return
	}
	s.retry[chatID] = since
}

// Tick 执行一轮增量同步：读游标 → 裁剪 bootstrap 窗口 → 列活跃会话 →
// 受限并发拉新消息 → 按 Message.Key 去重入库 → 规则/待回复/过期 →
// 持久化游标 → 有变化时发一条 state 事件。
//
// 调用方必须串行调用 Tick（进程内 mutex/单飞）：游标推进与内存 retry 集合
// 都不是并发安全的，并发 Tick 会互相覆盖窗口并可能重复处理消息。
//
// overrideSince 非零时代替存储游标（手动刷新/重建）；仍受 bootstrap_days
// 上限约束。单个会话拉取失败只计入 Errors 并在内存 retry 集合中记下其窗口，
// 下轮用更早窗口补拉；全部会话失败时返回 502 BizError。
func (s *Syncer) Tick(ctx context.Context, overrideSince time.Time) (TickResult, error) {
	now := time.Now()
	since := overrideSince
	if since.IsZero() {
		if v, err := s.st.MetaGet(ctx, MetaCursor); err == nil && v != "" {
			if t, perr := time.Parse(time.RFC3339Nano, v); perr == nil {
				since = t
			}
		}
	}
	maxLookback := time.Duration(s.cfg.BootstrapDays) * 24 * time.Hour
	if since.IsZero() || now.Sub(since) > maxLookback {
		since = now.Add(-maxLookback)
	}
	windowStart := since.Add(-s.cfg.Overlap)
	s.lastWindowStart = windowStart

	chats, err := s.src.ListChats(ctx, windowStart)
	if err != nil {
		return TickResult{}, err
	}
	// 活跃会话的元信息先入缓存：失败会话下轮可能已不在活跃窗口，补拉时
	// 仍需 Name/IsGroup（群聊/私聊路由）。
	for _, c := range chats {
		s.chatMeta[c.ID] = c
	}
	plan := s.buildPlan(chats, windowStart)

	slots := syncx.FanInLimitCtx(ctx, len(plan), s.cfg.Concurrency, func(ctx context.Context, i int) ([]lanxinsource.Message, error) {
		return s.src.MessagesSince(ctx, plan[i].chat, plan[i].since)
	})

	seen := make(map[string]struct{})
	msgs := make([]lanxinsource.Message, 0)
	newest := make(map[string]lanxinsource.Message)
	errs := 0
	for i, slot := range slots {
		job := plan[i]
		if slot.Err != nil {
			errs++
			s.recordRetry(job.chat.ID, job.since)
			s.logger.Error("拉取会话失败", "chat", job.chat.Name, logx.ErrKey, slot.Err)
			continue
		}
		delete(s.retry, job.chat.ID)
		for _, m := range slot.Val {
			if _, ok := seen[m.Key]; ok {
				continue
			}
			seen[m.Key] = struct{}{}
			msgs = append(msgs, m)
			if cur, ok := newest[m.ChatID]; !ok || m.SendTime.After(cur.SendTime) {
				newest[m.ChatID] = m
			}
		}
	}

	stored := make([]store.Message, 0, len(msgs))
	for _, m := range msgs {
		stored = append(stored, toStoreMessage(m, now))
	}
	fresh, err := s.freshMessages(ctx, stored)
	if err != nil {
		return TickResult{}, err
	}
	if _, err := s.st.InsertMessages(ctx, stored); err != nil {
		return TickResult{}, err
	}

	var changed []string
	for _, m := range fresh {
		ids, err := s.eng.HandleMessage(ctx, s.st, m)
		if err != nil {
			return TickResult{}, err
		}
		changed = append(changed, ids...)
	}
	for _, job := range plan {
		chat := job.chat
		if chat.IsGroup {
			continue
		}
		last, ok := newest[chat.ID]
		if !ok {
			continue
		}
		ids, err := s.eng.RefreshPending(ctx, s.st, chat.ID, chat.Name, toStoreMessage(last, now), now)
		if err != nil {
			return TickResult{}, err
		}
		changed = append(changed, ids...)
	}
	expired, err := s.eng.ExpirePending(ctx, s.st, now)
	if err != nil {
		return TickResult{}, err
	}
	changed = append(changed, expired...)

	if err := s.st.MetaSet(ctx, MetaCursor, now.Format(time.RFC3339Nano)); err != nil {
		return TickResult{}, err
	}

	res := TickResult{Messages: len(fresh), ChatsActive: len(chats), Errors: errs, ItemChanges: len(changed)}
	if res.Messages > 0 || res.ItemChanges > 0 {
		payload, _ := json.Marshal(map[string]any{"at": now.Format(time.RFC3339), "messages": res.Messages, "itemChanges": res.ItemChanges})
		s.hub.Emit("state", string(payload))
	}
	if len(plan) > 0 && errs == len(plan) {
		return res, bizerr.NewBizErrorWithStatus(50201, 502, fmt.Sprintf("全部 %d 个会话拉取失败", errs))
	}
	return res, nil
}

// toStoreMessage 把源消息转换为持久化实体；CreatedAt 取本轮 tick 开始时间。
func toStoreMessage(m lanxinsource.Message, createdAt time.Time) store.Message {
	return store.Message{
		Key: m.Key, ChatID: m.ChatID, ChatName: m.ChatName, IsGroup: m.IsGroup,
		Sender: m.Sender, SenderIsMe: m.SenderIsMe, SendTime: m.SendTime,
		Type: m.Type, Text: m.Text, Aggregated: m.Aggregated, CreatedAt: createdAt,
	}
}

// freshMessages 筛出库中尚不存在的消息（按 key 分块查询，避免超出 SQLite
// 绑定变量上限）。只有新消息才交给 rules：overlap 窗口会重复拉到旧消息，
// 重复执行会让告警 Count 虚增、已忽略/已化解的条目被 upsert 复活。
func (s *Syncer) freshMessages(ctx context.Context, stored []store.Message) ([]store.Message, error) {
	if len(stored) == 0 {
		return nil, nil
	}
	const chunk = 500
	existing := make(map[string]struct{}, len(stored))
	for i := 0; i < len(stored); i += chunk {
		end := min(i+chunk, len(stored))
		keys := make([]string, 0, end-i)
		for _, m := range stored[i:end] {
			keys = append(keys, m.Key)
		}
		var found []string
		if err := s.st.DB().WithContext(ctx).Model(&store.Message{}).
			Where("key IN ?", keys).Pluck("key", &found).Error; err != nil {
			return nil, err
		}
		for _, k := range found {
			existing[k] = struct{}{}
		}
	}
	fresh := make([]store.Message, 0, len(stored))
	for _, m := range stored {
		if _, ok := existing[m.Key]; ok {
			continue
		}
		fresh = append(fresh, m)
	}
	return fresh, nil
}
