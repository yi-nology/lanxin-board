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
// store 时注入的 gormx logger 必须对 text/snippet/title/content 列做列级
// 脱敏——gormx 默认 Info logger 会打印完整绑定值，正文不得进日志。
func TestSQLLoggerRedactsMessageText(t *testing.T) {
	var buf bytes.Buffer
	prev := logx.Default()
	logx.SetDefault(logx.NewSlogLogger("daemon-test", logx.WithHandler(slog.NewJSONHandler(&buf, nil))))
	t.Cleanup(func() { logx.SetDefault(prev) })

	const secret = "SECRET-MESSAGE-BODY-42"
	dsn := filepath.Join(t.TempDir(), "data", "board.db")
	st, err := store.OpenWithOptions(dsn, gormx.WithLogger(
		gormx.NewDefaultLogger(gormx.WithRedactColumns("text", "snippet", "title", "content")),
	))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close(context.Background()) })
	if err := st.Migrate(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := st.InsertMessages(context.Background(), []store.Message{{
		Key: "k1", ChatID: "c1", Sender: "alice", SendTime: time.Now(), Type: "text", Text: secret,
	}}); err != nil {
		t.Fatal(err)
	}

	out := buf.String()
	if strings.Contains(out, secret) {
		t.Fatalf("日志泄漏消息正文:\n%s", out)
	}
	if !strings.Contains(out, "***") {
		t.Fatalf("未观察到列级脱敏标记:\n%s", out)
	}
}
