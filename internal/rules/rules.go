// Package rules 把消息变成「条目」：告警（按流水线归并/化解）、@我、
// 待回复（结束语启发式 + 时效）。
package rules

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"fmt"
	"os"
	"regexp"
	"strings"
	"time"

	oekitconfig "github.com/oekit/core/config"

	"lanxin-board/internal/store"
)

//go:embed rules.default.yaml
var defaultYAML []byte

// maxAlertMsgKeys 是告警条目保留的最近消息 key 上限。
const maxAlertMsgKeys = 20

// alertHashMergeWindow 是「同内容哈希」告警的归并窗口：窗口内重复只计数。
const alertHashMergeWindow = 10 * time.Minute

// Config 是规则集配置，YAML 键见 rules.default.yaml。
//
// MaxAge 以 duration 字符串（如 "72h"）保存：YAML 的 max_age 值不能直接
// 解码进 time.Duration，由 New 用 time.ParseDuration 解析到 Engine.maxAge。
type Config struct {
	AlertSenders        []string `yaml:"alert_senders"`
	AlertPatterns       []string `yaml:"alert_patterns"`
	ResolvePatterns     []string `yaml:"resolve_patterns"`
	CorrelationPatterns []string `yaml:"correlation_patterns"`
	CorrelationPrefix   string   `yaml:"correlation_prefix" default:"pipeline:"`
	// MentionPattern 可选：非空时作为 @我 的完整正则覆盖默认的
	// 「@<meName> + 边界」判定。
	MentionPattern string   `yaml:"mention_pattern"`
	ClosePatterns  []string `yaml:"close_patterns"`
	MaxAge         string   `yaml:"max_age" default:"72h"`

	// 通用过滤/范围配置。列表项都是 Go 正则；chat 匹配 chatID 或会话名，
	// sender 匹配发送人，text 匹配正文。空列表表示不启用该过滤。
	MuteChats        []string `yaml:"mute_chats"`
	MuteSenders      []string `yaml:"mute_senders"`
	MutePatterns     []string `yaml:"mute_patterns"`
	AlertChatAllow   []string `yaml:"alert_chat_allow"`
	AlertChatDeny    []string `yaml:"alert_chat_deny"`
	MentionChatAllow []string `yaml:"mention_chat_allow"`
	MentionChatDeny  []string `yaml:"mention_chat_deny"`

	// 关注对象：命中的消息进入「关注」条目（kind=follow），与告警/@我 并列。
	// follow_senders 匹配任何会话；follow_chats 匹配会话内所有发言；
	// follow_chat_members 只在指定群内匹配指定发送人。
	FollowSenders     []string           `yaml:"follow_senders" json:"follow_senders"`
	FollowChats       []string           `yaml:"follow_chats" json:"follow_chats"`
	FollowChatMembers []FollowMemberRule `yaml:"follow_chat_members" json:"follow_chat_members"`
	FollowApps        []string           `yaml:"follow_apps" json:"follow_apps"`

	Pending  PendingRules  `yaml:"pending"`
	Activity ActivityRules `yaml:"activity"`
}

// FollowMemberRule 描述「在某个群里只关注这些人的发言」。Chat 与 Members
// 都是 Go 正则，Chat 匹配 chatID 或会话名，Members 匹配发送人显示名。
type FollowMemberRule struct {
	Chat    string   `yaml:"chat" json:"chat"`
	Members []string `yaml:"members" json:"members"`
}

// PendingRules 控制哪些私聊消息可以生成待回复条目。
// 群聊仍不生成 pending：避免把群聊噪音误判成必须逐条回复的事项。
type PendingRules struct {
	SenderDeny []string `yaml:"sender_deny" json:"sender_deny"`
	TextDeny   []string `yaml:"text_deny" json:"text_deny"`
}

// ActivityRules 控制「动态」视图隐藏哪些消息。只影响动态列表，不影响
// 消息入库、搜索或条目的上下文。
type ActivityRules struct {
	ExcludeChats    []string `yaml:"exclude_chats" json:"exclude_chats"`
	ExcludeSenders  []string `yaml:"exclude_senders" json:"exclude_senders"`
	ExcludePatterns []string `yaml:"exclude_patterns" json:"exclude_patterns"`
}

