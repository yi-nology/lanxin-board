// Package service 是 API 与 MCP 共用的用例层。
package service

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/oekit/concurrency/singleflight"
	"github.com/oekit/logx"
	auditchain "github.com/oekit/pkg/auditchain"
	"github.com/oekit/pkg/cache"
	bizerr "github.com/oekit/pkg/errors"

	"lanxin-board/internal/appconf"
	"lanxin-board/internal/audit"
	"lanxin-board/internal/events"
	"lanxin-board/internal/lanxinsource"
	"lanxin-board/internal/llmx"
	"lanxin-board/internal/otp"
	"lanxin-board/internal/rules"
	"lanxin-board/internal/store"
	"lanxin-board/internal/syncer"

	"lanxin-board/internal/fsutil"
)

// Lanxin 是 service 需要的外发能力（*lanxinsource.Source 已满足，测试用假实现）。
type Lanxin interface {
	SendText(ctx context.Context, chatID, text string, isGroup bool) (string, error)
	Revoke(ctx context.Context, msgID string, isGroup bool) error
	AuthStatus() lanxinsource.AuthStatus
}

// 审计来源只允许 spec §7.9 的 ui|mcp。空串用于直接调用 service 的内部路径，
// 归一为 ui（HTTP 层未带 X-Board-Origin 时的默认值）。
const (
	originUI  = "ui"
	originMCP = "mcp"
)

// normalizeOrigin 校验并归一审计来源；规范外取值拒绝，避免审计出现第三态。
func normalizeOrigin(origin string) (string, error) {
	switch origin {
	case "", originUI:
		return originUI, nil
	case originMCP:
		return originMCP, nil
	default:
		return "", bizerr.NewBadRequestError("未知来源: " + origin)
	}
}

type Deps struct {
	Store  *store.Store
	Syncer *syncer.Syncer
	Hub    *events.Hub
	Audit  *audit.Log
	Lanxin Lanxin
	Cfg    *appconf.Config
	// LLM 可选注入（测试/嵌入场景）；nil 时按 Cfg.LLM 构造。
	LLM *llmx.Client
	// Rules 可选注入：提供动态视图过滤与规则提示；nil 时不过滤。
	Rules *rules.Engine
	// RulesName 是规则里 @我 判定使用的本人显示名；空时回退 "我"。
	RulesName string
	// ConfigPath 是 config.yaml 的绝对路径；设置页读写配置时使用。
	ConfigPath string
	// CodesFunc 可选注入验证码来源（测试）；nil 时读取消息库 + 本机通知。
	CodesFunc func(context.Context) ([]otp.Code, error)
}

type Service struct {
	st         *store.Store
	syn        *syncer.Syncer
	hub        *events.Hub
	audit      *audit.Log
	lanxin     Lanxin
	cfg        *appconf.Config
	llm        *llmx.Client
	rules      *rules.Engine
	rulesMu    sync.RWMutex
	rulesName  string
	configPath string
	codesFunc  func(context.Context) ([]otp.Code, error)

	// 并发扫描合并：同一 fullDays 的并发 Scan 共享同一轮 Tick 结果（等待者
	// 不再被 429 拒绝）；不同窗口仍由 scanMu 串行/拒绝，保证 Syncer 的内存
	// 重试集合不并发。破坏性变更：429 语义从「任何并发都拒绝」收窄为
	// 「不同扫描意图并发才拒绝」。
	scanFlight *singleflight.Flight[syncer.TickResult]
	scanMu     sync.Mutex

	syncMu   sync.Mutex
	lastTick time.Time
	lastErr  string

	// 三块内存缓存统一走 oekit cache-aside + singleflight：回源函数按调用
	// 注入（GetOrLoadWithSource），同 key 并发只回源一次；force 语义用
	// Del + 回源实现。后台清扫关闭（TTL 过期由读路径惰性删除 + MaxSize
	// 上界兜底），避免测试/嵌入场景常驻清扫 goroutine。
	codesCache  *cache.SingleFlightCache[[]otp.Code]
	digestCache *cache.SingleFlightCache[DigestResult]

	// budgetMu 保护每日 LLM 调用预算的读-判-写。预算由日报、分诊、建议
	// 回复共用，必须在同一把锁内自增，否则并发点击会超出上限。
	budgetMu sync.Mutex

	// 建议回复缓存（键含 itemID+lastSeen+model）。
	suggestCache *cache.SingleFlightCache[[]string]
}

