//go:build !darwin

package otp

import (
	"context"
	"time"
)

// FromNotifications 在非 macOS 平台没有通知中心数据源，返回空。
func FromNotifications(context.Context, time.Time) ([]Code, error) {
	return nil, nil
}

// RecentNotifications 在非 macOS 平台没有通知中心数据源，返回空。
func RecentNotifications(context.Context, time.Time) ([]AppNotification, error) {
	return nil, nil
}
