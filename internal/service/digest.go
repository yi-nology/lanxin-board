package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/oekit/logx"
	"github.com/oekit/pkg/stringx"

	"lanxin-board/internal/llmx"
	"lanxin-board/internal/store"
)

const (
	// digestPromptVersion 参与缓存键：提示词/化名规则变更时递增，旧缓存自然失效。
	digestPromptVersion = "p2-digest-v1"
	// digestCacheTTL 是内存缓存有效期（spec §7.5：30 分钟）。
	digestCacheTTL = 30 * time.Minute
	// digestBudgetKeyPrefix 是 meta 表里的每日调用计数键前缀。
	digestBudgetKeyPrefix = "llm_calls:"
	// 规则摘要每节最多列出的条目数。
	ruleDigestTop = 3
	// 规则摘要单条正文的截断长度（仅本地展示）。
	ruleDigestSnippetRunes = 120
)

// 日报降级原因，直接作为 API 的 llm_status 返回。
const (
	digestStatusOK       = "ok"
	digestStatusDisabled = "disabled"
	digestStatusBudget   = "budget"
	digestStatusError    = "error"
)

// DigestResult 是 POST /api/digest 的返回体。字段名保持 snake_case 以便
// Web UI 与后续 MCP/脚本直接消费。
type DigestResult struct {
	Markdown    string    `json:"markdown"`
	LLMUsed     bool      `json:"llm_used"`
	LLMStatus   string    `json:"llm_status"`
	Model       string    `json:"model"`
	GeneratedAt time.Time `json:"generated_at"`
	Cached      bool      `json:"cached"`
}

type digestCacheEntry struct {
	result  DigestResult
	expires time.Time
}

// LatestDigestResult 是 GET /api/digest/latest 的日报载荷。digests 表不记录
// 是否由 LLM 生成，这里不做推断；UI 用 LLMEnabled 判断当前能力是否开启。
type LatestDigestResult struct {
	Markdown    string    `json:"markdown"`
	Model       string    `json:"model"`
	GeneratedAt time.Time `json:"generated_at"`
}

// LatestDigest 返回最近一次持久化的日报；从未生成过时返回 nil, nil，
// 由 API 映射为 found=false（200，而不是 404）。
func (s *Service) LatestDigest(ctx context.Context) (*LatestDigestResult, error) {
	d, err := s.st.LatestDigest(ctx)
	if err != nil || d == nil {
		return nil, err
	}
	return &LatestDigestResult{Markdown: d.Content, Model: d.Model, GeneratedAt: d.CreatedAt}, nil
}

// LLMEnabled 报告当前是否配置了可用的 LLM key，供 UI 区分「暂无日报」与
// 「日报能力未启用」。
func (s *Service) LLMEnabled() bool { return s.llm != nil && s.llm.Enabled() }