func New(d Deps) *Service {
	s := &Service{st: d.Store, syn: d.Syncer, hub: d.Hub, audit: d.Audit, lanxin: d.Lanxin, cfg: d.Cfg,
		rules:      d.Rules,
		rulesName:  d.RulesName,
		configPath: d.ConfigPath,
		codesFunc:  d.CodesFunc,
		scanFlight: &singleflight.Flight[syncer.TickResult]{}}
	s.llm = d.LLM
	if s.llm == nil {
		var cfg appconf.LLM
		if d.Cfg != nil {
			cfg = d.Cfg.LLM
		}
		client, err := llmx.New(cfg)
		if err != nil {
			// LLM 是可选能力：构造失败只降级为规则摘要，不影响 daemon 启动。
			logx.WithService("service").Warn("LLM 客户端初始化失败，日报将使用规则摘要", logx.ErrKey, err)
		} else {
			s.llm = client
		}
	}
	cloneStrings := func(v *[]string) *[]string {
		c := append([]string(nil), (*v)...)
		return &c
	}
	s.codesCache = cache.NewSingleFlightCache(cache.NewLocalCache(cache.LocalConfig[[]otp.Code]{
		TTL:               codesCacheTTL,
		MaxSize:           1,
		StaleIfError:      true,
		NoBackgroundSweep: true,
		Source:            s.loadCodesSource,
		CloneOnRead: func(v *[]otp.Code) *[]otp.Code {
			c := append([]otp.Code(nil), (*v)...)
			return &c
		},
	}))
	s.digestCache = cache.NewSingleFlightCache(cache.NewLocalCache(cache.LocalConfig[DigestResult]{
		TTL:               digestCacheTTL,
		MaxSize:           8,
		NoBackgroundSweep: true,
	}))
	s.suggestCache = cache.NewSingleFlightCache(cache.NewLocalCache(cache.LocalConfig[[]string]{
		TTL:               suggestCacheTTL,
		MaxSize:           64,
		NoBackgroundSweep: true,
		CloneOnRead:       cloneStrings,
	}))
	return s
}

type ReplyReq struct {
	ChatID   string `json:"chatID" validate:"required"`
	ChatName string `json:"chatName"`
	IsGroup  bool   `json:"isGroup"`
	Text     string `json:"text" validate:"required,max=4000"`
	Confirm  bool   `json:"confirm"`
}

type RevokeReq struct {
	MsgID   string `json:"msgID" validate:"required"`
	ChatID  string `json:"chatID"`
	IsGroup bool   `json:"isGroup"`
}

type SyncStatus struct {
	LastTick time.Time `json:"lastTick"`
	LastErr  string    `json:"lastErr,omitempty"`
}

type StateDTO struct {
	Counts Counts                  `json:"counts"`
	Items  []store.Item            `json:"items"`
	Auth   lanxinsource.AuthStatus `json:"auth"`
	Sync   SyncStatus              `json:"sync"`
	// ActivityFiltered 表示动态视图被 rules.yaml 的 activity.exclude_* 过滤。
	ActivityFiltered bool `json:"activity_filtered"`
}

type Counts struct {
	Attention int `json:"attention"`
	Pending   int `json:"pending"`
	// 按类型拆分的全量计数，供页面 chip 和分页加载使用；不受单页 500 条限制。
	Alert   int `json:"alert"`
	Mention int `json:"mention"`
	Follow  int `json:"follow"`
	App     int `json:"app"`
	Chats   int `json:"chats"`
}

