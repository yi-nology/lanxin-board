package llmx

import (
	"strings"
	"testing"
	"time"
)

func TestBuildPromptPseudonymizesConsistently(t *testing.T) {
	now := time.Date(2026, 12, 6, 10, 0, 0, 0, time.Local)
	in := DigestInput{
		Attention:      1,
		Pending:        2,
		IncludePrivate: true,
		Items: []DigestItem{
			{ID: "p1", Kind: "pending", ChatName: "王杰东", Title: "王杰东 问方案",
				Snippet: "王杰东：这个方案可以吗？我请王杰东确认", LastSeen: now},
			{ID: "p2", Kind: "pending", ChatName: "王杰东", Title: "跟进",
				Snippet: "王杰东：还在吗", LastSeen: now.Add(-time.Minute)},
			{ID: "a1", Kind: "alert", ChatName: "项目群", Title: "磁盘不足",
				Snippet: "请我处理", IsGroup: true, LastSeen: now.Add(-2 * time.Minute)},
		},
	}
	p, err := BuildPrompt(in)
	if err != nil {
		t.Fatal(err)
	}
	if p.System != SystemPrompt {
		t.Fatalf("system prompt=%q", p.System)
	}
	for _, raw := range []string{"王杰东", "项目群"} {
		if strings.Contains(p.User, raw) {
			t.Fatalf("raw name %q leaked:\n%s", raw, p.User)
		}
	}
	if got := strings.Count(p.User, "同事A"); got != 6 {
		t.Fatalf("同事A count=%d, want 6:\n%s", got, p.User)
	}
	if strings.Contains(p.User, "同事B") {
		t.Fatalf("same chat should keep one placeholder:\n%s", p.User)
	}
	if !strings.Contains(p.User, "群A") {
		t.Fatalf("group placeholder missing:\n%s", p.User)
	}
	// “我”不参与化名。
	if !strings.Contains(p.User, "我请同事A确认") {
		t.Fatalf("“我” must remain unchanged:\n%s", p.User)
	}
	if !strings.Contains(p.User, "[待回复] 同事A：同事A 问方案") {
		t.Fatalf("unexpected item line:\n%s", p.User)
	}
	if !strings.Contains(p.User, "需要关注 1 条，需要回复 2 条") {
		t.Fatalf("counts missing:\n%s", p.User)
	}
}

func TestBuildPromptExcludesPrivateWhenDisabled(t *testing.T) {
	in := DigestInput{
		Attention:      1,
		Pending:        1,
		IncludePrivate: false,
		Items: []DigestItem{
			{ID: "p1", Kind: "pending", ChatName: "王杰东", Title: "私聊标题",
				Snippet: "私聊机密内容", LastSeen: time.Now()},
			{ID: "a1", Kind: "alert", ChatName: "项目群", Title: "公开告警",
				Snippet: "公开摘要", IsGroup: true, LastSeen: time.Now()},
		},
	}
	p, err := BuildPrompt(in)
	if err != nil {
		t.Fatal(err)
	}
	for _, raw := range []string{"王杰东", "私聊标题", "私聊机密内容"} {
		if strings.Contains(p.User, raw) {
			t.Fatalf("private raw %q leaked:\n%s", raw, p.User)
		}
	}
	if !strings.Contains(p.User, "群A") || !strings.Contains(p.User, "公开告警") {
		t.Fatalf("group item missing:\n%s", p.User)
	}
}

func TestBuildPromptTruncatesSnippetTo500Runes(t *testing.T) {
	long := strings.Repeat("啊", 600)
	in := DigestInput{
		IncludePrivate: true,
		Items: []DigestItem{
			{ID: "a1", Kind: "alert", ChatName: "项目群", Title: "长文",
				Snippet: long, IsGroup: true, LastSeen: time.Now()},
		},
	}
	p, err := BuildPrompt(in)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(p.User, strings.Repeat("啊", 500)) {
		t.Fatal("expected 500-rune snippet")
	}
	if strings.Contains(p.User, strings.Repeat("啊", 501)) {
		t.Fatal("snippet was not truncated to 500 runes")
	}
}
