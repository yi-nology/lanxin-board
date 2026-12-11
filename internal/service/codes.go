package service

import (
	"context"
	"time"

	"lanxin-board/internal/otp"
)

const (
	codesCacheTTL = 3 * time.Second
	codesCacheKey = "codes"
)

// loadCodesSource 是验证码缓存的回源函数：读消息库 + 本机通知中心，合并
// 后按有效期过滤并截断到 3 条。永远返回非 nil 切片（空结果也是真值），
// 不产生 null marker——新验证码最多延迟一个 TTL（3s）可见。
func (s *Service) loadCodesSource(ctx context.Context, _ string) (*[]otp.Code, error) {
	now := time.Now()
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
	return &codes, nil
}

// Codes 返回当前仍在有效期内的登录验证码。来源有两类：
//  1. 已同步进消息库的“验证码”消息（通用回退）；
//  2. macOS 通知中心里蓝信 App 的通知（统一认证平台等 API 不返回的会话）。
//
// 读取走 oekit cache-aside + singleflight：3 秒内重复轮询共享一次回源，
// 回源失败时回退最近一份已过期真值（StaleIfError）。结果只在本机页面内存
// 中展示；不落库、不写日志、不送 LLM。
func (s *Service) Codes(ctx context.Context) ([]otp.Code, error) {
	if s.codesFunc != nil {
		// 注入来源（测试）绕过缓存：每次调用都应看到注入方的实时状态。
		codes, err := s.codesFunc(ctx)
		if err != nil {
			return nil, err
		}
		return otp.Active(otp.Merge(codes), time.Now()), nil
	}
	v, err := s.codesCache.GetOrLoad(ctx, codesCacheKey)
	if err != nil {
		return nil, err
	}
	if v == nil {
		return []otp.Code{}, nil
	}
	// 缓存值再按当前时刻过滤一次：TTL 内刚过期的验证码立即消失。
	return otp.Active(*v, time.Now()), nil
}