// ItemStore 是规则引擎需要的条目存储能力（internal/store.Store 已满足）。
//
// OpenItemsForChatKinds / ListPendingBefore 把「过滤」下推到存储层：这两条
// 扫描路径不能先取前 N 条再在内存里过滤，否则积压超过 N 后旧条目永远轮不到。
type ItemStore interface {
	GetItem(ctx context.Context, id string) (*store.Item, error)
	UpsertItem(ctx context.Context, it store.Item) error
	ListItems(ctx context.Context, kind, state string, limit int) ([]store.Item, error)
	SetItemState(ctx context.Context, id, state, reason string, now time.Time) (bool, error)
	OpenItemsForChatKinds(ctx context.Context, chatID string, kinds []string) ([]store.Item, error)
	ListPendingBefore(ctx context.Context, before time.Time, limit int) ([]store.Item, error)
}

// Engine 是编译好规则后的无状态（除配置外）规则引擎，可并发使用。
type Engine struct {
	cfg       Config
	maxAge    time.Duration
	senders   map[string]struct{}
	alertRe   *regexp.Regexp
	resolveRe *regexp.Regexp
	mentionRe *regexp.Regexp
	corrRes   []*regexp.Regexp
	closeRe   *regexp.Regexp
	linkRe    *regexp.Regexp

	muteChatRe              *regexp.Regexp
	muteSenderRe            *regexp.Regexp
	muteTextRe              *regexp.Regexp
	alertChatAllowRe        *regexp.Regexp
	alertChatDenyRe         *regexp.Regexp
	mentionChatAllowRe      *regexp.Regexp
	mentionChatDenyRe       *regexp.Regexp
	followSenderRe          *regexp.Regexp
	followChatRe            *regexp.Regexp
	followMemberRules       []followMemberRule
	followAppRe             *regexp.Regexp
	pendingSenderDenyRe     *regexp.Regexp
	pendingTextDenyRe       *regexp.Regexp
	activityChatExcludeRe   *regexp.Regexp
	activitySenderExcludeRe *regexp.Regexp
	activityTextExcludeRe   *regexp.Regexp
}

type followMemberRule struct {
	chat    *regexp.Regexp
	members *regexp.Regexp
}

// Config 返回构建引擎时的有效配置（切片为只读副本使用）。
func (e *Engine) Config() Config {
	return e.cfg
}

// DefaultYAML 返回内嵌默认规则的副本（供 CLI init/show 使用）。
func DefaultYAML() []byte {
	return append([]byte(nil), defaultYAML...)
}

// defaultConfig 解码内嵌 rules.default.yaml 并补齐 struct tag 默认值。
func defaultConfig() (Config, error) {
	var cfg Config
	// Unmarshal 已按 ApplyEnv → FillDefaults → ValidateTags 接线 struct tag。
	if err := oekitconfig.Unmarshal(defaultYAML, &cfg); err != nil {
		return cfg, fmt.Errorf("解析默认规则: %w", err)
	}
	if err := oekitconfig.FillDefaults(&cfg); err != nil {
		return cfg, err
	}
	return cfg, nil
}

// Default 用内嵌的 rules.default.yaml 构建引擎。
func Default(meName string) (*Engine, error) {
	cfg, err := defaultConfig()
	if err != nil {
		return nil, err
	}
	return New(cfg, meName)
}

// Load 从 path 加载用户规则覆盖内嵌默认规则。
//
// path 为空或文件不存在时与 Default 完全一致。文件存在时先以内嵌默认配置为
// 基础，再把用户文件覆盖到同一 Config 上（严格模式：未知键拒载）；未出现的
// 键保留默认值，出现的键按整值覆盖（切片整体替换，不与默认合并）。
func Load(path, meName string) (*Engine, error) {
	cfg, err := defaultConfig()
	if err != nil {
		return nil, err
	}
	if path != "" {
		if _, statErr := os.Stat(path); statErr != nil {
			if !os.IsNotExist(statErr) {
				return nil, fmt.Errorf("读取规则文件 %s: %w", path, statErr)
			}
		} else if loadErr := oekitconfig.LoadFile(path, &cfg, oekitconfig.WithStrict()); loadErr != nil {
			return nil, fmt.Errorf("加载规则文件 %s: %w", path, loadErr)
		}
	}
	return New(cfg, meName)
}