// Digest 生成今日总结。force=true 跳过缓存并重新请求 LLM（预算照常扣减）。
//
// 降级顺序：缓存 → LLM（启用且预算允许）→ 规则摘要。规则摘要永远可用，
// 因此无 key、超预算、网关故障时 UI/MCP 仍能拿到一份确定性摘要。
// 整个方法串行执行：日报不是高频操作，串行能保证预算计数与缓存不会并发翻倍。
func (s *Service) Digest(ctx context.Context, force bool) (DigestResult, error) {
	s.digestMu.Lock()
	defer s.digestMu.Unlock()
	if s.digestCache == nil {
		// 防御性初始化：正常路径由 New 创建；直接构造 Service 的调用方也能用。
		s.digestCache = make(map[string]digestCacheEntry)
	}

	now := time.Now()
	// 顺手清理过期项：条目集合变化会产生新键，旧键不应无限堆积。
	for k, entry := range s.digestCache {
		if !now.Before(entry.expires) {
			delete(s.digestCache, k)
		}
	}
	model := s.llmModel()

	open, err := s.st.ListItems(ctx, "", store.StateNew, 1000)
	if err != nil {
		return DigestResult{}, err
	}
	alert, err := s.st.CountItems(ctx, "alert", store.StateNew)
	if err != nil {
		return DigestResult{}, err
	}
	mention, err := s.st.CountItems(ctx, "mention", store.StateNew)
	if err != nil {
		return DigestResult{}, err
	}
	pending, err := s.st.CountItems(ctx, "pending", store.StateNew)
	if err != nil {
		return DigestResult{}, err
	}
	attention := int(alert + mention)

	in := llmx.DigestInput{
		Attention:      attention,
		Pending:        int(pending),
		Items:          toDigestItems(open),
		IncludePrivate: s.includePrivate(),
	}
	key := digestCacheKey(in.Selected(), model, digestPromptVersion)

	if !force {
		if entry, ok := s.digestCache[key]; ok {
			if now.Before(entry.expires) {
				res := entry.result
				res.Cached = true
				return res, nil
			}
			delete(s.digestCache, key)
		}
	}

	if s.llm == nil || !s.llm.Enabled() {
		return ruleDigestResult(digestStatusDisabled, open, attention, int(pending), model, now), nil
	}

	allowed, berr := s.reserveLLMCall(ctx, now)
	if berr != nil {
		logx.WithService("service").Warn("日报预算读取失败，降级规则摘要", logx.ErrKey, berr)
		return ruleDigestResult(digestStatusError, open, attention, int(pending), model, now), nil
	}
	if !allowed {
		return ruleDigestResult(digestStatusBudget, open, attention, int(pending), model, now), nil
	}

	md, err := s.llm.Digest(ctx, in)
	if err != nil {
		// 错误只含状态码/分类，不含请求或响应正文，可安全记录。
		logx.WithService("service").Warn("日报 LLM 调用失败，降级规则摘要", logx.ErrKey, err)
		return ruleDigestResult(digestStatusError, open, attention, int(pending), model, now), nil
	}
	md = strings.TrimSpace(md)
	if md == "" {
		logx.WithService("service").Warn("日报 LLM 返回空内容，降级规则摘要")
		return ruleDigestResult(digestStatusError, open, attention, int(pending), model, now), nil
	}

	res := DigestResult{
		Markdown:    md,
		LLMUsed:     true,
		LLMStatus:   digestStatusOK,
		Model:       model,
		GeneratedAt: now,
	}
	s.digestCache[key] = digestCacheEntry{result: res, expires: now.Add(digestCacheTTL)}
	// 只持久化 LLM 成稿：规则摘要可随时重建，不应覆盖上一份真实日报。
	if err := s.st.SaveDigest(ctx, store.Digest{
		ID: key, ScopeHash: key, Model: model, Content: md, CreatedAt: now,
	}); err != nil {
		logx.WithService("service").Warn("日报持久化失败", logx.ErrKey, err)
	}
	return res, nil
}

// reserveLLMCall 在 budgetMu 内原子地读-判-写当日计数，返回 false 表示
// 预算已用完（0 预算同样视为用完）。日报/分诊/建议回复共用同一计数键。
func (s *Service) reserveLLMCall(ctx context.Context, now time.Time) (bool, error) {
	s.budgetMu.Lock()
	defer s.budgetMu.Unlock()
	budget := 0
	if s.llm != nil {
		budget = s.llm.DailyCallBudget()
	}
	if budget <= 0 {
		return false, nil
	}
	key := digestBudgetKeyPrefix + now.Format("2006-01-02")
	cur, err := s.st.MetaGet(ctx, key)
	if err != nil {
		return false, err
	}
	used := 0
	if cur != "" {
		if n, cerr := strconv.Atoi(cur); cerr == nil {
			used = n
		}
	}
	if used >= budget {
		return false, nil
	}
	if err := s.st.MetaSet(ctx, key, strconv.Itoa(used+1)); err != nil {
		return false, err
	}
	return true, nil
}

func (s *Service) llmModel() string {
	if s.llm != nil {
		return s.llm.Model()
	}
	if s.cfg != nil {
		if m := strings.TrimSpace(s.cfg.LLM.Model); m != "" {
			return m
		}
	}
	return llmx.DefaultModel
}

// includePrivate 未装配配置时按默认允许（appconf 默认 true）。显式构造的
// 配置里 false 就是关闭，不做二次默认。
func (s *Service) includePrivate() bool {
	if s.cfg == nil {
		return true
	}
	return s.cfg.LLM.IncludePrivate
}

