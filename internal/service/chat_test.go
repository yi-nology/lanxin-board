package service

import (
	"context"
	"strings"
	"testing"
	"time"

	"lanxin-board/internal/store"
)

func TestChatsHistoryAndItemContext(t *testing.T) {
	svc, _, st := newService(t)
	ctx := context.Background()
	now := time.Now().Truncate(time.Second)
	msgs := []store.Message{
		{Key: "c1-1", ChatID: "c1", ChatName: "产品群", IsGroup: true, Sender: "甲", SendTime: now.Add(-3 * time.Hour), Type: "text", Text: "第一句"},
		{Key: "c1-2", ChatID: "c1", ChatName: "产品群", IsGroup: true, Sender: "乙", SendTime: now.Add(-2 * time.Hour), Type: "text", Text: "第二句"},
		{Key: "c1-3", ChatID: "c1", ChatName: "产品群", IsGroup: true, Sender: "丙", SendTime: now.Add(-1 * time.Hour), Type: "text", Text: "第三句"},
		{Key: "c2-1", ChatID: "c2", ChatName: "运维群", IsGroup: true, Sender: "丁", SendTime: now.Add(-30 * time.Minute), Type: "text", Text: "另一个会话"},
	}
	if _, err := st.InsertMessages(ctx, msgs); err != nil {
		t.Fatal(err)
	}
	item := store.Item{
		ID: "pending:c1", Kind: "pending", ChatID: "c1", ChatName: "产品群", IsGroup: true,
		Title: "产品群", Snippet: "第三句", State: store.StateNew,
		FirstSeen: now.Add(-3 * time.Hour), LastSeen: now.Add(-1 * time.Hour),
	}
	if err := st.UpsertItem(ctx, item); err != nil {
		t.Fatal(err)
	}

	chats, err := svc.Chats(ctx, 7, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(chats) != 2 || chats[0].ChatID != "c2" || chats[0].MessageCount != 1 {
		t.Fatalf("chats=%+v", chats)
	}
	if chats[1].ChatID != "c1" || chats[1].MessageCount != 3 {
		t.Fatalf("chats=%+v", chats)
	}

	history, err := svc.ChatHistory(ctx, "c1", 7, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(history) != 3 || history[0].Key != "c1-3" || history[2].Key != "c1-1" {
		t.Fatalf("history=%v", messageKeys(history))
	}

	itemCtx, err := svc.ItemContext(ctx, item.ID, 10)
	if err != nil {
		t.Fatal(err)
	}
	if itemCtx.Item.ID != item.ID || len(itemCtx.Messages) != 3 {
		t.Fatalf("context=%+v", itemCtx)
	}
	if itemCtx.Messages[0].Key != "c1-1" || itemCtx.Messages[2].Key != "c1-3" {
		t.Fatalf("context messages not ascending: %v", messageKeys(itemCtx.Messages))
	}

	limited, err := svc.ItemContext(ctx, item.ID, 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(limited.Messages) != 2 || limited.Messages[0].Key != "c1-2" || limited.Messages[1].Key != "c1-3" {
		t.Fatalf("limited context=%v", messageKeys(limited.Messages))
	}

	if _, err := svc.ChatHistory(ctx, "  ", 7, 10); err == nil {
		t.Fatal("empty chatID must fail")
	} else {
		assertBadRequest(t, err, "chatID 不能为空")
	}
	if _, err := svc.ItemContext(ctx, "missing", 10); err == nil ||
		!strings.Contains(err.Error(), "条目不存在") {
		t.Fatalf("missing item err=%v", err)
	}
}

func messageKeys(msgs []store.Message) []string {
	out := make([]string, 0, len(msgs))
	for _, m := range msgs {
		out = append(out, m.Key)
	}
	return out
}
