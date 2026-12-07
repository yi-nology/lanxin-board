package service

import (
	"context"
	"time"

	"lanxin-board/internal/otp"
)

const codesCacheTTL = 3 * time.Second

// Codes 返回当前仍在有效期内的登录验证码。来源有两类：
//  1. 已同步进消息库的“验证码”消息（通用回退）；
//  2. macOS 通知中心里蓝信 App 的通知（统一认证平台等 API 不返回的会话）。
//
// 结果只在本机页面内存中展示；不落库、不写日志、不送 LLM。
func (s *Service) Codes(ctx context.Context) ([]otp.Code, error) {
	now := time.Now()
	if s.codesFunc != nil {
		codes, err := s.codesFunc(ctx)
		if err != nil {
			return nil, err
		}
		return otp.Active(otp.Merge(codes), now), nil
	}
	s.codesMu.Lock()
	if !s.codesAt.IsZero() && now.Sub(s.codesAt) < codesCacheTTL {
		cached := append([]otp.Code(nil), s.codesCache...)
		s.codesMu.Unlock()
		return otp.Active(cached, now), nil
	}
	s.codesMu.Unlock()

	since := now.Add(-1 * time.Hour)
	var messages []otp.Code
	if s.st != nil {
		msgs, err := s.st.SearchMessages(ctx, "验证码", since, 200)
		if err != nil {
			return nil, err
		}
		messages = otp.FromMessages(msgs, now)
	}
	notifications, _ := otp.FromNotifications(ctx, since)
	codes := otp.Active(otp.Merge(messages, notifications), now)
	if len(codes) > 3 {
		codes = codes[:3]
	}

	s.codesMu.Lock()
	s.codesCache = append([]otp.Code(nil), codes...)
	s.codesAt = now
	s.codesMu.Unlock()
	return codes, nil
}
