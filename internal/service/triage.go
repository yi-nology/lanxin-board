package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/oekit/logx"
	bizerr "github.com/oekit/pkg/errors"

	"lanxin-board/internal/llmx"
	"lanxin-board/internal/store"
)

const (
	// triageBatchLimit 是单次分诊的条目上限（spec §7.5：满 20 条一批）。
	triageBatchLimit = 20
	// suggestCacheTTL 是建议回复的内存缓存有效期（spec §7.5：30 分钟）。
	suggestCacheTTL = 30 * time.Minute
)

// LLM 分诊/建议回复的业务错误码。LLM 未配置必须是显式 503（UI 要能说明
// 原因），预算耗尽用 429，上游失败用 502；响应 message 不含上游正文。
const (
	bizCodeLLMDisabled = 50301
	bizCodeLLMBudget   = 42902
	bizCodeLLMFailed   = 50203
)

// TriageResult 是 POST /api/triage 的返回体。triaged 是实际落库的建议数，
// needs_reply/fyi/closed 为各结论计数；verdict 只是 advisory，不改变条目状态。
type TriageResult struct {
	Triaged    int    `json:"triaged"`
	NeedsReply int    `json:"needs_reply"`
	FYI        int    `json:"fyi"`
	Closed     int    `json:"closed"`
	Model      string `json:"model"`
}

type suggestCacheEntry struct {
	suggestions []string
	expires     time.Time
}

func newLLMDisabledError() error {
	return bizerr.NewBizErrorWithStatus(bizCodeLLMDisabled, 503, "LLM 未配置")
}

func newLLMBudgetError() error {
	return bizerr.NewBizErrorWithStatus(bizCodeLLMBudget, 429, "今日 LLM 预算已用完")
}

func newLLMFailedError() error {
	return bizerr.NewBizErrorWithStatus(bizCodeLLMFailed, 502, "LLM 调用失败，请稍后再试")
}

// Triage 对最近 20 条未处理待回复条目做分诊，并把结论写回条目。
//
// 设计约束：
//   - 没有任何待回复条目时直接返回 {triaged:0}，不要求 LLM 可用、不扣预算；
//   - LLM 未配置时显式 503（不是静默降级），UI 必须能展示原因；
//   - 每次分诊只申请 1 次日调用预算（日报/建议回复共用同一计数键）；
//   - 结论只写 llm_verdict/llm_reason，绝不改 state（advisory，不自动隐藏）。
func (s *Service) Triage(ctx context.Context) (TriageResult, error) {
	model := s.llmModel()
	items, err := s.st.ListItems(ctx, "pending", store.StateNew, triageBatchLimit)
	if err != nil {
		return TriageResult{}, err
	}
	if len(items) == 0 {
		return TriageResult{Model: model}, nil
	}
	if !s.LLMEnabled() {
		return TriageResult{}, newLLMDisabledError()
	}
	// spec §7.5：include_private=false 时私聊候选不得外送（群聊不受限）。
	// pending 按规则只来自私聊，因此该开关关闭时通常没有可分诊的候选；
	// 显式报错比静默返回 0 更容易让 UI 说明原因。
	if !s.includePrivate() {
		groups := make([]store.Item, 0, len(items))
		for _, it := range items {
			if it.IsGroup {
				groups = append(groups, it)
			}
		}
		if len(groups) == 0 {
			return TriageResult{}, bizerr.NewBadRequestError("llm.include_private=false，私聊内容不允许外送")
		}
		items = groups
	}
	allowed, err := s.reserveLLMCall(ctx, time.Now())
	if err != nil {
		return TriageResult{}, err
	}
	if !allowed {
		return TriageResult{}, newLLMBudgetError()
	}

	verdicts, err := s.llm.Triage(ctx, llmx.TriageInput{Items: toTriageItems(items)})
	if err != nil {
		// 错误只含状态码/分类，不含请求或响应正文，可安全记录。
		logx.WithService("service").Warn("分诊 LLM 调用失败", logx.ErrKey, err)
		if errors.Is(err, llmx.ErrDisabled) {
			return TriageResult{}, newLLMDisabledError()
		}
		return TriageResult{}, newLLMFailedError()
	}

	res := TriageResult{Model: model}
	updated := false
	for _, v := range verdicts {
		// 逐条重新加载后只改 LLM 字段：保留计数、时间、状态等全部现有字段。
		cur, gerr := s.st.GetItem(ctx, v.ItemID)
		if gerr != nil {
			return res, gerr
		}
		if cur == nil || cur.Kind != "pending" || cur.State != store.StateNew {
			// 条目在分诊期间被处理/清理：跳过，避免把建议写到已关闭条目。
			continue
		}
		cur.LLMVerdict = v.Verdict
		cur.LLMReason = v.Reason
		if uerr := s.st.UpsertItem(ctx, *cur); uerr != nil {
			return res, uerr
		}
		updated = true
		res.Triaged++
		switch v.Verdict {
		case "needs_reply":
			res.NeedsReply++
		case "fyi":
			res.FYI++
		case "closed":
			res.Closed++
		}
	}
	if updated {
		s.hub.Emit("state", `{"reason":"triage"}`)
	}
	return res, nil
}

