package lanxinsource

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	lansenger "github.com/lansenger-pm/lansenger-sdk-go"
	"github.com/oekit/logx"
	bizerr "github.com/oekit/pkg/errors"
)

const msgFixture = `{"errCode":0,"data":{"hasMore":false,"lastVersion":"v1","name":"告警群","chatType":"群聊","total":4,"messageList":[
 {"msgAggType":2,"messageInfos":[
   {"sendTime":"2026-12-05 14:00:00","sender":"流水线通知","messageType":"text","content":{"text":"❌ 失败 pipelines/28363"}},
   {"sendTime":"2026-12-05 14:00:01","sender":"流水线通知","messageType":"text","content":{"text":"✅ 恢复 pipelines/28363"}}
 ]},
 {"msgAggType":0,"messageInfos":[{"sendTime":"2026-12-05 14:00:02","sender":"测试用户","messageType":"text","content":{"text":"收到"}}]},
 {"msgAggType":0,"messageInfo":{"sendTime":"2026-12-05 14:00:03","sender":"李四","messageType":"text","content":{"text":"单条消息"}}},
 {"msgAggType":0,"messageInfos":[{"sendTime":"2026-12-05 14:00:04","sender":"王五","messageType":"image","content":{"text":"不应提取","imageId":"img-1"}}]}
]}}`

func fakeGateway(t *testing.T) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/apptoken/create", func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"errCode":0,"data":{"appToken":"app-token","expiresIn":7200}}`)
	})
	mux.HandleFunc("/v1/chats/fetch", func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"errCode":0,"data":{"staffIdInfos":[{"staffId":"s1","staffName":"王五"}],"groupIdInfos":[{"groupId":"g1","groupName":"告警群"}]}}`)
	})
	mux.HandleFunc("/v1/messages/fetch", func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, msgFixture)
	})
	mux.HandleFunc("/v1/users/fetch", func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"errCode":0,"data":{"staffId":"s1","name":"测试用户"}}`)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func newTestSource(t *testing.T, url string) *sdkSource {
	t.Helper()
	cfg := lansenger.NewConfig("app", "secret")
	cfg.APIGatewayURL = url
	cfg.UserToken = "user-token"
	return &sdkSource{client: lansenger.NewClientWithConfig(cfg), meName: "测试用户", staffID: "s1"}
}

func assertBizError(t *testing.T, err error, wantBizCode, wantHTTPCode int) *bizerr.BizError {
	t.Helper()
	if err == nil {
		t.Fatal("expected error")
	}
	be, ok := bizerr.AsBizError(err)
	if !ok {
		t.Fatalf("expected BizError, got %T: %v", err, err)
	}
	if be.BizCode != wantBizCode || be.HTTPCode != wantHTTPCode {
		t.Fatalf("biz_code/http_code=%d/%d, want %d/%d: %v", be.BizCode, be.HTTPCode, wantBizCode, wantHTTPCode, err)
	}
	return be
}

