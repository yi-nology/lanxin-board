package daemon

import (
	"bytes"
	"context"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/oekit/gormx"
	"github.com/oekit/logx"

	"lanxin-board/internal/store"
)

// TestSQLLoggerRedactsMessageText 钉住 Task 4 隐私carry-forward：daemon 打开
// store 时注入的 gormx logger 必须对消息正文（text/snippet/title/content）
// 与会话元信息（chat_name/sender/chat_id）做列级脱敏——gormx 默认 Info
// logger 会打印完整绑定值，这些内容都不得进日志。
func TestSQLLoggerRedactsMessageText(t *testing.T) {
	var buf bytes.Buffer
	prev := logx.Default()
	logx.SetDefault(logx.NewSlogLogger("daemon-test", logx.WithHandler(slog.NewJSONHandler(&buf, nil))))
	t.Cleanup(func() { logx.SetDefault(prev) })

	const (
		secretBody     = "SECRET-MESSAGE-BODY-42"
		secretChatName = "SECRET-CHAT-NAME-77"
		secretSender   = "SECRET-SENDER-88"
		secretChatID   = "SECRET-CHAT-ID-99"
	)
	dsn := filepath.Join(t.TempDir(), "data", "board.db")
	st, err := store.OpenWithOptions(dsn, gormx.WithLogger(
		gormx.NewDefaultLogger(gormx.WithRedactColumns(sqlRedactColumns...)),
	))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close(context.Background()) })
	if err := st.Migrate(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := st.InsertMessages(context.Background(), []store.Message{{
		Key: "k1", ChatID: secretChatID, ChatName: secretChatName, Sender: secretSender,
		SendTime: time.Now(), Type: "text", Text: secretBody,
	}}); err != nil {
		t.Fatal(err)
	}

	out := buf.String()
	for name, secret := range map[string]string{
		"消息正文":  secretBody,
		"会话名":   secretChatName,
		"发送者":   secretSender,
		"会话 ID": secretChatID,
	} {
		if strings.Contains(out, secret) {
			t.Fatalf("日志泄漏%s:\n%s", name, out)
		}
	}
	if !strings.Contains(out, "***") {
		t.Fatalf("未观察到列级脱敏标记:\n%s", out)
	}
}
