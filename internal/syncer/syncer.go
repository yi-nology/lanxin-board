// Package syncer 时间游标增量同步：先拉「活跃会话」（并补拉上轮失败、可能
// 已不在活跃窗口的会话），再只拉这些会话的新消息。
package syncer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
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
	// Errors 是本轮会话拉取失败数与规则处理失败数之和；出错不中断本轮，
	// 失败的消息进入内存重放集合，下轮继续处理。
	Errors int
	// ItemChanges 是本轮规则引擎实际改变状态的条目 ID 数。
	ItemChanges int
}

// RuleEngine 是 syncer 需要的规则能力（*rules.Engine 已满足）。
type RuleEngine interface {
	HandleMessage(ctx context.Context, st rules.ItemStore, m store.Message) ([]string, error)
	RefreshPending(ctx context.Context, st rules.ItemStore, chatID, chatName string, last store.Message, now time.Time) ([]string, error)
	ExpirePending(ctx context.Context, st rules.ItemStore, now time.Time) ([]string, error)
}

// Syncer 按全局时间游标做增量同步。单轮内部对会话并发拉取，但 Tick 本身
// 不是并发安全的：必须由调用方（周期循环/手动刷新）用进程内 mutex/单飞
// 串行化，见 Tick 文档。
type Syncer struct {
	src     lanxinsource.Source
	st      *store.Store
	eng     RuleEngine
	rulesMu sync.RWMutex
	hub     *events.Hub
	cfg     appconf.Sync
	logger  logx.Logger

	// retry 记录拉取失败的会话及其实拉窗口起点（chatID → since）。只要集合
	// 非空，本轮写回的游标就停在最早的重试起点而不是 now——游标绝不越过任何
	// 失败会话的缺口，即使进程在下轮补拉前重启，也能从缺口起点重新拉取。
	// 下轮用记录下的更早 since 显式补拉，成功后删除。
	//
	// 仅存内存、不持久化：游标回退本身已保证重启不丢缺口；bootstrap_days
	// 回看是额外的上限兜底，因此无需落库。
	retry map[string]time.Time
	// chatMeta 缓存最近一次 ListChats 见过的会话元信息。失败会话下一轮可能
	// 已不在活跃窗口（无新消息），补拉时仍需正确的 Name/IsGroup 才能区分
	// 群聊/私聊（MessagesSince 的 staff/group 路由与 RefreshPending 都依赖）。
	chatMeta map[string]lanxinsource.Chat
	// pendingRules 记录 HandleMessage 失败、尚未成功应用规则的消息（key → 消息）。
	// 消息已入库但规则未生效；每轮在 fresh 之后重放下轮遗留项，成功即删除。
	// 单个规则失败不再中断整轮，也不会因「已入库」而在后续 tick 被跳过。
	//
	// 仅存内存、不持久化：重启后无法从已存消息反推哪些消息的规则未生效
	// （库中不记录该状态），这些消息的规则处理会丢失——与 retry 集合同类
	// 的已知取舍，文档明确，不做落库。
	pendingRules map[string]store.Message

	// lastWindowStart 是本轮消息窗口起点（cursor-overlap，受 bootstrap 下限
	// 约束），仅供测试断言窗口裁剪；生产逻辑只写不读。
	lastWindowStart time.Time
}

// SetRules 热替换规则引擎。Tick 在开始时取一次快照，替换期间正在跑的 Tick
// 继续用旧规则，下一轮使用新规则；不会出现半新半旧。
func (s *Syncer) SetRules(eng RuleEngine) {
	s.rulesMu.Lock()
	s.eng = eng
	s.rulesMu.Unlock()
}

func (s *Syncer) engine() RuleEngine {
	s.rulesMu.RLock()
	eng := s.eng
	s.rulesMu.RUnlock()
	return eng
}