func TestListChatsAndMessages(t *testing.T) {
	src := newTestSource(t, fakeGateway(t).URL)
	ctx := context.Background()
	chats, err := src.ListChats(ctx, time.Date(2026, 12, 5, 12, 0, 0, 0, time.Local))
	if err != nil {
		t.Fatal(err)
	}
	if len(chats) != 2 || chats[0].ID != "s1" || !chats[1].IsGroup || chats[1].Name != "告警群" {
		t.Fatalf("chats=%+v", chats)
	}
	msgs, err := src.MessagesSince(ctx, chats[1], time.Date(2026, 12, 5, 12, 0, 0, 0, time.Local))
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 5 {
		t.Fatalf("want 5 messages (aggregated expanded + singular messageInfo + non-text), got %d: %+v", len(msgs), msgs)
	}
	if !msgs[0].Aggregated || !msgs[1].Aggregated || msgs[2].Aggregated || msgs[3].Aggregated || msgs[4].Aggregated {
		t.Fatalf("aggregated flags wrong: %+v", msgs)
	}
	if msgs[2].SenderIsMe != true || msgs[0].SenderIsMe != false || msgs[3].SenderIsMe != false || msgs[4].SenderIsMe != false {
		t.Fatalf("senderIsMe wrong: %+v", msgs)
	}
	if msgs[0].Key == "" || msgs[0].Key == msgs[1].Key {
		t.Fatalf("keys must be stable and distinct: %q %q", msgs[0].Key, msgs[1].Key)
	}
	wantText := []string{"❌ 失败 pipelines/28363", "✅ 恢复 pipelines/28363", "收到", "单条消息", ""}
	wantType := []string{"text", "text", "text", "text", "image"}
	wantTime := []time.Time{
		time.Date(2026, 12, 5, 14, 0, 0, 0, time.Local),
		time.Date(2026, 12, 5, 14, 0, 1, 0, time.Local),
		time.Date(2026, 12, 5, 14, 0, 2, 0, time.Local),
		time.Date(2026, 12, 5, 14, 0, 3, 0, time.Local),
		time.Date(2026, 12, 5, 14, 0, 4, 0, time.Local),
	}
	seen := make(map[string]bool, len(msgs))
	for i := range msgs {
		if msgs[i].Type != wantType[i] || msgs[i].Text != wantText[i] {
			t.Fatalf("msg[%d] type/text=%q/%q, want %q/%q", i, msgs[i].Type, msgs[i].Text, wantType[i], wantText[i])
		}
		if !msgs[i].SendTime.Equal(wantTime[i]) {
			t.Fatalf("msg[%d] sendTime=%v, want %v", i, msgs[i].SendTime, wantTime[i])
		}
		if msgs[i].Key == "" || seen[msgs[i].Key] {
			t.Fatalf("msg[%d] key must be non-empty and unique: %q", i, msgs[i].Key)
		}
		seen[msgs[i].Key] = true
	}
	if msgs[3].Sender != "李四" || msgs[4].Sender != "王五" {
		t.Fatalf("singular/non-text senders wrong: %+v", msgs)
	}
}

func TestNetworkErrorSanitized(t *testing.T) {
	cfg := lansenger.NewConfig("app", "secret")
	cfg.APIGatewayURL = "http://127.0.0.1:1"
	cfg.UserToken = "secret-user-token"
	cfg.HTTPTimeout = 0.2
	src := &sdkSource{client: lansenger.NewClientWithConfig(cfg)}
	_, err := src.ListChats(context.Background(), time.Time{})
	if err == nil {
		t.Fatal("expected error")
	}
	if strings.Contains(err.Error(), "secret-user-token") || strings.Contains(err.Error(), "user_token=") {
		t.Fatalf("error leaks token: %v", err)
	}
}

func TestMessageKeyTruncatesLongText(t *testing.T) {
	long := strings.Repeat("长", 5000)
	key := messageKey("c1", "2026-12-05 14:00:00", "甲", long)
	if len(key) != 32 {
		t.Fatalf("key len=%d", len(key))
	}
	if got := truncateRunes(long, 4000); len([]rune(got)) != 4000 {
		t.Fatalf("truncateRunes=%d", len([]rune(got)))
	}
}

func TestMessagesMissingShapeReturnsError(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/apptoken/create", func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"errCode":0,"data":{"appToken":"app-token","expiresIn":7200}}`)
	})
	mux.HandleFunc("/v1/messages/fetch", func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"errCode":0,"data":{"hasMore":false,"messageList":[{"msgAggType":0}]}}`)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	src := newTestSource(t, srv.URL)
	_, err := src.MessagesSince(context.Background(), Chat{ID: "g1", Name: "告警群", IsGroup: true}, time.Time{})
	if err == nil {
		t.Fatal("expected error for entry without messageInfo/messageInfos")
	}
	if !strings.Contains(err.Error(), "消息条目") {
		t.Fatalf("error must identify the outer entry: %v", err)
	}
	assertBizError(t, err, 50201, 502)
}

func TestMessagesFetchHTTP500Is502(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/apptoken/create", func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"errCode":0,"data":{"appToken":"app-token","expiresIn":7200}}`)
	})
	mux.HandleFunc("/v1/messages/fetch", func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	src := newTestSource(t, srv.URL)
	_, err := src.MessagesSince(context.Background(), Chat{ID: "g1", Name: "告警群", IsGroup: true}, time.Time{})
	assertBizError(t, err, 50201, 502)
}

