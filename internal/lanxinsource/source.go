// Package lanxinsource 是蓝信 SDK 的防腐层：只解析 RawResponse（SDK 的
// typed 结构会丢聚合消息），合成消息 Key，脱敏错误，时间统一换算微秒。
package lanxinsource

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	lansenger "github.com/lansenger-pm/lansenger-sdk-go"
	"github.com/oekit/logx"
	bizerr "github.com/oekit/pkg/errors"

	"lanxin-board/internal/appconf"
)

const maxTextRunes = 4000

var secretRe = regexp.MustCompile(`(?i)(app_token|user_token|refresh_token|secret|code)=[^&\s"]+`)

// ErrEmptyChatWindow 表示 chats/fetch 的请求窗口内没有任何活跃会话。
//
// 实测（2026-12-06，私有化网关）：[startTime,endTime) 内无活跃会话时，
// chats/fetch 返回 success=false、errCode=63001，
// error="未知错误||failed to fetch all chats||magic=<n> (errCode: 63001)"；
// 窗口内只要有一条活跃会话就 success。这是「空结果」而不是故障，调用方应
// 按空会话列表处理。messages/fetch 无此怪癖（空窗口返回 success + 0 条）。
var ErrEmptyChatWindow = errors.New("chats/fetch 空窗口（errCode 63001）")

// isEmptyChatWindow 判断响应是否为上述「窗口内无活跃会话」的专有形状。
// 只认 errCode=63001 且 error 含 "failed to fetch all chats" 的组合，
// 其他任何失败（包括信息不同的 63001）都必须继续按 502 上抛。
func isEmptyChatWindow(res *lansenger.ChatListResult) bool {
	return res != nil && !res.Success && res.ErrCode == 63001 &&
		strings.Contains(res.Error, "failed to fetch all chats")
}

type Chat struct {
	ID      string
	Name    string
	IsGroup bool
}

// Contact 是通讯录搜索返回的员工；Sectors 是部门路径（可能为空）。
type Contact struct {
	StaffID string   `json:"staff_id"`
	Name    string   `json:"name"`
	Sectors []string `json:"sectors,omitempty"`
}

type Message struct {
	Key        string
	ChatID     string
	ChatName   string
	IsGroup    bool
	Sender     string
	SenderIsMe bool
	SendTime   time.Time
	Type       string
	Text       string
	Aggregated bool
}

type MeInfo struct {
	StaffID string
	Name    string
}

type AuthStatus struct {
	StaffID            string    `json:"staff_id"`
	Name               string    `json:"name"`
	UserTokenExpiry    time.Time `json:"user_token_expiry"`
	RefreshTokenExpiry time.Time `json:"refresh_token_expiry"`
	NeedsAuth          bool      `json:"needs_auth"`
}

type Source interface {
	Me(ctx context.Context) (MeInfo, error)
	AuthStatus() AuthStatus
	ListChats(ctx context.Context, since time.Time) ([]Chat, error)
	MessagesSince(ctx context.Context, chat Chat, since time.Time) ([]Message, error)
	SendText(ctx context.Context, chatID, text string, isGroup bool) (string, error)
	Revoke(ctx context.Context, msgID string, isGroup bool) error
}

type sdkSource struct {
	client  *lansenger.LansengerClient
	store   *lansenger.CredentialStore
	meName  string
	staffID string
	// callbackAddr 是 config.yaml 的 lanxin.callback_addr（可空）。非空时
	// 优先于凭证库 redirect_uri，作为 OAuth redirect 与本地回调监听地址。
	callbackAddr string
	mu           sync.RWMutex
}

// snapshot 在读锁内取出 client/staffID/meName，供各方法使用局部副本，
// 避免与 userToken 的 client 重建竞态。
func (s *sdkSource) snapshot() (*lansenger.LansengerClient, string, string) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.client, s.staffID, s.meName
}

