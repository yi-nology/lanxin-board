// Package service 是 API 与 MCP 共用的用例层。
package service

import (
	"context"
	"sync"
	"time"

	auditchain "github.com/oekit/pkg/auditchain"
	bizerr "github.com/oekit/pkg/errors"

	"lanxin-board/internal/appconf"
	"lanxin-board/internal/audit"
	"lanxin-board/internal/events"
	"lanxin-board/internal/lanxinsource"
	"lanxin-board/internal/store"
	"lanxin-board/internal/syncer"
)

// Lanxin 是 service 需要的外发能力（*lanxinsource.Source 已满足，测试用假实现）。
type Lanxin interface {
	SendText(ctx context.Context, chatID, text string, isGroup bool) (string, error)
	Revoke(ctx context.Context, msgID string, isGroup bool) error
	AuthStatus() lanxinsource.AuthStatus
}

type Deps struct {
	Store  *store.Store
	Syncer *syncer.Syncer
	Hub    *events.Hub
	Audit  *audit.Log
	Lanxin Lanxin
	Cfg    *appconf.Config
}

type Service struct {
	st     *store.Store
	syn    *syncer.Syncer
	hub    *events.Hub
	audit  *audit.Log
	lanxin Lanxin
	cfg    *appconf.Config

	scanMu sync.Mutex

	syncMu   sync.Mutex
	lastTick time.Time
	lastErr  string
}

func New(d Deps) *Service {
	return &Service{st: d.Store, syn: d.Syncer, hub: d.Hub, audit: d.Audit, lanxin: d.Lanxin, cfg: d.Cfg}
}

type ReplyReq struct {
	ChatID   string `json:"chatID" validate:"required"`
	ChatName string `json:"chatName"`
	IsGroup  bool   `json:"isGroup"`
	Text     string `json:"text" validate:"required,max=4000"`
	Confirm  bool   `json:"confirm"`
}

type RevokeReq struct {
	MsgID   string `json:"msgID" validate:"required"`
	ChatID  string `json:"chatID"`
	IsGroup bool   `json:"isGroup"`
}

type SyncStatus struct {
	LastTick time.Time `json:"lastTick"`
	LastErr  string    `json:"lastErr,omitempty"`
}

type StateDTO struct {
	Counts Counts                  `json:"counts"`
	Items  []store.Item            `json:"items"`
	Auth   lanxinsource.AuthStatus `json:"auth"`
	Sync   SyncStatus              `json:"sync"`
}

type Counts struct {
	Attention int `json:"attention"`
	Pending   int `json:"pending"`
}

func (s *Service) State(ctx context.Context) (StateDTO, error) {
	open, err := s.st.ListItems(ctx, "", store.StateNew, 500)
	if err != nil {
		return StateDTO{}, err
	}
	dto := StateDTO{Items: open, Auth: s.AuthStatus(), Sync: s.SyncStatus()}
	for _, it := range open {
		switch it.Kind {
		case "alert", "mention":
			dto.Counts.Attention++
		case "pending":
			dto.Counts.Pending++
		}
	}
	return dto, nil
}

func (s *Service) Items(ctx context.Context, kind, state string) ([]store.Item, error) {
	return s.st.ListItems(ctx, kind, state, 500)
}

func (s *Service) Activity(ctx context.Context, days int) ([]store.Message, error) {
	if days <= 0 || days > 30 {
		days = 2
	}
	return s.st.Activity(ctx, time.Now().AddDate(0, 0, -days), 500)
}

func (s *Service) ItemAction(ctx context.Context, id, action string) error {
	var state, reason string
	switch action {
	case "dismiss":
		state, reason = store.StateDismissed, "user"
	case "done":
		state, reason = store.StateDone, "user"
	case "reopen":
		state, reason = store.StateNew, "user"
	default:
		return bizerr.NewBadRequestError("未知操作: " + action)
	}
	ok, err := s.st.SetItemState(ctx, id, state, reason, time.Now())
	if err != nil {
		return err
	}
	if !ok {
		if it, gerr := s.st.GetItem(ctx, id); gerr != nil || it == nil {
			return bizerr.NewNotFoundError("条目不存在: " + id)
		}
	}
	s.audit.Append(audit.Event{Actor: "user", Action: action, Origin: "ui", Result: "ok", MsgID: id, Ts: time.Now().Format(time.RFC3339Nano)})
	s.hub.Emit("state", `{"reason":"item"}`)
	return nil
}