func toDigestItems(items []store.Item) []llmx.DigestItem {
	out := make([]llmx.DigestItem, 0, len(items))
	for _, it := range items {
		out = append(out, llmx.DigestItem{
			ID:       it.ID,
			Kind:     it.Kind,
			ChatName: it.ChatName,
			Title:    it.Title,
			Snippet:  it.Snippet,
			IsGroup:  it.IsGroup,
			LastSeen: it.LastSeen,
		})
	}
	return out
}

// digestCacheKey = sha256(条目 ID+状态 + model + prompt 版本)。条目顺序无关，
// 先按 ID 排序；条目集合或模型/提示词任一变化都会换键。
func digestCacheKey(items []llmx.DigestItem, model, promptVersion string) string {
	ids := make([]string, 0, len(items))
	for _, it := range items {
		ids = append(ids, it.ID)
	}
	sort.Strings(ids)
	h := sha256.New()
	for _, id := range ids {
		fmt.Fprintf(h, "%s|%s\n", id, store.StateNew)
	}
	fmt.Fprintf(h, "%s|%s", model, promptVersion)
	return hex.EncodeToString(h.Sum(nil))
}

// ruleDigestResult 用本地条目构造确定性摘要，并按降级原因打标。
func ruleDigestResult(status string, items []store.Item, attention, pending int, model string, now time.Time) DigestResult {
	return DigestResult{
		Markdown:    buildRuleDigest(status, items, attention, pending),
		LLMUsed:     false,
		LLMStatus:   status,
		Model:       model,
		GeneratedAt: now,
	}
}

// buildRuleDigest 是纯函数：计数 + 三节 Top 条目。规则摘要只在本机展示，
// 因此保留真实会话名（不外送）。
func buildRuleDigest(status string, items []store.Item, attention, pending int) string {
	alerts := make([]store.Item, 0)
	pendingItems := make([]store.Item, 0)
	mentions := make([]store.Item, 0)
	for _, it := range items {
		switch it.Kind {
		case "alert":
			alerts = append(alerts, it)
		case "pending":
			pendingItems = append(pendingItems, it)
		case "mention":
			mentions = append(mentions, it)
		}
	}
	sortRuleItems(alerts)
	sortRuleItems(pendingItems)
	sortRuleItems(mentions)

	var b strings.Builder
	b.WriteString("## 今日总结\n\n")
	b.WriteString("（规则摘要：" + ruleDigestReason(status) + "）\n\n")
	fmt.Fprintf(&b, "- 需要关注：%d 条\n", attention)
	fmt.Fprintf(&b, "- 需要回复：%d 条\n", pending)
	writeRuleSection(&b, "要处理", alerts)
	writeRuleSection(&b, "要回复", pendingItems)
	writeRuleSection(&b, "知会", mentions)
	return strings.TrimRight(b.String(), "\n") + "\n"
}

func ruleDigestReason(status string) string {
	switch status {
	case digestStatusDisabled:
		return "LLM 未启用"
	case digestStatusBudget:
		return "预算已用完"
	default:
		return "调用失败"
	}
}

func writeRuleSection(b *strings.Builder, title string, items []store.Item) {
	fmt.Fprintf(b, "\n### %s\n", title)
	if len(items) == 0 {
		b.WriteString("- 暂无\n")
		return
	}
	if len(items) > ruleDigestTop {
		items = items[:ruleDigestTop]
	}
	for _, it := range items {
		b.WriteString(ruleLine(it))
		b.WriteString("\n")
	}
}

func ruleLine(it store.Item) string {
	name := strings.TrimSpace(it.ChatName)
	if name == "" {
		name = "未知会话"
	}
	title := flattenText(it.Title)
	if title == "" {
		title = "（无标题）"
	}
	snippet := flattenText(it.Snippet)
	snippet, _ = stringx.TruncRunes(snippet, ruleDigestSnippetRunes)
	line := "- " + name + "：" + title
	if snippet != "" {
		line += " — " + snippet
	}
	if !it.LastSeen.IsZero() {
		line += "（" + it.LastSeen.Format("01-02 15:04") + "）"
	}
	return line
}

func flattenText(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

// sortRuleItems 按最近时间倒序；同时间按 ID 兜底，保证摘要确定性。
func sortRuleItems(items []store.Item) {
	sort.SliceStable(items, func(i, j int) bool {
		a, b := items[i], items[j]
		if !a.LastSeen.Equal(b.LastSeen) {
			return a.LastSeen.After(b.LastSeen)
		}
		return a.ID < b.ID
	})
}