// LoadWithMaxAge 与 Load 相同，但当 maxAge > 0 时用它覆盖待回复时效
// （rules.yaml 的 max_age）：config.yaml 的 pending.max_age 优先，规则文件
// 的 max_age 是回退。maxAge <= 0 表示「未配置」，完全等价于 Load。
func LoadWithMaxAge(path, meName string, maxAge time.Duration) (*Engine, error) {
	e, err := Load(path, meName)
	if err != nil {
		return nil, err
	}
	// 优级：config.yaml pending.max_age（非零）> rules.yaml max_age > 默认 72h。
	// 非零覆盖发生在 New 之后，避免把规则文件的解析结果再写回配置。
	if maxAge > 0 {
		e.maxAge = maxAge
	}
	return e, nil
}

// New 编译规则配置。meName 是本人显示名，@我 规则依赖它。
func New(cfg Config, meName string) (*Engine, error) {
	if meName == "" {
		return nil, fmt.Errorf("rules: meName 不能为空（@我 规则依赖本人显示名）")
	}
	maxAge := 72 * time.Hour
	if cfg.MaxAge != "" {
		d, err := time.ParseDuration(cfg.MaxAge)
		if err != nil {
			return nil, fmt.Errorf("rules: 解析 max_age %q: %w", cfg.MaxAge, err)
		}
		maxAge = d
	}
	compile := func(ps []string) (*regexp.Regexp, error) {
		if len(ps) == 0 {
			return nil, nil
		}
		return regexp.Compile("(" + strings.Join(ps, ")|(") + ")")
	}
	compileNamed := func(name string, ps []string) (*regexp.Regexp, error) {
		re, err := compile(ps)
		if err != nil {
			return nil, fmt.Errorf("rules: %s: %w", name, err)
		}
		return re, nil
	}
	alertRe, err := compile(cfg.AlertPatterns)
	if err != nil {
		return nil, err
	}
	resolveRe, err := compile(cfg.ResolvePatterns)
	if err != nil {
		return nil, err
	}
	closeRe, err := compile(cfg.ClosePatterns)
	if err != nil {
		return nil, err
	}
	mentionExpr := "@" + regexp.QuoteMeta(meName) + "($|[\\s\\x{3000}，,。.；;:：!！?？、])"
	if cfg.MentionPattern != "" {
		mentionExpr = cfg.MentionPattern
	}
	mentionRe, err := regexp.Compile(mentionExpr)
	if err != nil {
		return nil, fmt.Errorf("mention pattern: %w", err)
	}
	muteChatRe, err := compileNamed("mute_chats", cfg.MuteChats)
	if err != nil {
		return nil, err
	}
	muteSenderRe, err := compileNamed("mute_senders", cfg.MuteSenders)
	if err != nil {
		return nil, err
	}
	muteTextRe, err := compileNamed("mute_patterns", cfg.MutePatterns)
	if err != nil {
		return nil, err
	}
	alertChatAllowRe, err := compileNamed("alert_chat_allow", cfg.AlertChatAllow)
	if err != nil {
		return nil, err
	}
	alertChatDenyRe, err := compileNamed("alert_chat_deny", cfg.AlertChatDeny)
	if err != nil {
		return nil, err
	}
	mentionChatAllowRe, err := compileNamed("mention_chat_allow", cfg.MentionChatAllow)
	if err != nil {
		return nil, err
	}
	mentionChatDenyRe, err := compileNamed("mention_chat_deny", cfg.MentionChatDeny)
	if err != nil {
		return nil, err
	}
	followSenderRe, err := compileNamed("follow_senders", cfg.FollowSenders)
	if err != nil {
		return nil, err
	}
	followChatRe, err := compileNamed("follow_chats", cfg.FollowChats)
	if err != nil {
		return nil, err
	}
	followAppRe, err := compileNamed("follow_apps", cfg.FollowApps)
	if err != nil {
		return nil, err
	}
	followMemberRules := make([]followMemberRule, 0, len(cfg.FollowChatMembers))
	for i, rule := range cfg.FollowChatMembers {
		if strings.TrimSpace(rule.Chat) == "" {
			return nil, fmt.Errorf("follow_chat_members[%d].chat 不能为空", i)
		}
		chatRe, err := regexp.Compile(rule.Chat)
		if err != nil {
			return nil, fmt.Errorf("follow_chat_members[%d].chat: %w", i, err)
		}
		memberRe, err := compile(rule.Members)
		if err != nil {
			return nil, fmt.Errorf("follow_chat_members[%d].members: %w", i, err)
		}
		if memberRe == nil {
			continue
		}
		followMemberRules = append(followMemberRules, followMemberRule{chat: chatRe, members: memberRe})
	}
	pendingSenderDenyRe, err := compileNamed("pending.sender_deny", cfg.Pending.SenderDeny)
	if err != nil {
		return nil, err
	}
	pendingTextDenyRe, err := compileNamed("pending.text_deny", cfg.Pending.TextDeny)
	if err != nil {
		return nil, err
	}
	activityChatExcludeRe, err := compileNamed("activity.exclude_chats", cfg.Activity.ExcludeChats)
	if err != nil {
		return nil, err
	}
	activitySenderExcludeRe, err := compileNamed("activity.exclude_senders", cfg.Activity.ExcludeSenders)
	if err != nil {
		return nil, err
	}
	activityTextExcludeRe, err := compileNamed("activity.exclude_patterns", cfg.Activity.ExcludePatterns)
	if err != nil {
		return nil, err
	}
	e := &Engine{
		cfg:                     cfg,
		maxAge:                  maxAge,
		senders:                 map[string]struct{}{},
		alertRe:                 alertRe,
		resolveRe:               resolveRe,
		mentionRe:               mentionRe,
		closeRe:                 closeRe,
		linkRe:                  regexp.MustCompile(`^https?://\S+$`),
		muteChatRe:              muteChatRe,
		muteSenderRe:            muteSenderRe,
		muteTextRe:              muteTextRe,
		alertChatAllowRe:        alertChatAllowRe,
		alertChatDenyRe:         alertChatDenyRe,
		mentionChatAllowRe:      mentionChatAllowRe,
		mentionChatDenyRe:       mentionChatDenyRe,
		followSenderRe:          followSenderRe,
		followChatRe:            followChatRe,
		followMemberRules:       followMemberRules,
		followAppRe:             followAppRe,
		pendingSenderDenyRe:     pendingSenderDenyRe,
		pendingTextDenyRe:       pendingTextDenyRe,
		activityChatExcludeRe:   activityChatExcludeRe,
		activitySenderExcludeRe: activitySenderExcludeRe,
		activityTextExcludeRe:   activityTextExcludeRe,
	}
	for _, s := range cfg.AlertSenders {
		e.senders[s] = struct{}{}
	}
	for _, p := range cfg.CorrelationPatterns {
		re, err := regexp.Compile(p)
		if err != nil {
			return nil, fmt.Errorf("correlation pattern %q: %w", p, err)
		}
		if re.NumSubexp() < 1 {
			return nil, fmt.Errorf("correlation pattern %q 必须包含至少一个捕获组", p)
		}
		e.corrRes = append(e.corrRes, re)
	}
	return e, nil
}