func (s *Service) State(ctx context.Context) (StateDTO, error) {
	// Items 仍是 500 条页面切片；Counts 必须用 SQL COUNT(*) 统计全量，
	// 否则积压超过 500 后计数会冻结在 500（页面数字与真实积压不符）。
	open, err := s.st.ListItems(ctx, "", store.StateNew, 500)
	if err != nil {
		return StateDTO{}, err
	}
	// 一次 GROUP BY 拿到各 kind 全量计数（替代 5 次逐 kind COUNT）；
	// 去重会话数单独一条聚合查询。
	byKind, err := s.st.CountItemsByKind(ctx, store.StateNew)
	if err != nil {
		return StateDTO{}, err
	}
	chats, err := s.st.CountItemChats(ctx, store.StateNew, []string{"alert", "mention", "follow", "app"})
	if err != nil {
		return StateDTO{}, err
	}
	alert, mention, follow, app := byKind["alert"], byKind["mention"], byKind["follow"], byKind["app"]
	return StateDTO{
		Items: open,
		Auth:  s.AuthStatus(),
		Sync:  s.SyncStatus(),
		Counts: Counts{
			Attention: int(alert + mention + follow + app),
			Pending:   int(byKind["pending"]),
			Alert:     int(alert),
			Mention:   int(mention),
			Follow:    int(follow),
			App:       int(app),
			Chats:     int(chats),
		},
		ActivityFiltered: s.ActivityFiltered(),
	}, nil
}

func (s *Service) Items(ctx context.Context, kind, state string) ([]store.Item, error) {
	return s.ItemsPage(ctx, kind, state, 500, 0)
}

// ItemsPage 读取一页条目；limit 上限 500，offset 非法值按 0 处理。
func (s *Service) ItemsPage(ctx context.Context, kind, state string, limit, offset int) ([]store.Item, error) {
	if limit <= 0 || limit > 500 {
		limit = 500
	}
	if offset < 0 {
		offset = 0
	}
	return s.st.ListItemsPage(ctx, kind, state, limit, offset)
}

func (s *Service) Activity(ctx context.Context, days int) ([]store.Message, error) {
	if days <= 0 || days > 30 {
		days = 2
	}
	msgs, err := s.st.Activity(ctx, time.Now().AddDate(0, 0, -days), 500)
	if err != nil {
		return nil, err
	}
	if eng := s.currentRules(); eng != nil {
		msgs = eng.FilterActivity(msgs)
	}
	return msgs, nil
}

func (s *Service) currentRules() *rules.Engine {
	s.rulesMu.RLock()
	eng := s.rules
	s.rulesMu.RUnlock()
	return eng
}

func (s *Service) setRules(eng *rules.Engine) {
	s.rulesMu.Lock()
	s.rules = eng
	s.rulesMu.Unlock()
}

// ActivityFiltered 报告动态视图是否受 rules.yaml 的 activity.exclude_* 过滤。
func (s *Service) ActivityFiltered() bool {
	return s.currentRules().HasActivityFilter()
}

// Chats 返回最近活跃会话及消息数，按最后消息时间倒序。days 默认 7
// （1..30），limit 默认 20（1..100）。
func (s *Service) Chats(ctx context.Context, days, limit int) ([]store.ChatSummary, error) {
	if days <= 0 || days > 30 {
		days = 7
	}
	if limit <= 0 {
		limit = 20
	}
	if limit > 100 {
		limit = 100
	}
	return s.st.RecentChats(ctx, time.Now().AddDate(0, 0, -days), limit)
}