// New 从 board 自有凭证库构造（默认 ~/.lanxin-board/credentials.json；
// lanxin.state_path 显式配置时可指向任意 SDK 兼容文件，含 lansenger CLI
// 共享库）。构造错误一律脱敏（SDK 错误可能携带 secret/app_token）。
func New(cfg appconf.Lanxin) (*sdkSource, error) {
	statePath, err := StatePath(cfg.StatePath)
	if err != nil {
		return nil, err
	}
	store, err := lansenger.NewCredentialStore(statePath, cfg.Profile)
	if err != nil {
		return nil, fmt.Errorf("打开凭证库: %s", sanitize(err.Error()))
	}
	client, err := lansenger.NewClientFromStore(store)
	if err != nil {
		// SDK 的英文原文对使用者不可行动：补上“缺什么、去哪里补、然后跑什么”。
		if strings.Contains(err.Error(), "no credentials") {
			return nil, fmt.Errorf(
				"未找到蓝信 app 凭证（profile %q）：请先执行 lanxin-board auth init 写入管理员发放的 app 凭证，再执行 lanxin-board auth login；完整步骤见 docs/install.md 的「蓝信凭证」一节",
				cfg.Profile)
		}
		return nil, fmt.Errorf("初始化蓝信客户端: %s", sanitize(err.Error()))
	}
	return &sdkSource{client: client, store: store, callbackAddr: strings.TrimSpace(cfg.CallbackAddr)}, nil
}

func (s *sdkSource) Me(ctx context.Context) (MeInfo, error) {
	_, staffID, meName := s.snapshot()
	if staffID != "" {
		return MeInfo{StaffID: staffID, Name: meName}, nil
	}
	tok, err := s.userToken(ctx)
	if err != nil {
		return MeInfo{}, err
	}
	client, _, _ := s.snapshot()
	res, err := client.FetchUserInfo(ctx, tok)
	if err != nil {
		return MeInfo{}, wrap("users/fetch", err)
	}
	if !res.Success {
		return MeInfo{}, wrapResult("users/fetch", res.Error, res.ErrCode)
	}
	s.mu.Lock()
	s.staffID, s.meName = res.StaffID, res.Name
	s.mu.Unlock()
	return MeInfo{StaffID: res.StaffID, Name: res.Name}, nil
}

func (s *sdkSource) AuthStatus() AuthStatus {
	st := AuthStatus{}
	_, _, name := s.snapshot()
	if s.store == nil {
		st.NeedsAuth = true
		return st
	}
	tokens, err := s.store.LoadUserToken("")
	if err != nil {
		st.NeedsAuth = true
		return st
	}
	st.StaffID = tokens["staff_id"]
	parse := func(v string) time.Time {
		n, _ := strconv.ParseInt(v, 10, 64)
		if n <= 0 {
			return time.Time{}
		}
		return time.Unix(n, 0)
	}
	st.UserTokenExpiry = parse(tokens["user_token_expiry"])
	st.RefreshTokenExpiry = parse(tokens["refresh_token_expiry"])
	now := time.Now()
	st.NeedsAuth = tokens["refresh_token"] == "" ||
		st.RefreshTokenExpiry.IsZero() ||
		st.RefreshTokenExpiry.Before(now.Add(24*time.Hour))
	st.Name = name
	return st
}

func (s *sdkSource) ListChats(ctx context.Context, since time.Time) ([]Chat, error) {
	tok, err := s.userToken(ctx)
	if err != nil {
		return nil, err
	}
	client, _, _ := s.snapshot()
	var start int64
	if !since.IsZero() {
		start = since.UnixMicro()
	}
	res, err := client.FetchChatList(ctx, tok, 0, "", start, 0)
	if err != nil {
		return nil, wrap("chats/fetch", err)
	}
	if !res.Success {
		if isEmptyChatWindow(res) {
			return nil, ErrEmptyChatWindow
		}
		return nil, wrapResult("chats/fetch", res.Error, res.ErrCode)
	}
	chats := make([]Chat, 0, len(res.StaffInfos)+len(res.GroupInfos))
	for _, si := range res.StaffInfos {
		chats = append(chats, Chat{ID: si.StaffID, Name: si.StaffName})
	}
	for _, gi := range res.GroupInfos {
		chats = append(chats, Chat{ID: gi.GroupID, Name: gi.GroupName, IsGroup: true})
	}
	return chats, nil
}

