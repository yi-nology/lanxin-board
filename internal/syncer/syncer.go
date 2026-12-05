// Package syncer 时间游标增量同步：先拉「活跃会话」，再只拉这些会话的新消息。
package syncer

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/oekit/concurrency/syncx"
	"github.com/oekit/logx"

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
// 不是并发安全的：由周期循环/手动刷新在进程内串行调用。
type Syncer struct {
	src    lanxinsource.Source
	st     *store.Store
	eng    *rules.Engine
	hub    *events.Hub
	cfg    appconf.Sync
	logger logx.Logger

	// lastWindowStart 是本轮消息窗口起点（cursor-overlap，受 bootstrap 下限
	// 约束），仅供测试断言窗口裁剪；生产逻辑只写不读。
	lastWindowStart time.Time
}

func New(src lanxinsource.Source, st *store.Store, eng *rules.Engine, hub *events.Hub, cfg appconf.Sync) *Syncer {
	return &Syncer{src: src, st: st, eng: eng, hub: hub, cfg: cfg, logger: logx.WithService("syncer")}
}

// Tick 执行一轮增量同步：读游标 → 裁剪 bootstrap 窗口 → 列活跃会话 →
// 受限并发拉新消息 → 按 Message.Key 去重入库 → 规则/待回复/过期 →
// 持久化游标 → 有变化时发一条 state 事件。
//
// overrideSince 非零时代替存储游标（手动刷新/重建）；仍受 bootstrap_days
// 上限约束。单个会话拉取失败只计入 Errors 并继续；全部会话失败时返回错误。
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

	slots := syncx.FanInLimitCtx(ctx, len(chats), s.cfg.Concurrency, func(ctx context.Context, i int) ([]lanxinsource.Message, error) {
		return s.src.MessagesSince(ctx, chats[i], windowStart)
	})

	seen := make(map[string]struct{})
	msgs := make([]lanxinsource.Message, 0)
	newest := make(map[string]lanxinsource.Message)
	errs := 0
	for i, slot := range slots {
		if slot.Err != nil {
			errs++
			s.logger.Error("拉取会话失败", "chat", chats[i].Name, logx.ErrKey, slot.Err)
			continue
		}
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
	for _, chat := range chats {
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
	if len(chats) > 0 && errs == len(chats) {
		return res, fmt.Errorf("全部 %d 个会话拉取失败", errs)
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
