//go:build darwin

package otp

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"
	"time"

	"howett.net/plist"
)

func TestFromNotificationsReadsBluexinOTP(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "notifications.db")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, stmt := range []string{
		`CREATE TABLE app (app_id INTEGER PRIMARY KEY, identifier VARCHAR)`,
		`CREATE TABLE record (rec_id INTEGER PRIMARY KEY, app_id INTEGER, data BLOB, request_date REAL, delivered_date REAL)`,
		`INSERT INTO app (app_id, identifier) VALUES (72, 'com.comisys.lanxinplus')`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now()
	blob, err := plist.Marshal(map[string]any{
		"title": "统一安全认证平台",
		"body":  "验证码：028356，您正在登录统一安全认证平台，请在5分钟内进行验证。",
	}, plist.BinaryFormat)
	if err != nil {
		t.Fatal(err)
	}
	rawTS := float64(now.Add(-time.Minute).Unix() - appleEpochOffset)
	if _, err := db.Exec(`INSERT INTO record (app_id, data, delivered_date) VALUES (?, ?, ?)`, 72, blob, rawTS); err != nil {
		t.Fatal(err)
	}
	t.Setenv("LANXIN_BOARD_NOTIFY_DB", dbPath)
	codes, err := FromNotifications(context.Background(), now.Add(-time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if len(codes) != 1 {
		t.Fatalf("codes=%+v", codes)
	}
	if codes[0].Code != "028356" || codes[0].Source != "notification" || codes[0].ChatName != "统一安全认证平台" {
		t.Fatalf("code=%+v", codes[0])
	}

	t.Setenv("LANXIN_BOARD_NOTIFY_DB", filepath.Join(dir, "missing.db"))
	codes, err = FromNotifications(context.Background(), now.Add(-time.Hour))
	if err != nil || len(codes) != 0 {
		t.Fatalf("missing db: codes=%+v err=%v", codes, err)
	}
	_ = os.Remove(dbPath)
}