// SearchStaff 按姓名/手机号/邮箱搜索企业通讯录（需要通讯录读取权限）。
// 只返回 staffId/姓名/部门，不返回手机号等敏感字段。
func (s *sdkSource) SearchStaff(ctx context.Context, keyword string) ([]Contact, error) {
	keyword = strings.TrimSpace(keyword)
	if keyword == "" {
		return nil, nil
	}
	tok, err := s.userToken(ctx)
	if err != nil {
		return nil, err
	}
	me, err := s.Me(ctx)
	if err != nil {
		return nil, err
	}
	client, _, _ := s.snapshot()
	res, err := client.SearchStaff(ctx, keyword, tok, me.StaffID, true, nil, 1, 20)
	if err != nil {
		return nil, wrap("staffs/search", err)
	}
	if !res.Success {
		return nil, wrapResult("staffs/search", res.Error, res.ErrCode)
	}
	out := make([]Contact, 0, len(res.StaffInfo))
	for _, m := range res.StaffInfo {
		id := strings.TrimSpace(mapString(m, "staffId"))
		if id == "" {
			id = strings.TrimSpace(mapString(m, "staff_id"))
		}
		name := strings.TrimSpace(mapString(m, "name"))
		if id == "" || name == "" {
			continue
		}
		out = append(out, Contact{StaffID: id, Name: name, Sectors: mapStrings(m["sectorNames"])})
	}
	return out, nil
}

func mapString(m map[string]any, key string) string {
	if v, ok := m[key].(string); ok {
		return v
	}
	return ""
}