func TestUserTokenNonAuthErrorIs502(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/apptoken/create", func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	// 凭证库里有 refresh token、没有 user token：GetUserToken 会尝试刷新，
	// 而 app token 端点返回 500 → 非鉴权类 SDK 错误，必须映射为 502。
	path := filepath.Join(t.TempDir(), "state.json")
	payload := fmt.Sprintf(`{"profiles":{"default":{"app_id":"app","app_secret":"secret","api_gateway_url":%q,"refresh_token":"rt","refresh_token_expiry":%d}},"active_profile":"default"}`,
		srv.URL, time.Now().Add(7*24*time.Hour).Unix())
	if err := os.WriteFile(path, []byte(payload), 0o600); err != nil {
		t.Fatal(err)
	}
	store, err := lansenger.NewCredentialStore(path, "default")
	if err != nil {
		t.Fatal(err)
	}
	client, err := lansenger.NewClientFromStore(store)
	if err != nil {
		t.Fatal(err)
	}
	src := &sdkSource{client: client, store: store}

	_, err = src.MessagesSince(context.Background(), Chat{ID: "g1", Name: "告警群", IsGroup: true}, time.Time{})
	assertBizError(t, err, 50201, 502)
}

func TestEmptyStaffIDFailsFastWithoutHTTP(t *testing.T) {
	var hits int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		io.WriteString(w, `{"errCode":0,"data":{}}`)
	}))
	t.Cleanup(srv.Close)

	cfg := lansenger.NewConfig("app", "secret")
	cfg.APIGatewayURL = srv.URL
	cfg.UserToken = "user-token"
	src := &sdkSource{client: lansenger.NewClientWithConfig(cfg), store: nil}

	_, err := src.SendText(context.Background(), "g1", "hi", true)
	assertBizError(t, err, 40101, 401)

	err = src.Revoke(context.Background(), "m1", true)
	assertBizError(t, err, 40101, 401)

	if n := atomic.LoadInt32(&hits); n != 0 {
		t.Fatalf("identity check must fail before any HTTP call, got %d calls", n)
	}
}

func TestConcurrentAccessIsRaceFree(t *testing.T) {
	cfg := lansenger.NewConfig("app", "secret")
	cfg.APIGatewayURL = fakeGateway(t).URL
	cfg.UserToken = "user-token"
	src := &sdkSource{client: lansenger.NewClientWithConfig(cfg)}
	chat := Chat{ID: "g1", Name: "告警群", IsGroup: true}

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 20; j++ {
				if _, err := src.Me(context.Background()); err != nil {
					t.Errorf("Me: %v", err)
					return
				}
				if _, err := src.MessagesSince(context.Background(), chat, time.Time{}); err != nil {
					t.Errorf("MessagesSince: %v", err)
					return
				}
				_ = src.AuthStatus()
			}
		}()
	}
	wg.Wait()
}

func newTestStoreWithTokens(t *testing.T, refreshToken string, refreshExpiry int64) *lansenger.CredentialStore {
	t.Helper()
	path := filepath.Join(t.TempDir(), "state.json")
	payload := fmt.Sprintf(`{"profiles":{"default":{"app_id":"app","app_secret":"secret","staff_id":"s1","user_token":"ut","refresh_token":%q,"refresh_token_expiry":%d}},"active_profile":"default"}`,
		refreshToken, refreshExpiry)
	if err := os.WriteFile(path, []byte(payload), 0o600); err != nil {
		t.Fatal(err)
	}
	store, err := lansenger.NewCredentialStore(path, "default")
	if err != nil {
		t.Fatal(err)
	}
	return store
}