// ChatHistory 返回某会话最近消息（倒序）。chatID 必填；days 默认 7
// （1..30），limit 默认 50（1..200）。
func (s *Service) ChatHistory(ctx context.Context, chatID string, days, limit int) ([]store.Message, error) {
	id := strings.TrimSpace(chatID)
	if id == "" {
		return nil, bizerr.NewBadRequestError("chatID 不能为空")
	}
	if days <= 0 || days > 30 {
		days = 7
	}
	if limit <= 0 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}
	return s.st.ChatMessages(ctx, id, time.Now().AddDate(0, 0, -days), limit)
}

// ItemContext 是「条目 + 该会话在条目最后出现时间之前的最近消息」。
// 用于 AI 回复前读上下文：消息按时间正序返回，便于模型理解对话顺序。
type ItemContext struct {
	Item     store.Item      `json:"item"`
	Messages []store.Message `json:"messages"`
}

// ItemContext 返回条目的对话上下文。limit 默认 20（1..50），只取条目
// lastSeen 之前的消息，避免把后续新消息混进当时的语境。
func (s *Service) ItemContext(ctx context.Context, itemID string, limit int) (ItemContext, error) {
	id := strings.TrimSpace(itemID)
	if id == "" {
		return ItemContext{}, bizerr.NewBadRequestError("条目 ID 不能为空")
	}
	it, err := s.st.GetItem(ctx, id)
	if err != nil {
		return ItemContext{}, err
	}
	if it == nil {
		return ItemContext{}, bizerr.NewNotFoundError("条目不存在: " + id)
	}
	if limit <= 0 {
		limit = 20
	}
	if limit > 50 {
		limit = 50
	}
	before := it.LastSeen
	if before.IsZero() {
		before = time.Now()
	} else {
		before = before.Add(time.Second)
	}
	msgs, err := s.st.ChatMessagesBefore(ctx, it.ChatID, before, limit)
	if err != nil {
		return ItemContext{}, err
	}
	// store 返回倒序；上下文按正序更符合对话阅读习惯。
	slices.Reverse(msgs)
	return ItemContext{Item: *it, Messages: msgs}, nil
}

// 搜索参数边界：与 MCP 工具、Web 搜索框保持一致。
const (
	defaultSearchDays  = 7
	maxSearchDays      = 30
	defaultSearchLimit = 50
	maxSearchLimit     = 200
	maxSearchQueryRune = 100
)

// Search 在保留期内按正文关键词搜索消息（最近在前）。query 必填，
// 空白/超长直接 400；days 默认 7、夹在 1..30；limit 默认 50、夹在 1..200。
func (s *Service) Search(ctx context.Context, query string, days, limit int) ([]store.Message, error) {
	q := strings.TrimSpace(query)
	if q == "" {
		return nil, bizerr.NewBadRequestError("搜索关键词不能为空")
	}
	if utf8.RuneCountInString(q) > maxSearchQueryRune {
		return nil, bizerr.NewBadRequestError("搜索关键词过长（最多 100 个字符）")
	}
	if days <= 0 {
		days = defaultSearchDays
	}
	if days > maxSearchDays {
		days = maxSearchDays
	}
	if limit <= 0 {
		limit = defaultSearchLimit
	}
	if limit > maxSearchLimit {
		limit = maxSearchLimit
	}
	return s.st.SearchMessages(ctx, q, time.Now().AddDate(0, 0, -days), limit)
}