func (s *Service) Reply(ctx context.Context, req ReplyReq) (string, error) {
	if req.IsGroup && !req.Confirm {
		return "", bizerr.NewBadRequestError("群聊回复需要二次确认（confirm=true）")
	}
	msgID, err := s.lanxin.SendText(ctx, req.ChatID, req.Text, req.IsGroup)
	if err != nil {
		code := 0
		if be, ok := bizerr.AsBizError(err); ok {
			code = be.BizCode
		}
		s.audit.Append(audit.Event{Actor: "user", Action: "reply", ChatID: req.ChatID,
			ChatName: req.ChatName, TextHash: audit.HashText(req.Text), Origin: "ui",
			Result: "error", ErrCode: code, Ts: time.Now().Format(time.RFC3339Nano)})
		return "", err
	}
	items, _ := s.st.OpenItemsForChat(ctx, req.ChatID)
	for _, it := range items {
		_, _ = s.st.SetItemState(ctx, it.ID, store.StateDone, "auto:replied", time.Now())
	}
	s.audit.Append(audit.Event{Actor: "user", Action: "reply", ChatID: req.ChatID,
		ChatName: req.ChatName, TextHash: audit.HashText(req.Text), Origin: "ui",
		Result: "ok", MsgID: msgID, Ts: time.Now().Format(time.RFC3339Nano)})
	s.hub.Emit("state", `{"reason":"reply"}`)
	return msgID, nil
}

func (s *Service) Revoke(ctx context.Context, req RevokeReq) error {
	if err := s.lanxin.Revoke(ctx, req.MsgID, req.IsGroup); err != nil {
		return err
	}
	s.audit.Append(audit.Event{Actor: "user", Action: "revoke", ChatID: req.ChatID,
		Origin: "ui", Result: "ok", MsgID: req.MsgID, Ts: time.Now().Format(time.RFC3339Nano)})
	s.hub.Emit("state", `{"reason":"revoke"}`)
	return nil
}

func (s *Service) Scan(ctx context.Context, fullDays int) (syncer.TickResult, error) {
	if !s.scanMu.TryLock() {
		return syncer.TickResult{}, bizerr.NewBizErrorWithStatus(42901, 429, "扫描进行中，请稍后再试")
	}
	defer s.scanMu.Unlock()
	var since time.Time
	if fullDays > 0 {
		since = time.Now().AddDate(0, 0, -fullDays)
	}
	res, err := s.syn.Tick(ctx, since)
	s.NoteTick(res, err)
	return res, err
}

func (s *Service) NoteTick(_ syncer.TickResult, err error) {
	s.syncMu.Lock()
	defer s.syncMu.Unlock()
	s.lastTick = time.Now()
	if err != nil {
		s.lastErr = err.Error()
	} else {
		s.lastErr = ""
	}
}

func (s *Service) SyncStatus() SyncStatus {
	s.syncMu.Lock()
	defer s.syncMu.Unlock()
	return SyncStatus{LastTick: s.lastTick, LastErr: s.lastErr}
}

func (s *Service) AuthStatus() lanxinsource.AuthStatus { return s.lanxin.AuthStatus() }

func (s *Service) VerifyAudit() (auditchain.VerifyResult, error) { return s.audit.Verify() }

func (s *Service) Prune(ctx context.Context) error {
	cutoff := time.Now().AddDate(0, 0, -s.cfg.Store.RetentionDays)
	if _, err := s.st.PruneMessages(ctx, cutoff); err != nil {
		return err
	}
	_, err := s.st.PruneItems(ctx, cutoff)
	return err
}