// HandleMessage 处理一条新消息，返回发生变化的条目 ID。
func (e *Engine) HandleMessage(ctx context.Context, st ItemStore, m store.Message) ([]string, error) {
	var changed []string
	if m.SenderIsMe {
		items, err := st.OpenItemsForChatKinds(ctx, m.ChatID, []string{"pending", "mention", "follow", "app"})
		if err != nil {
			return nil, err
		}
		for _, it := range items {
			// 只有不早于条目最后一条相关消息的本人消息才可化解。批量/乱序
			// 处理时旧消息可能晚到，不能让它化解在其之后才出现的待办。
			// 同一秒（m.SendTime == it.LastSeen）视为已回复，仍触发化解。
			if m.SendTime.Before(it.LastSeen) {
				continue
			}
			switch {
			case it.Kind == "pending" && !m.IsGroup:
				if ok, _ := st.SetItemState(ctx, it.ID, store.StateDone, "auto:replied", m.SendTime); ok {
					changed = append(changed, it.ID)
				}
			case it.Kind == "mention":
				if ok, _ := st.SetItemState(ctx, it.ID, store.StateResolved, "auto:replied", m.SendTime); ok {
					changed = append(changed, it.ID)
				}
			case it.Kind == "follow", it.Kind == "app":
				if ok, _ := st.SetItemState(ctx, it.ID, store.StateDone, "auto:replied", m.SendTime); ok {
					changed = append(changed, it.ID)
				}
			}
		}
		return changed, nil
	}

	alertByText := e.alertRe != nil && e.alertRe.MatchString(m.Text)
	resolveMatch := e.resolveRe != nil && e.resolveRe.MatchString(m.Text)
	// 纯成功通知：即使发送者是告警机器人，也不得创建/计数告警；只按
	// correlation key 尝试化解既有告警。该标记只约束告警 upsert，
	// @我 等其他规则照常执行。
	resolveOnly := resolveMatch && !alertByText

	appHit := !resolveOnly && strings.TrimSpace(m.Text) != "" && e.appFollowed(m)
	alertHit := !appHit && e.isAlert(m) && !resolveOnly
	if alertHit {
		id, corr, err := e.alertTarget(ctx, st, m)
		if err != nil {
			return nil, err
		}
		cur, err := st.GetItem(ctx, id)
		if err != nil {
			return nil, err
		}
		it := store.Item{
			ID: id, Kind: "alert", ChatID: m.ChatID, ChatName: m.ChatName, IsGroup: m.IsGroup,
			Title: headline(m.Text), Snippet: snippet(m.Text), Severity: "high",
			CorrelationKey: corr, Count: 1, FirstSeen: m.SendTime, LastSeen: m.SendTime,
			State: store.StateNew, MsgKeys: []string{m.Key},
		}
		if cur != nil {
			// 归并时保留首条消息的标题；FirstSeen/LastSeen 取真正的最早/最晚，
			// 与消息到达顺序无关（网关可能新→旧返回，跨轮也可能乱序补拉）。
			it.Title = cur.Title
			it.Count = cur.Count + 1
			it.FirstSeen = cur.FirstSeen
			if it.FirstSeen.IsZero() || m.SendTime.Before(it.FirstSeen) {
				it.FirstSeen = m.SendTime
			}
			it.LastSeen = cur.LastSeen
			if m.SendTime.After(it.LastSeen) {
				it.LastSeen = m.SendTime
			}
			// 只有当前消息是已见最新时才更新摘要，避免旧消息覆盖新摘要。
			it.Snippet = cur.Snippet
			if !m.SendTime.Before(cur.LastSeen) {
				it.Snippet = snippet(m.Text)
			}
			keys := make([]string, 0, len(cur.MsgKeys)+1)
			keys = append(keys, cur.MsgKeys...)
			keys = append(keys, m.Key)
			if len(keys) > maxAlertMsgKeys {
				keys = keys[len(keys)-maxAlertMsgKeys:]
			}
			it.MsgKeys = keys
			// 已化解/已忽略/已处理的告警收到同流水线的新告警消息时重新打开。
			// 只有不早于该条目已见最新消息（cur.LastSeen）的消息才可重开：
			// 重试/补拉窗口可能晚到更旧的消息，不能把已处理告警打回 new。
			// Count/FirstSeen/LastSeen/摘要仍按上面的 min/max/newest 规则归并。
			it.State, it.StateReason = cur.State, cur.StateReason
			switch cur.State {
			case store.StateResolved, store.StateDismissed, store.StateDone:
				if !m.SendTime.Before(cur.LastSeen) {
					it.State, it.StateReason = store.StateNew, "auto:reopened"
				}
			}
		}
		if err := st.UpsertItem(ctx, it); err != nil {
			return nil, err
		}
		changed = append(changed, id)
	}

	if resolveMatch {
		if corr := e.correlationKey(m.Text); corr != "" {
			id := "alert:" + corr
			if ok, err := st.SetItemState(ctx, id, store.StateResolved, "auto:resolved", m.SendTime); err == nil && ok {
				changed = append(changed, id)
			}
		}
	}

	mentionHit := !appHit && m.IsGroup && e.mentionAllowed(m) && e.mentionRe.MatchString(m.Text)
	if mentionHit {
		id := "mention:" + m.Key
		it := store.Item{
			ID: id, Kind: "mention", ChatID: m.ChatID, ChatName: m.ChatName, IsGroup: true,
			Title: headline(m.Text), Snippet: snippet(m.Text), Severity: "high",
			Count: 1, FirstSeen: m.SendTime, LastSeen: m.SendTime, State: store.StateNew,
			MsgKeys: []string{m.Key},
		}
		if err := st.UpsertItem(ctx, it); err != nil {
			return nil, err
		}
		changed = append(changed, id)
	}

	if appHit {
		id := "app:" + m.Key
		cur, err := st.GetItem(ctx, id)
		if err != nil {
			return nil, err
		}
		if cur == nil {
			title := headline(m.Text)
			if m.Sender != "" {
				title = m.Sender + "：" + title
			}
			it := store.Item{
				ID: id, Kind: "app", ChatID: m.ChatID, ChatName: m.ChatName, IsGroup: m.IsGroup,
				Title: title, Snippet: snippet(m.Text), Severity: "normal",
				Count: 1, FirstSeen: m.SendTime, LastSeen: m.SendTime,
				State: store.StateNew, MsgKeys: []string{m.Key},
			}
			if err := st.UpsertItem(ctx, it); err != nil {
				return nil, err
			}
			changed = append(changed, id)
		}
	}

	if !appHit && !alertHit && !mentionHit && !resolveOnly && !m.SenderIsMe &&
		strings.TrimSpace(m.Text) != "" && e.followed(m) {
		id := "follow:" + m.Key
		cur, err := st.GetItem(ctx, id)
		if err != nil {
			return nil, err
		}
		if cur == nil {
			title := headline(m.Text)
			if m.Sender != "" {
				title = m.Sender + "：" + title
			}
			it := store.Item{
				ID: id, Kind: "follow", ChatID: m.ChatID, ChatName: m.ChatName, IsGroup: m.IsGroup,
				Title: title, Snippet: snippet(m.Text), Severity: "normal",
				Count: 1, FirstSeen: m.SendTime, LastSeen: m.SendTime,
				State: store.StateNew, MsgKeys: []string{m.Key},
			}
			if err := st.UpsertItem(ctx, it); err != nil {
				return nil, err
			}
			changed = append(changed, id)
		}
	}
	return changed, nil
}