func (s *Service) ItemAction(ctx context.Context, id, action, origin string) error {
	origin, err := normalizeOrigin(origin)
	if err != nil {
		return err
	}
	var state, reason string
	switch action {
	case "dismiss":
		state, reason = store.StateDismissed, "user"
	case "done":
		state, reason = store.StateDone, "user"
	case "reopen":
		state, reason = store.StateNew, "user"
	default:
		return bizerr.NewBadRequestError("未知操作: " + action)
	}
	// 条目只取一次：既做 404 判定，也给审计补上 ChatID/ChatName（审计要能
	// 追溯到具体会话；用户面上仍只回 not-found 或成功）。
	it, err := s.st.GetItem(ctx, id)
	if err != nil {
		return err
	}
	if it == nil {
		return bizerr.NewNotFoundError("条目不存在: " + id)
	}
	ok, err := s.st.SetItemState(ctx, id, state, reason, time.Now())
	if err != nil {
		return err
	}
	if !ok {
		// 状态已等于目标（重复点击）也视为成功；但若条目在两次查询之间
		// 被并发清理，则保持原有 404 语义。
		if cur, gerr := s.st.GetItem(ctx, id); gerr != nil || cur == nil {
			return bizerr.NewNotFoundError("条目不存在: " + id)
		}
	}
	s.appendAudit(audit.Event{Actor: "user", Action: action, Origin: origin, Result: "ok",
		ChatID: it.ChatID, ChatName: it.ChatName, MsgID: id, Ts: time.Now().Format(time.RFC3339Nano)})
	s.hub.Emit("state", `{"reason":"item"}`)
	return nil
}

// attentionKinds 是批量忽略允许的 kind：只清关注（告警/@我/关注对象/应用）。
// pending 不在范围内——待回复必须逐条处理，批量忽略会把需要回复的事项静默吞掉。
var attentionKinds = []string{"alert", "mention", "follow", "app"}

// DismissBatch 批量忽略某会话下的关注条目（alert/mention/follow），返回实际变更
// 的条目数。重复调用返回 0（SetItemState 只统计真实状态变化，幂等）。
// 审计只记会话 ID 与条数，不落任何消息正文/会话名。
func (s *Service) DismissBatch(ctx context.Context, chatID string, kinds []string, origin string) (int, error) {
	origin, err := normalizeOrigin(origin)
	if err != nil {
		return 0, err
	}
	chatID = strings.TrimSpace(chatID)
	if chatID == "" {
		return 0, bizerr.NewBadRequestError("chatID 不能为空")
	}
	if len(kinds) == 0 {
		// 缺省只清关注类；attentionKinds 只读，不会被下方校验修改。
		kinds = attentionKinds
	}
	// 去重并校验：未知 kind 直接 400，避免把 pending 等条目误判为「关注」。
	allowed := make(map[string]struct{}, len(attentionKinds))
	for _, k := range attentionKinds {
		allowed[k] = struct{}{}
	}
	selected := make(map[string]struct{}, len(kinds))
	query := make([]string, 0, len(kinds))
	for _, k := range kinds {
		k = strings.TrimSpace(k)
		if _, ok := allowed[k]; !ok {
			return 0, bizerr.NewBadRequestError("kinds 只支持 alert/mention/follow/app（收到 " + k + "）")
		}
		if _, dup := selected[k]; dup {
			continue
		}
		selected[k] = struct{}{}
		query = append(query, k)
	}

	items, err := s.st.OpenItemsForChatKinds(ctx, chatID, query)
	if err != nil {
		s.appendBatchAudit(chatID, origin, "error")
		return 0, err
	}
	now := time.Now()
	n := 0
	for _, it := range items {
		// SQL 已按 kind IN 过滤；这里再精确判定一次，防止将来 SQL 放宽后
		// 误伤其他 kind（例如 pending）。
		if _, ok := selected[it.Kind]; !ok {
			continue
		}
		changed, serr := s.st.SetItemState(ctx, it.ID, store.StateDismissed, "user:batch", now)
		if serr != nil {
			s.appendBatchAudit(chatID, origin, "error")
			return n, serr
		}
		if changed {
			n++
		}
	}
	// Event 没有计数字段：条数放进 Result（ok:N），便于审计核对批量规模。
	s.appendBatchAudit(chatID, origin, fmt.Sprintf("ok:%d", n))
	if n > 0 {
		s.hub.Emit("state", `{"reason":"dismiss_batch"}`)
	}
	return n, nil
}

