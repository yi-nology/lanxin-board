// Package otp 从本地蓝信消息/通知中提取登录验证码。
//
// 验证码只在内存和本机页面短暂展示，不写配置、不写日志、不送 LLM。
package otp

import (
	"regexp"
	"sort"
	"strings"
	"time"

	"lanxin-board/internal/store"
)

const (
	// DefaultTTL 是验证码短信没有写明有效期时的保守默认值。
	DefaultTTL = 5 * time.Minute
	maxTTL     = 30 * time.Minute
)

var (
	codeRE    = regexp.MustCompile(`(?:验证码|校验码|动态码)\s*[：:]\s*([0-9]{4,8})`)
	ttlRE     = regexp.MustCompile(`([0-9]{1,2})\s*分钟`)
	contextRE = regexp.MustCompile(`(登录|认证|校验|请验证|进行验证)`)
)

// Code 是一条仍在有效期内的登录验证码。
type Code struct {
	Code       string    `json:"code"`
	ChatName   string    `json:"chat_name"`
	Source     string    `json:"source"` // notification | message
	ReceivedAt time.Time `json:"received_at"`
	ExpiresAt  time.Time `json:"expires_at"`
}

// AppNotification 是一条蓝信应用通知（标题 + 正文），用于页面上的
// 「关注的应用」消息流。只从本机通知库读取，不持久化。
type AppNotification struct {
	Title      string    `json:"title"`
	Body       string    `json:"body"`
	ReceivedAt time.Time `json:"received_at"`
}

// LooksLikeVerification 判断文本是否像一条登录验证码消息（不判断是否过期）。
// 用于应用消息面板：验证码统一由顶栏验证码条展示，避免历史验证码被误用。
func LooksLikeVerification(text string) bool {
	return codeRE.MatchString(text) && contextRE.MatchString(text)
}

// Extract 从一条文本中提取验证码和有效期。没有上下文（登录/验证/认证/
// 校验）时不提取，避免把普通聊天里的“验证码 1234”误报成登录码。
func Extract(text string, at, now time.Time) (string, time.Time, bool) {
	text = strings.TrimSpace(text)
	if text == "" || len(text) > 8000 {
		return "", time.Time{}, false
	}
	m := codeRE.FindStringSubmatch(text)
	if len(m) != 2 || !contextRE.MatchString(text) {
		return "", time.Time{}, false
	}
	if at.IsZero() {
		at = now
	}
	if at.After(now.Add(2 * time.Minute)) {
		// 通知库时间戳异常时不要把未来时间当成新码。
		at = now
	}
	ttl := DefaultTTL
	if tm := ttlRE.FindStringSubmatch(text); len(tm) == 2 {
		if n, ok := parseSmallInt(tm[1]); ok && n > 0 {
			ttl = time.Duration(n) * time.Minute
			if ttl > maxTTL {
				ttl = maxTTL
			}
		}
	}
	expires := at.Add(ttl)
	if !now.Before(expires) {
		return "", time.Time{}, false
	}
	return m[1], expires, true
}

func parseSmallInt(s string) (int, bool) {
	if s == "" || len(s) > 2 {
		return 0, false
	}
	n := 0
	for _, r := range s {
		if r < '0' || r > '9' {
			return 0, false
		}
		n = n*10 + int(r-'0')
	}
	return n, true
}

// FromMessages 从已同步的消息中提取验证码（用于统一认证平台等会进入
// 消息库的场景）。只处理最近一小时内、带登录上下文的文本。
func FromMessages(msgs []store.Message, now time.Time) []Code {
	out := make([]Code, 0, 2)
	for _, m := range msgs {
		if m.SendTime.IsZero() || m.SendTime.After(now.Add(2*time.Minute)) {
			continue
		}
		code, expires, ok := Extract(m.Text, m.SendTime, now)
		if !ok {
			continue
		}
		name := strings.TrimSpace(m.ChatName)
		if name == "" {
			name = "蓝信消息"
		}
		out = append(out, Code{
			Code:       code,
			ChatName:   name,
			Source:     "message",
			ReceivedAt: m.SendTime,
			ExpiresAt:  expires,
		})
	}
	return out
}

// Merge 合并多来源验证码：同一验证码只保留最新一条，按接收时间倒序。
func Merge(groups ...[]Code) []Code {
	byCode := make(map[string]Code)
	for _, group := range groups {
		for _, c := range group {
			if strings.TrimSpace(c.Code) == "" || c.ExpiresAt.IsZero() {
				continue
			}
			old, ok := byCode[c.Code]
			if !ok || c.ReceivedAt.After(old.ReceivedAt) {
				byCode[c.Code] = c
			}
		}
	}
	out := make([]Code, 0, len(byCode))
	for _, c := range byCode {
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ReceivedAt.After(out[j].ReceivedAt) })
	return out
}

// Active 过滤过期验证码（页面每次轮询/倒计时也会再过滤一次）。
func Active(codes []Code, now time.Time) []Code {
	out := make([]Code, 0, len(codes))
	for _, c := range codes {
		if now.Before(c.ExpiresAt) {
			out = append(out, c)
		}
	}
	return out
}
