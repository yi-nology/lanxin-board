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
	if len(prompts) != 1 {
		t.Fatalf("prompts=%d, want 1", len(prompts))
	}
	p := prompts[0]
	if p.Name != promptDailyBriefName || p.Title != promptDailyBriefTitle {
		t.Fatalf("prompt=%+v", p)
	}
	if p.Description == "" {
		t.Fatal("prompt description empty")
	}
	if len(p.Arguments) != 1 || p.Arguments[0].Name != "days" || p.Arguments[0].Required {
		t.Fatalf("prompt arguments=%+v", p.Arguments)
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
