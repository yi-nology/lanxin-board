package service

import (
	"context"
	"time"

	"lanxin-board/internal/otp"
)

const appMessagesWindow = 24 * time.Hour

// AppMessages 返回「关注的应用」在本机通知中心里的最近通知。跟随应用的
// 普通消息若能进入消息库，会以 kind=app 出现在关注页；这里专门覆盖
// 统一认证平台这类不进入 chats/fetch 的应用/公众号通知。
func (s *Service) AppMessages(ctx context.Context) ([]otp.AppNotification, error) {
	eng := s.currentRules()
	if eng == nil || len(eng.Config().FollowApps) == 0 {
		return []otp.AppNotification{}, nil
	}
	notifications, err := otp.RecentNotifications(ctx, time.Now().Add(-appMessagesWindow))
	if err != nil {
		return []otp.AppNotification{}, nil
	}
	out := make([]otp.AppNotification, 0, 8)
	for _, n := range notifications {
		if otp.LooksLikeVerification(n.Body) {
			continue
		}
		if !eng.MatchesFollowApp(n.Title) && !eng.MatchesFollowApp(n.Body) {
			continue
		}
		out = append(out, n)
		if len(out) >= 20 {
			break
		}
	}
	return out, nil
}
