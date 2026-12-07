package service

import (
	"context"
	"time"

	"lanxin-board/internal/otp"
)

const appMessagesWindow = 24 * time.Hour

// AppMessagesResult 是概览页「关注的应用」面板的数据：messages 为近 24h
// 本机通知中心命中关注应用的消息，apps 为当前规则里的关注应用（即使没有
// 消息也返回，让页面能明确展示「已关注但暂无通知」）。
type AppMessagesResult struct {
	Messages []otp.AppNotification `json:"messages"`
	Apps     []string              `json:"apps"`
}

// AppMessages 返回「关注的应用」在本机通知中心里的最近通知。跟随应用的
// 普通消息若能进入消息库，会以 kind=app 出现在关注页；这里专门覆盖
// 统一认证平台这类不进入 chats/fetch 的应用/公众号通知。
func (s *Service) AppMessages(ctx context.Context) (AppMessagesResult, error) {
	eng := s.currentRules()
	if eng == nil {
		return AppMessagesResult{Messages: []otp.AppNotification{}, Apps: []string{}}, nil
	}
	apps := append([]string{}, eng.Config().FollowApps...)
	result := AppMessagesResult{Messages: []otp.AppNotification{}, Apps: apps}
	if len(apps) == 0 {
		return result, nil
	}
	notifications, err := otp.RecentNotifications(ctx, time.Now().Add(-appMessagesWindow))
	if err != nil {
		return result, nil
	}
	for _, n := range notifications {
		if otp.LooksLikeVerification(n.Body) {
			continue
		}
		if !eng.MatchesFollowApp(n.Title) && !eng.MatchesFollowApp(n.Body) {
			continue
		}
		result.Messages = append(result.Messages, n)
		if len(result.Messages) >= 20 {
			break
		}
	}
	return result, nil
}
