package store

import (
	"time"

	"github.com/oekit/gormx/datatypes"
)

const (
	StateNew       = "new"
	StateDone      = "done"
	StateDismissed = "dismissed"
	StateExpired   = "expired"
	StateResolved  = "resolved"
)

type Message struct {
	Key        string    `gorm:"column:key;primaryKey;size:64" json:"key"`
	ChatID     string    `gorm:"column:chat_id;size:128;not null" json:"chat_id"`
	ChatName   string    `gorm:"column:chat_name;size:256" json:"chat_name"`
	IsGroup    bool      `gorm:"column:is_group" json:"is_group"`
	Sender     string    `gorm:"column:sender;size:128" json:"sender"`
	SenderIsMe bool      `gorm:"column:sender_is_me" json:"sender_is_me"`
	SendTime   time.Time `gorm:"column:send_time;index" json:"send_time"`
	Type       string    `gorm:"column:type;size:32" json:"type"`
	Text       string    `gorm:"column:text" json:"text"`
	Aggregated bool      `gorm:"column:aggregated" json:"aggregated"`
	CreatedAt  time.Time `gorm:"column:created_at" json:"-"`
}

func (Message) TableName() string { return "messages" }

// ChatSummary 是按会话聚合的消息统计，用于会话列表/上下文导航。
// MessageCount/LastMessage 由 SQL 聚合得出，不是表字段。
type ChatSummary struct {
	ChatID       string    `json:"chat_id"`
	ChatName     string    `json:"chat_name"`
	IsGroup      bool      `json:"is_group"`
	MessageCount int64     `json:"message_count"`
	LastMessage  time.Time `json:"last_message"`
	LastText     string    `json:"last_text"`
}

type Item struct {
	ID             string                      `gorm:"column:id;primaryKey;size:160" json:"id"`
	Kind           string                      `gorm:"column:kind;size:16;not null" json:"kind"`
	ChatID         string                      `gorm:"column:chat_id;size:128" json:"chat_id"`
	ChatName       string                      `gorm:"column:chat_name;size:256" json:"chat_name"`
	IsGroup        bool                        `gorm:"column:is_group" json:"is_group"`
	Title          string                      `gorm:"column:title;size:512" json:"title"`
	Snippet        string                      `gorm:"column:snippet;size:512" json:"snippet"`
	Severity       string                      `gorm:"column:severity;size:16" json:"severity"`
	CorrelationKey string                      `gorm:"column:correlation_key;size:128" json:"correlation_key"`
	Count          int                         `gorm:"column:count" json:"count"`
	FirstSeen      time.Time                   `gorm:"column:first_seen" json:"first_seen"`
	LastSeen       time.Time                   `gorm:"column:last_seen;index" json:"last_seen"`
	State          string                      `gorm:"column:state;size:16;index" json:"state"`
	StateReason    string                      `gorm:"column:state_reason;size:64" json:"state_reason"`
	MsgKeys        datatypes.JSONSlice[string] `gorm:"column:msg_keys" json:"msg_keys"`
	// LLM 分诊结果是 advisory（建议性）的：verdict/reason/suggestions 只供
	// UI 展示，不参与条目状态机；state 仍只由规则/用户操作驱动。
	LLMVerdict     string                      `gorm:"column:llm_verdict;size:16" json:"llm_verdict"`
	LLMReason      string                      `gorm:"column:llm_reason;size:512" json:"llm_reason"`
	LLMSuggestions datatypes.JSONSlice[string] `gorm:"column:llm_suggestions" json:"llm_suggestions"`
	UpdatedAt      time.Time                   `gorm:"column:updated_at" json:"updated_at"`
}

func (Item) TableName() string { return "items" }

type Digest struct {
	ID        string    `gorm:"column:id;primaryKey;size:64"`
	ScopeHash string    `gorm:"column:scope_hash;size:64"`
	Model     string    `gorm:"column:model;size:64"`
	Content   string    `gorm:"column:content"`
	CreatedAt time.Time `gorm:"column:created_at"`
}

func (Digest) TableName() string { return "digests" }

type Meta struct {
	K string `gorm:"column:k;primaryKey;size:64"`
	V string `gorm:"column:v"`
}

func (Meta) TableName() string { return "meta" }