// RefreshPending 根据私聊最后一条消息生成待回复条目。now 用于时效判定。
func (e *Engine) RefreshPending(ctx context.Context, st ItemStore, chatID, chatName string, last store.Message, now time.Time) ([]string, error) {
	if last.IsGroup || last.SenderIsMe ||
		(last.Type != "" && last.Type != "text") || e.isClosedText(last.Text) ||
		!e.pendingAllowed(last) {
		return nil, nil
	}
	if now.Sub(last.SendTime) > e.maxAge {
		return nil, nil
	}
	id := "pending:" + last.Key
	cur, err := st.GetItem(ctx, id)
	if err != nil {
		return nil, err
	}
	// 条目按消息 key 去重：已存在（无论 new/done/dismissed/resolved/expired）
	// 一律不动，既不清空状态也不复活终态。
	if cur != nil {
		return nil, nil
	}
	it := store.Item{
		ID: id, Kind: "pending", ChatID: chatID, ChatName: chatName,
		Title: chatName, Snippet: snippet(last.Text), Severity: "normal",
		Count: 1, FirstSeen: last.SendTime, LastSeen: last.SendTime,
		State: store.StateNew, MsgKeys: []string{last.Key},
	}
	if err := st.UpsertItem(ctx, it); err != nil {
		return nil, err
	}
	return []string{id}, nil
}

