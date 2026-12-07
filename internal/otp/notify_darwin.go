//go:build darwin

package otp

import (
	"context"
	"database/sql"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"howett.net/plist"
)

// appleEpochOffset 把 macOS 通知库的 CFAbsoluteTime（2001-01-01 起）转成
// Unix 时间。通知记录的 delivered_date 实测为 818311344.3 这类值。
const appleEpochOffset = 978307200

// notificationsDBPath 返回 macOS 通知中心数据库；LANXIN_BOARD_NOTIFY_DB
// 仅供测试/特殊安装覆盖。其他平台不存在该文件。
func notificationsDBPath() string {
	if p := strings.TrimSpace(os.Getenv("LANXIN_BOARD_NOTIFY_DB")); p != "" {
		return p
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, "Library", "Group Containers", "group.com.apple.usernoted", "db2", "db")
}

// FromNotifications 读取 macOS 通知中心里蓝信的通知，提取统一认证平台等
// 登录验证码。通知库只读；不写日志、不返回通知全文，只返回验证码与来源名。
// 非 darwin 或数据库不可用时导出空结果（不阻塞消息来源）。
func FromNotifications(ctx context.Context, since time.Time) ([]Code, error) {
	if runtime.GOOS != "darwin" {
		return nil, nil
	}
	path := notificationsDBPath()
	if path == "" {
		return nil, nil
	}
	if _, err := os.Stat(path); err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	dsn := "file:" + path + "?mode=ro&_pragma=busy_timeout(1000)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("打开通知库: %w", err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)

	appIDs, err := lanxinAppIDs(ctx, db)
	if err != nil || len(appIDs) == 0 {
		return nil, err
	}
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(appIDs)), ",")
	args := make([]any, 0, len(appIDs)+1)
	for _, id := range appIDs {
		args = append(args, id)
	}
	args = append(args, since.Unix()-appleEpochOffset)
	query := fmt.Sprintf(`SELECT data, COALESCE(NULLIF(delivered_date, 0), request_date)
		FROM record WHERE app_id IN (%s) AND COALESCE(NULLIF(delivered_date, 0), request_date) >= ?
		ORDER BY delivered_date DESC LIMIT 200`, placeholders)
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("查询通知: %w", err)
	}
	defer rows.Close()

	now := time.Now()
	out := make([]Code, 0, 2)
	for rows.Next() {
		var blob []byte
		var rawTS float64
		if err := rows.Scan(&blob, &rawTS); err != nil {
			continue
		}
		at := time.Unix(int64(rawTS)+appleEpochOffset, int64((rawTS-math.Trunc(rawTS))*1e9))
		if at.Before(since.Add(-5*time.Minute)) || at.After(now.Add(2*time.Minute)) {
			continue
		}
		texts := decodeNotificationStrings(blob)
		var code string
		var expires time.Time
		for _, text := range texts {
			c, exp, ok := Extract(text, at, now)
			if ok {
				code, expires = c, exp
				break
			}
		}
		if code == "" {
			continue
		}
		out = append(out, Code{
			Code:       code,
			ChatName:   notificationSourceName(texts),
			Source:     "notification",
			ReceivedAt: at,
			ExpiresAt:  expires,
		})
	}
	return out, rows.Err()
}