// Suggest 为单条未处理待回复条目生成建议回复草稿。草稿仅持久化/展示，
// 绝不自动发送。
//
// 缓存键为 itemID+lastSeen+model，30 分钟内重复点击不再消耗预算；
// 条目内容变化（lastSeen 更新）后自然换键重新生成。
func (s *Service) Suggest(ctx context.Context, itemID string) ([]string, error) {
	id := strings.TrimSpace(itemID)
	if id == "" {
		return nil, bizerr.NewBadRequestError("条目 ID 不能为空")
	}
	it, err := s.st.GetItem(ctx, id)
	if err != nil {
		return nil, err
	}
	if it == nil {
		return nil, bizerr.NewNotFoundError("条目不存在: " + id)
	}
	if it.Kind != "pending" || it.State != store.StateNew {
		return nil, bizerr.NewBadRequestError("仅未处理的待回复条目可生成建议")
	}
	if !s.LLMEnabled() {
		return nil, newLLMDisabledError()
	}
	// 与日报/分诊保持同一隐私口径：include_private=false 时私聊内容不外送。
	if !it.IsGroup && !s.includePrivate() {
		return nil, bizerr.NewBadRequestError("llm.include_private=false，私聊内容不允许外送")
	}

	now := time.Now()
	model := s.llmModel()
	key := suggestCacheKey(it, model)
	if cached, ok := s.loadSuggestCache(key, now); ok {
		return cached, nil
	}

	allowed, err := s.reserveLLMCall(ctx, now)
	if err != nil {
		return nil, err
	}
	if !allowed {
		return nil, newLLMBudgetError()
	}

	out, err := s.llm.Suggest(ctx, toTriageItem(*it))
	if err != nil {
		logx.WithService("service").Warn("建议回复 LLM 调用失败", logx.ErrKey, err)
		if errors.Is(err, llmx.ErrDisabled) {
			return nil, newLLMDisabledError()
		}
		return nil, newLLMFailedError()
	}

	// 持久化到条目：重新加载，避免把 LLM 调用期间的其他字段变更覆盖掉。
	if cur, gerr := s.st.GetItem(ctx, id); gerr == nil && cur != nil &&
		cur.Kind == "pending" && cur.State == store.StateNew {
		cur.LLMSuggestions = append([]string(nil), out...)
		if uerr := s.st.UpsertItem(ctx, *cur); uerr != nil {
			// 持久化失败不影响本次返回；下次点击会重新生成（并再扣一次预算）。
			logx.WithService("service").Warn("建议回复持久化失败", logx.ErrKey, uerr)
		}
	}
	s.storeSuggestCache(key, out, now)
	return out, nil
}

func toTriageItems(items []store.Item) []llmx.TriageItem {
	out := make([]llmx.TriageItem, 0, len(items))
	for _, it := range items {
		out = append(out, toTriageItem(it))
	}
	return out
}

func toTriageItem(it store.Item) llmx.TriageItem {
	return llmx.TriageItem{
		ID:       it.ID,
		ChatName: it.ChatName,
		Title:    it.Title,
		Snippet:  it.Snippet,
		IsGroup:  it.IsGroup,
		LastSeen: it.LastSeen,
	}
}

// suggestCacheKey 绑定条目内容版本（lastSeen）与模型；两者任一变化都会
// 换键，避免把旧建议展示到新消息上。
func suggestCacheKey(it *store.Item, model string) string {
	return fmt.Sprintf("%s|%d|%s", it.ID, it.LastSeen.UnixNano(), model)
}

func (s *Service) loadSuggestCache(key string, now time.Time) ([]string, bool) {
	s.suggestMu.Lock()
	defer s.suggestMu.Unlock()
	entry, ok := s.suggestCache[key]
	if !ok {
		return nil, false
	}
	if !now.Before(entry.expires) {
		delete(s.suggestCache, key)
		return nil, false
	}
	// 返回副本：调用方修改切片不能污染缓存。
	return append([]string(nil), entry.suggestions...), true
}

func (s *Service) storeSuggestCache(key string, suggestions []string, now time.Time) {
	s.suggestMu.Lock()
	defer s.suggestMu.Unlock()
	if s.suggestCache == nil {
		s.suggestCache = make(map[string]suggestCacheEntry)
	}
	// 顺手清理过期项：条目内容变化会产生新键，旧键不应无限堆积。
	for k, entry := range s.suggestCache {
		if !now.Before(entry.expires) {
			delete(s.suggestCache, k)
		}
	}
	s.suggestCache[key] = suggestCacheEntry{
		suggestions: append([]string(nil), suggestions...),
		expires:     now.Add(suggestCacheTTL),
	}
}
