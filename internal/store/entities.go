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
	Key        string    `gorm:"column:key;primaryKey;size:64"`
	ChatID     string    `gorm:"column:chat_id;size:128;not null"`
	ChatName   string    `gorm:"column:chat_name;size:256"`
	IsGroup    bool      `gorm:"column:is_group"`
	Sender     string    `gorm:"column:sender;size:128"`
	SenderIsMe bool      `gorm:"column:sender_is_me"`
	SendTime   time.Time `gorm:"column:send_time;index"`
	Type       string    `gorm:"column:type;size:32"`
	Text       string    `gorm:"column:text"`
	Aggregated bool      `gorm:"column:aggregated"`
	CreatedAt  time.Time `gorm:"column:created_at"`
}

func (Message) TableName() string { return "messages" }

type Item struct {
	ID             string                      `gorm:"column:id;primaryKey;size:160"`
	Kind           string                      `gorm:"column:kind;size:16;not null"`
	ChatID         string                      `gorm:"column:chat_id;size:128"`
	ChatName       string                      `gorm:"column:chat_name;size:256"`
	IsGroup        bool                        `gorm:"column:is_group"`
	Title          string                      `gorm:"column:title;size:512"`
	Snippet        string                      `gorm:"column:snippet;size:512"`
	Severity       string                      `gorm:"column:severity;size:16"`
	CorrelationKey string                      `gorm:"column:correlation_key;size:128"`
	Count          int                         `gorm:"column:count"`
	FirstSeen      time.Time                   `gorm:"column:first_seen"`
	LastSeen       time.Time                   `gorm:"column:last_seen;index"`
	State          string                      `gorm:"column:state;size:16;index"`
	StateReason    string                      `gorm:"column:state_reason;size:64"`
	MsgKeys        datatypes.JSONSlice[string] `gorm:"column:msg_keys"`
	UpdatedAt      time.Time                   `gorm:"column:updated_at"`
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