func TestAuthStatusNeedsAuthRules(t *testing.T) {
	future := time.Now().Add(7 * 24 * time.Hour).Unix()

	valid := (&sdkSource{store: newTestStoreWithTokens(t, "rt", future)}).AuthStatus()
	if valid.NeedsAuth || valid.StaffID != "s1" {
		t.Fatalf("valid refresh token must not need auth: %+v", valid)
	}

	missingExpiry := (&sdkSource{store: newTestStoreWithTokens(t, "rt", 0)}).AuthStatus()
	if !missingExpiry.NeedsAuth {
		t.Fatalf("missing refresh_token_expiry must need auth: %+v", missingExpiry)
	}

	missingToken := (&sdkSource{store: newTestStoreWithTokens(t, "", future)}).AuthStatus()
	if !missingToken.NeedsAuth {
		t.Fatalf("empty refresh_token must need auth: %+v", missingToken)
	}
}

// TestIsEmptyChatWindow 固定「空窗口」识别形状：只认 errCode=63001 且
// error 含 "failed to fetch all chats" 的失败响应。
func TestIsEmptyChatWindow(t *testing.T) {
	cases := []struct {
		name string
		res  *lansenger.ChatListResult
		want bool
	}{
		{
			name: "实测空窗口形状",
			res: &lansenger.ChatListResult{
				Success: false,
				ErrCode: 63001,
				Error:   "未知错误||failed to fetch all chats||magic=42 (errCode: 63001)",
			},
			want: true,
		},
		{
			name: "同信息不同错误码",
			res: &lansenger.ChatListResult{
				Success: false,
				ErrCode: 63000,
				Error:   "未知错误||failed to fetch all chats||magic=42 (errCode: 63000)",
			},
			want: false,
		},
		{
			name: "同错误码不同信息",
			res: &lansenger.ChatListResult{
				Success: false,
				ErrCode: 63001,
				Error:   "权限不足 (errCode: 63001)",
			},
			want: false,
		},
		{
			name: "成功但空列表不是错误",
			res:  &lansenger.ChatListResult{Success: true},
			want: false,
		},
		{
			name: "nil 响应",
			res:  nil,
			want: false,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := isEmptyChatWindow(c.res); got != c.want {
				t.Fatalf("isEmptyChatWindow(%+v) = %v, want %v", c.res, got, c.want)
			}
		})
	}
}

// chatFetchGateway 返回固定的 chats/fetch 响应（含 app token 端点）。
func chatFetchGateway(t *testing.T, chatBody string) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/apptoken/create", func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"errCode":0,"data":{"appToken":"app-token","expiresIn":7200}}`)
	})
	mux.HandleFunc("/v1/chats/fetch", func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, chatBody)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

// TestListChatsEmptyWindowQuirkReturnsSentinel 覆盖真实网关的空窗口响应：
// ListChats 返回 ErrEmptyChatWindow，而不是 502 BizError。
func TestListChatsEmptyWindowQuirkReturnsSentinel(t *testing.T) {
	srv := chatFetchGateway(t, `{"errCode":63001,"errMsg":"未知错误||failed to fetch all chats||magic=42 (errCode: 63001)"}`)
	src := newTestSource(t, srv.URL)
	chats, err := src.ListChats(context.Background(), time.Time{})
	if len(chats) != 0 {
		t.Fatalf("空窗口不得返回会话: %+v", chats)
	}
	if !errors.Is(err, ErrEmptyChatWindow) {
		t.Fatalf("err = %v, want ErrEmptyChatWindow", err)
	}
	if _, ok := bizerr.AsBizError(err); ok {
		t.Fatalf("空窗口不得映射为 BizError: %v", err)
	}
}