// RecentNotifications 读取本机通知中心里蓝信应用的通知（标题/正文/时间）。
// 用于「关注的应用」消息流；只读、不落库，调用方按关注应用正则过滤。
func RecentNotifications(ctx context.Context, since time.Time) ([]AppNotification, error) {
	if runtime.GOOS != "darwin" {
		return nil, nil
	}
	path := notificationsDBPath()
	if path == "" {
		return nil, nil
	}
	if _, err := os.Stat(path); err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	dsn := "file:" + path + "?mode=ro&_pragma=busy_timeout(1000)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("打开通知库: %w", err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	appIDs, err := lanxinAppIDs(ctx, db)
	if err != nil || len(appIDs) == 0 {
		return nil, err
	}
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(appIDs)), ",")
	args := make([]any, 0, len(appIDs)+1)
	for _, id := range appIDs {
		args = append(args, id)
	}
	args = append(args, since.Unix()-appleEpochOffset)
	query := fmt.Sprintf(`SELECT data, COALESCE(NULLIF(delivered_date, 0), request_date)
		FROM record WHERE app_id IN (%s) AND COALESCE(NULLIF(delivered_date, 0), request_date) >= ?
		ORDER BY delivered_date DESC LIMIT 200`, placeholders)
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("查询通知: %w", err)
	}
	defer rows.Close()
	now := time.Now()
	out := make([]AppNotification, 0, 8)
	seen := make(map[string]struct{})
	for rows.Next() {
		var blob []byte
		var rawTS float64
		if err := rows.Scan(&blob, &rawTS); err != nil {
			continue
		}
		at := time.Unix(int64(rawTS)+appleEpochOffset, int64((rawTS-math.Trunc(rawTS))*1e9))
		if at.Before(since.Add(-5*time.Minute)) || at.After(now.Add(2*time.Minute)) {
			continue
		}
		title, body := notificationTitleBody(decodeNotificationStrings(blob))
		if body == "" {
			continue
		}
		key := title + "\x00" + body
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, AppNotification{Title: title, Body: body, ReceivedAt: at})
		if len(out) >= 30 {
			break
		}
	}
	return out, rows.Err()
}

func notificationTitleBody(texts []string) (string, string) {
	seen := make(map[string]struct{}, len(texts))
	uniq := make([]string, 0, len(texts))
	for _, s := range texts {
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		if _, ok := seen[s]; ok {
			continue
		}
		seen[s] = struct{}{}
		uniq = append(uniq, s)
	}
	body := ""
	for _, s := range uniq {
		if len([]rune(s)) > len([]rune(body)) {
			body = s
		}
	}
	title := ""
	for _, s := range uniq {
		if s == body || len([]rune(s)) > 40 {
			continue
		}
		if title == "" || len([]rune(s)) < len([]rune(title)) {
			title = s
		}
	}
	if title == "" {
		title = "蓝信通知"
	}
	return title, body
}

func lanxinAppIDs(ctx context.Context, db *sql.DB) ([]int, error) {
	rows, err := db.QueryContext(ctx, `SELECT app_id FROM app
		WHERE lower(identifier) IN ('com.comisys.lanxinplus', 'com.comisys.lanxinplus.hook')`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []int
	for rows.Next() {
		var id int
		if err := rows.Scan(&id); err == nil {
			ids = append(ids, id)
		}
	}
	return ids, rows.Err()
}

func decodeNotificationStrings(blob []byte) []string {
	var v any
	if _, err := plist.Unmarshal(blob, &v); err != nil {
		return nil
	}
	out := make([]string, 0, 16)
	collectStrings(v, &out, 0)
	return out
}

func collectStrings(v any, out *[]string, depth int) {
	if depth > 12 {
		return
	}
	switch x := v.(type) {
	case string:
		if s := strings.TrimSpace(x); s != "" && len(s) <= 8000 {
			*out = append(*out, s)
		}
	case []any:
		for _, item := range x {
			collectStrings(item, out, depth+1)
		}
	case map[string]any:
		for _, item := range x {
			collectStrings(item, out, depth+1)
		}
	case map[any]any:
		for _, item := range x {
			collectStrings(item, out, depth+1)
		}
	}
}

func notificationSourceName(texts []string) string {
	best := ""
	for _, s := range texts {
		if !strings.Contains(s, "统一安全认证平台") && !strings.Contains(s, "安全认证") {
			continue
		}
		if best == "" || len([]rune(s)) < len([]rune(best)) {
			best = s
		}
	}
	if best != "" && len([]rune(best)) <= 40 {
		return best
	}
	return "蓝信通知"
}
