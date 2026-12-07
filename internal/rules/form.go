package rules

import (
	"fmt"

	"gopkg.in/yaml.v3"
)

// Form 是设置页可视化编辑器使用的规则子集。只覆盖最常用的过滤/范围字段；
// 高级字段仍可通过原始 YAML 编辑，表单保存时会保留当前生效的其余配置。
type Form struct {
	MuteChats         []string           `json:"mute_chats"`
	MuteSenders       []string           `json:"mute_senders"`
	MutePatterns      []string           `json:"mute_patterns"`
	AlertSenders      []string           `json:"alert_senders"`
	AlertPatterns     []string           `json:"alert_patterns"`
	AlertChatAllow    []string           `json:"alert_chat_allow"`
	AlertChatDeny     []string           `json:"alert_chat_deny"`
	MentionChatAllow  []string           `json:"mention_chat_allow"`
	MentionChatDeny   []string           `json:"mention_chat_deny"`
	FollowSenders     []string           `json:"follow_senders"`
	FollowChats       []string           `json:"follow_chats"`
	FollowChatMembers []FollowMemberRule `json:"follow_chat_members"`
	FollowApps        []string           `json:"follow_apps"`
	Pending           PendingRules       `json:"pending"`
	Activity          ActivityRules      `json:"activity"`
}

// PendingRules / ActivityRules 的 JSON 形状由 form.go 单独使用；YAML 加载不变。
func FormFromConfig(cfg Config) Form {
	copyList := func(in []string) []string {
		if len(in) == 0 {
			return []string{}
		}
		return append([]string(nil), in...)
	}
	return Form{
		MuteChats:         copyList(cfg.MuteChats),
		MuteSenders:       copyList(cfg.MuteSenders),
		MutePatterns:      copyList(cfg.MutePatterns),
		AlertSenders:      copyList(cfg.AlertSenders),
		AlertPatterns:     copyList(cfg.AlertPatterns),
		AlertChatAllow:    copyList(cfg.AlertChatAllow),
		AlertChatDeny:     copyList(cfg.AlertChatDeny),
		MentionChatAllow:  copyList(cfg.MentionChatAllow),
		MentionChatDeny:   copyList(cfg.MentionChatDeny),
		FollowSenders:     copyList(cfg.FollowSenders),
		FollowChats:       copyList(cfg.FollowChats),
		FollowChatMembers: append([]FollowMemberRule{}, cfg.FollowChatMembers...),
		FollowApps:        copyList(cfg.FollowApps),
		Pending: PendingRules{
			SenderDeny: copyList(cfg.Pending.SenderDeny),
			TextDeny:   copyList(cfg.Pending.TextDeny),
		},
		Activity: ActivityRules{
			ExcludeChats:    copyList(cfg.Activity.ExcludeChats),
			ExcludeSenders:  copyList(cfg.Activity.ExcludeSenders),
			ExcludePatterns: copyList(cfg.Activity.ExcludePatterns),
		},
	}
}

// Apply 把表单字段覆盖到完整配置上；未出现在表单里的高级字段保持不变。
func (f Form) Apply(cfg *Config) {
	copyList := func(in []string) []string {
		if len(in) == 0 {
			return []string{}
		}
		return append([]string(nil), in...)
	}
	cfg.MuteChats = copyList(f.MuteChats)
	cfg.MuteSenders = copyList(f.MuteSenders)
	cfg.MutePatterns = copyList(f.MutePatterns)
	cfg.AlertSenders = copyList(f.AlertSenders)
	cfg.AlertPatterns = copyList(f.AlertPatterns)
	cfg.AlertChatAllow = copyList(f.AlertChatAllow)
	cfg.AlertChatDeny = copyList(f.AlertChatDeny)
	cfg.MentionChatAllow = copyList(f.MentionChatAllow)
	cfg.MentionChatDeny = copyList(f.MentionChatDeny)
	cfg.FollowSenders = copyList(f.FollowSenders)
	cfg.FollowChats = copyList(f.FollowChats)
	cfg.FollowChatMembers = append([]FollowMemberRule(nil), f.FollowChatMembers...)
	cfg.FollowApps = copyList(f.FollowApps)
	cfg.Pending.SenderDeny = copyList(f.Pending.SenderDeny)
	cfg.Pending.TextDeny = copyList(f.Pending.TextDeny)
	cfg.Activity.ExcludeChats = copyList(f.Activity.ExcludeChats)
	cfg.Activity.ExcludeSenders = copyList(f.Activity.ExcludeSenders)
	cfg.Activity.ExcludePatterns = copyList(f.Activity.ExcludePatterns)
}

// MarshalConfig 把完整规则配置写成 YAML（不含注释；保存表单时使用）。
func MarshalConfig(cfg Config) ([]byte, error) {
	b, err := yaml.Marshal(cfg)
	if err != nil {
		return nil, fmt.Errorf("rules: 序列化配置: %w", err)
	}
	return b, nil
}