func mapStrings(v any) []string {
	arr, ok := v.([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(arr))
	for _, item := range arr {
		if s, ok := item.(string); ok && strings.TrimSpace(s) != "" {
			out = append(out, s)
		}
	}
	return out
}

func (s *sdkSource) MessagesSince(ctx context.Context, chat Chat, since time.Time) ([]Message, error) {
	tok, err := s.userToken(ctx)
	if err != nil {
		return nil, err
	}
	var start int64
	if !since.IsZero() {
		start = since.UnixMicro()
	}
	staffID, groupID := "", chat.ID
	if !chat.IsGroup {
		staffID, groupID = chat.ID, ""
	}
	client, _, meName := s.snapshot()
	var out []Message
	version := "0"
	const maxPages = 5
	truncated := true
	for page := 0; page < maxPages; page++ {
		res, err := client.FetchChatMessages(ctx, tok, 100, version, staffID, groupID, start, 0, "")
		if err != nil {
			return nil, wrap("messages/fetch", err)
		}
		if !res.Success {
			return nil, wrapResult("messages/fetch", res.Error, res.ErrCode)
		}
		data, _ := res.RawResponse["data"].(map[string]any)
		list, _ := data["messageList"].([]any)
		for i, item := range list {
			expanded, err := s.expand(chat, meName, item, i)
			if err != nil {
				return nil, wrap("messages/fetch", err)
			}
			out = append(out, expanded...)
		}
		if !res.HasMore || res.LastVersion == "" {
			truncated = false
			break
		}
		version = res.LastVersion
	}
	if truncated {
		// 单会话单轮上限 5 页（500 条）：达到上限时本批被截断，只告警不扩展
		// 接口。成功拉取的会话会照常前移游标，因此本窗口内超出的更旧消息
		// 不会在后续窗口补回（spec 接受该截断）。只带会话 ID，不带消息内容。
		logx.WithService("lanxinsource").Warn("单会话消息分页达到上限，本批已截断（超出部分不补拉）",
			"chat", chat.ID, "limit", maxPages*100)
	}
	return out, nil
}

// SendText 以「用户本人」身份发送文本消息：私聊走用户代发通道
// （messages/chat_create，receiverId），群聊走群消息通道
// （messages/group_create，senderId=本人 staffId）。两条通道都用用户 token，
// 因此撤回时可以按 staff/group + senderId=本人 与之一致。
//
// 不使用 SDK 的 SendText：其私聊分支走 bot 身份（/v1/bot/messages/create），
// 发出的消息不属于本人，既不是「我回复了」也不可撤回。
func (s *sdkSource) SendText(ctx context.Context, chatID, text string, isGroup bool) (string, error) {
	_, staff, _ := s.snapshot()
	if staff == "" {
		return "", errIdentityUninitialized()
	}
	tok, err := s.userToken(ctx)
	if err != nil {
		return "", err
	}
	client, staff, _ := s.snapshot()
	// 蓝信 text 消息的正文在 msgData.text.content（与 SDK SendText 的组装
	// 形状一致）；扁平 msgData.content 会被网关判为 40060「消息为空」。
	msgData := map[string]any{"text": map[string]any{"content": text}}
	if !isGroup {
		res, err := client.SendUserMessage(ctx, chatID, "text", msgData, nil, tok, "")
		if err != nil {
			return "", wrap("messages/chat_create", err)
		}
		if !res.Success {
			return "", wrapResult("messages/chat_create", res.Error, res.ErrCode)
		}
		if res.MessageID == "" {
			return "", errNoMessageID()
		}
		return res.MessageID, nil
	}
	res, err := client.SendGroupMessage(ctx, chatID, "text", msgData, tok, staff, "", "", "", "")
	if err != nil {
		return "", wrap("messages/group_create", err)
	}
	if !res.Success {
		return "", wrapResult("messages/group_create", res.Error, res.ErrCode)
	}
	if res.MessageID == "" {
		return "", errNoMessageID()
	}
	return res.MessageID, nil
}

func (s *sdkSource) Revoke(ctx context.Context, msgID string, isGroup bool) error {
	_, staff, _ := s.snapshot()
	if staff == "" {
		return errIdentityUninitialized()
	}
	// 确认用户授权可用（必要时从凭证库重建 client）；SDK 的 revoke 自身
	// 只带 app_token，不接收 user_token 参数。
	if _, err := s.userToken(ctx); err != nil {
		return err
	}
	client, staff, _ := s.snapshot()
	// v0.18.0 的 revoke 只接受 staff/group/notification/account/bot 字面量，
	// 不接受旧版的 "1"/"2"。发送与撤回必须使用同一身份：SendText 统一以
	// 用户本人（staff）身份代发，因此这里固定 senderId=staff。
	chatType := "staff"
	if isGroup {
		chatType = "group"
	}
	res, err := client.RevokeMessage(ctx, []string{msgID}, chatType, staff, nil)
	if err != nil {
		return wrap("messages/revoke", err)
	}
	if !res.Success {
		return wrapResult("messages/revoke", res.Error, res.ErrCode)
	}
	return nil
}

func errIdentityUninitialized() error {
	return bizerr.NewBizErrorWithStatus(40101, 401, "身份未初始化，请重新授权或等待同步")
}

// errNoMessageID：网关返回成功但没有 msgId。没有消息 ID 就无法撤回，
// 必须按失败上抛，不能把空 ID 交给上层展示「撤回」。
func errNoMessageID() error {
	return bizerr.NewBizErrorWithStatus(50201, 502, "发送成功但未返回消息 ID，无法提供撤回")
}

// userToken 取用户 token；AuthError 时重建 client（重读凭证库）重试一次——
// 兼容用户同时用 lansenger CLI 重新授权的情况。
// 只有 *lansenger.AuthError（或空 token 无错误）才归为 401；其余 SDK 错误
// （网络/API/配置）一律脱敏包装为 502，不得伪装成授权失效。
func (s *sdkSource) userToken(ctx context.Context) (string, error) {
	client, _, _ := s.snapshot()
	tok, err := client.GetUserToken(ctx)
	if err == nil && tok != "" {
		return tok, nil
	}
	if err != nil && !isAuthError(err) {
		return "", wrap("user_token", err)
	}
	if s.store != nil {
		nc, nerr := lansenger.NewClientFromStore(s.store)
		if nerr != nil {
			if !isAuthError(nerr) {
				return "", wrap("user_token", nerr)
			}
		} else {
			tok2, err2 := nc.GetUserToken(ctx)
			if err2 == nil && tok2 != "" {
				s.mu.Lock()
				s.client = nc
				s.mu.Unlock()
				return tok2, nil
			}
			if err2 != nil && !isAuthError(err2) {
				return "", wrap("user_token", err2)
			}
		}
	}
	return "", bizerr.NewBizErrorWithStatus(40101, 401, "蓝信授权失效，请重新授权")
}

func isAuthError(err error) bool {
	var ae *lansenger.AuthError
	return errors.As(err, &ae)
}

// expand 展开一条外层消息条目。SDK 两种形状都出现过：聚合/普通列表用
// messageInfos 数组，部分网关用单数 messageInfo 对象——两者都必须识别，
// 形状缺失时返回错误而不是静默丢消息。只有 text 类型才提取 content.text。
func (s *sdkSource) expand(chat Chat, meName string, outer any, idx int) ([]Message, error) {
	m, ok := outer.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("消息条目 #%d 不是 JSON 对象", idx)
	}
	infos, ok := m["messageInfos"].([]any)
	if !ok {
		single, ok := m["messageInfo"].(map[string]any)
		if !ok {
			return nil, fmt.Errorf("消息条目 #%d 缺少 messageInfo/messageInfos", idx)
		}
		infos = []any{single}
	}
	agg := toInt(m["msgAggType"]) != 0
	out := make([]Message, 0, len(infos))
	for _, raw := range infos {
		info, _ := raw.(map[string]any)
		if info == nil {
			continue
		}
		send := str(info["sendTime"])
		sender := str(info["sender"])
		typ := str(info["messageType"])
		text := ""
		if typ == "text" {
			if c, ok := info["content"].(map[string]any); ok {
				text, _ = c["text"].(string)
			}
		}
		text = truncateRunes(text, maxTextRunes)
		t, terr := time.ParseInLocation("2006-01-02 15:04:05", send, time.Local)
		if terr != nil {
			// 时间解析失败保持零值（既有语义）；脱敏：只记录字段长度，不落
			// 原始 sendTime 文本。
			logx.WithService("lanxinsource").Warn("消息时间解析失败",
				"chat", chat.ID, "field_len", len(send))
		}
		out = append(out, Message{
			Key:        messageKey(chat.ID, send, sender, text),
			ChatID:     chat.ID,
			ChatName:   chat.Name,
			IsGroup:    chat.IsGroup,
			Sender:     sender,
			SenderIsMe: meName != "" && sender == meName,
			SendTime:   t,
			Type:       typ,
			Text:       text,
			Aggregated: agg,
		})
	}
	return out, nil
}

func messageKey(chatID, send, sender, text string) string {
	h := sha256.Sum256([]byte(chatID + "|" + send + "|" + sender + "|" + text))
	return hex.EncodeToString(h[:])[:32]
}

func truncateRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n])
}

func str(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}

func toInt(v any) int {
	switch n := v.(type) {
	case float64:
		return int(n)
	case int:
		return n
	case string:
		i, _ := strconv.Atoi(strings.TrimSpace(n))
		return i
	}
	return 0
}

func sanitize(s string) string {
	return secretRe.ReplaceAllString(s, "$1=***")
}

func wrap(op string, err error) error {
	return bizerr.WrapBizErrorWithStatus(50201, 502, "蓝信接口失败: "+op, errors.New(sanitize(err.Error())))
}

func wrapResult(op, msg string, code int) error {
	return bizerr.NewBizErrorWithStatus(50201, 502, fmt.Sprintf("蓝信接口失败: %s (errCode=%d) %s", op, code, sanitize(msg)))
}
