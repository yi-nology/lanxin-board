package service

import (
	"context"
	"sort"
	"strings"
	"time"

	"lanxin-board/internal/lanxinsource"
	"lanxin-board/internal/store"

	bizerr "github.com/oekit/pkg/errors"
)

// LiveHistorySource 是按会话直接向蓝信拉取消息的能力；*lanxinsource.Source
// 已满足。用于通讯录里尚未同步到本地的联系人/群。
type LiveHistorySource interface {
	MessagesSince(ctx context.Context, chat lanxinsource.Chat, since time.Time) ([]lanxinsource.Message, error)
}

// LiveChatHistory 直接向蓝信拉取某会话最近 N 天消息（最多 500 条，返回最后
// limit 条，按时间正序）。不写入本地消息库；只用于页面临时查看。
func (s *Service) LiveChatHistory(ctx context.Context, chatID, chatName string, isGroup bool, days, limit int) ([]store.Message, error) {
	chatID = strings.TrimSpace(chatID)
	if chatID == "" {
		return nil, bizerr.NewBadRequestError("chatID 不能为空")
	}
	if days <= 0 || days > 30 {
		days = 7
	}
	if limit <= 0 || limit > 200 {
		limit = 100
	}
	src, ok := s.lanxin.(LiveHistorySource)
	if !ok {
		return nil, bizerr.NewBadRequestError("当前消息源不支持在线拉取会话消息")
	}
	msgs, err := src.MessagesSince(ctx, lanxinsource.Chat{ID: chatID, Name: strings.TrimSpace(chatName), IsGroup: isGroup}, time.Now().AddDate(0, 0, -days))
	if err != nil {
		return nil, err
	}
	out := make([]store.Message, 0, len(msgs))
	for _, m := range msgs {
		if m.SendTime.IsZero() {
			continue
		}
		out = append(out, store.Message{
			Key: m.Key, ChatID: m.ChatID, ChatName: m.ChatName, IsGroup: m.IsGroup,
			Sender: m.Sender, SenderIsMe: m.SenderIsMe, SendTime: m.SendTime,
			Type: m.Type, Text: m.Text, Aggregated: m.Aggregated,
		})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].SendTime.Before(out[j].SendTime) })
	if len(out) > limit {
		out = out[len(out)-limit:]
	}
	return out, nil
}
