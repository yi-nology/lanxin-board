package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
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

// digestJob 是一次日报生成的输入快照：缓存键相同 ⇒ 条目集合相同，快照
// 只携带「生成时刻」的 now/model 与已读出的条目/计数，避免回源时重复查询。
type digestJob struct {
	now                time.Time
	model              string
	open               []store.Item
	attention, pending int
	in                 llmx.DigestInput
}

// Digest 生成今日总结。force=true 删除缓存键后重新生成（预算照常扣减）。
//
// 缓存走 oekit cache-aside + singleflight：同 key 并发请求只回源一次（等待
// 者共享结果，不再并发重复扣预算）；30 分钟 TTL 内重复点击直接命中缓存。
// 降级顺序：缓存 → LLM（启用且预算允许）→ 规则摘要。规则摘要永远可用，
// 因此无 key、超预算、网关故障时 UI/MCP 仍能拿到一份确定性摘要。
func (s *Service) Digest(ctx context.Context, force bool) (DigestResult, error) {
	now := time.Now()
	model := s.llmModel()

	open, err := s.st.ListItems(ctx, "", store.StateNew, 1000)
	if err != nil {
		return DigestResult{}, err
	}
	byKind, err := s.st.CountItemsByKind(ctx, store.StateNew)
	if err != nil {
		return DigestResult{}, err
	}
	alert, mention, pending := byKind["alert"], byKind["mention"], byKind["pending"]
	attention := int(alert + mention)
	in := llmx.DigestInput{
		Attention:      attention,
		Pending:        int(pending),
		Items:          toDigestItems(open),
		IncludePrivate: s.includePrivate(),
	}
	key := digestCacheKey(in.Selected(), model, digestPromptVersion)
	job := digestJob{now: now, model: model, open: open, attention: attention, pending: int(pending), in: in}

	if force {
		if derr := s.digestCache.Del(ctx, key); derr != nil {
			return DigestResult{}, derr
		}
	}
	// 回源按调用注入：leader 的 job 快照生效；同 key 等待者共享其结果。
	v, err := s.digestCache.GetOrLoadWithSource(ctx, key, func(ctx context.Context, _ string) (*DigestResult, error) {
		return s.generateDigest(ctx, job, key)
	})
	if err != nil {
		return DigestResult{}, err
	}
	res := *v
	if !res.GeneratedAt.Equal(job.now) {
		// 命中的是历史缓存（含 singleflight 等待者共享的他人本轮结果）：
		// 标注 Cached，供 UI/MCP 区分实时生成与复用。
		res.Cached = true
	}
	return res, nil
}

// generateDigest 执行一次日报生成（缓存回源函数）：预算 → LLM/规则摘要 →
// 持久化 LLM 成稿。错误只来自本地存储；LLM 失败一律降级为规则摘要结果。
func (s *Service) generateDigest(ctx context.Context, job digestJob, key string) (*DigestResult, error) {
	if s.llm == nil || !s.llm.Enabled() {
		res := ruleDigestResult(digestStatusDisabled, job.open, job.attention, job.pending, job.model, job.now)
		return &res, nil
	}
	allowed, berr := s.reserveLLMCall(ctx, job.now)
	if berr != nil {
		logx.WithService("service").Warn("日报预算读取失败，降级规则摘要", logx.ErrKey, berr)
		res := ruleDigestResult(digestStatusError, job.open, job.attention, job.pending, job.model, job.now)
		return &res, nil
	}
	if !allowed {
		res := ruleDigestResult(digestStatusBudget, job.open, job.attention, job.pending, job.model, job.now)
		return &res, nil
	}
	md, err := s.llm.Digest(ctx, job.in)
	if err != nil {
		// 错误只含状态码/分类，不含请求或响应正文，可安全记录。
		logx.WithService("service").Warn("日报 LLM 调用失败，降级规则摘要", logx.ErrKey, err)
		res := ruleDigestResult(digestStatusError, job.open, job.attention, job.pending, job.model, job.now)
		return &res, nil
	}
	md = strings.TrimSpace(md)
	if md == "" {
		logx.WithService("service").Warn("日报 LLM 返回空内容，降级规则摘要")
		res := ruleDigestResult(digestStatusError, job.open, job.attention, job.pending, job.model, job.now)
		return &res, nil
	}
	res := DigestResult{
		Markdown:    md,
		LLMUsed:     true,
		LLMStatus:   digestStatusOK,
		Model:       job.model,
		GeneratedAt: job.now,
	}
	// 只持久化 LLM 成稿：规则摘要可随时重建，不应覆盖上一份真实日报。
	if err := s.st.SaveDigest(ctx, store.Digest{
		ID: key, ScopeHash: key, Model: job.model, Content: md, CreatedAt: job.now,
	}); err != nil {
		logx.WithService("service").Warn("日报持久化失败", logx.ErrKey, err)
	}
	return &res, nil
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
	return ""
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
	slices.SortStableFunc(items, func(a, b store.Item) int {
		if c := b.LastSeen.Compare(a.LastSeen); c != 0 {
			return c
		}
		return strings.Compare(a.ID, b.ID)
	})
}