// TestListChatsOther63001Is502 覆盖「信息不同的 63001」：仍按 502 上抛，
// 不得被误判为空窗口。
func TestListChatsOther63001Is502(t *testing.T) {
	srv := chatFetchGateway(t, `{"errCode":63001,"errMsg":"权限不足 (errCode: 63001)"}`)
	src := newTestSource(t, srv.URL)
	_, err := src.ListChats(context.Background(), time.Time{})
	if errors.Is(err, ErrEmptyChatWindow) {
		t.Fatalf("非空窗口形状不得返回 sentinel: %v", err)
	}
	assertBizError(t, err, 50201, 502)
}

// recordedRequest 是一次网关调用的快照（发送/撤回断言用）。
type recordedRequest struct {
	Path  string
	Query url.Values
	Body  map[string]any
}

// gatewayRecorder 记录所有非 apptoken 请求，既用于断言命中正确通道，也用于
// 反证没有误走 bot 通道。
type gatewayRecorder struct {
	mu   sync.Mutex
	reqs []recordedRequest
}

func (g *gatewayRecorder) add(r recordedRequest) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.reqs = append(g.reqs, r)
}

func (g *gatewayRecorder) all() []recordedRequest {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]recordedRequest(nil), g.reqs...)
}

func (g *gatewayRecorder) last(t *testing.T) recordedRequest {
	t.Helper()
	reqs := g.all()
	if len(reqs) == 0 {
		t.Fatal("网关未收到发送/撤回请求")
	}
	return reqs[len(reqs)-1]
}

func (g *gatewayRecorder) countPath(path string) int {
	n := 0
	for _, r := range g.all() {
		if r.Path == path {
			n++
		}
	}
	return n
}

// sendGateway 构造一个记录请求体的网关；responses 按 URL 路径返回固定 JSON。
func sendGateway(t *testing.T, responses map[string]string) (*sdkSource, *gatewayRecorder) {
	t.Helper()
	rec := &gatewayRecorder{}
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/apptoken/create" {
			io.WriteString(w, `{"errCode":0,"data":{"appToken":"app-token","expiresIn":7200}}`)
			return
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		rec.add(recordedRequest{Path: r.URL.Path, Query: r.URL.Query(), Body: body})
		resp, ok := responses[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		io.WriteString(w, resp)
	})
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	return newTestSource(t, srv.URL), rec
}

// TestSendTextPrivateUsesUserImpersonationChannel 固定私聊走用户代发通道：
// POST /v1/messages/chat/create，receiverId + msgType=text
// + msgData.text.content（网关按该形状取正文；扁平 content 会 40060）
// + 用户 token，绝不走 bot 通道。
func TestSendTextPrivateUsesUserImpersonationChannel(t *testing.T) {
	src, rec := sendGateway(t, map[string]string{
		"/v1/messages/chat/create": `{"errCode":0,"data":{"msgId":"cm-1"}}`,
	})
	id, err := src.SendText(context.Background(), "s2", "你好", false)
	if err != nil {
		t.Fatal(err)
	}
	if id != "cm-1" {
		t.Fatalf("msg id=%q, want cm-1", id)
	}
	req := rec.last(t)
	if req.Path != "/v1/messages/chat/create" {
		t.Fatalf("path=%q, want /v1/messages/chat/create", req.Path)
	}
	if got := req.Query.Get("user_token"); got != "user-token" {
		t.Fatalf("user_token=%q", got)
	}
	if got := req.Body["receiverId"]; got != "s2" {
		t.Fatalf("receiverId=%v, want s2", got)
	}
	if got := req.Body["msgType"]; got != "text" {
		t.Fatalf("msgType=%v, want text", got)
	}
	msgData, _ := req.Body["msgData"].(map[string]any)
	textData, _ := msgData["text"].(map[string]any)
	if textData["content"] != "你好" {
		t.Fatalf("msgData=%v", req.Body["msgData"])
	}
	if _, flat := msgData["content"]; flat {
		t.Fatalf("正文必须是 msgData.text.content，不能有扁平 content: %v", msgData)
	}
	if n := rec.countPath("/v1/bot/messages/create"); n != 0 {
		t.Fatalf("私聊误走 bot 通道 %d 次", n)
	}
}