// ExpirePending 把超过 max_age 仍未处理的待回复条目置为 expired。
// 存储层按 last_seen < cutoff 过滤后再限制批量，引擎分批排空，积压不会饿死。
func (e *Engine) ExpirePending(ctx context.Context, st ItemStore, now time.Time) ([]string, error) {
	cutoff := now.Add(-e.maxAge)
	const batch = 500
	var changed []string
	for {
		items, err := st.ListPendingBefore(ctx, cutoff, batch)
		if err != nil {
			return nil, err
		}
		if len(items) == 0 {
			break
		}
		expired := 0
		for _, it := range items {
			if ok, _ := st.SetItemState(ctx, it.ID, store.StateExpired, "auto:expired", now); ok {
				expired++
				changed = append(changed, it.ID)
			}
		}
		if len(items) < batch || expired == 0 {
			break
		}
	}
	return changed, nil
}

func (e *Engine) isAlert(m store.Message) bool {
	if !e.alertAllowed(m) {
		return false
	}
	if _, ok := e.senders[m.Sender]; ok {
		return true
	}
	return e.alertRe != nil && e.alertRe.MatchString(m.Text)
}

func matchesAny(re *regexp.Regexp, values ...string) bool {
	if re == nil {
		return false
	}
	for _, v := range values {
		if re.MatchString(v) {
			return true
		}
	}
	return false
}