// appendBatchAudit 写一条批量忽略审计；失败只记日志（appendAudit 语义）。
func (s *Service) appendBatchAudit(chatID, origin, result string) {
	s.appendAudit(audit.Event{Actor: "user", Action: "dismiss_batch", ChatID: chatID,
		Origin: origin, Result: result, Ts: time.Now().Format(time.RFC3339Nano)})
}

// appendAudit 写审计事件；失败只记日志，不改变用户可见的成功/失败语义
// （审计不可用不应让已生效的条目操作报错）。
func (s *Service) appendAudit(ev audit.Event) {
	if err := s.audit.Append(ev); err != nil {
		logx.WithService("service").Error("审计写入失败", logx.ErrKey, err)
	}
}

func (s *Service) Reply(ctx context.Context, req ReplyReq, origin string) (string, error) {
	origin, err := normalizeOrigin(origin)
	if err != nil {
		return "", err
	}
	// MCP 的工具清单与白名单是 MCP 进程启动时的快照；长驻进程不会感知配置
	// 变更。所以 MCP 来源的发送必须以 daemon 当前配置为准再校验一次：关掉
	// allow_send 或移除白名单会话后，旧 MCP 进程不能继续代发。
	if origin == originMCP {
		if reason := s.mcpSendDenied(req.ChatID); reason != "" {
			s.appendAudit(audit.Event{Actor: "user", Action: "reply", ChatID: req.ChatID,
				ChatName: req.ChatName, TextHash: audit.HashText(req.Text), Origin: origin,
				Result: "error", ErrCode: 403, Ts: time.Now().Format(time.RFC3339Nano)})
			return "", bizerr.NewForbiddenError(reason)
		}
	}
	if req.IsGroup && !req.Confirm {
		return "", bizerr.NewBadRequestError("群聊回复需要二次确认（confirm=true）")
	}
	msgID, err := s.lanxin.SendText(ctx, req.ChatID, req.Text, req.IsGroup)
	if err != nil {
		code := 0
		if be, ok := bizerr.AsBizError(err); ok {
			code = be.BizCode
		}
		s.appendAudit(audit.Event{Actor: "user", Action: "reply", ChatID: req.ChatID,
			ChatName: req.ChatName, TextHash: audit.HashText(req.Text), Origin: origin,
			Result: "error", ErrCode: code, Ts: time.Now().Format(time.RFC3339Nano)})
		return "", err
	}
	items, _ := s.st.OpenItemsForChat(ctx, req.ChatID)
	for _, it := range items {
		_, _ = s.st.SetItemState(ctx, it.ID, store.StateDone, "auto:replied", time.Now())
	}
	s.appendAudit(audit.Event{Actor: "user", Action: "reply", ChatID: req.ChatID,
		ChatName: req.ChatName, TextHash: audit.HashText(req.Text), Origin: origin,
		Result: "ok", MsgID: msgID, Ts: time.Now().Format(time.RFC3339Nano)})
	s.hub.Emit("state", `{"reason":"reply"}`)
	return msgID, nil
}

// mcpSendDenied 返回拒绝原因（空串 = 放行）。只检查 daemon 当前配置：
// allow_send 必须为 true，且 chatID 精确命中 send_allowlist。
// cfg 为 nil（未装配配置的测试/嵌入场景）时 fail-closed。
func (s *Service) mcpSendDenied(chatID string) string {
	if s.cfg == nil || !s.cfg.Mcp.AllowSend {
		return "MCP 发送未启用（mcp.allow_send=false）；修改配置后需重启 daemon"
	}
	for _, id := range s.cfg.Mcp.SendAllowlist {
		if id == chatID {
			return ""
		}
	}
	return "会话不在 mcp.send_allowlist 中: " + chatID
}

func (s *Service) Revoke(ctx context.Context, req RevokeReq, origin string) error {
	origin, err := normalizeOrigin(origin)
	if err != nil {
		return err
	}
	if err := s.lanxin.Revoke(ctx, req.MsgID, req.IsGroup); err != nil {
		return err
	}
	s.appendAudit(audit.Event{Actor: "user", Action: "revoke", ChatID: req.ChatID,
		Origin: origin, Result: "ok", MsgID: req.MsgID, Ts: time.Now().Format(time.RFC3339Nano)})
	s.hub.Emit("state", `{"reason":"revoke"}`)
	return nil
}

