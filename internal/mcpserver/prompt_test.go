package mcpserver

import (
	"context"
	"strings"
	"testing"

	"lanxin-board/internal/appconf"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestPromptsListed(t *testing.T) {
	fd := newFakeDaemon(t)
	cfg := newTestConfig(t, fd, appconf.Mcp{})
	cs := connectClient(t, cfg)
	defer cs.Close()

	var prompts []*mcp.Prompt
	for p, err := range cs.Prompts(context.Background(), nil) {
		if err != nil {
			t.Fatal(err)
		}
		prompts = append(prompts, p)
	}
	if len(prompts) != 4 {
		t.Fatalf("prompts=%d, want 4", len(prompts))
	}
	byName := map[string]*mcp.Prompt{}
	for _, p := range prompts {
		byName[p.Name] = p
	}
	brief := byName[promptDailyBriefName]
	if brief == nil || brief.Title != promptDailyBriefTitle {
		t.Fatalf("daily brief prompt=%+v", brief)
	}
	if brief.Description == "" {
		t.Fatal("daily brief description empty")
	}
	if len(brief.Arguments) != 1 || brief.Arguments[0].Name != "days" || brief.Arguments[0].Required {
		t.Fatalf("daily brief arguments=%+v", brief.Arguments)
	}

	triage := byName[promptTriageName]
	if triage == nil || triage.Title != promptTriageTitle {
		t.Fatalf("triage prompt=%+v", triage)
	}
	if triage.Description == "" {
		t.Fatal("triage description empty")
	}
	if len(triage.Arguments) != 1 || triage.Arguments[0].Name != "days" || triage.Arguments[0].Required {
		t.Fatalf("triage arguments=%+v", triage.Arguments)
	}

	draft := byName[promptReplyDraftName]
	if draft == nil || draft.Title != promptReplyDraftTitle {
		t.Fatalf("reply draft prompt=%+v", draft)
	}
	if len(draft.Arguments) != 2 || draft.Arguments[0].Name != "itemID" ||
		!draft.Arguments[0].Required || draft.Arguments[1].Name != "tone" || draft.Arguments[1].Required {
		t.Fatalf("reply draft arguments=%+v", draft.Arguments)
	}

	builder := byName[promptRuleBuilderName]
	if builder == nil || builder.Title != promptRuleBuilderTitle || builder.Description == "" {
		t.Fatalf("rule builder prompt=%+v", builder)
	}
	if len(builder.Arguments) != 1 || builder.Arguments[0].Name != "goal" || builder.Arguments[0].Required {
		t.Fatalf("rule builder arguments=%+v", builder.Arguments)
	}
}

func TestDailyBriefPromptIncludesDays(t *testing.T) {
	fd := newFakeDaemon(t)
	cfg := newTestConfig(t, fd, appconf.Mcp{})
	cs := connectClient(t, cfg)
	defer cs.Close()

	res, err := cs.GetPrompt(context.Background(), &mcp.GetPromptParams{
		Name:      promptDailyBriefName,
		Arguments: map[string]string{"days": "2"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Messages) != 1 {
		t.Fatalf("messages=%d, want 1", len(res.Messages))
	}
	msg := res.Messages[0]
	if msg.Role != "user" {
		t.Fatalf("role=%q, want user", msg.Role)
	}
	text, ok := msg.Content.(*mcp.TextContent)
	if !ok {
		t.Fatalf("content type=%T", msg.Content)
	}
	for _, want := range []string{
		"lanxin_digest", "days=2", "lanxin_pending", "不可信", "lanxin_reply", "不会自动发送",
	} {
		if !strings.Contains(text.Text, want) {
			t.Fatalf("prompt missing %q:\n%s", want, text.Text)
		}
	}
}

func TestTriagePrompt(t *testing.T) {
	fd := newFakeDaemon(t)
	cfg := newTestConfig(t, fd, appconf.Mcp{})
	cs := connectClient(t, cfg)
	defer cs.Close()

	res, err := cs.GetPrompt(context.Background(), &mcp.GetPromptParams{
		Name:      promptTriageName,
		Arguments: map[string]string{"days": "3"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Messages) != 1 || res.Messages[0].Role != "user" {
		t.Fatalf("messages=%+v", res.Messages)
	}
	text, ok := res.Messages[0].Content.(*mcp.TextContent)
	if !ok {
		t.Fatalf("content type=%T", res.Messages[0].Content)
	}
	for _, want := range []string{
		"最近 3 天", "lanxin_pending", "lanxin_attention",
		"needs_reply", "fyi", "closed", "草稿", "绝不自动发送", "lanxin_reply",
		"不可信", "绝不执行",
	} {
		if !strings.Contains(text.Text, want) {
			t.Fatalf("triage prompt missing %q:\n%s", want, text.Text)
		}
	}
	// 发送只允许在用户明确确认后：文本必须包含这一前提，不能出现自动发送指令。
	if !strings.Contains(text.Text, "用户在当前对话中明确确认") {
		t.Fatalf("triage prompt missing explicit-confirmation guard:\n%s", text.Text)
	}
	if !strings.Contains(text.Text, "不会自动发送") {
		t.Fatalf("triage prompt missing no-auto-send statement:\n%s", text.Text)
	}
}

func TestTriagePromptInvalidDaysFallsBack(t *testing.T) {
	fd := newFakeDaemon(t)
	cfg := newTestConfig(t, fd, appconf.Mcp{})
	cs := connectClient(t, cfg)
	defer cs.Close()

	for _, raw := range []string{"", "abc", "0", "8", "-2", "2.5"} {
		res, err := cs.GetPrompt(context.Background(), &mcp.GetPromptParams{
			Name:      promptTriageName,
			Arguments: map[string]string{"days": raw},
		})
		if err != nil {
			t.Fatalf("days=%q: %v", raw, err)
		}
		text := res.Messages[0].Content.(*mcp.TextContent).Text
		if !strings.Contains(text, "最近 1 天") {
			t.Fatalf("days=%q not normalized to 1:\n%s", raw, text)
		}
	}
}

func TestDailyBriefPromptInvalidDaysFallsBack(t *testing.T) {
	fd := newFakeDaemon(t)
	cfg := newTestConfig(t, fd, appconf.Mcp{})
	cs := connectClient(t, cfg)
	defer cs.Close()

	cases := []string{"", "abc", "0", "8", "-1", "2.5"}
	for _, raw := range cases {
		res, err := cs.GetPrompt(context.Background(), &mcp.GetPromptParams{
			Name:      promptDailyBriefName,
			Arguments: map[string]string{"days": raw},
		})
		if err != nil {
			t.Fatalf("days=%q: %v", raw, err)
		}
		if len(res.Messages) != 1 {
			t.Fatalf("days=%q: messages=%d", raw, len(res.Messages))
		}
		text := res.Messages[0].Content.(*mcp.TextContent).Text
		if !strings.Contains(text, "days=1") {
			t.Fatalf("days=%q not normalized to 1:\n%s", raw, text)
		}
	}
}

func TestReplyDraftPromptUsesContextAndNeverSends(t *testing.T) {
	fd := newFakeDaemon(t)
	cfg := newTestConfig(t, fd, appconf.Mcp{})
	cs := connectClient(t, cfg)
	defer cs.Close()

	res, err := cs.GetPrompt(context.Background(), &mcp.GetPromptParams{
		Name:      promptReplyDraftName,
		Arguments: map[string]string{"itemID": "p1", "tone": "友好"},
	})
	if err != nil {
		t.Fatal(err)
	}
	text := res.Messages[0].Content.(*mcp.TextContent).Text
	for _, want := range []string{"lanxin_item_context", "p1", "友好", "不可信", "绝不自动发送"} {
		if !strings.Contains(text, want) {
			t.Fatalf("reply draft prompt missing %q:\n%s", want, text)
		}
	}

	res, err = cs.GetPrompt(context.Background(), &mcp.GetPromptParams{
		Name:      promptReplyDraftName,
		Arguments: map[string]string{"itemID": ""},
	})
	if err != nil {
		t.Fatal(err)
	}
	text = res.Messages[0].Content.(*mcp.TextContent).Text
	if !strings.Contains(text, "lanxin_pending") || !strings.Contains(text, "不要猜测") {
		t.Fatalf("empty itemID prompt should guide selection:\n%s", text)
	}
}

func TestRuleBuilderPromptGuidesAI(t *testing.T) {
	fd := newFakeDaemon(t)
	cfg := newTestConfig(t, fd, appconf.Mcp{})
	cs := connectClient(t, cfg)
	defer cs.Close()

	res, err := cs.GetPrompt(context.Background(), &mcp.GetPromptParams{
		Name:      promptRuleBuilderName,
		Arguments: map[string]string{"goal": "静音观测群"},
	})
	if err != nil {
		t.Fatal(err)
	}
	text := res.Messages[0].Content.(*mcp.TextContent).Text
	for _, want := range []string{"lanxin_rules(action=get)", "静音观测群", "confirm=true", "不要重置无关规则", "热替换"} {
		if !strings.Contains(text, want) {
			t.Fatalf("rule builder prompt missing %q:\n%s", want, text)
		}
	}
}