func chatMatches(re *regexp.Regexp, m store.Message) bool {
	return matchesAny(re, m.ChatID, m.ChatName)
}

// muted 是全局静音：命中后不创建新的 alert/mention/pending；已有条目仍可
// 通过本人回复/成功消息正常化解。
func (e *Engine) muted(m store.Message) bool {
	return chatMatches(e.muteChatRe, m) ||
		matchesAny(e.muteSenderRe, m.Sender) ||
		matchesAny(e.muteTextRe, m.Text)
}

// followed 判断一条消息是否命中关注对象。全局静音优先于关注。
func (e *Engine) followed(m store.Message) bool {
	if e.muted(m) {
		return false
	}
	if e.followSenderRe != nil && matchesAny(e.followSenderRe, m.Sender) {
		return true
	}
	if e.followChatRe != nil && chatMatches(e.followChatRe, m) {
		return true
	}
	if m.IsGroup {
		for _, rule := range e.followMemberRules {
			if rule.chat.MatchString(m.ChatID) || rule.chat.MatchString(m.ChatName) {
				if rule.members.MatchString(m.Sender) {
					return true
				}
			}
		}
	}
	return false
}

// MatchesFollowApp 判断一段应用通知文本是否命中「关注的应用」。用于
// 通知中心里的应用消息（不在 messages 表，无法走 HandleMessage）。
func (e *Engine) MatchesFollowApp(text string) bool {
	return e != nil && e.followAppRe != nil && e.followAppRe.MatchString(text)
}

// appFollowed 判断消息是否来自「关注的应用」：匹配会话名/ID 或发送人。
func (e *Engine) appFollowed(m store.Message) bool {
	if e.muted(m) || e.followAppRe == nil {
		return false
	}
	return chatMatches(e.followAppRe, m) || matchesAny(e.followAppRe, m.Sender)
}

func (e *Engine) alertAllowed(m store.Message) bool {
	if e.muted(m) {
		return false
	}
	if chatMatches(e.alertChatDenyRe, m) {
		return false
	}
	return e.alertChatAllowRe == nil || chatMatches(e.alertChatAllowRe, m)
}