func (s *Service) Scan(ctx context.Context, fullDays int) (syncer.TickResult, error) {
	// 同一扫描意图（同 fullDays）的并发调用合并为一轮 Tick，等待者共享结果；
	// 不同窗口的意图由 leader 内的 scanMu.TryLock 快速拒绝（429），保证
	// Syncer 的游标/内存重试集合绝不并发。
	key := "scan"
	if fullDays > 0 {
		key = fmt.Sprintf("scan:full:%d", fullDays)
	}
	return s.scanFlight.Do(ctx, key, func(ctx context.Context) (syncer.TickResult, error) {
		if !s.scanMu.TryLock() {
			return syncer.TickResult{}, bizerr.NewBizErrorWithStatus(42901, 429, "扫描进行中，请稍后再试")
		}
		defer s.scanMu.Unlock()
		var since time.Time
		if fullDays > 0 {
			since = time.Now().AddDate(0, 0, -fullDays)
		}
		res, err := s.syn.Tick(ctx, since)
		s.NoteTick(res, err)
		return res, err
	})
}

func (s *Service) NoteTick(_ syncer.TickResult, err error) {
	s.syncMu.Lock()
	defer s.syncMu.Unlock()
	s.lastTick = time.Now()
	if err != nil {
		s.lastErr = err.Error()
	} else {
		s.lastErr = ""
	}
}

func (s *Service) SyncStatus() SyncStatus {
	s.syncMu.Lock()
	defer s.syncMu.Unlock()
	return SyncStatus{LastTick: s.lastTick, LastErr: s.lastErr}
}

func (s *Service) AuthStatus() lanxinsource.AuthStatus { return s.lanxin.AuthStatus() }

func (s *Service) VerifyAudit() (auditchain.VerifyResult, error) { return s.audit.Verify() }

func (s *Service) Prune(ctx context.Context) error {
	cutoff := time.Now().AddDate(0, 0, -s.cfg.Store.RetentionDays)
	if _, err := s.st.PruneMessages(ctx, cutoff); err != nil {
		return err
	}
	_, err := s.st.PruneItems(ctx, cutoff)
	return err
}

const maxRulesBytes = 64 << 10

// RulesFile 是 GET /api/rules 的返回：规则文件路径、是否存在、当前内容。
// 文件不存在时 Content 返回内嵌默认规则，供设置页直接展示/编辑。
type RulesFile struct {
	Path    string `json:"path"`
	Exists  bool   `json:"exists"`
	Content string `json:"content"`
}

// RulesFilePath 与 daemon 使用同一算法：rules.yaml 在 data 目录的上一级。
func (s *Service) RulesFilePath() string {
	if s.cfg == nil {
		return ""
	}
	return filepath.Join(filepath.Dir(appconf.BoardTokenPath(s.cfg.Store.DSN)), "rules.yaml")
}

// Rules 读取规则文件；不存在时返回默认规则内容。
func (s *Service) Rules() (RulesFile, error) {
	path := s.RulesFilePath()
	if path == "" {
		return RulesFile{}, bizerr.NewBadRequestError("配置未加载，无法定位规则文件")
	}
	b, err := os.ReadFile(path)
	if err == nil {
		return RulesFile{Path: path, Exists: true, Content: string(b)}, nil
	}
	if !os.IsNotExist(err) {
		return RulesFile{}, err
	}
	return RulesFile{Path: path, Exists: false, Content: string(rules.DefaultYAML())}, nil
}

