package llmx

import (
	"fmt"
	"sort"
	"strings"

	"github.com/oekit/pkg/jsonrepair"
	"github.com/oekit/pkg/stringx"
)

// BuildTriagePrompt 生成化名后的分诊提示词。化名规则与日报一致：私聊会话名
// 依次映射为 同事A/同事B/…，群聊依次映射为 群A/群B/…；“我”保持原样。
// item_id 必须原样回给模型，解析层据此把结论映射回本地条目。
func BuildTriagePrompt(in TriageInput) (Prompt, error) {
	items := make([]TriageItem, len(in.Items))
	copy(items, in.Items)
	sortTriageItems(items)
	if len(items) > maxPromptItems {
		items = items[:maxPromptItems]
	}

	rep, err := buildReplacer(triageAsDigestItems(items))
	if err != nil {
		return Prompt{}, err
	}

	var b strings.Builder
	b.WriteString("待分诊条目（只可返回下列 item_id，不要新增或改写）：\n")
	if len(items) == 0 {
		b.WriteString("（无待分诊条目）\n")
	} else {
		for _, it := range items {
			b.WriteString(formatTriageLine(it, rep))
			b.WriteString("\n")
		}
	}
	b.WriteString("\n请判断每条是否需要「我」本人回复，只输出 JSON 数组。\n")
	return Prompt{System: TriageSystemPrompt, User: b.String()}, nil
}

// BuildSuggestPrompt 生成单条待回复消息的建议回复提示词。会话名同样先
// 化名再截断，原始显示名不会离开本机。
func BuildSuggestPrompt(item TriageItem) (Prompt, error) {
	rep, err := buildReplacer(triageAsDigestItems([]TriageItem{item}))
	if err != nil {
		return Prompt{}, err
	}

	var b strings.Builder
	b.WriteString("待回复消息：\n")
	b.WriteString(formatTriageLine(item, rep))
	b.WriteString("\n\n请生成 1-3 条建议回复，只输出 JSON {\"suggestions\":[...]}。\n")
	return Prompt{System: SuggestSystemPrompt, User: b.String()}, nil
}

// formatTriageLine 输出 `- item_id=… [私聊] 同事A：标题 — 摘要（时间）`。
func formatTriageLine(it TriageItem, rep *stringx.Replacer) string {
	chatName := strings.TrimSpace(replace(rep, it.ChatName))
	if chatName == "" {
		chatName = "未知会话"
	}
	title := strings.TrimSpace(replace(rep, it.Title))
	if title == "" {
		title = "（无标题）"
	}
	// 先化名再截断：截断不能把原始姓名切成半截漏出去。
	snippet := flatten(replace(rep, it.Snippet))
	snippet, _ = stringx.TruncRunes(snippet, snippetRunes)

	scope := "私聊"
	if it.IsGroup {
		scope = "群聊"
	}
	line := fmt.Sprintf("- item_id=%s [%s] %s：%s", it.ID, scope, chatName, title)
	if snippet != "" {
		line += " — " + snippet
	}
	if !it.LastSeen.IsZero() {
		line += "（" + it.LastSeen.Format("01-02 15:04") + "）"
	}
	return line
}

// triageAsDigestItems 复用日报的化名器输入结构；只保留化名相关字段。
func triageAsDigestItems(items []TriageItem) []DigestItem {
	out := make([]DigestItem, 0, len(items))
	for _, it := range items {
		out = append(out, DigestItem{ChatName: it.ChatName, IsGroup: it.IsGroup})
	}
	return out
}

// sortTriageItems 按最近时间倒序；同时间按 ID/会话/标题/摘要兜底，保证
// 同一批输入每次生成的条目顺序与占位符编号一致。
func sortTriageItems(items []TriageItem) {
	sort.SliceStable(items, func(i, j int) bool {
		a, b := items[i], items[j]
		if !a.LastSeen.Equal(b.LastSeen) {
			return a.LastSeen.After(b.LastSeen)
		}
		if a.ID != b.ID {
			return a.ID < b.ID
		}
		if a.ChatName != b.ChatName {
			return a.ChatName < b.ChatName
		}
		if a.Title != b.Title {
			return a.Title < b.Title
		}
		return a.Snippet < b.Snippet
	})
}

// 分诊枚举白名单。模型返回其他值（大小写/中文/拼写错误）一律丢弃。
var triageVerdictSet = map[string]struct{}{
	"needs_reply": {},
	"fyi":         {},
	"closed":      {},
}

// parseTriageVerdicts 宽松解析模型输出并只保留合法结论：
//   - 拒绝未知 item_id（allowed 之外的结论无法对应本地条目）；
//   - 拒绝未知 verdict 枚举；
//   - 同一 item_id 只保留第一条；
//   - reason 压成单行并截断到 40 字。
//
// 完全无法解析成 JSON 数组时返回 ErrInvalidResponse；合法数组但没有任何
// 有效项时返回空切片（调用方按 0 条处理，不视为协议错误）。
func parseTriageVerdicts(content string, allowed map[string]struct{}) ([]TriageVerdict, error) {
	raw := strings.TrimSpace(content)
	// 不预抽数组：jsonrepair.UnmarshalLenient 自带围栏/散文/数组抽取；
	// 预先 ExtractArray 会把 {"verdicts":[...]} 这类对象包装中的内层数组
	// 当成合法答案，违背「只接受 JSON 数组」的协议。
	var parsed []TriageVerdict
	if _, err := jsonrepair.UnmarshalLenient(raw, &parsed); err != nil {
		return nil, ErrInvalidResponse
	}
	out := make([]TriageVerdict, 0, len(parsed))
	seen := make(map[string]struct{}, len(parsed))
	for _, v := range parsed {
		id := strings.TrimSpace(v.ItemID)
		if _, ok := allowed[id]; !ok {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		verdict := strings.TrimSpace(v.Verdict)
		if _, ok := triageVerdictSet[verdict]; !ok {
			continue
		}
		reason := flatten(v.Reason)
		reason, _ = stringx.TruncRunes(reason, triageReasonRunes)
		seen[id] = struct{}{}
		out = append(out, TriageVerdict{ItemID: id, Verdict: verdict, Reason: reason})
	}
	return out, nil
}

// parseSuggestions 宽松解析 {"suggestions":[...]}：先剥围栏/散文再解析；
// 每条压成单行、去空、去重、截断到 300 字，最多保留 3 条。没有任何有效
// 建议时返回 ErrInvalidResponse（避免把空草稿当成成功展示）。
func parseSuggestions(content string) ([]string, error) {
	raw := strings.TrimSpace(content)
	if obj := jsonrepair.ExtractObject(raw); obj != "" {
		raw = obj
	}
	var parsed struct {
		Suggestions []string `json:"suggestions"`
	}
	if _, err := jsonrepair.UnmarshalLenient(raw, &parsed); err != nil {
		return nil, ErrInvalidResponse
	}
	out := make([]string, 0, suggestMax)
	seen := make(map[string]struct{}, len(parsed.Suggestions))
	for _, s := range parsed.Suggestions {
		s = flatten(s)
		if s == "" {
			continue
		}
		s, _ = stringx.TruncRunes(s, suggestRunes)
		if _, dup := seen[s]; dup {
			continue
		}
		seen[s] = struct{}{}
		out = append(out, s)
		if len(out) == suggestMax {
			break
		}
	}
	if len(out) == 0 {
		return nil, ErrInvalidResponse
	}
	return out, nil
}