// TestSendTextGroupUsesGroupChannelWithSenderID 固定群聊走用户代发群通道：
// POST /v1/messages/group/create，groupId + senderId=本人 + msgData.text.content。
func TestSendTextGroupUsesGroupChannelWithSenderID(t *testing.T) {
	src, rec := sendGateway(t, map[string]string{
		"/v1/messages/group/create": `{"errCode":0,"data":{"msgId":"gm-1"}}`,
	})
	id, err := src.SendText(context.Background(), "g1", "收到", true)
	if err != nil {
		t.Fatal(err)
	}
	if id != "gm-1" {
		t.Fatalf("msg id=%q, want gm-1", id)
	}
	req := rec.last(t)
	if req.Path != "/v1/messages/group/create" {
		t.Fatalf("path=%q, want /v1/messages/group/create", req.Path)
	}
	if got := req.Query.Get("user_token"); got != "user-token" {
		t.Fatalf("user_token=%q", got)
	}
	if got := req.Body["groupId"]; got != "g1" {
		t.Fatalf("groupId=%v, want g1", got)
	}
	if got := req.Body["senderId"]; got != "s1" {
		t.Fatalf("senderId=%v, want staff s1", got)
	}
	if got := req.Body["msgType"]; got != "text" {
		t.Fatalf("msgType=%v, want text", got)
	}
	msgData, _ := req.Body["msgData"].(map[string]any)
	textData, _ := msgData["text"].(map[string]any)
	if textData["content"] != "收到" {
		t.Fatalf("msgData=%v", req.Body["msgData"])
	}
	if _, flat := msgData["content"]; flat {
		t.Fatalf("正文必须是 msgData.text.content，不能有扁平 content: %v", msgData)
	}
	if n := rec.countPath("/v1/bot/messages/create"); n != 0 {
		t.Fatalf("群聊误走 bot 通道 %d 次", n)
	}
}

// TestSendTextMissingMessageIDIsBizError：200 但无 msgId 时不能把空 ID 交给
// 上层（否则会展示无法兑现的「撤回」）。
func TestSendTextMissingMessageIDIsBizError(t *testing.T) {
	cases := []struct {
		name  string
		path  string
		group bool
	}{
		{"private", "/v1/messages/chat/create", false},
		{"group", "/v1/messages/group/create", true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			src, _ := sendGateway(t, map[string]string{c.path: `{"errCode":0,"data":{}}`})
			_, err := src.SendText(context.Background(), "x1", "hi", c.group)
			be := assertBizError(t, err, 50201, 502)
			if !strings.Contains(be.Error(), "未返回消息 ID") {
				t.Fatalf("err=%v", err)
			}
		})
	}
}

// TestSendTextAPIFailureIs502：网关失败信封（errCode≠0）必须映射为 502，
// 并按实际通道命名（chat_create / group_create）。
func TestSendTextAPIFailureIs502(t *testing.T) {
	cases := []struct {
		name  string
		path  string
		op    string
		group bool
	}{
		{"private", "/v1/messages/chat/create", "messages/chat_create", false},
		{"group", "/v1/messages/group/create", "messages/group_create", true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			src, _ := sendGateway(t, map[string]string{c.path: `{"errCode":50001,"errMsg":"boom"}`})
			_, err := src.SendText(context.Background(), "x1", "hi", c.group)
			be := assertBizError(t, err, 50201, 502)
			if !strings.Contains(be.Error(), c.op) {
				t.Fatalf("err=%v, want op %q", err, c.op)
			}
		})
	}
}

