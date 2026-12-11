package service

import (
	"context"
	"path/filepath"
	"testing"

	"lanxin-board/internal/rules"
)

func TestAppMessagesReturnsConfiguredAppsWithoutNotifications(t *testing.T) {
	t.Setenv("LANXIN_BOARD_NOTIFY_DB", filepath.Join(t.TempDir(), "missing.db"))
	eng, err := rules.New(rules.Config{FollowApps: []string{"测试应用"}}, "测试用户")
	if err != nil {
		t.Fatal(err)
	}
	svc := New(Deps{Rules: eng})
	res, err := svc.AppMessages(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Apps) != 1 || res.Apps[0] != "测试应用" || len(res.Messages) != 0 {
		t.Fatalf("result=%+v", res)
	}
}
