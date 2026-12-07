package otp

import (
	"testing"
	"time"

	"lanxin-board/internal/store"
)

func TestExtractVerificationCode(t *testing.T) {
	now := time.Date(2026, 12, 7, 12, 42, 0, 0, time.Local)
	text := "验证码：028356，您正在登录统一安全认证平台，请在5分钟内进行验证。"
	code, expires, ok := Extract(text, now, now)
	if !ok || code != "028356" {
		t.Fatalf("code=%q ok=%v", code, ok)
	}
	if want := now.Add(5 * time.Minute); !expires.Equal(want) {
		t.Fatalf("expires=%v, want %v", expires, want)
	}
}

func TestLooksLikeVerification(t *testing.T) {
	if !LooksLikeVerification("验证码：028356，您正在登录统一安全认证平台") {
		t.Fatal("verification text should match")
	}
	if LooksLikeVerification("应用通知：服务已恢复") {
		t.Fatal("ordinary app text must not match")
	}
}

func TestExtractVariantsAndRejections(t *testing.T) {
	now := time.Date(2026, 12, 7, 12, 42, 0, 0, time.Local)
	cases := []struct {
		name string
		text string
		want string
	}{
		{"ascii colon", "验证码: 1234，登录验证", "1234"},
		{"spaces", "动态码： 000123 ，请验证", "000123"},
		{"two minutes", "校验码：87654321，认证有效期 2 分钟", "87654321"},
	}
	for _, tc := range cases {
		code, _, ok := Extract(tc.text, now, now)
		if !ok || code != tc.want {
			t.Fatalf("%s: code=%q ok=%v", tc.name, code, ok)
		}
	}

	if _, _, ok := Extract("验证码：1234，普通聊天", now, now); ok {
		t.Fatal("context-free text must not extract")
	}
	if _, _, ok := Extract("验证码：12，登录", now, now); ok {
		t.Fatal("too-short code must not extract")
	}
	if _, _, ok := Extract("验证码：123456，登录", now.Add(-10*time.Minute), now); ok {
		t.Fatal("expired code must not extract")
	}
	code, _, ok := Extract("验证码：123456，登录", now.Add(10*time.Minute), now)
	if !ok || code != "123456" {
		t.Fatal("future timestamp should clamp to now and still extract")
	}
}

func TestFromMessagesAndMerge(t *testing.T) {
	now := time.Date(2026, 12, 7, 12, 42, 0, 0, time.Local)
	msgs := []store.Message{
		{ChatName: "统一安全认证平台", SendTime: now.Add(-time.Minute), Text: "验证码：028356，您正在登录统一安全认证平台，请在5分钟内进行验证。"},
		{ChatName: "普通群", SendTime: now.Add(-time.Minute), Text: "验证码：999999，随便聊聊"},
	}
	codes := FromMessages(msgs, now)
	if len(codes) != 1 || codes[0].Code != "028356" || codes[0].Source != "message" {
		t.Fatalf("codes=%+v", codes)
	}
	merged := Merge(codes, []Code{{
		Code: "028356", ChatName: "统一安全认证平台", Source: "notification",
		ReceivedAt: now, ExpiresAt: now.Add(4 * time.Minute),
	}})
	if len(merged) != 1 || merged[0].Source != "notification" {
		t.Fatalf("merge should keep newest: %+v", merged)
	}
}

func TestNotificationTitleBody(t *testing.T) {
	title, body := notificationTitleBody([]string{
		"验证码：028356，您正在登录统一安全认证平台，请在5分钟内进行验证。",
		"统一安全认证平台",
		"验证码：028356，您正在登录统一安全认证平台，请在5分钟内进行验证。",
	})
	if title != "统一安全认证平台" || body != "验证码：028356，您正在登录统一安全认证平台，请在5分钟内进行验证。" {
		t.Fatalf("title=%q body=%q", title, body)
	}
	if title, body := notificationTitleBody([]string{"只有正文"}); title != "蓝信通知" || body != "只有正文" {
		t.Fatalf("single: title=%q body=%q", title, body)
	}
}