// TestSendTimeParseFailureLogsLengthOnly：sendTime 解析失败保持零值（既有
// 行为），日志只带字段长度，不落原始时间文本。
func TestSendTimeParseFailureLogsLengthOnly(t *testing.T) {
	var buf bytes.Buffer
	prev := logx.Default()
	logx.SetDefault(logx.NewSlogLogger("lanxinsource-test",
		logx.WithHandler(slog.NewJSONHandler(&buf, nil))))
	t.Cleanup(func() { logx.SetDefault(prev) })

	const rawSendTime = "20XX-13-99 99:99:99"
	src := &sdkSource{}
	item := map[string]any{
		"msgAggType": float64(0),
		"messageInfos": []any{map[string]any{
			"sendTime": rawSendTime, "sender": "甲", "messageType": "text",
			"content": map[string]any{"text": "hi"},
		}},
	}
	msgs, err := src.expand(Chat{ID: "p1", Name: "王杰东"}, "", item, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 1 {
		t.Fatalf("msgs=%d", len(msgs))
	}
	if !msgs[0].SendTime.IsZero() {
		t.Fatalf("解析失败必须保持零值时间，got %v", msgs[0].SendTime)
	}
	out := buf.String()
	if !strings.Contains(out, "消息时间解析失败") || !strings.Contains(out, "field_len") {
		t.Fatalf("缺少时间解析告警: %s", out)
	}
	if strings.Contains(out, rawSendTime) {
		t.Fatalf("日志泄漏原始 sendTime 文本: %s", out)
	}
}

// TestMessagesSinceCapsPageLoop 固定单会话单轮 5 页上限：网关始终 hasMore
// 时循环必须在 5 次请求后停止（不会无限翻页）。
func TestMessagesSinceCapsPageLoop(t *testing.T) {
	var hits int32
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/apptoken/create", func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"errCode":0,"data":{"appToken":"app-token","expiresIn":7200}}`)
	})
	mux.HandleFunc("/v1/messages/fetch", func(w http.ResponseWriter, r *http.Request) {
		n := atomic.AddInt32(&hits, 1)
		fmt.Fprintf(w, `{"errCode":0,"data":{"hasMore":true,"lastVersion":"v%d","messageList":[`+
			`{"msgAggType":0,"messageInfos":[{"sendTime":"2026-12-05 14:00:00","sender":"甲",`+
			`"messageType":"text","content":{"text":"m"}}]}]}}`, n)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	src := newTestSource(t, srv.URL)
	msgs, err := src.MessagesSince(context.Background(), Chat{ID: "g1", Name: "群", IsGroup: true}, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if got := atomic.LoadInt32(&hits); got != 5 {
		t.Fatalf("fetch 次数=%d, want 5（单轮页数上限）", got)
	}
	if len(msgs) != 5 {
		t.Fatalf("msgs=%d, want 5（每页 1 条）", len(msgs))
	}
}

// TestRevokeUsesStaffOrGroupSenderID 固定撤回与发送身份一致：chatType 为
// staff/group，sender_id 为本人 staffId。
func TestRevokeUsesStaffOrGroupSenderID(t *testing.T) {
	cases := []struct {
		name     string
		isGroup  bool
		chatType string
	}{
		{"private", false, "staff"},
		{"group", true, "group"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			src, rec := sendGateway(t, map[string]string{
				"/v1/messages/revoke": `{"errCode":0,"data":{}}`,
			})
			if err := src.Revoke(context.Background(), "m1", c.isGroup); err != nil {
				t.Fatal(err)
			}
			req := rec.last(t)
			if req.Path != "/v1/messages/revoke" {
				t.Fatalf("path=%q", req.Path)
			}
			if got := req.Body["chatType"]; got != c.chatType {
				t.Fatalf("chatType=%v, want %s", got, c.chatType)
			}
			if got := req.Body["senderId"]; got != "s1" {
				t.Fatalf("senderId=%v, want s1", got)
			}
			ids, _ := req.Body["messageIds"].([]any)
			if len(ids) != 1 || ids[0] != "m1" {
				t.Fatalf("messageIds=%v", req.Body["messageIds"])
			}
		})
	}
}