func (e *Engine) mentionAllowed(m store.Message) bool {
	if e.muted(m) {
		return false
	}
	if chatMatches(e.mentionChatDenyRe, m) {
		return false
	}
	return e.mentionChatAllowRe == nil || chatMatches(e.mentionChatAllowRe, m)
}

func (e *Engine) pendingAllowed(m store.Message) bool {
	return !e.muted(m) &&
		!matchesAny(e.pendingSenderDenyRe, m.Sender) &&
		!matchesAny(e.pendingTextDenyRe, m.Text)
}

func (e *Engine) activityExcluded(m store.Message) bool {
	return chatMatches(e.activityChatExcludeRe, m) ||
		matchesAny(e.activitySenderExcludeRe, m.Sender) ||
		matchesAny(e.activityTextExcludeRe, m.Text)
}

// FilterActivity 按 activity.exclude_* 规则过滤动态列表；只影响展示，不改库。
func (e *Engine) FilterActivity(msgs []store.Message) []store.Message {
	if e == nil {
		return msgs
	}
	out := make([]store.Message, 0, len(msgs))
	for _, m := range msgs {
		if e.activityExcluded(m) {
			continue
		}
		out = append(out, m)
	}
	return out
}

// HasActivityFilter 报告是否配置了动态过滤（供 UI/API 展示提示）。
func (e *Engine) HasActivityFilter() bool {
	return e != nil && (e.activityChatExcludeRe != nil ||
		e.activitySenderExcludeRe != nil || e.activityTextExcludeRe != nil)
}

// alertTarget 计算告警条目的 ID 与归并键。
//
// 有流水线关联键时按 pipeline:<id> 归并且不做内容去重（同一流水线的不同
// 阶段消息仍各自计数）。没有关联键时按内容哈希去重：只在本会话 open 告警
// 中查找同一 hash 且 LastSeen 落在窗口内的条目，命中则复用其 ID/归并键，
// 让既有 upsert 路径只增加 Count；窗口用消息时间差的绝对值，乱序翻页
// （旧消息晚到）仍能归并，超过窗口的旧条目不再合并。
func (e *Engine) alertTarget(ctx context.Context, st ItemStore, m store.Message) (string, string, error) {
	if corr := e.correlationKey(m.Text); corr != "" {
		return "alert:" + corr, corr, nil
	}
	corr := "hash:" + contentHash(m.Text)
	items, err := st.OpenItemsForChatKinds(ctx, m.ChatID, []string{"alert"})
	if err != nil {
		return "", "", err
	}
	for _, it := range items {
		if it.CorrelationKey != corr {
			continue
		}
		diff := it.LastSeen.Sub(m.SendTime)
		if diff < 0 {
			diff = -diff
		}
		if diff <= alertHashMergeWindow {
			return it.ID, it.CorrelationKey, nil
		}
	}
	return "alert:msg:" + m.Key, corr, nil
}

// contentHash 返回归一化文本（空白折叠）的 SHA-256 前 8 字节 hex。
func contentHash(text string) string {
	norm := strings.Join(strings.Fields(text), " ")
	sum := sha256.Sum256([]byte(norm))
	return hex.EncodeToString(sum[:8])
}

func (e *Engine) correlationKey(text string) string {
	for _, re := range e.corrRes {
		if mm := re.FindStringSubmatch(text); len(mm) > 1 && mm[1] != "" {
			return e.cfg.CorrelationPrefix + mm[1]
		}
	}
	return ""
}

func (e *Engine) isClosedText(text string) bool {
	t := strings.TrimSpace(text)
	if t == "" {
		return true // 非文本消息没有可判断的内容
	}
	if e.linkRe.MatchString(t) {
		return true
	}
	return e.closeRe != nil && e.closeRe.MatchString(t)
}

func headline(text string) string {
	t := strings.TrimSpace(strings.SplitN(text, "\n", 2)[0])
	if t == "" {
		return snippet(text)
	}
	return snippetOf(t, 120)
}

func snippet(text string) string {
	t := strings.Join(strings.Fields(text), " ")
	return snippetOf(t, 200)
}

func snippetOf(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n])
}