// SaveRules 校验并原子写入规则文件，成功后热替换 syncer 的规则引擎。
// 空内容表示删除自定义文件、恢复默认。返回 restartRequired：只有没有 syncer
// 的嵌入场景才为 true（正常 daemon 可立即生效）。
func (s *Service) SaveRules(content string) (bool, error) {
	path := s.RulesFilePath()
	if path == "" {
		return true, bizerr.NewBadRequestError("配置未加载，无法定位规则文件")
	}
	if len(content) > maxRulesBytes {
		return true, bizerr.NewBadRequestError("规则文件过大（上限 64KB）")
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return true, err
	}
	name := strings.TrimSpace(s.rulesName)
	if name == "" {
		name = "我"
	}
	maxAge := time.Duration(0)
	if s.cfg != nil {
		maxAge = s.cfg.Pending.MaxAge
	}
	if strings.TrimSpace(content) == "" {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return true, err
		}
		eng, err := rules.LoadWithMaxAge("", name, maxAge)
		if err != nil {
			return true, err
		}
		return s.applyRules(eng), nil
	}
	// 原子 IO 收敛到 fsutil：先用同目录临时文件走与 daemon 完全一致的
	// LoadWithMaxAge 校验，校验通过后 WriteFileAtomic 原子替换正式文件。
	tmp, cleanup, err := fsutil.WriteTemp(dir, ".rules-validate-*.yaml", []byte(content), 0o600)
	if err != nil {
		return true, err
	}
	defer cleanup()
	if _, err := rules.LoadWithMaxAge(tmp, name, maxAge); err != nil {
		return true, bizerr.NewBadRequestError("规则无效: " + err.Error())
	}
	if err := fsutil.WriteFileAtomic(path, []byte(content), 0o600); err != nil {
		return true, err
	}
	eng, err := rules.LoadWithMaxAge(path, name, maxAge)
	if err != nil {
		return true, err
	}
	return s.applyRules(eng), nil
}

// applyRules 更新服务自身的动态过滤引擎，并热替换 syncer（若有）。
func (s *Service) applyRules(eng *rules.Engine) bool {
	s.setRules(eng)
	if s.syn == nil {
		return true
	}
	s.syn.SetRules(eng)
	return false
}

// RulesForm 返回设置页可视化编辑器的规则子集（从当前生效配置合并默认值）。
func (s *Service) RulesForm() (rules.Form, error) {
	path := s.RulesFilePath()
	if path == "" {
		return rules.Form{}, bizerr.NewBadRequestError("配置未加载，无法定位规则文件")
	}
	name := strings.TrimSpace(s.rulesName)
	if name == "" {
		name = "我"
	}
	maxAge := time.Duration(0)
	if s.cfg != nil {
		maxAge = s.cfg.Pending.MaxAge
	}
	eng, err := rules.LoadWithMaxAge(path, name, maxAge)
	if err != nil {
		return rules.Form{}, bizerr.NewBadRequestError("规则无效: " + err.Error())
	}
	return rules.FormFromConfig(eng.Config()), nil
}

// SaveRulesForm 把可视化表单覆盖到当前生效配置（保留高级字段），
// 序列化后走 SaveRules 的严格校验/原子写/热替换。
func (s *Service) SaveRulesForm(form rules.Form) (bool, error) {
	path := s.RulesFilePath()
	if path == "" {
		return true, bizerr.NewBadRequestError("配置未加载，无法定位规则文件")
	}
	name := strings.TrimSpace(s.rulesName)
	if name == "" {
		name = "我"
	}
	maxAge := time.Duration(0)
	if s.cfg != nil {
		maxAge = s.cfg.Pending.MaxAge
	}
	eng, err := rules.LoadWithMaxAge(path, name, maxAge)
	if err != nil {
		return true, bizerr.NewBadRequestError("规则无效: " + err.Error())
	}
	cfg := eng.Config()
	form.Apply(&cfg)
	b, err := rules.MarshalConfig(cfg)
	if err != nil {
		return true, err
	}
	return s.SaveRules(string(b))
}
