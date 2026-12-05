package lanxinsource

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	lansenger "github.com/lansenger-pm/lansenger-sdk-go"
)

const msgFixture = `{"errCode":0,"data":{"hasMore":false,"lastVersion":"v1","name":"告警群","chatType":"群聊","total":2,"messageList":[
 {"msgAggType":2,"messageInfos":[
   {"sendTime":"2026-12-05 14:00:00","sender":"流水线通知","messageType":"text","content":{"text":"❌ 失败 pipelines/28363"}},
   {"sendTime":"2026-12-05 14:00:01","sender":"流水线通知","messageType":"text","content":{"text":"✅ 恢复 pipelines/28363"}}
 ]},
 {"msgAggType":0,"messageInfos":[{"sendTime":"2026-12-05 14:00:02","sender":"张易","messageType":"text","content":{"text":"收到"}}]}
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
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func newTestSource(t *testing.T, url string) *sdkSource {
	t.Helper()
	cfg := lansenger.NewConfig("app", "secret")
	cfg.APIGatewayURL = url
	cfg.UserToken = "user-token"
	return &sdkSource{client: lansenger.NewClientWithConfig(cfg), meName: "张易", staffID: "s1"}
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
	if len(msgs) != 3 {
		t.Fatalf("want 3 messages (aggregated expanded), got %d: %+v", len(msgs), msgs)
	}
	if !msgs[0].Aggregated || !msgs[1].Aggregated || msgs[2].Aggregated {
		t.Fatalf("aggregated flags wrong: %+v", msgs)
	}
	if msgs[2].SenderIsMe != true || msgs[0].SenderIsMe != false {
		t.Fatalf("senderIsMe wrong: %+v", msgs)
	}
	if msgs[0].Key == "" || msgs[0].Key == msgs[1].Key {
		t.Fatalf("keys must be stable and distinct: %q %q", msgs[0].Key, msgs[1].Key)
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
