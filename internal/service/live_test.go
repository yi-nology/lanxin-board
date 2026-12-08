package service

import (
	"context"
	"testing"
	"time"

	"lanxin-board/internal/lanxinsource"
)

type liveTestLanxin struct{}

func (liveTestLanxin) SendText(context.Context, string, string, bool) (string, error) {
	return "", nil
}
func (liveTestLanxin) Revoke(context.Context, string, bool) error { return nil }
func (liveTestLanxin) AuthStatus() lanxinsource.AuthStatus {
	return lanxinsource.AuthStatus{}
}
func (liveTestLanxin) MessagesSince(context.Context, lanxinsource.Chat, time.Time) ([]lanxinsource.Message, error) {
	base := time.Now().Add(-time.Hour)
	return []lanxinsource.Message{
		{Key: "m1", ChatID: "u1", ChatName: "同事", Sender: "同事", SendTime: base, Type: "text", Text: "一"},
		{Key: "m2", ChatID: "u1", ChatName: "同事", Sender: "同事", SendTime: base.Add(time.Minute), Type: "text", Text: "二"},
		{Key: "m3", ChatID: "u1", ChatName: "同事", Sender: "我", SenderIsMe: true, SendTime: base.Add(2 * time.Minute), Type: "text", Text: "三"},
	}, nil
}

func TestLiveChatHistoryReturnsLastMessagesAscending(t *testing.T) {
	svc := New(Deps{Lanxin: liveTestLanxin{}})
	msgs, err := svc.LiveChatHistory(context.Background(), "u1", "同事", false, 7, 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 2 || msgs[0].Key != "m2" || msgs[1].Key != "m3" {
		t.Fatalf("msgs=%+v", msgs)
	}
	if _, err := svc.LiveChatHistory(context.Background(), " ", "", false, 7, 2); err == nil {
		t.Fatal("empty chatID must fail")
	}
}