func New(src lanxinsource.Source, st *store.Store, eng RuleEngine, hub *events.Hub, cfg appconf.Sync) *Syncer {
	return &Syncer{
		src: src, st: st, eng: eng, hub: hub, cfg: cfg, logger: logx.WithService("syncer"),
		retry:        map[string]time.Time{},
		chatMeta:     map[string]lanxinsource.Chat{},
		pendingRules: map[string]store.Message{},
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
// 已不在活跃列表里（期间无新消息），因此要显式并入。所有 since 都以
// floor（now-bootstrap_days）为下限，长期失败不会让窗口无限增长。
func (s *Syncer) buildPlan(chats []lanxinsource.Chat, windowStart, floor time.Time) []fetchJob {
	plan := make([]fetchJob, 0, len(chats)+len(s.retry))
	active := make(map[string]struct{}, len(chats))
	for _, c := range chats {
		active[c.ID] = struct{}{}
		since := windowStart
		if rs, ok := s.retry[c.ID]; ok {
			if rs.Before(floor) {
				rs = floor
			}
			if rs.Before(since) {
				since = rs
			}
		}
		plan = append(plan, fetchJob{chat: c, since: since})
	}
	for id, rs := range s.retry {
		if _, ok := active[id]; ok {
			continue
		}
		if rs.Before(floor) {
			rs = floor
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

// recordRetry 记录失败会话的补拉起点；同一会话多次失败保留最早的 since，
// 且不早于 floor（now-bootstrap_days），避免失败越久窗口越大。
func (s *Syncer) recordRetry(chatID string, since, floor time.Time) {
	if since.Before(floor) {
		since = floor
	}
	if cur, ok := s.retry[chatID]; ok && !since.Before(cur) {
		return
	}
	s.retry[chatID] = since
}

// Tick 执行一轮增量同步：读游标 → 裁剪 bootstrap 窗口 → 列活跃会话（并入
// 上轮失败的重试会话）→ 受限并发拉新消息（会话内按 SendTime 升序）→ 按
// Message.Key 去重入库 → 规则/待回复/过期（失败的规则下轮重放）→ 持久化
// 游标（有失败会话时停在最早的重试起点，绝不越过缺口）→ 有变化时发一条
// state 事件。
//
// 调用方必须串行调用 Tick（进程内 mutex/单飞）：游标推进与内存 retry /
// pendingRules 集合都不是并发安全的，并发 Tick 会互相覆盖窗口并可能重复
// 处理消息。
//
// overrideSince 非零时代替存储游标（手动刷新/重建）；仍受 bootstrap_days
// 上限约束。chats/fetch 的空窗口（errCode 63001）按无活跃会话处理，本轮
// 不前移游标。单个会话拉取失败只计入 Errors 并在内存 retry 集合中记下其窗口，
// 下轮用更早窗口补拉；单条消息的规则处理失败同样只计入 Errors 并进入内存
// 重放集合，不中断本轮；全部会话失败时返回 502 BizError。中途出错返回已
// 计算出的部分 TickResult。
func (s *Syncer) Tick(ctx context.Context, overrideSince time.Time) (TickResult, error) {
	eng := s.engine()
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
	floor := now.Add(-maxLookback)
	if since.IsZero() || now.Sub(since) > maxLookback {
		since = floor
	}
	windowStart := since.Add(-s.cfg.Overlap)
	s.lastWindowStart = windowStart

	chats, err := s.src.ListChats(ctx, windowStart)
	// 空窗口（chats/fetch 返回 errCode 63001，见 lanxinsource.ErrEmptyChatWindow）
	// 不是故障：按「没有活跃会话」继续本轮——重试补拉、过期清扫、规则重放
	// 照常执行。但本轮绝不前移游标：万一 63001 将来另有含义，不前移只会让
	// 窗口变大（受 bootstrap_days 上限约束），不会跳过消息。
	emptyWindow := false
	if err != nil {
		if !errors.Is(err, lanxinsource.ErrEmptyChatWindow) {
			return TickResult{}, err
		}
		chats = nil
		emptyWindow = true
	}
	// 活跃会话的元信息先入缓存：失败会话下轮可能已不在活跃窗口，补拉时
	// 仍需 Name/IsGroup（群聊/私聊路由）。
	for _, c := range chats {
		s.chatMeta[c.ID] = c
	}
	plan := s.buildPlan(chats, windowStart, floor)

	slots := syncx.FanInLimitCtx(ctx, len(plan), s.cfg.Concurrency, func(ctx context.Context, i int) ([]lanxinsource.Message, error) {
		return s.src.MessagesSince(ctx, plan[i].chat, plan[i].since)
	})

	res := TickResult{ChatsActive: len(chats)}
	chatErrs := 0
	seen := make(map[string]struct{})
	msgs := make([]lanxinsource.Message, 0)
	newest := make(map[string]lanxinsource.Message)
	for i, slot := range slots {
		job := plan[i]
		if slot.Err != nil {
			chatErrs++
			res.Errors++
			s.recordRetry(job.chat.ID, job.since, floor)
			s.logger.Error("拉取会话失败", "chat", job.chat.Name, logx.ErrKey, slot.Err)
			continue
		}
		delete(s.retry, job.chat.ID)
		// MessagesSince 的返回顺序由网关决定（实测为新→旧）。规则（@我化解、
		// 待回复、告警归并）都隐含时间顺序，先按 SendTime 升序稳定排序再入批；
		// 只排本会话内，不跨会话重排。相同时间保持网关原始顺序。
		slices.SortStableFunc(slot.Val, func(a, b lanxinsource.Message) int {
			return a.SendTime.Compare(b.SendTime)
		})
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
		return res, err
	}
	inserted, err := s.st.InsertMessages(ctx, fresh)
	if err != nil {
		return res, err
	}
	res.Messages = inserted

	// 上一轮遗留的规则失败消息先快照：本轮新失败的消息只留到下一轮，
	// 避免同一 tick 内立即重试造成抖动。
	carry := make(map[string]store.Message, len(s.pendingRules))
	for k, v := range s.pendingRules {
		carry[k] = v
	}
	failedNow := make(map[string]struct{})
	var changed []string
	for _, m := range fresh {
		ids, err := eng.HandleMessage(ctx, s.st, m)
		if err != nil {
			res.Errors++
			failedNow[m.Key] = struct{}{}
			s.pendingRules[m.Key] = m
			s.logger.Error("规则处理失败，已记入重放", "chat", m.ChatName, "key", m.Key, logx.ErrKey, err)
			continue
		}
		delete(s.pendingRules, m.Key)
		changed = append(changed, ids...)
	}
	for key, m := range carry {
		if _, ok := s.pendingRules[key]; !ok {
			continue // 本轮 fresh 已成功处理（或已被删除）
		}
		if _, failed := failedNow[key]; failed {
			continue // 本轮刚失败，留到下一轮
		}
		ids, err := eng.HandleMessage(ctx, s.st, m)
		if err != nil {
			res.Errors++
			s.logger.Error("规则重放失败，继续保留", "chat", m.ChatName, "key", key, logx.ErrKey, err)
			continue
		}
		delete(s.pendingRules, key)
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
		ids, err := eng.RefreshPending(ctx, s.st, chat.ID, chat.Name, toStoreMessage(last, now), now)
		if err != nil {
			res.ItemChanges = len(changed)
			return res, err
		}
		changed = append(changed, ids...)
	}
	expired, err := eng.ExpirePending(ctx, s.st, now)
	if err != nil {
		res.ItemChanges = len(changed)
		return res, err
	}
	changed = append(changed, expired...)

	if !emptyWindow {
		cursorAt := now
		// 有会话拉取失败时，游标不得越过其缺口：停在最早的重试起点（再按
		// 当前 floor 夹一次，避免回退超过 bootstrap 下限）。retry 只在内存，
		// 回退游标保证「失败后立即重启」也能从缺口重新拉取；代价是下一轮
		// 窗口更大，但仍受 bootstrap_days 上限约束。
		for _, rs := range s.retry {
			if rs.Before(floor) {
				rs = floor
			}
			if rs.Before(cursorAt) {
				cursorAt = rs
			}
		}
		if err := s.st.MetaSet(ctx, MetaCursor, cursorAt.Format(time.RFC3339Nano)); err != nil {
			res.ItemChanges = len(changed)
			return res, err
		}
	}

	res.ItemChanges = len(changed)
	if res.Messages > 0 || res.ItemChanges > 0 {
		payload, _ := json.Marshal(map[string]any{"at": now.Format(time.RFC3339), "messages": res.Messages, "itemChanges": res.ItemChanges})
		s.hub.Emit("state", string(payload))
	}
	if len(plan) > 0 && chatErrs == len(plan) {
		return res, bizerr.NewBizErrorWithStatus(50201, 502, fmt.Sprintf("全部 %d 个会话拉取失败", chatErrs))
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
