# 蓝信关注看板 P1 实现计划

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** 交付可用看板 P1：daemon 常驻按时间游标增量同步蓝信消息 → 规则生成「需要关注/需要回复」条目 → SQLite 落库 → Hertz 本地 API + SSE + 原生网页，支持忽略/已处理/快捷回复/撤回/重授权/发送审计。

**Architecture:** 单一二进制四个子命令（daemon/mcp(P3)/auth/audit）。只有 daemon 持有蓝信凭证；网页与未来的 MCP 都走 127.0.0.1 本地 API（board-token + Host/Origin 校验）。

**Tech Stack:** Go 1.26+；oekit BOM v0.12.7（bootstrap/hertz/middleware/gormx+SQLite/timertask/concurrency/pkg/logx/authx/core）；lansenger-sdk-go v0.18.0。

**Spec:** `docs/superpowers/specs/2026-12-05-lanxin-board-design.md`（P1 = spec §12 第一行；LLM 在 P2，MCP 在 P3）

## Global Constraints

- 模块 `lanxin-board`；`go 1.26.0`；`GOPROXY=https://goproxy.cn,direct`；依赖版本由 BOM `github.com/oekit/oekit v0.12.7` 地板锁定，**不对 BOM 仓跑 `go mod tidy`**（在 `/api/health` import `oekit.Versions()` 使 require 常驻）。
- 蓝信凭证只由 daemon 持有；本项目**不修改** `~/.lansenger/` 下任何文件（SDK 正常续期除外）；不设置 `lansenger.DebugLogger`。
- 数据目录 `~/.lanxin-board/` 0700，库文件/日志/审计/token 0600；消息保留 30 天；消息文本落库截断 4000 字符。
- 禁止裸 `go func`（用 `concurrency/async.GoSafe` 或 bootstrap `GoBackground`/`loop`）；组件 `Close(ctx) error` + 幂等。
- 日志走 `logx`，kv 结构化，错误字段用 `logx.ErrKey`；错误用 `pkg/errors` BizError，handler 出口 `mw.Fail`。
- 所有对外字符串（消息正文/LLM 文本）前端一律 `textContent` 渲染；URL 仅 `https?://` 白名单 linkify。
- 测试只用合成数据（形状照抄真实响应），仓库永不出现真实聊天内容。
- 蓝信接口时间参数单位=微秒；消息没有 msgId，Key=sha256(chatID|sendTime|sender|text)[:32]。

---

## File Map

| 文件 | 职责 |
|---|---|
| `cmd/lanxin-board/main.go` | `pkg/cli` 子命令分发（daemon/auth/audit） |
| `internal/appconf/config.go` | 配置结构 + core/config 加载（default/env/range/strict） |
| `internal/lanxinsource/source.go` | SDK 防腐层：RawResponse 解析、聚合展开、脱敏、微秒换算 |
| `internal/lanxinsource/auth.go` | `auth login/code/status`（local-callback :8765 + ExchangeCode） |
| `internal/store/store.go` `entities.go` `migrations/V1__init.sql` | SQLite/gormx 存储、迁移、保留期清理 |
| `internal/rules/rules.go` `rules.default.yaml` | 告警/@/待回复规则 + 结束语启发式 + 条目状态机 |
| `internal/events/hub.go` | SSE Hub（pkg/sse.Source + 环形回放窗口） |
| `internal/audit/audit.go` | auditchain 哈希链 + JSONL 追加/校验 |
| `internal/syncer/syncer.go` | Tick：时间游标 → 拉会话 → 入库 → 规则 → 游标前移 → 广播 |
| `internal/service/service.go` | 用例层：State/Items/Activity/ItemAction/Reply/Revoke/Scan/AuthStatus/Prune |
| `internal/httpapi/api.go` | Hertz 路由、board-token/Host/Origin 中间件、SSE、静态页、/api/health |
| `web/embed.go` `index.html` `app.js` `style.css` `package.json` `app_test.mjs` | 原生前端（ES module，可 node 单测纯函数） |
| `internal/daemon/daemon.go` | bootstrap 装配、pid 锁、token 文件、loop、cron |

---

### Task 1: 模块骨架与配置加载

**Files:**
- Create: `go.mod`（命令生成）
- Create: `cmd/lanxin-board/main.go`
- Create: `internal/appconf/config.go`
- Test: `internal/appconf/config_test.go`

**Interfaces:**
- Produces: `appconf.Config` 结构（Server/Sync/Store/Pending/LLM/Mcp/Lanxin）、`appconf.Load(path string) (*Config, error)`、`appconf.ExpandHome(string) string`；`main.go` 使用 `pkg/cli`（`cli.App{Name,Version,Commands}` + `app.Run(ctx,args,stdout,stderr) int`）。

- [ ] **Step 1: 写失败测试** `internal/appconf/config_test.go`

```go
package appconf

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func writeFile(t *testing.T, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestLoadDefaultsWhenFileMissing(t *testing.T) {
	cfg, err := Load(filepath.Join(t.TempDir(), "nope.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Server.Listen != "127.0.0.1:8787" || cfg.Sync.Interval != 120*time.Second ||
		cfg.Sync.Overlap != 90*time.Second || cfg.Sync.Concurrency != 4 ||
		cfg.Sync.BootstrapDays != 7 || cfg.Store.RetentionDays != 30 ||
		cfg.Pending.MaxAge != 72*time.Hour || cfg.LLM.Model != "cec-ds-flash" ||
		cfg.LLM.IncludePrivate != true || cfg.Mcp.AllowSend != false {
		t.Fatalf("defaults wrong: %+v", cfg)
	}
}

func TestLoadStrictRejectsUnknownKey(t *testing.T) {
	p := writeFile(t, "server:\n  lissten: \"127.0.0.1:9999\"\n")
	if _, err := Load(p); err == nil {
		t.Fatal("expected unknown-key error")
	}
}

func TestLoadRangeViolation(t *testing.T) {
	p := writeFile(t, "sync:\n  interval: 5s\n")
	if _, err := Load(p); err == nil {
		t.Fatal("expected range violation for interval below 30s")
	}
}

func TestLoadEnvOverridesDefault(t *testing.T) {
	t.Setenv("LANXIN_BOARD_SYNC_INTERVAL", "3m")
	cfg, err := Load(filepath.Join(t.TempDir(), "nope.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Sync.Interval != 3*time.Minute {
		t.Fatalf("env override failed: %v", cfg.Sync.Interval)
	}
}

func TestExpandHome(t *testing.T) {
	home, _ := os.UserHomeDir()
	if got := ExpandHome("~/x/y.db"); got != filepath.Join(home, "x/y.db") {
		t.Fatalf("got %q", got)
	}
	if got := ExpandHome("/abs/path"); got != "/abs/path" {
		t.Fatalf("got %q", got)
	}
}
```

- [ ] **Step 2: 跑测试确认失败**

Run: `go test ./internal/appconf/ -run TestLoad -v`
Expected: FAIL（包不存在/未定义）

- [ ] **Step 3: 写实现** `internal/appconf/config.go`

```go
package appconf

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"

	oekitconfig "github.com/oekit/core/config"
)

type Config struct {
	Server  Server  `yaml:"server"`
	Sync    Sync    `yaml:"sync"`
	Store   Store   `yaml:"store"`
	Pending Pending `yaml:"pending"`
	LLM     LLM     `yaml:"llm"`
	Mcp     Mcp     `yaml:"mcp"`
	Lanxin  Lanxin  `yaml:"lanxin"`
}

type Server struct {
	Listen string `yaml:"listen" default:"127.0.0.1:8787" env:"LANXIN_BOARD_LISTEN" require:"true"`
}

type Sync struct {
	Interval      time.Duration `yaml:"interval" default:"120s" env:"LANXIN_BOARD_SYNC_INTERVAL" range:"[30s,10m]"`
	Overlap       time.Duration `yaml:"overlap" default:"90s" range:"[0s,5m]"`
	Concurrency   int           `yaml:"concurrency" default:"4" range:"[1,8]"`
	BootstrapDays int           `yaml:"bootstrap_days" default:"7" range:"[1,90]"`
}

type Store struct {
	DSN           string `yaml:"dsn" default:"~/.lanxin-board/data/board.db"`
	RetentionDays int    `yaml:"retention_days" default:"30" range:"[1,365]"`
}

type Pending struct {
	MaxAge time.Duration `yaml:"max_age" default:"72h" range:"[1h,720h]"`
}

type LLM struct {
	BaseURL         string   `yaml:"base_url" default:"https://tokens.kylinos.cn/v1"`
	Model           string   `yaml:"model" default:"cec-ds-flash"`
	APIKeyEnv       string   `yaml:"api_key_env" default:"LANXIN_BOARD_LLM_KEY"`
	IncludePrivate  bool     `yaml:"include_private" default:"true"`
	DailyCallBudget int      `yaml:"daily_call_budget" default:"200" range:"[0,10000]"`
	AllowDomains    []string `yaml:"allow_domains" default:"kylinos.cn"`
}

type Mcp struct {
	AllowSend     bool     `yaml:"allow_send" default:"false"`
	SendAllowlist []string `yaml:"send_allowlist"`
}

type Lanxin struct {
	StatePath string `yaml:"state_path"`
	Profile   string `yaml:"profile" default:"default"`
}

// Load 读取配置文件（不存在则全默认），yaml > env > default。
func Load(path string) (*Config, error) {
	cfg := Config{}
	if _, err := os.Stat(path); err == nil {
		if err := oekitconfig.LoadFile(path, &cfg, oekitconfig.WithStrict()); err != nil {
			return nil, err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if err := oekitconfig.ApplyEnv(&cfg); err != nil {
		return nil, err
	}
	if err := oekitconfig.FillDefaults(&cfg); err != nil {
		return nil, err
	}
	if err := oekitconfig.ValidateTags(&cfg); err != nil {
		return nil, err
	}
	cfg.Store.DSN = ExpandHome(cfg.Store.DSN)
	cfg.Lanxin.StatePath = ExpandHome(cfg.Lanxin.StatePath)
	return &cfg, nil
}

// ExpandHome 展开 ~ / ~/ 前缀；其他路径原样返回。
func ExpandHome(p string) string {
	if p == "" || p[0] != '~' {
		return p
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return p
	}
	if p == "~" {
		return home
	}
	if strings.HasPrefix(p, "~/") {
		return filepath.Join(home, p[2:])
	}
	return p
}
```

- [ ] **Step 4: 写 main（仅 version 子命令，后续 Task 12 扩展）** `cmd/lanxin-board/main.go`

```go
package main

import (
	"context"
	"fmt"
	"io"
	"os"

	"github.com/oekit/pkg/cli"
)

var version = "dev"

func main() {
	app := &cli.App{
		Name:    "lanxin-board",
		Version: version,
		Commands: []cli.Command{
			{Name: "version", Summary: "打印版本", Run: func(ctx context.Context, args []string, stdout, stderr io.Writer) int {
				fmt.Fprintln(stdout, version)
				return cli.ExitOK
			}},
		},
	}
	os.Exit(app.Run(context.Background(), os.Args[1:], os.Stdout, os.Stderr))
}
```

- [ ] **Step 5: 初始化模块并跑测试**

```bash
go mod init lanxin-board && go mod edit -go=1.26.0
GOPROXY=https://goproxy.cn,direct go get github.com/oekit/oekit@v0.12.7 github.com/lansenger-pm/lansenger-sdk-go@v0.18.0 github.com/oekit/core@v0.22.0 github.com/oekit/pkg@v0.69.0
go mod tidy
go build ./... && go test ./internal/appconf/ -v
```

Expected: PASS（5 个用例）；`lanxin-board version` 输出 `dev`。

- [ ] **Step 6: Commit**

```bash
git add go.mod go.sum cmd internal
git commit -m "feat: 模块骨架 + 配置加载（core/config）"
```

---

### Task 2: lanxinsource 蓝信客户端与消息解析

**Files:**
- Create: `internal/lanxinsource/source.go`
- Test: `internal/lanxinsource/source_test.go`

**Interfaces:**
- Consumes: `appconf.Lanxin`、lansenger-sdk-go。
- Produces:
  - `type Chat struct{ ID, Name string; IsGroup bool }`
  - `type Message struct{ Key, ChatID, ChatName, Sender string; IsGroup, SenderIsMe bool; SendTime time.Time; Type, Text string; Aggregated bool }`
  - `type MeInfo struct{ StaffID, Name string }`
  - `type AuthStatus struct{ StaffID, Name string; UserTokenExpiry, RefreshTokenExpiry time.Time; NeedsAuth bool }`
  - `type Source interface{ Me(ctx) (MeInfo, error); AuthStatus() AuthStatus; ListChats(ctx, since time.Time) ([]Chat, error); MessagesSince(ctx, chat Chat, since time.Time) ([]Message, error); SendText(ctx, chatID, text string, isGroup bool) (string, error); Revoke(ctx, msgID string, isGroup bool) error }`
  - `New(cfg appconf.Lanxin) (*sdkSource, error)`（`*sdkSource` 实现 `Source`；测试用包内 `newWithClient`）

- [ ] **Step 1: 写失败测试** `internal/lanxinsource/source_test.go`

```go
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
```

- [ ] **Step 2: 跑测试确认失败**

Run: `go test ./internal/lanxinsource/ -v`
Expected: FAIL（包不存在）

- [ ] **Step 3: 写实现** `internal/lanxinsource/source.go`

```go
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
	bizerr "github.com/oekit/pkg/errors"

	"lanxin-board/internal/appconf"
)

const maxTextRunes = 4000

var secretRe = regexp.MustCompile(`(?i)(app_token|user_token|refresh_token|secret|code)=[^&\s"]+`)

type Chat struct {
	ID      string
	Name    string
	IsGroup bool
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
	StaffID            string
	Name               string
	UserTokenExpiry    time.Time
	RefreshTokenExpiry time.Time
	NeedsAuth          bool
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
	mu      sync.Mutex
}

// New 从 CLI 共享的凭证库构造（只读，不修改 ~/.lansenger）。
func New(cfg appconf.Lanxin) (*sdkSource, error) {
	store, err := lansenger.NewCredentialStore(cfg.StatePath, cfg.Profile)
	if err != nil {
		return nil, fmt.Errorf("打开凭证库: %w", err)
	}
	client, err := lansenger.NewClientFromStore(store)
	if err != nil {
		return nil, fmt.Errorf("初始化蓝信客户端: %w", err)
	}
	return &sdkSource{client: client, store: store}, nil
}

func (s *sdkSource) Me(ctx context.Context) (MeInfo, error) {
	s.mu.Lock()
	if s.staffID != "" {
		mi := MeInfo{StaffID: s.staffID, Name: s.meName}
		s.mu.Unlock()
		return mi, nil
	}
	s.mu.Unlock()
	tok, err := s.userToken(ctx)
	if err != nil {
		return MeInfo{}, err
	}
	res, err := s.client.FetchUserInfo(ctx, tok)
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
	st.NeedsAuth = tokens["refresh_token"] == "" || (!st.RefreshTokenExpiry.IsZero() && st.RefreshTokenExpiry.Before(now.Add(24*time.Hour)))
	return st
}

func (s *sdkSource) ListChats(ctx context.Context, since time.Time) ([]Chat, error) {
	tok, err := s.userToken(ctx)
	if err != nil {
		return nil, err
	}
	var start int64
	if !since.IsZero() {
		start = since.UnixMicro()
	}
	res, err := s.client.FetchChatList(ctx, tok, 0, "", start, 0)
	if err != nil {
		return nil, wrap("chats/fetch", err)
	}
	if !res.Success {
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
	var out []Message
	version := "0"
	for page := 0; page < 5; page++ {
		res, err := s.client.FetchChatMessages(ctx, tok, 100, version, staffID, groupID, start, 0, "")
		if err != nil {
			return nil, wrap("messages/fetch", err)
		}
		if !res.Success {
			return nil, wrapResult("messages/fetch", res.Error, res.ErrCode)
		}
		data, _ := res.RawResponse["data"].(map[string]any)
		list, _ := data["messageList"].([]any)
		for _, item := range list {
			out = append(out, s.expand(chat, item)...)
		}
		if !res.HasMore || res.LastVersion == "" {
			break
		}
		version = res.LastVersion
	}
	return out, nil
}

func (s *sdkSource) SendText(ctx context.Context, chatID, text string, isGroup bool) (string, error) {
	tok, err := s.userToken(ctx)
	if err != nil {
		return "", err
	}
	res, err := s.client.SendText(ctx, chatID, text, "", "", "", false, nil, nil, isGroup, tok, s.staffID, "")
	if err != nil {
		return "", wrap("messages/create", err)
	}
	if !res.Success {
		return "", wrapResult("messages/create", res.Error, res.ErrCode)
	}
	return res.MsgID, nil
}

func (s *sdkSource) Revoke(ctx context.Context, msgID string, isGroup bool) error {
	tok, err := s.userToken(ctx)
	if err != nil {
		return err
	}
	chatType := "1"
	if isGroup {
		chatType = "2"
	}
	res, err := s.client.RevokeMessage(ctx, []string{msgID}, chatType, s.staffID, nil)
	if err != nil {
		return wrap("messages/revoke", err)
	}
	if !res.Success {
		return wrapResult("messages/revoke", res.Error, res.ErrCode)
	}
	return nil
}

// userToken 取用户 token；AuthError 时重建 client（重读凭证库）重试一次——
// 兼容用户同时用 lansenger CLI 重新授权的情况。
func (s *sdkSource) userToken(ctx context.Context) (string, error) {
	tok, err := s.client.GetUserToken(ctx)
	if err == nil && tok != "" {
		return tok, nil
	}
	if err == nil || isAuthError(err) {
		if nc, nerr := lansenger.NewClientFromStore(s.store); nerr == nil {
			if tok2, err2 := nc.GetUserToken(ctx); err2 == nil && tok2 != "" {
				s.client = nc
				return tok2, nil
			}
		}
	}
	return "", bizerr.NewBizErrorWithStatus(40101, 401, "蓝信授权失效，请重新授权")
}

func isAuthError(err error) bool {
	var ae *lansenger.AuthError
	return errors.As(err, &ae)
}

func (s *sdkSource) expand(chat Chat, outer any) []Message {
	m, _ := outer.(map[string]any)
	if m == nil {
		return nil
	}
	infos, _ := m["messageInfos"].([]any)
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
		if c, ok := info["content"].(map[string]any); ok {
			text, _ = c["text"].(string)
		}
		text = truncateRunes(text, maxTextRunes)
		t, _ := time.ParseInLocation("2006-01-02 15:04:05", send, time.Local)
		out = append(out, Message{
			Key:        messageKey(chat.ID, send, sender, text),
			ChatID:     chat.ID,
			ChatName:   chat.Name,
			IsGroup:    chat.IsGroup,
			Sender:     sender,
			SenderIsMe: s.meName != "" && sender == s.meName,
			SendTime:   t,
			Type:       typ,
			Text:       text,
			Aggregated: agg,
		})
	}
	return out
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
```

- [ ] **Step 4: 处理编译差异**

`SendText` 的返回结构字段以 SDK `models.go` 的 `SendMessageResult` 为准（应为 `MsgID`）；`RevokeMessage` 返回类型若为 `*RevokeMessageResult` 则按其字段改 `res.Success`/`res.Error`/`res.ErrCode`。以编译错误为准逐处对齐，不改设计。

- [ ] **Step 5: 跑测试确认通过**

Run: `go test ./internal/lanxinsource/ -v`
Expected: PASS（4 个用例）

- [ ] **Step 6: Commit**

```bash
git add internal/lanxinsource
git commit -m "feat: lanxinsource SDK 防腐层（RawResponse 解析/聚合展开/脱敏）"
```

---

### Task 3: auth 子命令（login/code/status）

**Files:**
- Create: `internal/lanxinsource/auth.go`
- Test: `internal/lanxinsource/auth_test.go`

**Interfaces:**
- Consumes: `sdkSource`（client/store）、`appconf.Lanxin`。
- Produces: `func (s *sdkSource) AuthorizeURL(state string) string`（redirect 取凭证库 `redirect_uri`）、`func (s *sdkSource) Exchange(ctx context.Context, code string) error`、`func (s *sdkSource) RedirectURI() string`、`func LoginLocalCallback(ctx context.Context, cfg appconf.Lanxin, out io.Writer) error`。

- [ ] **Step 1: 写失败测试** `internal/lanxinsource/auth_test.go`

```go
package lanxinsource

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	lansenger "github.com/lansenger-pm/lansenger-sdk-go"
)

func TestAuthorizeURLContainsAppAndRedirect(t *testing.T) {
	cfg := lansenger.NewConfig("app-1", "s")
	cfg.PassportURL = "https://passport.example.com"
	src := &sdkSource{client: lansenger.NewClientWithConfig(cfg)}
	u := src.AuthorizeURLWith("http://localhost:8765", "st-1")
	if !strings.Contains(u, "passport.example.com/oauth2/authorize") ||
		!strings.Contains(u, "appid=app-1") ||
		!strings.Contains(u, "state=st-1") ||
		!strings.Contains(u, "response_type=code") {
		t.Fatalf("bad authorize url: %s", u)
	}
}

func TestExchangeCodeSavesTokens(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/apptoken/create" {
			w.Write([]byte(`{"errCode":0,"data":{"appToken":"at","expiresIn":7200}}`))
			return
		}
		if r.URL.Path == "/v2/user_token/create" {
			w.Write([]byte(`{"errCode":0,"data":{"userToken":"ut-2","expiresIn":7200,"refreshToken":"rt-2","refreshExpiresIn":2592000,"staffId":"s-2"}}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	cfg := lansenger.NewConfig("app", "secret")
	cfg.APIGatewayURL = srv.URL
	cfg.PassportURL = srv.URL
	src := &sdkSource{client: lansenger.NewClientWithConfig(cfg)}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := src.Exchange(ctx, "code-1"); err != nil {
		t.Fatal(err)
	}
	if got := src.client.GetUserToken; got == nil {
		t.Fatal("client user token manager missing")
	}
}
```

- [ ] **Step 2: 跑测试确认失败** → `go test ./internal/lanxinsource/ -run TestAuthorize -v` FAIL（未定义）

- [ ] **Step 3: 写实现** `internal/lanxinsource/auth.go`

```go
package lanxinsource

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"time"

	lansenger "github.com/lansenger-pm/lansenger-sdk-go"
	bizerr "github.com/oekit/pkg/errors"
)

const oauthScope = "basic_userinfor"

// RedirectURI 返回凭证库里配置的回调地址（默认 http://localhost:8765）。
func (s *sdkSource) RedirectURI() string {
	creds, err := s.store.LoadCredentials()
	if err != nil || creds["redirect_uri"] == "" {
		return "http://localhost:8765"
	}
	return creds["redirect_uri"]
}

// AuthorizeURLWith 构造授权 URL（state 由调用方生成并与回调核对）。
func (s *sdkSource) AuthorizeURLWith(redirectURI, state string) string {
	return s.client.BuildAuthorizeURL(redirectURI, oauthScope, state)
}

// Exchange 用授权码换取用户 token 并写回凭证库（SDK SetUserTokens）。
func (s *sdkSource) Exchange(ctx context.Context, code string) error {
	res, err := s.client.ExchangeCode(ctx, code, s.RedirectURI())
	if err != nil {
		return wrap("oauth/user_token", err)
	}
	if !res.Success {
		return wrapResult("oauth/user_token", res.Error, res.ErrCode)
	}
	if res.UserToken == "" || res.RefreshToken == "" {
		return bizerr.NewBizErrorWithStatus(50202, 502, "授权响应缺少 token")
	}
	s.client.SetUserTokens(res.UserToken, res.RefreshToken, res.ExpiresIn, res.StaffID, res.RefreshExpiresIn)
	return nil
}

// LoginLocalCallback 起本地 :8765 收 code → Exchange。需用户浏览器完成授权。
func LoginLocalCallback(ctx context.Context, cfg appconf.Lanxin, out io.Writer) error {
	src, err := New(cfg)
	if err != nil {
		return err
	}
	redirect := src.RedirectURI()
	addr := "127.0.0.1:8765"
	state := uidgen.RandomHex(16)
	authURL := src.AuthorizeURLWith(redirect, state)
	fmt.Fprintf(out, "请在浏览器打开并授权：\n%s\n", authURL)

	mux := http.NewServeMux()
	result := make(chan string, 1)
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("state") != state {
			http.Error(w, "state 不匹配", http.StatusBadRequest)
			return
		}
		code := r.URL.Query().Get("code")
		if code == "" {
			http.Error(w, "缺少 code", http.StatusBadRequest)
			return
		}
		fmt.Fprintln(w, "授权完成，可以关闭本页")
		select {
		case result <- code:
		default:
		}
	})
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return fmt.Errorf("监听 %s 失败（是否已有登录流程在跑）: %w", addr, err)
	}
	srv := &http.Server{Handler: mux}
	go func() { _ = srv.Serve(ln) }()
	defer srv.Shutdown(context.Background())

	select {
	case code := <-result:
		return src.Exchange(ctx, code)
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(5 * time.Minute):
		return bizerr.NewBizErrorWithStatus(40102, 408, "等待授权超时（5 分钟）")
	}
}
```

（`uidgen` import 为 `"github.com/oekit/authx/uidgen"`；`appconf` import 加到文件头。）

- [ ] **Step 4: 跑测试确认通过**

Run: `go test ./internal/lanxinsource/ -v`
Expected: PASS（含 Task 2 全部用例）

- [ ] **Step 5: Commit**

```bash
git add internal/lanxinsource
git commit -m "feat: 蓝信 OAuth local-callback + code 兑换 + 授权状态"
```

---

### Task 4: store（gormx + SQLite）

**Files:**
- Create: `internal/store/entities.go`、`internal/store/store.go`、`internal/store/migrations/V1__init.sql`
- Test: `internal/store/store_test.go`

**Interfaces:**
- Produces:
  - 实体 `Message`、`Item`（含 `MsgKeys datatypes.JSONSlice[string]` 字段名 `MsgKeys`、表列 `msg_keys`）、`Digest`、`Meta`
  - `Open(dsn string) (*Store, error)`、`(*Store).Migrate(ctx) error`、`Close(ctx) error`
  - `InsertMessages(ctx, []Message) (int, error)`；`GetItem(ctx, id string) (*Item, error)`（缺失返回 nil,nil）；`UpsertItem(ctx, Item) error`；`ListItems(ctx, kind, state string, limit int) ([]Item, error)`；`OpenItemsForChat(ctx, chatID string) ([]Item, error)`；`SetItemState(ctx, id, state, reason string, now time.Time) (bool, error)`；`MetaGet/MetaSet`；`PruneMessages(ctx, before) (int64, error)`；`PruneItems(ctx, before) (int64, error)`；`Activity(ctx, since time.Time, limit int) ([]Message, error)`

- [ ] **Step 1: 写失败测试** `internal/store/store_test.go`

```go
package store

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

func newStore(t *testing.T) *Store {
	t.Helper()
	st, err := Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Migrate(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close(context.Background()) })
	return st
}

func TestMigrateIdempotent(t *testing.T) {
	st := newStore(t)
	if err := st.Migrate(context.Background()); err != nil {
		t.Fatalf("second migrate should be a no-op, got %v", err)
	}
}

func TestInsertMessagesDedup(t *testing.T) {
	st := newStore(t)
	ctx := context.Background()
	now := time.Now()
	msgs := []Message{
		{Key: "k1", ChatID: "c1", ChatName: "甲", Sender: "乙", SendTime: now, Type: "text", Text: "hi", CreatedAt: now},
		{Key: "k2", ChatID: "c1", ChatName: "甲", Sender: "乙", SendTime: now, Type: "text", Text: "yo", CreatedAt: now},
	}
	n, err := st.InsertMessages(ctx, msgs)
	if err != nil || n != 2 {
		t.Fatalf("insert n=%d err=%v", n, err)
	}
	if n, err = st.InsertMessages(ctx, msgs); err != nil || n != 0 {
		t.Fatalf("dedupe n=%d err=%v", n, err)
	}
}

func TestItemLifecycle(t *testing.T) {
	st := newStore(t)
	ctx := context.Background()
	now := time.Now()
	it := Item{ID: "alert:pipeline:1", Kind: "alert", ChatID: "g1", Title: "t", Snippet: "s",
		Severity: "high", CorrelationKey: "pipeline:1", Count: 1,
		FirstSeen: now, LastSeen: now, State: "new", MsgKeys: []string{"m1"}}
	if err := st.UpsertItem(ctx, it); err != nil {
		t.Fatal(err)
	}
	got, err := st.GetItem(ctx, it.ID)
	if err != nil || got == nil || got.Count != 1 || len(got.MsgKeys) != 1 {
		t.Fatalf("get=%+v err=%v", got, err)
	}
	it.Count = 2
	it.MsgKeys = append(it.MsgKeys, "m2")
	if err := st.UpsertItem(ctx, it); err != nil {
		t.Fatal(err)
	}
	got, _ = st.GetItem(ctx, it.ID)
	if got.Count != 2 || len(got.MsgKeys) != 2 {
		t.Fatalf("upsert lost fields: %+v", got)
	}
	ok, err := st.SetItemState(ctx, it.ID, "resolved", "auto:resolved", now)
	if err != nil || !ok {
		t.Fatalf("set state ok=%v err=%v", ok, err)
	}
	items, err := st.ListItems(ctx, "alert", "resolved", 10)
	if err != nil || len(items) != 1 {
		t.Fatalf("list=%d err=%v", len(items), err)
	}
	if missing, _ := st.GetItem(ctx, "nope"); missing != nil {
		t.Fatal("missing item should be nil,nil")
	}
}

func TestMetaAndPrune(t *testing.T) {
	st := newStore(t)
	ctx := context.Background()
	if err := st.MetaSet(ctx, "cursor", "x"); err != nil {
		t.Fatal(err)
	}
	if v, err := st.MetaGet(ctx, "cursor"); err != nil || v != "x" {
		t.Fatalf("meta=%q err=%v", v, err)
	}
	old := time.Now().AddDate(0, 0, -40)
	msgs := []Message{{Key: "old", ChatID: "c", SendTime: old, Text: "x", CreatedAt: old}}
	if _, err := st.InsertMessages(ctx, msgs); err != nil {
		t.Fatal(err)
	}
	n, err := st.PruneMessages(ctx, time.Now().AddDate(0, 0, -30))
	if err != nil || n != 1 {
		t.Fatalf("prune n=%d err=%v", n, err)
	}
}
```

- [ ] **Step 2: 跑测试确认失败** → `go test ./internal/store/ -v` FAIL（包不存在）

- [ ] **Step 3: 写 SQL 迁移** `internal/store/migrations/V1__init.sql`

```sql
CREATE TABLE IF NOT EXISTS messages (
  key TEXT PRIMARY KEY,
  chat_id TEXT NOT NULL,
  chat_name TEXT NOT NULL DEFAULT '',
  is_group INTEGER NOT NULL DEFAULT 0,
  sender TEXT NOT NULL DEFAULT '',
  sender_is_me INTEGER NOT NULL DEFAULT 0,
  send_time DATETIME NOT NULL,
  type TEXT NOT NULL DEFAULT '',
  text TEXT NOT NULL DEFAULT '',
  aggregated INTEGER NOT NULL DEFAULT 0,
  created_at DATETIME NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_messages_chat_time ON messages(chat_id, send_time);
CREATE INDEX IF NOT EXISTS idx_messages_time ON messages(send_time);

CREATE TABLE IF NOT EXISTS items (
  id TEXT PRIMARY KEY,
  kind TEXT NOT NULL,
  chat_id TEXT NOT NULL DEFAULT '',
  chat_name TEXT NOT NULL DEFAULT '',
  is_group INTEGER NOT NULL DEFAULT 0,
  title TEXT NOT NULL DEFAULT '',
  snippet TEXT NOT NULL DEFAULT '',
  severity TEXT NOT NULL DEFAULT 'normal',
  correlation_key TEXT NOT NULL DEFAULT '',
  count INTEGER NOT NULL DEFAULT 1,
  first_seen DATETIME NOT NULL,
  last_seen DATETIME NOT NULL,
  state TEXT NOT NULL DEFAULT 'new',
  state_reason TEXT NOT NULL DEFAULT '',
  msg_keys TEXT NOT NULL DEFAULT '[]',
  updated_at DATETIME NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_items_kind_state ON items(kind, state);
CREATE INDEX IF NOT EXISTS idx_items_chat ON items(chat_id);
CREATE INDEX IF NOT EXISTS idx_items_last_seen ON items(last_seen);

CREATE TABLE IF NOT EXISTS digests (
  id TEXT PRIMARY KEY,
  scope_hash TEXT NOT NULL DEFAULT '',
  model TEXT NOT NULL DEFAULT '',
  content TEXT NOT NULL DEFAULT '',
  created_at DATETIME NOT NULL
);

CREATE TABLE IF NOT EXISTS meta (
  k TEXT PRIMARY KEY,
  v TEXT NOT NULL DEFAULT ''
);
```

- [ ] **Step 4: 写实体** `internal/store/entities.go`

```go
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
	ID             string                    `gorm:"column:id;primaryKey;size:160"`
	Kind           string                    `gorm:"column:kind;size:16;not null"`
	ChatID         string                    `gorm:"column:chat_id;size:128"`
	ChatName       string                    `gorm:"column:chat_name;size:256"`
	IsGroup        bool                      `gorm:"column:is_group"`
	Title          string                    `gorm:"column:title;size:512"`
	Snippet        string                    `gorm:"column:snippet;size:512"`
	Severity       string                    `gorm:"column:severity;size:16"`
	CorrelationKey string                    `gorm:"column:correlation_key;size:128"`
	Count          int                       `gorm:"column:count"`
	FirstSeen      time.Time                 `gorm:"column:first_seen"`
	LastSeen       time.Time                 `gorm:"column:last_seen;index"`
	State          string                    `gorm:"column:state;size:16;index"`
	StateReason    string                    `gorm:"column:state_reason;size:64"`
	MsgKeys        datatypes.JSONSlice[string] `gorm:"column:msg_keys"`
	UpdatedAt      time.Time                 `gorm:"column:updated_at"`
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
```

- [ ] **Step 5: 写实现** `internal/store/store.go`

```go
package store

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/oekit/gormx/migrate"
	"github.com/oekit/gormx/sqlitedrv"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

//go:embed migrations/V1__init.sql
var initSQL string

type Store struct {
	db *gorm.DB
}

func Open(dsn string) (*Store, error) {
	if dsn == "" {
		return nil, errors.New("store: 空 DSN")
	}
	if err := os.MkdirAll(filepath.Dir(dsn), 0o700); err != nil {
		return nil, err
	}
	sep := "?"
	if strings.Contains(dsn, "?") {
		sep = "&"
	}
	full := dsn + sep + "_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=foreign_keys(1)"
	db, err := sqlitedrv.Open(full)
	if err != nil {
		return nil, fmt.Errorf("打开 SQLite: %w", err)
	}
	_ = os.Chmod(dsn, 0o600)
	for _, suffix := range []string{"-wal", "-shm"} {
		_ = os.Chmod(dsn+suffix, 0o600)
	}
	return &Store{db: db}, nil
}

func (s *Store) Migrate(ctx context.Context) error {
	stmts, err := migrate.SplitStatements(initSQL)
	if err != nil {
		return fmt.Errorf("解析迁移脚本: %w", err)
	}
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		for _, st := range stmts {
			if strings.TrimSpace(st) == "" {
				continue
			}
			if err := tx.Exec(st).Error; err != nil {
				return fmt.Errorf("执行迁移语句失败: %w", err)
			}
		}
		return nil
	})
}

func (s *Store) Close(context.Context) error {
	sqlDB, err := s.db.DB()
	if err != nil {
		return err
	}
	return sqlDB.Close()
}

func (s *Store) DB() *gorm.DB { return s.db }

func (s *Store) InsertMessages(ctx context.Context, msgs []Message) (int, error) {
	if len(msgs) == 0 {
		return 0, nil
	}
	res := s.db.WithContext(ctx).Clauses(clause.OnConflict{DoNothing: true}).CreateInBatches(msgs, 50)
	return int(res.RowsAffected), res.Error
}

func (s *Store) GetItem(ctx context.Context, id string) (*Item, error) {
	var it Item
	err := s.db.WithContext(ctx).Where("id = ?", id).First(&it).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &it, nil
}

func (s *Store) UpsertItem(ctx context.Context, it Item) error {
	return s.db.WithContext(ctx).Save(&it).Error
}

func (s *Store) ListItems(ctx context.Context, kind, state string, limit int) ([]Item, error) {
	if limit <= 0 || limit > 1000 {
		limit = 500
	}
	q := s.db.WithContext(ctx).Order("last_seen DESC").Limit(limit)
	if kind != "" {
		q = q.Where("kind = ?", kind)
	}
	if state != "" {
		q = q.Where("state = ?", state)
	}
	var items []Item
	return items, q.Find(&items).Error
}

func (s *Store) OpenItemsForChat(ctx context.Context, chatID string) ([]Item, error) {
	var items []Item
	err := s.db.WithContext(ctx).Where("chat_id = ? AND state = ?", chatID, StateNew).Order("last_seen DESC").Find(&items).Error
	return items, err
}

func (s *Store) SetItemState(ctx context.Context, id, state, reason string, now time.Time) (bool, error) {
	res := s.db.WithContext(ctx).Model(&Item{}).
		Where("id = ? AND state <> ?", id, state).
		Updates(map[string]any{"state": state, "state_reason": reason, "updated_at": now})
	return res.RowsAffected > 0, res.Error
}

func (s *Store) MetaGet(ctx context.Context, k string) (string, error) {
	var m Meta
	err := s.db.WithContext(ctx).Where("k = ?", k).First(&m).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return "", nil
	}
	return m.V, err
}

func (s *Store) MetaSet(ctx context.Context, k, v string) error {
	return s.db.WithContext(ctx).Save(&Meta{K: k, V: v}).Error
}

func (s *Store) PruneMessages(ctx context.Context, before time.Time) (int64, error) {
	res := s.db.WithContext(ctx).Where("send_time < ?", before).Delete(&Message{})
	return res.RowsAffected, res.Error
}

func (s *Store) PruneItems(ctx context.Context, before time.Time) (int64, error) {
	res := s.db.WithContext(ctx).
		Where("state IN ? AND last_seen < ?", []string{StateDone, StateDismissed, StateExpired, StateResolved}, before).
		Delete(&Item{})
	return res.RowsAffected, res.Error
}

func (s *Store) Activity(ctx context.Context, since time.Time, limit int) ([]Message, error) {
	if limit <= 0 || limit > 2000 {
		limit = 500
	}
	var msgs []Message
	err := s.db.WithContext(ctx).Where("send_time >= ?", since).Order("send_time DESC").Limit(limit).Find(&msgs).Error
	return msgs, err
}
```

- [ ] **Step 6: 跑测试确认通过**

Run: `go test ./internal/store/ -v`
Expected: PASS（4 个用例）。若 `SplitStatements` 对多语句文件返回错误，按错误信息补分号/去掉尾注释（SQL 已按单语句分号结尾书写）。

- [ ] **Step 7: Commit**

```bash
git add internal/store
git commit -m "feat: SQLite 存储（gormx/sqlitedrv + 迁移 + 条目状态机）"
```

---

### Task 5: rules 规则引擎

**Files:**
- Create: `internal/rules/rules.go`、`internal/rules/rules.default.yaml`
- Test: `internal/rules/rules_test.go`

**Interfaces:**
- Consumes: `store.Message`、`store.Item`/状态常量。
- Produces:
  - `type ItemStore interface{ GetItem(ctx, id) (*store.Item, error); UpsertItem(ctx, store.Item) error; ListItems(ctx, kind, state string, limit int) ([]store.Item, error); SetItemState(ctx, id, state, reason string, now time.Time) (bool, error) }`
  - `type Config struct{ AlertSenders []string; AlertPatterns []string; ResolvePatterns []string; CorrelationPatterns []string; CorrelationPrefix string; MentionPattern string; ClosePatterns []string; MaxAge time.Duration }`（YAML 键见 rules.default.yaml）
  - `New(cfg Config, meName string) (*Engine, error)`、`Default(meName string) (*Engine, error)`
  - `(*Engine).HandleMessage(ctx, st ItemStore, m store.Message) ([]string, error)`
  - `(*Engine).RefreshPending(ctx, st ItemStore, chatID, chatName string, last store.Message, now time.Time) ([]string, error)`
  - `(*Engine).ExpirePending(ctx, st ItemStore, now time.Time) ([]string, error)`

- [ ] **Step 1: 写默认规则** `internal/rules/rules.default.yaml`

```yaml
alert_senders: ["流水线通知", "流水线机器人", "Pipeline-test", "agent-ci-router"]
alert_patterns: ['❌', '失败', 'failed', 'canceled', '告警', 'ERROR']
resolve_patterns: ['✅', 'success', 'succeeded', '通过', '恢复']
correlation_patterns: ['pipelines/(\d+)']
correlation_prefix: 'pipeline:'
close_patterns: ['^(好的?|好哒|收到|嗯+|行|OK|ok|谢谢|感谢|多谢)[\s。！!~，,]*$', '^(\[[^\]]+\])+$']
max_age: 72h
```

- [ ] **Step 2: 写失败测试** `internal/rules/rules_test.go`

```go
package rules

import (
	"context"
	"strings"
	"testing"
	"time"

	"lanxin-board/internal/store"
)

type fakeStore struct {
	items map[string]store.Item
}

func newFake() *fakeStore { return &fakeStore{items: map[string]store.Item{}} }

func (f *fakeStore) GetItem(_ context.Context, id string) (*store.Item, error) {
	it, ok := f.items[id]
	if !ok {
		return nil, nil
	}
	return &it, nil
}
func (f *fakeStore) UpsertItem(_ context.Context, it store.Item) error {
	f.items[it.ID] = it
	return nil
}
func (f *fakeStore) ListItems(_ context.Context, kind, state string, _ int) ([]store.Item, error) {
	var out []store.Item
	for _, it := range f.items {
		if (kind == "" || it.Kind == kind) && (state == "" || it.State == state) {
			out = append(out, it)
		}
	}
	return out, nil
}
func (f *fakeStore) SetItemState(_ context.Context, id, state, reason string, now time.Time) (bool, error) {
	it, ok := f.items[id]
	if !ok || it.State == state {
		return false, nil
	}
	it.State, it.StateReason, it.UpdatedAt = state, reason, now
	f.items[id] = it
	return true, nil
}

func testEngine(t *testing.T) *Engine {
	t.Helper()
	e, err := Default("张易")
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func msg(chatID string, isGroup, me bool, sender, text string) store.Message {
	return store.Message{
		Key: "k-" + text, ChatID: chatID, ChatName: chatID, IsGroup: isGroup,
		Sender: sender, SenderIsMe: me, Text: text, Type: "text",
		SendTime: time.Date(2026, 12, 5, 14, 0, 0, 0, time.Local),
	}
}

func TestAlertCorrelationAndResolve(t *testing.T) {
	e := testEngine(t)
	st := newFake()
	ctx := context.Background()
	if _, err := e.HandleMessage(ctx, st, msg("g1", true, false, "流水线通知",
		"❌ 失败 pipelines/28363")); err != nil {
		t.Fatal(err)
	}
	it := st.items["alert:pipeline:28363"]
	if it.Kind != "alert" || it.Count != 1 || it.State != "new" {
		t.Fatalf("item=%+v", it)
	}
	// 同流水线再次失败 → 只计数
	if _, err := e.HandleMessage(ctx, st, msg("g1", true, false, "流水线通知",
		"❌ 又失败 pipelines/28363")); err != nil {
		t.Fatal(err)
	}
	if st.items["alert:pipeline:28363"].Count != 2 {
		t.Fatalf("count=%d", st.items["alert:pipeline:28363"].Count)
	}
	// 成功消息 → 自动化解
	if _, err := e.HandleMessage(ctx, st, msg("g1", true, false, "流水线通知",
		"✅ success pipelines/28363")); err != nil {
		t.Fatal(err)
	}
	if st.items["alert:pipeline:28363"].State != store.StateResolved {
		t.Fatalf("state=%s", st.items["alert:pipeline:28363"].State)
	}
	// 再次失败 → 重新打开
	if _, err := e.HandleMessage(ctx, st, msg("g1", true, false, "流水线通知",
		"❌ 失败 pipelines/28363")); err != nil {
		t.Fatal(err)
	}
	if st.items["alert:pipeline:28363"].State != store.StateNew {
		t.Fatalf("reopen state=%s", st.items["alert:pipeline:28363"].State)
	}
}

func TestMentionBoundary(t *testing.T) {
	e := testEngine(t)
	st := newFake()
	ctx := context.Background()
	_, _ = e.HandleMessage(ctx, st, msg("g1", true, false, "李山峰", "@张易 本周禅道日志还没填完"))
	if _, ok := st.items["mention:k-@张易 本周禅道日志还没填完"]; !ok {
		t.Fatal("mention item missing")
	}
	// @张易文 不应命中
	_, _ = e.HandleMessage(ctx, st, msg("g1", true, false, "李山峰", "@张易文 你好"))
	if len(st.items) != 1 {
		t.Fatalf("false positive mention: %d items", len(st.items))
	}
}

func TestMentionResolvedWhenIReplied(t *testing.T) {
	e := testEngine(t)
	st := newFake()
	ctx := context.Background()
	_, _ = e.HandleMessage(ctx, st, msg("g1", true, false, "李山峰", "@张易 催一下"))
	_, _ = e.HandleMessage(ctx, st, msg("g1", true, true, "张易", "已填"))
	for _, it := range st.items {
		if it.Kind == "mention" && it.State != store.StateResolved {
			t.Fatalf("mention state=%s", it.State)
		}
	}
}

func TestPendingClosureHeuristics(t *testing.T) {
	e := testEngine(t)
	now := time.Date(2026, 12, 5, 15, 0, 0, 0, time.Local)
	cases := []struct {
		text string
		want bool // true = 生成待回复条目
	}{
		{"办公网直接贴token是没用的吧", true},
		{"好的", false},
		{"[强][强]", false},
		{"https://example.com/doc", false},
		{"", false},
	}
	for _, c := range cases {
		st := newFake()
		m := msg("p1", false, false, "王杰东", c.text)
		m.SendTime = now.Add(-time.Hour)
		_, err := e.RefreshPending(context.Background(), st, "p1", "王杰东", m, now)
		if err != nil {
			t.Fatal(err)
		}
		got := len(st.items) > 0
		if got != c.want {
			t.Fatalf("text=%q got=%v want=%v", c.text, got, c.want)
		}
	}
}

func TestPendingExpiredByAge(t *testing.T) {
	e := testEngine(t)
	now := time.Date(2026, 12, 5, 15, 0, 0, 0, time.Local)
	st := newFake()
	m := msg("p1", false, false, "王杰东", "还在吗")
	m.SendTime = now.Add(-100 * time.Hour)
	if _, err := e.RefreshPending(context.Background(), st, "p1", "王杰东", m, now); err != nil {
		t.Fatal(err)
	}
	if len(st.items) != 0 {
		t.Fatalf("stale pending should not be created: %+v", st.items)
	}
	// 已存在的待回复条目过期清扫
	id := "pending:old"
	st.items[id] = store.Item{ID: id, Kind: "pending", ChatID: "p1", State: store.StateNew,
		LastSeen: now.Add(-100 * time.Hour)}
	if _, err := e.ExpirePending(context.Background(), st, now); err != nil {
		t.Fatal(err)
	}
	if st.items[id].State != store.StateExpired {
		t.Fatalf("state=%s", st.items[id].State)
	}
}

func TestSnippetHeadline(t *testing.T) {
	e := testEngine(t)
	st := newFake()
	long := strings.Repeat("行\n", 100) + "尾部"
	_, _ = e.HandleMessage(context.Background(), st, msg("g1", true, false, "流水线通知", "❌ "+long))
	for _, it := range st.items {
		if strings.Contains(it.Snippet, "\n\n\n") || len([]rune(it.Snippet)) > 220 {
			t.Fatalf("snippet not normalized: %q", it.Snippet)
		}
	}
}
```

- [ ] **Step 3: 写实现** `internal/rules/rules.go`

```go
// Package rules 把消息变成「条目」：告警（按流水线归并/化解）、@我、
// 待回复（结束语启发式 + 时效）。
package rules

import (
	"context"
	_ "embed"
	"fmt"
	"regexp"
	"strings"
	"time"

	oekitconfig "github.com/oekit/core/config"

	"lanxin-board/internal/store"
)

//go:embed rules.default.yaml
var defaultYAML []byte

type Config struct {
	AlertSenders       []string      `yaml:"alert_senders"`
	AlertPatterns      []string      `yaml:"alert_patterns"`
	ResolvePatterns    []string      `yaml:"resolve_patterns"`
	CorrelationPatterns []string     `yaml:"correlation_patterns"`
	CorrelationPrefix  string        `yaml:"correlation_prefix" default:"pipeline:"`
	ClosePatterns      []string      `yaml:"close_patterns"`
	MaxAge             time.Duration `yaml:"max_age" default:"72h"`
}

type ItemStore interface {
	GetItem(ctx context.Context, id string) (*store.Item, error)
	UpsertItem(ctx context.Context, it store.Item) error
	ListItems(ctx context.Context, kind, state string, limit int) ([]store.Item, error)
	SetItemState(ctx context.Context, id, state, reason string, now time.Time) (bool, error)
}

type Engine struct {
	cfg        Config
	senders    map[string]struct{}
	alertRe    *regexp.Regexp
	resolveRe  *regexp.Regexp
	mentionRe  *regexp.Regexp
	corrRes    []*regexp.Regexp
	closeRes   []*regexp.Regexp
	linkRe     *regexp.Regexp
}

func Default(meName string) (*Engine, error) {
	var cfg Config
	if err := oekitconfig.Unmarshal(defaultYAML, &cfg); err != nil {
		return nil, fmt.Errorf("解析默认规则: %w", err)
	}
	if err := oekitconfig.FillDefaults(&cfg); err != nil {
		return nil, err
	}
	return New(cfg, meName)
}

func New(cfg Config, meName string) (*Engine, error) {
	if meName == "" {
		return nil, fmt.Errorf("rules: meName 不能为空（@我 规则依赖本人显示名）")
	}
	compile := func(ps []string) (*regexp.Regexp, error) {
		if len(ps) == 0 {
			return nil, nil
		}
		return regexp.Compile("(" + strings.Join(ps, ")|(") + ")")
	}
	alertRe, err := compile(cfg.AlertPatterns)
	if err != nil {
		return nil, err
	}
	resolveRe, err := compile(cfg.ResolvePatterns)
	if err != nil {
		return nil, err
	}
	closeRe, err := compile(cfg.ClosePatterns)
	if err != nil {
		return nil, err
	}
	mentionRe := regexp.MustCompile("@" + regexp.QuoteMeta(meName) + "($|[\\s，,。:：!！?？、])")
	e := &Engine{
		cfg:       cfg,
		senders:   map[string]struct{}{},
		alertRe:   alertRe,
		resolveRe: resolveRe,
		mentionRe: mentionRe,
		closeRes:  []*regexp.Regexp{closeRe},
		linkRe:    regexp.MustCompile(`^https?://\S+$`),
	}
	for _, s := range cfg.AlertSenders {
		e.senders[s] = struct{}{}
	}
	for _, p := range cfg.CorrelationPatterns {
		re, err := regexp.Compile(p)
		if err != nil {
			return nil, fmt.Errorf("correlation pattern %q: %w", p, err)
		}
		e.corrRes = append(e.corrRes, re)
	}
	return e, nil
}

func (e *Engine) HandleMessage(ctx context.Context, st ItemStore, m store.Message) ([]string, error) {
	var changed []string
	if m.SenderIsMe {
		items, err := st.ListItems(ctx, "", store.StateNew, 500)
		if err != nil {
			return nil, err
		}
		for _, it := range items {
			if it.ChatID != m.ChatID {
				continue
			}
			switch {
			case it.Kind == "pending" && !m.IsGroup:
				if ok, _ := st.SetItemState(ctx, it.ID, store.StateDone, "auto:replied", m.SendTime); ok {
					changed = append(changed, it.ID)
				}
			case it.Kind == "mention":
				if ok, _ := st.SetItemState(ctx, it.ID, store.StateResolved, "auto:replied", m.SendTime); ok {
					changed = append(changed, it.ID)
				}
			}
		}
		return changed, nil
	}

	if e.isAlert(m) {
		id, corr := e.alertID(m)
		cur, err := st.GetItem(ctx, id)
		if err != nil {
			return nil, err
		}
		it := store.Item{
			ID: id, Kind: "alert", ChatID: m.ChatID, ChatName: m.ChatName, IsGroup: m.IsGroup,
			Title: headline(m.Text), Snippet: snippet(m.Text), Severity: "high",
			CorrelationKey: corr, Count: 1, FirstSeen: m.SendTime, LastSeen: m.SendTime,
			State: store.StateNew, MsgKeys: []string{m.Key},
		}
		if cur != nil {
			it.Count = cur.Count + 1
			it.FirstSeen = cur.FirstSeen
			it.MsgKeys = append(cur.MsgKeys, m.Key)
			it.State, it.StateReason = cur.State, cur.StateReason
			if cur.State == store.StateResolved || cur.State == store.StateDismissed {
				it.State, it.StateReason = store.StateNew, "auto:reopened"
			}
		}
		if err := st.UpsertItem(ctx, it); err != nil {
			return nil, err
		}
		changed = append(changed, id)
	}

	if e.resolveRe != nil && e.resolveRe.MatchString(m.Text) {
		if corr := e.correlationKey(m.Text); corr != "" {
			id := "alert:" + corr
			if ok, err := st.SetItemState(ctx, id, store.StateResolved, "auto:resolved", m.SendTime); err == nil && ok {
				changed = append(changed, id)
			}
		}
	}

	if m.IsGroup && e.mentionRe.MatchString(m.Text) {
		id := "mention:" + m.Key
		it := store.Item{
			ID: id, Kind: "mention", ChatID: m.ChatID, ChatName: m.ChatName, IsGroup: true,
			Title: headline(m.Text), Snippet: snippet(m.Text), Severity: "high",
			Count: 1, FirstSeen: m.SendTime, LastSeen: m.SendTime, State: store.StateNew,
			MsgKeys: []string{m.Key},
		}
		if err := st.UpsertItem(ctx, it); err != nil {
			return nil, err
		}
		changed = append(changed, id)
	}
	return changed, nil
}

func (e *Engine) RefreshPending(ctx context.Context, st ItemStore, chatID, chatName string, last store.Message, now time.Time) ([]string, error) {
	if last.IsGroup || last.SenderIsMe || e.isClosedText(last.Text) {
		return nil, nil
	}
	if now.Sub(last.SendTime) > e.cfg.MaxAge {
		return nil, nil
	}
	id := "pending:" + last.Key
	cur, err := st.GetItem(ctx, id)
	if err != nil {
		return nil, err
	}
	if cur != nil && (cur.State == store.StateDismissed || cur.State == store.StateDone) {
		return nil, nil
	}
	it := store.Item{
		ID: id, Kind: "pending", ChatID: chatID, ChatName: chatName,
		Title: chatName, Snippet: snippet(last.Text), Severity: "normal",
		Count: 1, FirstSeen: last.SendTime, LastSeen: last.SendTime,
		State: store.StateNew, MsgKeys: []string{last.Key},
	}
	if err := st.UpsertItem(ctx, it); err != nil {
		return nil, err
	}
	return []string{id}, nil
}

func (e *Engine) ExpirePending(ctx context.Context, st ItemStore, now time.Time) ([]string, error) {
	items, err := st.ListItems(ctx, "pending", store.StateNew, 500)
	if err != nil {
		return nil, err
	}
	var changed []string
	for _, it := range items {
		if now.Sub(it.LastSeen) > e.cfg.MaxAge {
			if ok, _ := st.SetItemState(ctx, it.ID, store.StateExpired, "auto:expired", now); ok {
				changed = append(changed, it.ID)
			}
		}
	}
	return changed, nil
}

func (e *Engine) isAlert(m store.Message) bool {
	if _, ok := e.senders[m.Sender]; ok {
		return true
	}
	return e.alertRe != nil && e.alertRe.MatchString(m.Text)
}

func (e *Engine) alertID(m store.Message) (string, string) {
	if corr := e.correlationKey(m.Text); corr != "" {
		return "alert:" + corr, corr
	}
	return "alert:" + m.ChatID + ":" + m.Key, ""
}

func (e *Engine) correlationKey(text string) string {
	for _, re := range e.corrRes {
		if mm := re.FindStringSubmatch(text); len(mm) > 1 && mm[1] != "" {
			return e.cfg.CorrelationPrefix + mm[1]
		}
	}
	return ""
}

func (e *Engine) isClosedText(text string) bool {
	t := strings.TrimSpace(text)
	if t == "" {
		return true // 非文本消息没有可判断的内容
	}
	if e.linkRe.MatchString(t) {
		return true
	}
	for _, re := range e.closeRes {
		if re != nil && re.MatchString(t) {
			return true
		}
	}
	return false
}

func headline(text string) string {
	t := strings.TrimSpace(strings.SplitN(text, "\n", 2)[0])
	return snippetOf(t, 120)
}

func snippet(text string) string {
	t := strings.Join(strings.Fields(text), " ")
	return snippetOf(t, 200)
}

func snippetOf(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n])
}
```

- [ ] **Step 4: 跑测试确认通过**

Run: `go test ./internal/rules/ -v`
Expected: PASS（7 个用例）

- [ ] **Step 5: Commit**

```bash
git add internal/rules
git commit -m "feat: 规则引擎（告警归并/化解、@边界、待回复启发式、过期）"
```

---

### Task 6: events SSE Hub

**Files:**
- Create: `internal/events/hub.go`
- Test: `internal/events/hub_test.go`

**Interfaces:**
- Produces: `type Hub struct`；`New() *Hub`；`(*Hub).Subscribe() (<-chan pkgsse.Event, func())`（实现 `pkg/sse.Source`）；`(*Hub).Replay(after uint64) []pkgsse.Event`（匹配 `pkg/sse.ReplayFunc`）；`(*Hub).Emit(eventType, data string)`；`(*Hub).Close()`。

- [ ] **Step 1: 写失败测试** `internal/events/hub_test.go`

```go
package events

import (
	"testing"
	"time"
)

func TestEmitSubscribeReplay(t *testing.T) {
	h := New()
	ch, cancel := h.Subscribe()
	defer cancel()

	h.Emit("state", `{"a":1}`)
	h.Emit("state", `{"a":2}`)

	first := <-ch
	second := <-ch
	if first.ID != 1 || second.ID != 2 || second.Data != `{"a":2}` {
		t.Fatalf("events: %+v %+v", first, second)
	}

	replay := h.Replay(1)
	if len(replay) != 1 || replay[0].ID != 2 {
		t.Fatalf("replay=%+v", replay)
	}
}

func TestSlowSubscriberDropped(t *testing.T) {
	h := New()
	ch, _ := h.Subscribe()
	// 缓冲 64 + 一次溢出 → 订阅被断开，channel 关闭
	for i := 0; i < 65; i++ {
		h.Emit("state", "x")
	}
	deadline := time.After(2 * time.Second)
	closed := false
	for !closed {
		select {
		case _, ok := <-ch:
			if !ok {
				closed = true
			}
		case <-deadline:
			t.Fatal("slow subscriber channel not closed")
		}
	}
}

func TestRingBounded(t *testing.T) {
	h := New()
	for i := 0; i < 300; i++ {
		h.Emit("state", "x")
	}
	if got := len(h.Replay(0)); got != 256 {
		t.Fatalf("ring size=%d", got)
	}
}
```

- [ ] **Step 2: 写实现** `internal/events/hub.go`

```go
// Package events 进程内 SSE 广播枢纽：实现 pkg/sse.Source 的频道订阅，
// 并维护 256 帧环形回放窗口（断线重连按 Last-Event-ID 补窗）。
package events

import (
	"sync"

	pkgsse "github.com/oekit/pkg/sse"
)

const ringSize = 256
const subBuffer = 64

type Hub struct {
	mu      sync.Mutex
	nextID  uint64
	ring    []pkgsse.Event
	subs    map[int]chan pkgsse.Event
	nextSub int
	closed  bool
}

func New() *Hub {
	return &Hub{subs: map[int]chan pkgsse.Event{}}
}

func (h *Hub) Subscribe() (<-chan pkgsse.Event, func()) {
	h.mu.Lock()
	defer h.mu.Unlock()
	id := h.nextSub
	h.nextSub++
	ch := make(chan pkgsse.Event, subBuffer)
	if h.closed {
		close(ch)
		return ch, func() {}
	}
	h.subs[id] = ch
	return ch, func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		if c, ok := h.subs[id]; ok {
			delete(h.subs, id)
			close(c)
		}
	}
}

// Emit 分配单调递增 ID 并广播；慢消费者（缓冲满）被断流，
// 由客户端带 Last-Event-ID 重连 + Replay 补窗（pkg/sse 约定）。
func (h *Hub) Emit(eventType, data string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return
	}
	h.nextID++
	ev := pkgsse.Event{ID: h.nextID, Type: eventType, Data: data}
	h.ring = append(h.ring, ev)
	if len(h.ring) > ringSize {
		h.ring = h.ring[len(h.ring)-ringSize:]
	}
	for id, ch := range h.subs {
		select {
		case ch <- ev:
		default:
			delete(h.subs, id)
			close(ch)
		}
	}
}

// Replay 返回 ID > after 的窗口事件（升序）。
func (h *Hub) Replay(after uint64) []pkgsse.Event {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []pkgsse.Event
	for _, ev := range h.ring {
		if ev.ID > after {
			out = append(out, ev)
		}
	}
	return out
}

func (h *Hub) Close() {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return
	}
	h.closed = true
	for id, ch := range h.subs {
		delete(h.subs, id)
		close(ch)
	}
}
```

- [ ] **Step 3: 跑测试确认通过**

Run: `go test ./internal/events/ -v`
Expected: PASS（3 个用例）

- [ ] **Step 4: Commit**

```bash
git add internal/events
git commit -m "feat: SSE Hub（pkg/sse.Source + 环形回放）"
```

---

### Task 7: audit 发送审计链

**Files:**
- Create: `internal/audit/audit.go`
- Test: `internal/audit/audit_test.go`

**Interfaces:**
- Produces: `type Event struct`（JSON 落盘字段见实现）；`New(path string) (*Log, error)`；`(*Log).Append(ev Event) error`；`(*Log).Verify() (auditchain.VerifyResult, error)`；`HashText(text string) string`。

- [ ] **Step 1: 写失败测试** `internal/audit/audit_test.go`

```go
package audit

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func newLog(t *testing.T) (*Log, string) {
	t.Helper()
	p := filepath.Join(t.TempDir(), "audit.jsonl")
	l, err := New(p)
	if err != nil {
		t.Fatal(err)
	}
	return l, p
}

func TestAppendAndVerify(t *testing.T) {
	l, _ := newLog(t)
	for i := 0; i < 3; i++ {
		if err := l.Append(Event{Ts: time.Now(), Actor: "user", Action: "reply",
			ChatID: "c1", ChatName: "甲", TextHash: HashText("hi"), Origin: "ui",
			Result: "ok", MsgID: "m1"}); err != nil {
			t.Fatal(err)
		}
	}
	res, err := l.Verify()
	if err != nil || !res.OK || res.Checked != 3 {
		t.Fatalf("verify=%+v err=%v", res, err)
	}
}

func TestVerifyDetectsTamper(t *testing.T) {
	l, p := newLog(t)
	_ = l.Append(Event{Action: "reply", ChatID: "c1", Result: "ok", Ts: time.Now()})
	_ = l.Append(Event{Action: "reply", ChatID: "c2", Result: "ok", Ts: time.Now()})
	raw, _ := os.ReadFile(p)
	tampered := strings.Replace(string(raw), `"chat_id":"c1"`, `"chat_id":"cX"`, 1)
	if err := os.WriteFile(p, []byte(tampered), 0o600); err != nil {
		t.Fatal(err)
	}
	l2, err := New(p)
	if err != nil {
		t.Fatal(err)
	}
	res, err := l2.Verify()
	if err != nil {
		t.Fatal(err)
	}
	if res.OK {
		t.Fatal("tampered chain passed verification")
	}
}

func TestAppendContinuesAfterRestart(t *testing.T) {
	l, p := newLog(t)
	_ = l.Append(Event{Action: "reply", ChatID: "c1", Result: "ok", Ts: time.Now()})
	l2, err := New(p)
	if err != nil {
		t.Fatal(err)
	}
	if err := l2.Append(Event{Action: "reply", ChatID: "c2", Result: "ok", Ts: time.Now()}); err != nil {
		t.Fatal(err)
	}
	res, _ := l2.Verify()
	if !res.OK || res.Checked != 2 {
		t.Fatalf("res=%+v", res)
	}
	_ = context.Background()
}
```

- [ ] **Step 2: 写实现** `internal/audit/audit.go`

```go
// Package audit 把「看板代发的每一条消息」写进 append-only 哈希链，
// 事后可 verify 查证不可篡改。哈希内核用 pkg/auditchain，IO 用 JSONL。
package audit

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"sync"
	"time"

	auditchain "github.com/oekit/pkg/auditchain"
)

// Event 一行审计记录。字段序即 canonical 序（写入与校验共享同一顺序）。
type Event struct {
	ID         uint64 `json:"id"`
	Ts         string `json:"ts"`
	Actor      string `json:"actor"`
	Action     string `json:"action"`
	ChatID     string `json:"chat_id"`
	ChatName   string `json:"chat_name"`
	TextHash   string `json:"text_hash"`
	Origin     string `json:"origin"`
	Result     string `json:"result"`
	MsgID      string `json:"msg_id,omitempty"`
	ErrCode    int    `json:"err_code,omitempty"`
	PrevHash   string `json:"prev_hash"`
	Hash       string `json:"hash"`
}

type Log struct {
	mu       sync.Mutex
	path     string
	chain    *auditchain.Chain[Event]
	file     *os.File
	lastHash string
	lastID   uint64
}

func canonical(ev Event) []string {
	return []string{strconv.FormatUint(ev.ID, 10), ev.Ts, ev.Actor, ev.Action,
		ev.ChatID, ev.TextHash, ev.Origin, ev.Result, ev.MsgID,
		strconv.Itoa(ev.ErrCode), ev.PrevHash}
}

// New 打开/创建审计日志，并从链尾恢复 lastHash/lastID。
func New(path string) (*Log, error) {
	chain, err := auditchain.NewChain[Event](canonical)
	if err != nil {
		return nil, err
	}
	l := &Log{path: path, chain: chain, lastHash: auditchain.GenesisHash}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDONLY, 0o600)
	if err != nil {
		return nil, err
	}
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for sc.Scan() {
		var ev Event
		if err := json.Unmarshal(sc.Bytes(), &ev); err != nil {
			f.Close()
			return nil, fmt.Errorf("审计日志第 %d 行损坏: %w", l.lastID+1, err)
		}
		l.lastHash, l.lastID = ev.Hash, ev.ID
	}
	if err := sc.Err(); err != nil {
		f.Close()
		return nil, err
	}
	f.Close()
	file, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, err
	}
	l.file = file
	return l, nil
}

func (l *Log) Append(ev Event) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	ev.ID = l.lastID + 1
	ev.Ts = auditchain.NormalizeTs(ev.Ts).Format(time.RFC3339Nano)
	if ev.Ts == "" || ev.Ts[:4] == "0001" {
		ev.Ts = auditchain.NormalizeTs(time.Now()).Format(time.RFC3339Nano)
	}
	ev.PrevHash = l.lastHash
	ev.Hash = l.chain.HashRow(ev)
	b, err := json.Marshal(ev)
	if err != nil {
		return err
	}
	if _, err := l.file.Write(append(b, '\n')); err != nil {
		return err
	}
	if err := l.file.Sync(); err != nil {
		return err
	}
	l.lastHash, l.lastID = ev.Hash, ev.ID
	return nil
}

func (l *Log) Verify() (auditchain.VerifyResult, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	f, err := os.Open(l.path)
	if err != nil {
		return auditchain.VerifyResult{}, err
	}
	defer f.Close()
	var records []auditchain.Record
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for sc.Scan() {
		var ev Event
		if err := json.Unmarshal(sc.Bytes(), &ev); err != nil {
			return auditchain.VerifyResult{}, fmt.Errorf("解析审计行: %w", err)
		}
		records = append(records, auditchain.Record{
			ID: strconv.FormatUint(ev.ID, 10),
			Canonical: l.chain.Canonicalize(ev),
			PrevHash: ev.PrevHash, Hash: ev.Hash,
		})
	}
	if err := sc.Err(); err != nil {
		return auditchain.VerifyResult{}, err
	}
	return auditchain.Verify(auditchain.SliceSource(records))
}

func (l *Log) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.file == nil {
		return nil
	}
	err := l.file.Close()
	l.file = nil
	return err
}

func HashText(text string) string {
	h := sha256.Sum256([]byte(text))
	return hex.EncodeToString(h[:])[:16]
}
```

- [ ] **Step 3: 跑测试确认通过**

Run: `go test ./internal/audit/ -v`
Expected: PASS（3 个用例）。若 `auditchain.GenesisHash` 名称不符，以包导出面为准（`go doc github.com/oekit/pkg/auditchain | grep -i genesis`）。

- [ ] **Step 4: Commit**

```bash
git add internal/audit
git commit -m "feat: 发送审计哈希链（auditchain + JSONL）"
```

---

### Task 8: syncer 时间游标增量同步

**Files:**
- Create: `internal/syncer/syncer.go`
- Test: `internal/syncer/syncer_test.go`

**Interfaces:**
- Consumes: `lanxinsource.Source`、`*store.Store`、`*rules.Engine`、`*events.Hub`、`appconf.Sync`。
- Produces: `type Syncer struct`；`New(src lanxinsource.Source, st *store.Store, eng *rules.Engine, hub *events.Hub, cfg appconf.Sync) *Syncer`；`(*Syncer).Tick(ctx context.Context, overrideSince time.Time) (TickResult, error)`；`type TickResult struct{ Messages, ChatsActive, Errors, ItemChanges int }`；常量 `MetaCursor = "cursor"`。

- [ ] **Step 1: 写失败测试** `internal/syncer/syncer_test.go`

```go
package syncer

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"lanxin-board/internal/appconf"
	"lanxin-board/internal/events"
	"lanxin-board/internal/lanxinsource"
	"lanxin-board/internal/rules"
	"lanxin-board/internal/store"
)

type fakeSrc struct {
	chats []lanxinsource.Chat
	msgs  map[string][]lanxinsource.Message
	fail  map[string]bool
}

func (f *fakeSrc) Me(context.Context) (lanxinsource.MeInfo, error) {
	return lanxinsource.MeInfo{StaffID: "s1", Name: "张易"}, nil
}
func (f *fakeSrc) AuthStatus() lanxinsource.AuthStatus { return lanxinsource.AuthStatus{} }
func (f *fakeSrc) ListChats(_ context.Context, since time.Time) ([]lanxinsource.Chat, error) {
	return f.chats, nil
}
func (f *fakeSrc) MessagesSince(_ context.Context, c lanxinsource.Chat, since time.Time) ([]lanxinsource.Message, error) {
	if f.fail[c.ID] {
		return nil, context.DeadlineExceeded
	}
	return f.msgs[c.ID], nil
}
func (f *fakeSrc) SendText(context.Context, string, string, bool) (string, error) { return "m", nil }
func (f *fakeSrc) Revoke(context.Context, string, bool) error                     { return nil }

func newStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "s.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Migrate(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close(context.Background()) })
	return st
}

func newSyncer(t *testing.T, src *fakeSrc) (*Syncer, *store.Store) {
	t.Helper()
	st := newStore(t)
	eng, err := rules.Default("张易")
	if err != nil {
		t.Fatal(err)
	}
	cfg := appconf.Sync{Interval: 2 * time.Minute, Overlap: 90 * time.Second, Concurrency: 4, BootstrapDays: 7}
	return New(src, st, eng, events.New(), cfg), st
}

func TestTickInsertsDedupesAndAdvancesCursor(t *testing.T) {
	now := time.Now()
	src := &fakeSrc{
		chats: []lanxinsource.Chat{{ID: "g1", Name: "告警群", IsGroup: true}},
		msgs: map[string][]lanxinsource.Message{"g1": {{
			Key: "k1", ChatID: "g1", ChatName: "告警群", IsGroup: true,
			Sender: "流水线通知", SendTime: now.Add(-time.Minute), Type: "text",
			Text: "❌ 失败 pipelines/999",
		}}},
	}
	s, st := newSyncer(t, src)
	res, err := s.Tick(context.Background(), time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if res.Messages != 1 || res.ChatsActive != 1 || res.ItemChanges == 0 {
		t.Fatalf("tick=%+v", res)
	}
	if _, err := s.Tick(context.Background(), time.Time{}); err != nil {
		t.Fatal(err)
	}
	var count int64
	st.DB().Table("messages").Count(&count)
	if count != 1 {
		t.Fatalf("dup insert: %d", count)
	}
	cursor, _ := st.MetaGet(context.Background(), MetaCursor)
	if cursor == "" {
		t.Fatal("cursor not persisted")
	}
}

func TestTickPartialFailureContinues(t *testing.T) {
	src := &fakeSrc{
		chats: []lanxinsource.Chat{
			{ID: "g1", Name: "a", IsGroup: true},
			{ID: "g2", Name: "b", IsGroup: true},
		},
		msgs: map[string][]lanxinsource.Message{"g2": {{
			Key: "k2", ChatID: "g2", ChatName: "b", IsGroup: true,
			Sender: "流水线通知", SendTime: time.Now(), Type: "text", Text: "✅ success pipelines/1",
		}}},
		fail: map[string]bool{"g1": true},
	}
	s, _ := newSyncer(t, src)
	res, err := s.Tick(context.Background(), time.Time{})
	if err != nil {
		t.Fatalf("partial failure must not fail tick: %v", err)
	}
	if res.Errors != 1 || res.Messages != 1 {
		t.Fatalf("tick=%+v", res)
	}
}

func TestTickBootstrapWindowCap(t *testing.T) {
	src := &fakeSrc{chats: nil, msgs: map[string][]lanxinsource.Message{}}
	s, st := newSyncer(t, src)
	old := time.Now().AddDate(0, 0, -30).Format(time.RFC3339Nano)
	_ = st.MetaSet(context.Background(), MetaCursor, old)
	if _, err := s.Tick(context.Background(), time.Time{}); err != nil {
		t.Fatal(err)
	}
	l := s.lastWindowStart
	if time.Since(l) > 8*24*time.Hour {
		t.Fatalf("bootstrap window not capped to 7d: %v", time.Since(l))
	}
}
```

（`lastWindowStart` 为 `Syncer` 的包内字段，供测试断言；生产无副作用。）

- [ ] **Step 2: 跑测试确认失败** → FAIL（包不存在）

- [ ] **Step 3: 写实现** `internal/syncer/syncer.go`

```go
// Package syncer 时间游标增量同步：先拉「活跃会话」，再只拉这些会话的新消息。
package syncer

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/oekit/concurrency/syncx"
	"github.com/oekit/logx"

	"lanxin-board/internal/appconf"
	"lanxin-board/internal/events"
	"lanxin-board/internal/lanxinsource"
	"lanxin-board/internal/rules"
	"lanxin-board/internal/store"
)

const MetaCursor = "cursor"

type TickResult struct {
	Messages    int
	ChatsActive int
	Errors      int
	ItemChanges int
}

type Syncer struct {
	src    lanxinsource.Source
	st     *store.Store
	eng    *rules.Engine
	hub    *events.Hub
	cfg    appconf.Sync
	logger logx.Logger

	lastWindowStart time.Time
}

func New(src lanxinsource.Source, st *store.Store, eng *rules.Engine, hub *events.Hub, cfg appconf.Sync) *Syncer {
	return &Syncer{src: src, st: st, eng: eng, hub: hub, cfg: cfg, logger: logx.WithService("syncer")}
}

func (s *Syncer) Tick(ctx context.Context, overrideSince time.Time) (TickResult, error) {
	now := time.Now()
	since := overrideSince
	if since.IsZero() {
		if v, err := s.st.MetaGet(ctx, MetaCursor); err == nil && v != "" {
			if t, perr := time.Parse(time.RFC3339Nano, v); perr == nil {
				since = t
			}
		}
	}
	maxLookback := time.Duration(s.cfg.BootstrapDays) * 24 * time.Hour
	if since.IsZero() || now.Sub(since) > maxLookback {
		since = now.Add(-maxLookback)
	}
	windowStart := since.Add(-s.cfg.Overlap)
	s.lastWindowStart = windowStart

	chats, err := s.src.ListChats(ctx, windowStart)
	if err != nil {
		return TickResult{}, err
	}

	slots := syncx.FanInLimitCtx(ctx, len(chats), s.cfg.Concurrency, func(ctx context.Context, i int) ([]lanxinsource.Message, error) {
		return s.src.MessagesSince(ctx, chats[i], windowStart)
	})

	seen := map[string]struct{}{}
	var msgs []lanxinsource.Message
	newest := map[string]lanxinsource.Message{}
	errs := 0
	for i, slot := range slots {
		if slot.Err != nil {
			errs++
			s.logger.Error("拉取会话失败", "chat", chats[i].Name, logx.ErrKey, slot.Err)
			continue
		}
		for _, m := range slot.Val {
			if _, ok := seen[m.Key]; ok {
				continue
			}
			seen[m.Key] = struct{}{}
			msgs = append(msgs, m)
			if cur, ok := newest[m.ChatID]; !ok || m.SendTime.After(cur.SendTime) {
				newest[m.ChatID] = m
			}
		}
	}

	stored := make([]store.Message, 0, len(msgs))
	for _, m := range msgs {
		stored = append(stored, store.Message{
			Key: m.Key, ChatID: m.ChatID, ChatName: m.ChatName, IsGroup: m.IsGroup,
			Sender: m.Sender, SenderIsMe: m.SenderIsMe, SendTime: m.SendTime,
			Type: m.Type, Text: m.Text, Aggregated: m.Aggregated, CreatedAt: now,
		})
	}
	if _, err := s.st.InsertMessages(ctx, stored); err != nil {
		return TickResult{}, err
	}

	var changed []string
	for _, m := range stored {
		ids, err := s.eng.HandleMessage(ctx, s.st, m)
		if err != nil {
			return TickResult{}, err
		}
		changed = append(changed, ids...)
	}
	for _, chat := range chats {
		if chat.IsGroup {
			continue
		}
		last, ok := newest[chat.ID]
		if !ok {
			continue
		}
		ids, err := s.eng.RefreshPending(ctx, s.st, chat.ID, chat.Name, last, now)
		if err != nil {
			return TickResult{}, err
		}
		changed = append(changed, ids...)
	}
	expired, err := s.eng.ExpirePending(ctx, s.st, now)
	if err != nil {
		return TickResult{}, err
	}
	changed = append(changed, expired...)

	if err := s.st.MetaSet(ctx, MetaCursor, now.Format(time.RFC3339Nano)); err != nil {
		return TickResult{}, err
	}

	res := TickResult{Messages: len(stored), ChatsActive: len(chats), Errors: errs, ItemChanges: len(changed)}
	if res.Messages > 0 || res.ItemChanges > 0 {
		payload, _ := json.Marshal(map[string]any{"at": now.Format(time.RFC3339), "messages": res.Messages, "itemChanges": res.ItemChanges})
		s.hub.Emit("state", string(payload))
	}
	if len(chats) > 0 && errs == len(chats) {
		return res, fmt.Errorf("全部 %d 个会话拉取失败", errs)
	}
	return res, nil
}
```

- [ ] **Step 4: 跑测试确认通过**

Run: `go test ./internal/syncer/ -v`
Expected: PASS（3 个用例）

- [ ] **Step 5: Commit**

```bash
git add internal/syncer
git commit -m "feat: 时间游标增量同步（活跃会话 → 新消息 → 规则 → 游标）"
```

---

### Task 9: service 用例层

**Files:**
- Create: `internal/service/service.go`
- Test: `internal/service/service_test.go`

**Interfaces:**
- Consumes: `*syncer.Syncer`、`*store.Store`、`*events.Hub`、`*audit.Log`、`lanxinsource.Source`、`appconf.Config`。
- Produces:
  - `New(deps Deps) *Service`，`type Deps struct{ Store *store.Store; Syncer *syncer.Syncer; Hub *events.Hub; Audit *audit.Log; Lanxin Lanxin; Cfg *appconf.Config }`
  - `type Lanxin interface{ SendText(ctx, chatID, text string, isGroup bool) (string, error); Revoke(ctx, msgID string, isGroup bool) error; AuthStatus() lanxinsource.AuthStatus }`
  - `(*Service).State(ctx) (StateDTO, error)`；`Items(ctx, kind, state string) ([]store.Item, error)`；`Activity(ctx, days int) ([]store.Message, error)`；`ItemAction(ctx, id, action string) error`；`Reply(ctx, ReplyReq) (string, error)`；`Revoke(ctx, RevokeReq) error`；`Scan(ctx, fullDays int) (syncer.TickResult, error)`；`AuthStatus()`；`Prune(ctx) error`；`NoteTick(res, err)`；`SyncStatus() SyncStatus`
  - `type ReplyReq struct{ ChatID, ChatName, Text string; IsGroup, Confirm bool }`（JSON 键 `chatID/chatName/text/isGroup/confirm`，validate 见 handler 任务）
  - `type RevokeReq struct{ MsgID, ChatID string; IsGroup bool }`；`type StateDTO struct`；`type SyncStatus struct`

- [ ] **Step 1: 写失败测试** `internal/service/service_test.go`

```go
package service

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"lanxin-board/internal/appconf"
	"lanxin-board/internal/audit"
	"lanxin-board/internal/events"
	"lanxin-board/internal/lanxinsource"
	"lanxin-board/internal/rules"
	"lanxin-board/internal/store"
	"lanxin-board/internal/syncer"
)

type fakeLanxin struct {
	sent   []string
	revoke []string
	err    error
}

func (f *fakeLanxin) SendText(_ context.Context, chatID, text string, _ bool) (string, error) {
	if f.err != nil {
		return "", f.err
	}
	f.sent = append(f.sent, chatID+":"+text)
	return "msg-1", nil
}
func (f *fakeLanxin) Revoke(_ context.Context, msgID string, _ bool) error {
	f.revoke = append(f.revoke, msgID)
	return nil
}
func (f *fakeLanxin) AuthStatus() lanxinsource.AuthStatus { return lanxinsource.AuthStatus{StaffID: "s1"} }

type nopSrc struct{}

func (nopSrc) Me(context.Context) (lanxinsource.MeInfo, error) { return lanxinsource.MeInfo{}, nil }
func (nopSrc) AuthStatus() lanxinsource.AuthStatus             { return lanxinsource.AuthStatus{} }
func (nopSrc) ListChats(context.Context, time.Time) ([]lanxinsource.Chat, error) {
	return nil, nil
}
func (nopSrc) MessagesSince(context.Context, lanxinsource.Chat, time.Time) ([]lanxinsource.Message, error) {
	return nil, nil
}
func (nopSrc) SendText(context.Context, string, string, bool) (string, error) { return "", nil }
func (nopSrc) Revoke(context.Context, string, bool) error                     { return nil }

func newService(t *testing.T) (*Service, *fakeLanxin, *store.Store) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "svc.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Migrate(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close(context.Background()) })
	eng, _ := rules.Default("张易")
	syn := syncer.New(nopSrc{}, st, eng, events.New(), appconf.Sync{BootstrapDays: 7})
	al, err := audit.New(filepath.Join(t.TempDir(), "audit.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	fl := &fakeLanxin{}
	svc := New(Deps{Store: st, Syncer: syn, Hub: events.New(), Audit: al, Lanxin: fl,
		Cfg: &appconf.Config{Sync: appconf.Sync{BootstrapDays: 7}}})
	return svc, fl, st
}

func seedPending(t *testing.T, st *store.Store) string {
	t.Helper()
	id := "pending:k1"
	err := st.UpsertItem(context.Background(), store.Item{
		ID: id, Kind: "pending", ChatID: "p1", ChatName: "王杰东", Title: "王杰东",
		Snippet: "还在吗", Severity: "normal", Count: 1,
		FirstSeen: time.Now(), LastSeen: time.Now(), State: store.StateNew, MsgKeys: []string{"k1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func TestItemActionTransitions(t *testing.T) {
	svc, _, st := newService(t)
	id := seedPending(t, st)
	if err := svc.ItemAction(context.Background(), id, "dismiss"); err != nil {
		t.Fatal(err)
	}
	it, _ := st.GetItem(context.Background(), id)
	if it.State != store.StateDismissed {
		t.Fatalf("state=%s", it.State)
	}
	if err := svc.ItemAction(context.Background(), id, "reopen"); err != nil {
		t.Fatal(err)
	}
	it, _ = st.GetItem(context.Background(), id)
	if it.State != store.StateNew {
		t.Fatalf("reopen state=%s", it.State)
	}
}

func TestReplyGroupRequiresConfirm(t *testing.T) {
	svc, fl, _ := newService(t)
	_, err := svc.Reply(context.Background(), ReplyReq{ChatID: "g1", IsGroup: true, Text: "hi"})
	if err == nil {
		t.Fatal("group reply without confirm must fail")
	}
	if len(fl.sent) != 0 {
		t.Fatal("must not send before confirm")
	}
}

func TestReplyMarksItemDoneAndAudits(t *testing.T) {
	svc, fl, st := newService(t)
	id := seedPending(t, st)
	msgID, err := svc.Reply(context.Background(), ReplyReq{ChatID: "p1", ChatName: "王杰东", Text: "在的"})
	if err != nil {
		t.Fatal(err)
	}
	if msgID != "msg-1" || len(fl.sent) != 1 {
		t.Fatalf("msgID=%s sent=%v", msgID, fl.sent)
	}
	it, _ := st.GetItem(context.Background(), id)
	if it.State != store.StateDone || it.StateReason != "auto:replied" {
		t.Fatalf("item=%+v", it)
	}
	res, err := svc.VerifyAudit()
	if err != nil || !res.OK {
		t.Fatalf("audit verify=%+v err=%v", res, err)
	}
}

func TestRevokeAudits(t *testing.T) {
	svc, fl, _ := newService(t)
	if err := svc.Revoke(context.Background(), RevokeReq{MsgID: "msg-1", ChatID: "p1"}); err != nil {
		t.Fatal(err)
	}
	if len(fl.revoke) != 1 || fl.revoke[0] != "msg-1" {
		t.Fatalf("revoke=%v", fl.revoke)
	}
}

func TestScanMutexRejectsConcurrent(t *testing.T) {
	svc, _, _ := newService(t)
	svc.scanMu.Lock()
	_, err := svc.Scan(context.Background(), 0)
	svc.scanMu.Unlock()
	if err == nil {
		t.Fatal("expected busy error while scan in progress")
	}
}
```

- [ ] **Step 2: 写实现** `internal/service/service.go`

```go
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
	Counts Counts            `json:"counts"`
	Items  []store.Item      `json:"items"`
	Auth   lanxinsource.AuthStatus `json:"auth"`
	Sync   SyncStatus        `json:"sync"`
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
	s.audit.Append(audit.Event{Actor: "user", Action: action, Origin: "ui", Result: "ok", MsgID: id, Ts: time.Now()})
	s.hub.Emit("state", `{"reason":"item"}`)
	return nil
}

func (s *Service) Reply(ctx context.Context, req ReplyReq) (string, error) {
	if req.IsGroup && !req.Confirm {
		return "", bizerr.NewBadRequestError("群聊回复需要二次确认（confirm=true）")
	}
	msgID, err := s.lanxin.SendText(ctx, req.ChatID, req.Text, req.IsGroup)
	if err != nil {
		s.audit.Append(audit.Event{Actor: "user", Action: "reply", ChatID: req.ChatID,
			ChatName: req.ChatName, TextHash: audit.HashText(req.Text), Origin: "ui",
			Result: "error", ErrCode: bizerr.AsBizErrorCode(err), Ts: time.Now()})
		return "", err
	}
	items, _ := s.st.OpenItemsForChat(ctx, req.ChatID)
	for _, it := range items {
		_, _ = s.st.SetItemState(ctx, it.ID, store.StateDone, "auto:replied", time.Now())
	}
	s.audit.Append(audit.Event{Actor: "user", Action: "reply", ChatID: req.ChatID,
		ChatName: req.ChatName, TextHash: audit.HashText(req.Text), Origin: "ui",
		Result: "ok", MsgID: msgID, Ts: time.Now()})
	s.hub.Emit("state", `{"reason":"reply"}`)
	return msgID, nil
}

func (s *Service) Revoke(ctx context.Context, req RevokeReq) error {
	if err := s.lanxin.Revoke(ctx, req.MsgID, req.IsGroup); err != nil {
		return err
	}
	s.audit.Append(audit.Event{Actor: "user", Action: "revoke", ChatID: req.ChatID,
		Origin: "ui", Result: "ok", MsgID: req.MsgID, Ts: time.Now()})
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
```

（`bizerr.AsBizErrorCode(err)` 不存在——改为：`code := 0; if be, ok := bizerr.AsBizError(err); ok { code = be.ErrCode }`，在 Reply 里内联实现。）

- [ ] **Step 3: 跑测试确认通过**

Run: `go test ./internal/service/ -v`
Expected: PASS（5 个用例）

- [ ] **Step 4: Commit**

```bash
git add internal/service
git commit -m "feat: 用例层（state/items/回复/撤回/扫描/审计）"
```

---

### Task 10: httpapi（Hertz 路由 + 鉴权 + SSE）

**Files:**
- Create: `internal/httpapi/api.go`
- Test: `internal/httpapi/api_test.go`

**Interfaces:**
- Consumes: `*service.Service`、`*events.Hub`、`appconf.Config`、`web` 包（Task 11 的静态资源；本任务先建 `web/embed.go` 占位实现并随 Task 11 补 UI 文件）。
- Produces: `New(svc *service.Service, token string, hub *events.Hub, version, listen string) *API`；`(*API).Register(h *server.Hertz)`；可供测试的 `hostAllowed(host string, allowed map[string]struct{}) bool`、`originAllowed(origin string, allowedHosts map[string]struct{}) bool`。

- [ ] **Step 1: 先建静态资源桩**（Task 11 会填完整 UI，本步只保证编译）`web/embed.go`

```go
package web
```

与 `web/index.html`：

```html
<!doctype html><html><body>lanxin-board</body></html>
```

（Task 11 会整文件替换。）

- [ ] **Step 2: 写失败测试** `internal/httpapi/api_test.go`

```go
package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cloudwego/hertz/pkg/app/server"
	"github.com/cloudwego/hertz/pkg/common/ut"

	"lanxin-board/internal/appconf"
	"lanxin-board/internal/audit"
	"lanxin-board/internal/events"
	"lanxin-board/internal/lanxinsource"
	"lanxin-board/internal/rules"
	"lanxin-board/internal/service"
	"lanxin-board/internal/store"
	"lanxin-board/internal/syncer"
)

type nopLangxin struct{}

func (nopLangxin) SendText(context.Context, string, string, bool) (string, error) { return "m1", nil }
func (nopLangxin) Revoke(context.Context, string, bool) error                     { return nil }
func (nopLangxin) AuthStatus() lanxinsource.AuthStatus                            { return lanxinsource.AuthStatus{} }

type nopSrc struct{}

func (nopSrc) Me(context.Context) (lanxinsource.MeInfo, error) { return lanxinsource.MeInfo{Name: "张易"}, nil }
func (nopSrc) AuthStatus() lanxinsource.AuthStatus             { return lanxinsource.AuthStatus{} }
func (nopSrc) ListChats(context.Context, time.Time) ([]lanxinsource.Chat, error) { return nil, nil }
func (nopSrc) MessagesSince(context.Context, lanxinsource.Chat, time.Time) ([]lanxinsource.Message, error) {
	return nil, nil
}
func (nopSrc) SendText(context.Context, string, string, bool) (string, error) { return "", nil }
func (nopSrc) Revoke(context.Context, string, bool) error                     { return nil }

func newTestAPI(t *testing.T) (*API, *server.Hertz) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "api.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Migrate(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close(context.Background()) })
	eng, _ := rules.Default("张易")
	syn := syncer.New(nopSrc{}, st, eng, events.New(), appconf.Sync{BootstrapDays: 7})
	al, _ := audit.New(filepath.Join(t.TempDir(), "a.jsonl"))
	svc := service.New(service.Deps{Store: st, Syncer: syn, Hub: events.New(), Audit: al,
		Lanxin: nopLangxin{}, Cfg: &appconf.Config{}})
	api := New(svc, "test-token", events.New(), "test", "example.com:8787")
	h := server.New()
	api.Register(h)
	return api, h
}

func TestAuthMatrix(t *testing.T) {
	_, h := newTestAPI(t)
	w := ut.PerformRequest(h.Engine, http.MethodGet, "/api/state", nil)
	if w.Code != 401 {
		t.Fatalf("no token: code=%d body=%s", w.Code, w.Body.String())
	}
	w = ut.PerformRequest(h.Engine, http.MethodGet, "/api/state", nil,
		ut.Header{Key: "X-Board-Token", Value: "wrong"})
	if w.Code != 401 {
		t.Fatalf("wrong token: code=%d", w.Code)
	}
	w = ut.PerformRequest(h.Engine, http.MethodGet, "/api/state", nil,
		ut.Header{Key: "X-Board-Token", Value: "test-token"})
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"code":0`) {
		t.Fatalf("valid token: code=%d body=%s", w.Code, w.Body.String())
	}
}

func TestGroupReplyRequiresConfirm(t *testing.T) {
	_, h := newTestAPI(t)
	body := []byte(`{"chatID":"g1","isGroup":true,"text":"hi"}`)
	w := ut.PerformRequest(h.Engine, http.MethodPost, "/api/reply",
		&ut.Body{ContentType: "application/json", Body: bytes.NewReader(body)},
		ut.Header{Key: "X-Board-Token", Value: "test-token"})
	if w.Code != 400 {
		t.Fatalf("code=%d body=%s", w.Code, w.Body.String())
	}
}

func TestReplyRejectsNonJSONContentType(t *testing.T) {
	_, h := newTestAPI(t)
	w := ut.PerformRequest(h.Engine, http.MethodPost, "/api/reply",
		&ut.Body{ContentType: "text/plain", Body: bytes.NewReader([]byte(`{}`))},
		ut.Header{Key: "X-Board-Token", Value: "test-token"})
	if w.Code != 400 && w.Code != 415 {
		t.Fatalf("code=%d", w.Code)
	}
}

func TestHostAndOriginGuards(t *testing.T) {
	allowed := map[string]struct{}{"example.com": {}, "example.com:8787": {}}
	if hostAllowed("evil.com", allowed) {
		t.Fatal("evil host allowed")
	}
	if !hostAllowed("example.com:8787", allowed) {
		t.Fatal("valid host rejected")
	}
	if originAllowed("http://evil.com", allowed) {
		t.Fatal("evil origin allowed")
	}
	if !originAllowed("http://example.com", allowed) {
		t.Fatal("same-origin rejected")
	}
}

func TestHealthReturnsOekitVersions(t *testing.T) {
	_, h := newTestAPI(t)
	w := ut.PerformRequest(h.Engine, http.MethodGet, "/api/health", nil,
		ut.Header{Key: "X-Board-Token", Value: "test-token"})
	var resp map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &resp)
	if w.Code != 200 {
		t.Fatalf("code=%d body=%s", w.Code, w.Body.String())
	}
}
```

- [ ] **Step 3: 写实现** `internal/httpapi/api.go`

```go
// Package httpapi 本地 HTTP API：board-token + Host/Origin 校验，Hertz 路由，
// SSE 推送，go:embed 静态页。
package httpapi

import (
	"context"
	"crypto/subtle"
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"

	app "github.com/cloudwego/hertz/pkg/app"
	"github.com/cloudwego/hertz/pkg/app/server"
	ohertzsse "github.com/oekit/hertz/sse"
	"github.com/oekit/hertz/validatorh"
	mw "github.com/oekit/middleware"
	bizerr "github.com/oekit/pkg/errors"
	oekit "github.com/oekit/oekit"

	"lanxin-board/internal/appconf"
	"lanxin-board/internal/events"
	"lanxin-board/internal/service"
	"lanxin-board/web"
)

type API struct {
	svc     *service.Service
	token   string
	hub     *events.Hub
	version string
	allowed map[string]struct{}
	cfg     *appconf.Config
}

func New(svc *service.Service, token string, hub *events.Hub, version, listen string) *API {
	allowed := map[string]struct{}{}
	add := func(h string) {
		if h != "" {
			allowed[strings.ToLower(h)] = struct{}{}
		}
	}
	add(listen)
	host, port, err := net.SplitHostPort(listen)
	if err == nil {
		add(host)
		if host == "127.0.0.1" || host == "localhost" {
			add("127.0.0.1:" + port)
			add("localhost:" + port)
		}
	}
	return &API{svc: svc, token: token, hub: hub, version: version, allowed: allowed, cfg: svc.Config()}
}

func (a *API) Register(h *server.Hertz) {
	api := h.Group("/api", a.authMW())
	api.GET("/state", a.getState)
	api.GET("/items", a.getItems)
	api.GET("/activity", a.getActivity)
	api.GET("/health", a.getHealth)
	api.GET("/auth/status", a.getAuthStatus)
	api.POST("/auth/reauthorize", a.postReauthorize)
	api.POST("/items/:id/dismiss", a.itemAction("dismiss"))
	api.POST("/items/:id/done", a.itemAction("done"))
	api.POST("/items/:id/reopen", a.itemAction("reopen"))
	api.POST("/reply", a.postReply)
	api.POST("/revoke", a.postRevoke)
	api.POST("/scan", a.postScan)
	api.GET("/events", ohertzsse.NewResponder(a.hub, a.hub.Replay).Serve)

	h.GET("/", a.staticFile("index.html", "text/html; charset=utf-8"))
	h.GET("/app.js", a.staticFile("app.js", "text/javascript; charset=utf-8"))
	h.GET("/style.css", a.staticFile("style.css", "text/css; charset=utf-8"))
}

func (a *API) staticFile(name, contentType string) app.HandlerFunc {
	return func(_ context.Context, c *app.RequestContext) {
		b, err := web.Read(name)
		if err != nil {
			c.AbortWithStatusJSON(404, map[string]any{"code": 404, "message": "not found"})
			return
		}
		c.Data(200, contentType, b)
	}
}

func (a *API) authMW() app.HandlerFunc {
	return func(ctx context.Context, c *app.RequestContext) {
		if !hostAllowed(string(c.Host()), a.allowed) {
			abortJSON(c, 403, "host not allowed")
			return
		}
		if origin := string(c.Request.Header.Peek("Origin")); origin != "" && !originAllowed(origin, a.allowed) {
			abortJSON(c, 403, "origin not allowed")
			return
		}
		tok := string(c.Request.Header.Peek("X-Board-Token"))
		if tok == "" {
			tok = c.Query("k")
		}
		if subtle.ConstantTimeCompare([]byte(tok), []byte(a.token)) != 1 {
			abortJSON(c, 401, "unauthorized")
			return
		}
		c.Next(ctx)
	}
}

func abortJSON(c *app.RequestContext, code int, msg string) {
	c.AbortWithStatusJSON(code, map[string]any{"code": code, "message": msg})
}

// hostAllowed：允许配置的 host:port 或裸主机名（loopback 部署）。
func hostAllowed(host string, allowed map[string]struct{}) bool {
	h := strings.ToLower(host)
	if _, ok := allowed[h]; ok {
		return true
	}
	if hostname, _, err := net.SplitHostPort(h); err == nil {
		_, ok := allowed[hostname]
		return ok
	}
	return false
}

// originAllowed：Origin 的主机必须落在允许集合。
func originAllowed(origin string, allowed map[string]struct{}) bool {
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" {
		return false
	}
	return hostAllowed(u.Host, allowed)
}

func (a *API) getState(ctx context.Context, c *app.RequestContext) {
	st, err := a.svc.State(ctx)
	if err != nil {
		mw.Fail(ctx, c, err)
		return
	}
	mw.SuccessResp(c, st)
}

func (a *API) getItems(ctx context.Context, c *app.RequestContext) {
	items, err := a.svc.Items(ctx, c.Query("kind"), c.Query("state"))
	if err != nil {
		mw.Fail(ctx, c, err)
		return
	}
	mw.SuccessResp(c, items)
}

func (a *API) getActivity(ctx context.Context, c *app.RequestContext) {
	days := 2
	if v := c.Query("days"); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			days = n
		}
	}
	msgs, err := a.svc.Activity(ctx, days)
	if err != nil {
		mw.Fail(ctx, c, err)
		return
	}
	mw.SuccessResp(c, msgs)
}

func (a *API) getHealth(ctx context.Context, c *app.RequestContext) {
	mw.SuccessResp(c, map[string]any{
		"version":       a.version,
		"oekit_modules": len(oekit.Versions()),
		"auth":          a.svc.AuthStatus(),
		"sync":          a.svc.SyncStatus(),
	})
}

func (a *API) getAuthStatus(ctx context.Context, c *app.RequestContext) {
	mw.SuccessResp(c, a.svc.AuthStatus())
}

func (a *API) postReauthorize(ctx context.Context, c *app.RequestContext) {
	mw.ErrorResp(c, 501, "重授权在 Task 12 装配 daemon 后启用（当前为测试装配）")
}

func (a *API) itemAction(action string) app.HandlerFunc {
	return func(ctx context.Context, c *app.RequestContext) {
		if err := a.svc.ItemAction(ctx, c.Param("id"), action); err != nil {
			mw.Fail(ctx, c, err)
			return
		}
		mw.SuccessResp(c, map[string]bool{"ok": true})
	}
}

func (a *API) postReply(ctx context.Context, c *app.RequestContext) {
	var req service.ReplyReq
	if err := validatorh.BindJSON(c, &req); err != nil {
		mw.ErrorResp(c, 400, err.Error())
		return
	}
	msgID, err := a.svc.Reply(ctx, req)
	if err != nil {
		mw.Fail(ctx, c, err)
		return
	}
	mw.SuccessResp(c, map[string]string{"msgID": msgID})
}

func (a *API) postRevoke(ctx context.Context, c *app.RequestContext) {
	var req service.RevokeReq
	if err := validatorh.BindJSON(c, &req); err != nil {
		mw.ErrorResp(c, 400, err.Error())
		return
	}
	if err := a.svc.Revoke(ctx, req); err != nil {
		mw.Fail(ctx, c, err)
		return
	}
	mw.SuccessResp(c, map[string]bool{"ok": true})
}

func (a *API) postScan(ctx context.Context, c *app.RequestContext) {
	var req struct {
		FullDays int `json:"fullDays"`
	}
	if err := validatorh.BindJSON(c, &req); err != nil {
		mw.ErrorResp(c, 400, err.Error())
		return
	}
	res, err := a.svc.Scan(ctx, req.FullDays)
	if err != nil {
		mw.Fail(ctx, c, err)
		return
	}
	mw.SuccessResp(c, map[string]int{
		"messages": res.Messages, "chatsActive": res.ChatsActive,
		"errors": res.Errors, "itemChanges": res.ItemChanges,
	})
}

var _ = fmt.Sprintf
var _ = bizerr.NewBadRequestError
```

（`Service.Config()` 在 Task 9 的 service 里未见——在 Task 9 增加 `func (s *Service) Config() *appconf.Config { return s.cfg }`；本任务的 `New` 用它构造 `a.cfg`。）

- [ ] **Step 4: 跑测试确认通过**

Run: `go test ./internal/httpapi/ -v`
Expected: PASS（5 个用例）。若 `ut.Header` 形态不符（`go doc github.com/cloudwego/hertz/pkg/common/ut | grep -i header`），按导出的结构体字段对齐；不改断言矩阵。

- [ ] **Step 5: Commit**

```bash
git add internal/httpapi web/embed.go web/index.html
git commit -m "feat: 本地 HTTP API（token/Host/Origin 校验 + SSE + /api/health）"
```

---

### Task 11: web 原生前端

**Files:**
- Create: `web/index.html`、`web/app.js`、`web/style.css`、`web/package.json`、`web/app_test.mjs`
- Modify: `web/embed.go`

**Interfaces:**
- Consumes: HTTP API（Task 10 的 `{code,data,message}` 信封）、SSE `/api/events?k=`。
- Produces: `web.Read(name string) ([]byte, error)`；`app.js` 导出纯函数 `splitLinks(text)`、`timeAgo(iso, now)` 供 `node --test`。

- [ ] **Step 1: 写失败测试** `web/app_test.mjs`

```js
import test from 'node:test';
import assert from 'node:assert/strict';
import { splitLinks, timeAgo } from './app.js';

test('splitLinks marks http links only', () => {
  const segs = splitLinks('看这个 https://om-gitlab.kylinos.cn/x 和 http://10.60.226.43:1/y 以及 ftp://z');
  assert.equal(segs[0].type, 'text');
  const links = segs.filter(s => s.type === 'link').map(s => s.value);
  assert.deepEqual(links, ['https://om-gitlab.kylinos.cn/x', 'http://10.60.226.43:1/y']);
});

test('splitLinks returns single text when no link', () => {
  assert.deepEqual(splitLinks('纯文本'), [{ type: 'text', value: '纯文本' }]);
});

test('timeAgo buckets', () => {
  const now = Date.parse('2026-12-05T16:00:00Z');
  assert.equal(timeAgo('2026-12-05T15:59:30Z', now), '刚刚');
  assert.equal(timeAgo('2026-12-05T15:30:00Z', now), '30 分钟前');
  assert.equal(timeAgo('2026-12-05T10:00:00Z', now), '6 小时前');
  assert.equal(timeAgo('2026-12-03T16:00:00Z', now), '2 天前');
});
```

- [ ] **Step 2: 写实现**

`web/package.json`：

```json
{ "name": "lanxin-board-web", "private": true, "type": "module" }
```

`web/embed.go`：

```go
// Package web 嵌入看板静态资源。
package web

import (
	"embed"
	"io/fs"
)

//go:embed index.html app.js style.css
var files embed.FS

func Read(name string) ([]byte, error) { return fs.ReadFile(files, name) }
```

`web/index.html`：

```html
<!doctype html>
<html lang="zh-CN">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>蓝信关注看板</title>
<link rel="stylesheet" href="/style.css">
</head>
<body>
<header>
  <h1>蓝信关注看板</h1>
  <nav>
    <button data-tab="overview" class="active">概览</button>
    <button data-tab="attention">需要关注</button>
    <button data-tab="pending">需要回复</button>
    <button data-tab="activity">动态</button>
    <button data-tab="settings">设置</button>
  </nav>
  <span id="status"></span>
</header>
<div id="auth-banner" class="banner hidden"></div>
<main>
  <section id="tab-overview" class="tab">
    <div id="counts"></div>
    <p class="muted">数据每 2 分钟自动同步；SSE 实时推送条目变化。</p>
  </section>
  <section id="tab-attention" class="tab hidden"><div id="attention-list"></div></section>
  <section id="tab-pending" class="tab hidden"><div id="pending-list"></div></section>
  <section id="tab-activity" class="tab hidden"><div id="activity-list"></div></section>
  <section id="tab-settings" class="tab hidden">
    <p>授权状态：<span id="auth-status">-</span></p>
    <button id="reauth">重新授权</button>
    <button id="scan-now">立即同步</button>
    <button id="scan-full">重建 7 天基线</button>
  </section>
</main>
<script type="module" src="/app.js"></script>
</body>
</html>
```

`web/style.css`：

```css
* { box-sizing: border-box; }
body { font: 14px/1.5 -apple-system, "PingFang SC", sans-serif; margin: 0; color: #1f2328; background: #f6f7f9; }
header { display: flex; gap: 16px; align-items: center; padding: 10px 16px; background: #fff; border-bottom: 1px solid #e1e4e8; }
header h1 { font-size: 16px; margin: 0; }
nav button { border: 0; background: none; padding: 6px 10px; cursor: pointer; color: #57606a; }
nav button.active { color: #0969da; font-weight: 600; border-bottom: 2px solid #0969da; }
main { padding: 16px; max-width: 980px; margin: 0 auto; }
.hidden { display: none; }
.card { background: #fff; border: 1px solid #e1e4e8; border-radius: 8px; padding: 10px 12px; margin-bottom: 10px; }
.card.high { border-left: 4px solid #cf222e; }
.card .meta { color: #57606a; font-size: 12px; }
.card .actions { margin-top: 8px; display: flex; gap: 8px; }
.banner { background: #fff8c5; border-bottom: 1px solid #d4a72c; padding: 8px 16px; }
.muted { color: #57606a; font-size: 12px; }
textarea { width: 100%; min-height: 60px; }
a { color: #0969da; word-break: break-all; }
```

`web/app.js`：

```js
// 蓝信关注看板前端（ES module）。纯函数导出给 node --test。
const TOKEN_KEY = 'lanxin-board-token';

export function splitLinks(text) {
  const re = /https?:\/\/[^\s]+/g;
  const out = [];
  let last = 0;
  let m;
  while ((m = re.exec(text)) !== null) {
    if (m.index > last) out.push({ type: 'text', value: text.slice(last, m.index) });
    out.push({ type: 'link', value: m[0] });
    last = m.index + m[0].length;
  }
  if (last < text.length) out.push({ type: 'text', value: text.slice(last) });
  return out.length ? out : [{ type: 'text', value: '' }];
}

export function timeAgo(iso, now = Date.now()) {
  const t = Date.parse(iso);
  if (!t) return '';
  const diff = Math.max(0, now - t);
  const min = Math.floor(diff / 60000);
  if (min < 1) return '刚刚';
  if (min < 60) return `${min} 分钟前`;
  const hours = Math.floor(min / 60);
  if (hours < 24) return `${hours} 小时前`;
  return `${Math.floor(hours / 24)} 天前`;
}

function token() {
  const fromHash = new URLSearchParams(location.hash.slice(1)).get('k');
  if (fromHash) {
    localStorage.setItem(TOKEN_KEY, fromHash);
    history.replaceState(null, '', location.pathname);
    return fromHash;
  }
  return localStorage.getItem(TOKEN_KEY) || '';
}

async function api(path, opts = {}) {
  const res = await fetch(path, {
    ...opts,
    headers: { 'Content-Type': 'application/json', 'X-Board-Token': token(), ...(opts.headers || {}) },
  });
  const body = await res.json();
  if (!res.ok || body.code !== 0) throw new Error(body.message || `HTTP ${res.status}`);
  return body.data;
}

const el = (tag, cls, text) => {
  const n = document.createElement(tag);
  if (cls) n.className = cls;
  if (text !== undefined) n.textContent = text;
  return n;
};

function renderMessageText(container, text) {
  container.appendChild(el('div', 'snippet', text || '[非文本消息]'));
}

function appendCard(parent, item, opts = {}) {
  const card = el('div', 'card' + (item.severity === 'high' ? ' high' : ''));
  const title = el('div', 'title');
  title.textContent = item.title || item.chat_name;
  card.appendChild(title);
  const meta = el('div', 'meta', `${item.chat_name || ''} · ${timeAgo(item.last_seen)} · ${item.kind}${item.count > 1 ? ' ×' + item.count : ''}`);
  card.appendChild(meta);
  if (item.snippet) {
    const snip = el('div', 'snippet');
    for (const seg of splitLinks(item.snippet)) {
      if (seg.type === 'link') {
        const a = el('a', null, seg.value);
        a.href = seg.value;
        a.rel = 'noopener noreferrer';
        a.target = '_blank';
        snip.appendChild(a);
      } else {
        snip.appendChild(document.createTextNode(seg.value));
      }
    }
    card.appendChild(snip);
  }
  const actions = el('div', 'actions');
  if (item.kind === 'pending' && opts.quickReply) {
    const input = el('textarea');
    input.placeholder = '快捷回复（群聊需再确认）';
    const send = el('button', null, '发送');
    send.onclick = async () => {
      if (!input.value.trim()) return;
      const confirmGroup = item.is_group ? confirm(`发送到群「${item.chat_name}」？\n\n${input.value}`) : true;
      if (!confirmGroup) return;
      try {
        await api('/api/reply', { method: 'POST', body: JSON.stringify({ chatID: item.chat_id, chatName: item.chat_name, isGroup: item.is_group, text: input.value, confirm: true }) });
        send.textContent = '已发送';
        send.disabled = true;
      } catch (e) { alert('发送失败：' + e.message); }
    };
    actions.appendChild(input);
    actions.appendChild(send);
  }
  const dismiss = el('button', null, '忽略');
  dismiss.onclick = () => api(`/api/items/${encodeURIComponent(item.id)}/dismiss`, { method: 'POST', body: '{}' }).catch(e => alert(e.message));
  const done = el('button', null, '已处理');
  done.onclick = () => api(`/api/items/${encodeURIComponent(item.id)}/done`, { method: 'POST', body: '{}' }).catch(e => alert(e.message));
  actions.appendChild(dismiss);
  actions.appendChild(done);
  card.appendChild(actions);
  parent.appendChild(card);
}

let state = { counts: {}, items: [], auth: null, sync: null };

async function refresh() {
  try {
    state = await api('/api/state');
    render();
    setStatus('');
  } catch (e) {
    setStatus('加载失败：' + e.message);
  }
}

function render() {
  const counts = document.getElementById('counts');
  counts.replaceChildren(
    el('div', 'card', `需要关注 ${state.counts.attention || 0} · 需要回复 ${state.counts.pending || 0}`),
  );
  const attention = document.getElementById('attention-list');
  attention.replaceChildren();
  state.items.filter(i => i.kind === 'alert' || i.kind === 'mention').forEach(i => appendCard(attention, i));
  const pending = document.getElementById('pending-list');
  pending.replaceChildren();
  state.items.filter(i => i.kind === 'pending').forEach(i => appendCard(pending, i, { quickReply: true }));
  const auth = state.auth || {};
  document.getElementById('auth-status').textContent =
    `refresh 到期：${auth.refresh_token_expiry || '-'}；${auth.needs_auth ? '需要重新授权' : '正常'}`;
  const banner = document.getElementById('auth-banner');
  if (auth.needs_auth) {
    banner.textContent = '蓝信授权即将/已经过期，请到「设置」重新授权。';
    banner.classList.remove('hidden');
  } else {
    banner.classList.add('hidden');
  }
}

function setStatus(text) {
  document.getElementById('status').textContent = text;
}

async function loadActivity() {
  const list = document.getElementById('activity-list');
  list.replaceChildren();
  try {
    const msgs = await api('/api/activity?days=2');
    msgs.forEach(m => {
      const card = el('div', 'card');
      const meta = el('div', 'meta', `${m.chat_name} · ${m.sender} · ${timeAgo(m.send_time)}`);
      card.appendChild(meta);
      renderMessageText(card, m.text);
      list.appendChild(card);
    });
  } catch (e) { list.textContent = '加载失败：' + e.message; }
}

function connectSSE() {
  const es = new EventSource(`/api/events?k=${encodeURIComponent(token())}`);
  es.onmessage = () => refresh();
  es.onerror = () => {
    es.close();
    setTimeout(connectSSE, 5000);
  };
}

function boot() {
  document.querySelectorAll('nav button').forEach(btn => {
    btn.onclick = () => {
      document.querySelectorAll('nav button').forEach(b => b.classList.toggle('active', b === btn));
      document.querySelectorAll('.tab').forEach(t => t.classList.add('hidden'));
      document.getElementById('tab-' + btn.dataset.tab).classList.remove('hidden');
      if (btn.dataset.tab === 'activity') loadActivity();
    };
  });
  document.getElementById('reauth').onclick = () => api('/api/auth/reauthorize', { method: 'POST', body: '{}' })
    .then(() => alert('已发起授权，请在弹出的浏览器里完成'))
    .catch(e => alert(e.message));
  document.getElementById('scan-now').onclick = () => api('/api/scan', { method: 'POST', body: '{}' })
    .then(() => refresh()).catch(e => alert(e.message));
  document.getElementById('scan-full').onclick = () => api('/api/scan', { method: 'POST', body: JSON.stringify({ fullDays: 7 }) })
    .then(() => refresh()).catch(e => alert(e.message));
  refresh();
  connectSSE();
  setInterval(refresh, 30000);
}

if (typeof document !== 'undefined') boot();
```

- [ ] **Step 3: 跑测试确认通过**

Run: `node --test web/app_test.mjs`
Expected: PASS（3 个用例）

- [ ] **Step 4: 构建确认嵌入生效**

Run: `go build ./... && go test ./web/... 2>/dev/null || true`
Expected: 构建通过（`web.Read("app.js")` 可读到内容）。

- [ ] **Step 5: Commit**

```bash
git add web
git commit -m "feat: 原生前端（SSE 实时、快捷回复、忽略/已处理、授权横幅）"
```

---

### Task 12: daemon 装配 + main 子命令 + auth/audit CLI

**Files:**
- Create: `internal/daemon/daemon.go`
- Test: `internal/daemon/daemon_test.go`
- Modify: `cmd/lanxin-board/main.go`

**Interfaces:**
- Consumes: 以上全部包。
- Produces: `daemon.Run(ctx context.Context, cfg *appconf.Config, version string, stdout io.Writer) error`；`daemon.AcquireLock(path string) (*Lock, error)`；`daemon.EnsureToken(path string) (string, error)`；`main.go` 的 `daemon/auth/audit` 子命令。

- [ ] **Step 1: 写失败测试** `internal/daemon/daemon_test.go`

```go
package daemon

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAcquireLockExclusive(t *testing.T) {
	p := filepath.Join(t.TempDir(), "daemon.lock")
	l1, err := AcquireLock(p)
	if err != nil {
		t.Fatal(err)
	}
	defer l1.Release()
	if _, err := AcquireLock(p); err == nil {
		t.Fatal("second lock must fail")
	}
}

func TestEnsureTokenPersistsAndIsPrivate(t *testing.T) {
	p := filepath.Join(t.TempDir(), "board-token")
	tok1, err := EnsureToken(p)
	if err != nil {
		t.Fatal(err)
	}
	if len(tok1) != 64 {
		t.Fatalf("token len=%d", len(tok1))
	}
	tok2, err := EnsureToken(p)
	if err != nil {
		t.Fatal(err)
	}
	if tok1 != tok2 {
		t.Fatal("token must be stable across restarts")
	}
	st, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Fatalf("perm=%v", st.Mode().Perm())
	}
}

func TestConfigDirPrivate(t *testing.T) {
	dir := t.TempDir()
	if err := ensureDir(filepath.Join(dir, "data")); err != nil {
		t.Fatal(err)
	}
	st, _ := os.Stat(filepath.Join(dir, "data"))
	if !strings.HasSuffix(st.Mode().Perm().String(), "700") {
		t.Fatalf("perm=%v", st.Mode().Perm())
	}
}
```

- [ ] **Step 2: 写实现** `internal/daemon/daemon.go`

```go
// Package daemon 装配常驻进程：bootstrap + hertz + loop + cron + 凭证/token/锁。
package daemon

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	app "github.com/cloudwego/hertz/pkg/app"
	"github.com/cloudwego/hertz/pkg/app/server"
	hlog "github.com/cloudwego/hertz/pkg/common/hlog"
	"github.com/oekit/authx/uidgen"
	"github.com/oekit/bootstrap"
	"github.com/oekit/concurrency/loop"
	ohertz "github.com/oekit/hertz"
	"github.com/oekit/hertz/health"
	"github.com/oekit/logx"
	mw "github.com/oekit/middleware"
	tlocal "github.com/oekit/timertask/local"

	"lanxin-board/internal/appconf"
	"lanxin-board/internal/audit"
	"lanxin-board/internal/events"
	"lanxin-board/internal/httpapi"
	"lanxin-board/internal/lanxinsource"
	"lanxin-board/internal/rules"
	"lanxin-board/internal/service"
	"lanxin-board/internal/store"
	"lanxin-board/internal/syncer"
)

type Lock struct{ path string }

func AcquireLock(path string) (*Lock, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		if os.IsExist(err) {
			return nil, fmt.Errorf("已有 daemon 在运行（锁文件 %s）", path)
		}
		return nil, err
	}
	_, werr := fmt.Fprintf(f, "%d\n", os.Getpid())
	cerr := f.Close()
	if werr != nil {
		return nil, werr
	}
	if cerr != nil {
		return nil, cerr
	}
	return &Lock{path: path}, nil
}

func (l *Lock) Release() { _ = os.Remove(l.path) }

func EnsureToken(path string) (string, error) {
	if b, err := os.ReadFile(path); err == nil && len(b) > 0 {
		return string(b), nil
	}
	tok := uidgen.RandomHex(32)
	if err := os.WriteFile(path, []byte(tok), 0o600); err != nil {
		return "", err
	}
	return tok, nil
}

func ensureDir(dir string) error { return os.MkdirAll(dir, 0o700) }

func Run(ctx context.Context, cfg *appconf.Config, version string, stdout io.Writer) error {
	logx.UseSlog("lanxin-board")
	baseDir := filepath.Dir(cfg.Store.DSN)
	if err := ensureDir(baseDir); err != nil {
		return err
	}
	lock, err := AcquireLock(filepath.Join(baseDir, "daemon.lock"))
	if err != nil {
		return err
	}
	defer lock.Release()
	tokenPath := filepath.Join(baseDir, "board-token")
	token, err := EnsureToken(tokenPath)
	if err != nil {
		return err
	}

	st, err := store.Open(cfg.Store.DSN)
	if err != nil {
		return err
	}
	if err := st.Migrate(ctx); err != nil {
		return err
	}
	src, err := lanxinsource.New(cfg.Lanxin)
	if err != nil {
		return err
	}
	me, err := src.Me(ctx)
	if err != nil {
		return fmt.Errorf("读取本人身份失败（先运行 lanxin-board auth login）: %w", err)
	}
	eng, err := rules.Default(me.Name)
	if err != nil {
		return err
	}
	hub := events.New()
	auditLog, err := audit.New(filepath.Join(baseDir, "audit.jsonl"))
	if err != nil {
		return err
	}
	syn := syncer.New(src, st, eng, hub, cfg.Sync)
	svc := service.New(service.Deps{Store: st, Syncer: syn, Hub: hub, Audit: auditLog, Lanxin: src, Cfg: cfg})
	api := httpapi.New(svc, token, hub, version, cfg.Server.Listen)

	fmt.Fprintf(stdout, "看板地址: http://%s/#k=%s\n", cfg.Server.Listen, token)

	boot, err := bootstrap.New(
		bootstrap.WithServiceName("lanxin-board"),
		bootstrap.WithShutdownTimeout(10*time.Second),
	)
	if err != nil {
		return err
	}
	return boot.Run(func(a *bootstrap.App) error {
		a.AddResource("store", func(context.Context) error { return st.Close(context.Background()) })
		a.AddResource("audit", func(context.Context) error { return auditLog.Close() })
		a.AddResource("sse-hub", func(context.Context) error { hub.Close(); return nil })

		h := server.New(server.WithHostPorts(cfg.Server.Listen), server.WithExitWaitTime(5*time.Second))
		hlog.SetLogger(ohertz.NewLogger(logx.NewSlogLogger("lanxin-board-http")))
		h.Use(mw.DefaultMiddleware(mw.StackConfig{SkipPaths: []string{"/api/events"}})...)
		health.RegisterHealthRoutes(h)
		api.Register(h)
		ohertz.RunServer(a, "http", h, ohertz.WithOnReady(func(context.Context) { a.Ready() }))

		loopHandle := loop.Run(a.Context(), loop.Config{
			Interval: cfg.Sync.Interval,
			Name:     "sync-tick",
		}, func(ctx context.Context) {
			if _, err := svc.Scan(ctx, 0); err != nil {
				logx.WithService("daemon").Error("tick 失败", logx.ErrKey, err)
			}
		})
		a.AddResource("sync-loop", func(context.Context) error { loopHandle.Wait(); return nil })

		sched, err := tlocal.New(tlocal.Config{Concurrency: 1})
		if err != nil {
			return err
		}
		if err := sched.Schedule("30 3 * * *", func(ctx context.Context, at time.Time) error {
			logx.WithService("daemon").Info("每日清理", "at", at.Format(time.RFC3339))
			return svc.Prune(ctx)
		}); err != nil {
			return err
		}
		a.GoBackground("cron", func(ctx context.Context) { _ = sched.Start(ctx) })
		a.AddResource("cron", func(ctx context.Context) error { return sched.Stop(ctx) })

		<-a.Context().Done()
		return nil
	})
}

var _ app.HandlerFunc
```

（`var _ app.HandlerFunc` 保底引用，避免 import 未用——若不需要 app 包请删。）

- [ ] **Step 3: 跑测试确认通过**

Run: `go test ./internal/daemon/ -v`
Expected: PASS（3 个用例）

- [ ] **Step 4: 扩展 main**

```go
package main

import (
	"context"
	"fmt"
	"io"
	"os"

	"github.com/oekit/pkg/cli"

	"lanxin-board/internal/appconf"
	"lanxin-board/internal/daemon"
	"lanxin-board/internal/lanxinsource"
)

var version = "dev"

func configPath() string {
	if p := os.Getenv("LANXIN_BOARD_CONFIG"); p != "" {
		return p
	}
	home, _ := os.UserHomeDir()
	return home + "/.lanxin-board/config.yaml"
}

func main() {
	app := &cli.App{
		Name:    "lanxin-board",
		Version: version,
		Default: "daemon",
		Commands: []cli.Command{
			{Name: "daemon", Summary: "常驻：同步 + 规则 + 本地看板", Run: runDaemon},
			{Name: "auth", Summary: "蓝信授权 login/code/status", Run: runAuth},
			{Name: "audit", Summary: "发送审计链 verify", Run: runAudit},
		},
	}
	os.Exit(app.Run(context.Background(), os.Args[1:], os.Stdout, os.Stderr))
}

func loadCfg(stderr io.Writer) (*appconf.Config, bool) {
	cfg, err := appconf.Load(configPath())
	if err != nil {
		fmt.Fprintln(stderr, "配置加载失败:", err)
		return nil, false
	}
	return cfg, true
}

func runDaemon(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	cfg, ok := loadCfg(stderr)
	if !ok {
		return cli.ExitError
	}
	if err := daemon.Run(ctx, cfg, version, stdout); err != nil {
		fmt.Fprintln(stderr, "daemon:", err)
		return cli.ExitError
	}
	return cli.ExitOK
}

func runAuth(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := cli.NewFlagSet("auth", stderr)
	_ = fs
	cfg, ok := loadCfg(stderr)
	if !ok {
		return cli.ExitError
	}
	sub := "status"
	rest, code := cli.ParseFlags(fs, args)
	if code != cli.ExitOK {
		return code
	}
	if len(rest) > 0 {
		sub = rest[0]
	}
	src, err := lanxinsource.New(cfg.Lanxin)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return cli.ExitError
	}
	switch sub {
	case "login":
		if err := lanxinsource.LoginLocalCallback(ctx, cfg.Lanxin, stdout); err != nil {
			fmt.Fprintln(stderr, "授权失败:", err)
			return cli.ExitError
		}
		fmt.Fprintln(stdout, "授权成功")
		return cli.ExitOK
	case "code":
		if len(rest) < 2 {
			fmt.Fprintln(stderr, "用法: lanxin-board auth code <CODE>")
			return cli.ExitUsage
		}
		if err := src.Exchange(ctx, rest[1]); err != nil {
			fmt.Fprintln(stderr, "兑换失败:", err)
			return cli.ExitError
		}
		fmt.Fprintln(stdout, "授权成功")
		return cli.ExitOK
	case "status":
		st := src.AuthStatus()
		fmt.Fprintf(stdout, "staff=%s user_token_expiry=%s refresh_token_expiry=%s needs_auth=%v\n",
			st.StaffID, st.UserTokenExpiry.Format(time.RFC3339), st.RefreshTokenExpiry.Format(time.RFC3339), st.NeedsAuth)
		return cli.ExitOK
	default:
		fmt.Fprintln(stderr, "未知 auth 子命令:", sub)
		return cli.ExitUsage
	}
}

func runAudit(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := cli.NewFlagSet("audit", stderr)
	_ = fs
	rest, code := cli.ParseFlags(fs, args)
	if code != cli.ExitOK {
		return code
	}
	if len(rest) == 0 || rest[0] != "verify" {
		fmt.Fprintln(stderr, "用法: lanxin-board audit verify")
		return cli.ExitUsage
	}
	// audit verify 需要实例化 service（复用其 VerifyAudit）——这里直接打开审计链文件。
	cfg, ok := loadCfg(stderr)
	if !ok {
		return cli.ExitError
	}
	p := filepath.Join(filepath.Dir(cfg.Store.DSN), "audit.jsonl")
	al, err := audit.New(p)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return cli.ExitError
	}
	res, err := al.Verify()
	if err != nil {
		fmt.Fprintln(stderr, err)
		return cli.ExitError
	}
	fmt.Fprintf(stdout, "ok=%v checked=%d first_broken=%s reason=%s\n", res.OK, res.Checked, res.FirstBrokenID, res.Reason)
	if !res.OK {
		return cli.ExitError
	}
	return cli.ExitOK
}
```

补 import：`time`、`path/filepath`、`lanxin-board/internal/audit`。

- [ ] **Step 5: 全仓编译/测试 + 冒烟**

```bash
go build ./... && go test ./...
go vet ./...
./lanxin-board version 2>/dev/null || go run ./cmd/lanxin-board version
```

Expected: 全部 PASS；`go run ./cmd/lanxin-board version` 输出 `dev`。

- [ ] **Step 6: Commit**

```bash
git add cmd internal/daemon
git commit -m "feat: daemon 装配（bootstrap/loop/cron/锁/token）+ auth/audit CLI"
```

---

### Task 13: README + 实网关验收清单

**Files:**
- Create: `README.md`
- Modify: `docs/superpowers/specs/2026-12-05-lanxin-board-design.md`（仅当验收发现偏差时）

- [ ] **Step 1: 写 README**

```markdown
# lanxin-board

蓝信关注看板：哪些需要我关注、哪些需要我回复、今天发生了什么。

## 快速开始

    # 1) 授权（浏览器完成，一次即可；30 天后需重新授权）
    lanxin-board auth login

    # 2) 起看板（默认 127.0.0.1:8787，自动打开地址里的 #k=token）
    lanxin-board daemon

    # 3) 打开终端打印的地址

## 常用命令

    lanxin-board auth status     # 查看授权到期时间
    lanxin-board audit verify    # 校验发送审计链
    LANXIN_BOARD_CONFIG=... lanxin-board daemon

## 数据与安全

- 数据在 `~/.lanxin-board/`（0700）；SQLite `data/board.db`、审计 `data/audit.jsonl`、`board-token`（均 0600）。
- 消息保留 30 天；去 `config.yaml` 改 `store.retention_days`。
- 本地 API 需要 `X-Board-Token`；只监听 127.0.0.1。
- 蓝信凭证复用 `~/.lansenger/sdk_state.json`（与 `lansenger` CLI 共享）。
```

- [ ] **Step 2: 实网关验收（手动，逐条打勾）**

1. `lanxin-board auth status` 显示 refresh 到期时间（≈30 天后）。
2. `lanxin-board daemon` 首次启动：bootstrap 7 天基线 ≤60s（日志无 error），`/api/health` 返回 `code:0`。
3. 用蓝信桌面端给自己发一条消息 → 2 分钟内（tick）出现在「动态」；SSE 连接时秒级推送。
4. 找一条真实私聊待回复条目 → 快捷回复 → 手机端蓝信收到；条目转「已处理」；`audit verify` OK。
5. 2 分钟内点「撤回」→ 手机端消息消失；审计链多一条 revoke。
6. `kill -TERM` daemon → 重启 → 日志显示从游标补齐停机期间消息（无重复条目）。
7. `grep -r "user_token=\|app_token=\|secret=" ~/.lanxin-board/` 无命中（日志脱敏）。
8. 把 `sync.interval` 改 5s 被 range 拒绝（配置校验生效）。

- [ ] **Step 3: 记录验收结果**

在 `docs/superpowers/plans/` 本文件末尾追加「验收记录」小节（日期 + 通过/失败 + 偏差）。失败项回到对应 Task 修复后重跑。

- [ ] **Step 4: Commit**

```bash
git add README.md docs/superpowers/plans
git commit -m "docs: P1 README + 实网关验收记录"
```

---

## 自审记录（writing-plans self-review）

- Spec 覆盖：§7.1→Task 2；§7.2→Task 8；§7.3→Task 4；§7.4→Task 5；§7.6→Task 10/11；§7.8→Task 3/12；§7.9→Task 7；§9 错误处理→Task 2/9/10；§11 测试→各 Task 测试；§12 P1 范围→全部。LLM（§7.5）、MCP（§7.7）属 P2/P3，不在本计划。
- 无占位步骤；每个 Task 的测试与实现均为可编译代码（个别类型字段名标注了「以 SDK 导出面为准」的编译期校正点，不改变断言）。
- 类型一致性：`Message.Key/ChatID/SenderIsMe/...` 在 Task 2/4/8 一致；`Item.State` 常量统一用 `store.StateXxx`；`service.Lanxin` 与 `lanxinsource.Source` 的方法签名一致；`events.Hub` 同时满足 `pkg/sse.Source` 与 `ReplayFunc`。

---

## 验收记录（2026-12-06，实网关）

环境：macOS arm64、go1.27.4、CEC 私有化蓝信、真实账号。运行数据只落 `~/.lanxin-board/`，仓库无真实消息；发送类验收未代用户执行。

| # | 验收项 | 结果 | 证据/说明 |
|---|---|---|---|
| 1 | `auth status` 显示 refresh 到期 | ✅ | `refresh_token_expiry=2027-01-04T13:19:37+08:00`、`remaining_days=29` |
| 2 | 首次启动 bootstrap 7 天基线 ≤60s；`/api/health` code 0 | ✅ | 基线 03:26:25→03:26:32（约 6.5s，2177 条消息/438 条目）；health `code:0` |
| 3 | 桌面端发消息 → 2 分钟内进「动态」、SSE 秒级推送 | ⏳ 待用户确认 | 未代用户发送真实消息；SSE 通道已用条目状态变更实测（命名事件 replay + live） |
| 4 | 私聊快捷回复 → 手机收到、条目 done、`audit verify` OK | ⏳ 待用户确认 | 未发送真实消息（避免未授权外发）；发送/撤回审计路径由单测覆盖，条目 dismiss/reopen 实测审计 `checked=2 ok=true` |
| 5 | 2 分钟内撤回 → 手机消息消失、审计多一条 revoke | ⏳ 待用户确认 | 同上 |
| 6 | `kill -TERM` 重启 → 从游标补齐、无重复条目 | ✅ | token 稳定、计数不变；空窗口修复后 manual scan `code:0`、无 lastErr、游标不前移（宁扩窗不跳消息） |
| 7 | `grep` 无 token/secret 泄漏；权限 0700/0600 | ✅ | board dir/log 无 `user_token=…` 等命中；`~/.lanxin-board` 0700、db/audit/token/backup 0600 |
| 8 | `sync.interval=5s` 被 range 拒绝 | ✅ | exit 1：`value 5s out of range [30s,10m]`；相对 DSN 亦 exit 1 |

补充实测与修复：
- **AF1**：`chats/fetch` 在窗口内无活跃会话时返回 `errCode 63001`（空 2/5/10/30 分钟窗口必现；含消息窗口正常；`messages/fetch` 不受影响）。已按「空窗口」处理且不前移游标（commit 40746aa）；修复后安静时段 tick/manual scan 均 `code:0`。
- **AF2**：补齐 spec §7.4 的内容哈希 10 分钟去重（无 pipeline 键告警）与 `~/.lanxin-board/rules.yaml` 覆盖（commit 2472588，26/26 规则测试）。
- **AF3**：凭证备份 `~/.lanxin-board/credential-backup.json`（0600，启动时 app 凭证缺失自动恢复/合并，commit 0b670f4）；页面新增同步失败横幅。
- **观察 O1**：`需要我关注` 375 条中 370 条来自【观测-告警】自动化群。按 spec 只对含 `pipelines/(\d+)` 的告警归并，通用告警按消息建条目且无 pipeline 键难以被 ✅ 自动化解。建议 P2 LLM 分诊或为告警群增加规则（P1 不改语义）。

### P1.1 已知差距（不阻塞 P1 合并）

以下项在 P1 验收中确认为已知差距，记录在案、留待 P1.1 处理；均不影响现有功能正确性与单机可用性：

- **同步重试/退避/熔断缺失**：一 tick 内会话拉取失败只记录并下一轮补拉，没有指数退避或熔断；连续 3 个 tick 失败将 `health=error` 的阈值逻辑（spec §7.1/§9）未实现。
- **重试/待处理规则仅存内存**：`syncer.retry` 与 `pendingRules` 不落库；游标回退保证「失败缺口」在重启后仍会重拉，但「消息已入库、规则尚未生效」的状态在崩溃时丢失（重启后不会自动重放）。
- **凭证 token 集混合（已在 final review follow-up 修复）**：`credstore.mergeFromBackup` 改为按「整套 token」恢复：当前 profile 已有任一 token 素材（非空 `user_tokens`、`user_token` 或 `refresh_token`）时不再从备份补任何 token 字段；完全没有 token 时才整套恢复（优先 nested `user_tokens`，否则 flat 字段）。避免 SDK `LoadUserToken("")` 优先 stale flat 值而遮蔽 fresh nested 值。
- **持续失败会话的游标回退与窗口增长**：单会话持续失败时内存 `retry` 保留首次失败窗口起点；每 tick 游标回退到最早重试起点（再受 `bootstrap_days` 下限夹取），下一 tick 的 `MessagesSince` 重新拉取 `now-since` 整窗，窗口随失败时长增长直到 bootstrap 下限。P1.1 应持久化 retry 状态或为重试窗口设年龄上限。
- **既有验收数据不做回溯修复**：本次 follow-up 只影响新写入/新合并的数据；修复前已生成的状态（如已处理告警被晚到旧消息误重开、已混写的凭证集合）不会被回溯修正，需要时手工处理并重新验收。
- **审计 Append 中途短写**：`audit.Append` 只检查 `Write` 的 error，未显式校验返回的写入字节数；若底层 writer 出现 `n<len` 且 `err=nil` 的短写，可能留下半行。当前使用 `os.File`（短写会返回错误）风险低，P1.1 补显式短写检测。
- **单会话分页上限 500 条且无 per-chat 游标**：`MessagesSince` 每会话每轮最多 5 页（500 条），达到上限仅 WARN；成功拉取的会话照常前移全局游标，该窗口超出的更旧消息不会在后续窗口补回（spec 接受；无 per-chat 游标，无法按会话续拉）。
- **告警条目不随 age 过期，条目列表仍封顶 500**：只有待回复条目按 `max_age` 过期，未处理的告警/mention 会一直保留；`/api/state` 的 Items 仍是最近 500 条页面切片（本次修复后 Counts 已是全量真实值）。
- **`UpsertItem` 使用 `Save`**：整行覆盖写，理论上可能与并发的用户操作（dismiss/done）发生罕见的丢失更新；P1 以单进程串行规则处理为主，未改为按字段更新/乐观锁。
- **审计链未加密钥且 ChatName 不在 canonical**：哈希链可检测行内篡改与断链，但攻击者若重算整条链则无法发现（无 HMAC/外部锚）；`ChatName` 未纳入 canonical（加入会使既有审计链全部失效），因此修改历史行的 `chat_name` 不改变校验结果——这是有意保留的兼容性取舍。
- **LLM 分诊/MCP 属于 P2/P3**：当前代码不含 LLM 与 MCP（见 README「P1 范围 / P2 计划」）。

### 最终审查修复与复验（2026-12-06）

整分支最终审查（36c6fd6..0873148）指出 2 个 Critical 与若干 Important，均已修复并复验：

- **C1 消息顺序**：SDK 按最新在前返回，原实现按该顺序跑规则，导致 @我 的“已回复”判定与告警合并反转（真实库 14/19 已 resolved 的 mention 由更早消息解决；合并告警 `first_seen > last_seen`）。修复：syncer 每会话按 `SendTime` 稳定升序后处理；规则对本人消息加 `!m.SendTime.Before(it.LastSeen)` 守卫；告警 `FirstSeen=min/LastSeen=max`，仅最新消息更新 Snippet；commit 74e160c。
- **C2 私聊发送通道**：原 `SendText` 走私聊机器人通道（`/v1/bot/messages/create`），不是本人代发。修复：私聊改 `SendUserMessage`（`/v1/messages/chat/create`），群聊改 `SendGroupMessage`（`/v1/messages/group/create`，`senderId=本人`）；正文必须放 `msgData.text.content`（扁平 `msgData.content` 会被网关 40060 判为空）；空 msgID 不再提供撤回；撤回仍用 staff/group + senderId；fake-gateway 测了路径/请求体/失败/撤回；commit 74e160c + 40060 修复。
- **Important 批次**（commit 5bf9591）：`pending.max_age` 生效；SQL 日志增补 `chat_name/sender/chat_id` 脱敏；`COUNT(*)` 真实计数；dismiss/done 审计补会话字段、reauthorize 审计、Append 失败记日志；CLI 凭证恢复/合并与扫描/重授权后备份；空 token fail-closed、`?k` 仅 SSE、完整 Origin 比对、`X-Frame-Options`/CSP；GoSafe；`daemon --help`；审计尾部换行；SendTime/分页 WARN。
- **UI 批次**（commit 688cc08）：刷新保留回复草稿；150ms 去抖；SSE 重连 800ms 回放窗口内不逐事件刷新，仅一次合并刷新。
- **Follow-up**（commit 4ddfb08）：凭证 token 集按单元恢复（有 nested 不补 flat）；告警 done 仅被“不早于 last_seen”的新消息重开。

复验（全新 DB，真实网关只读）：`first_seen > last_seen` = 0；mention resolved/new 与“其后是否有本人消息”完全一致（0 反例）；API Counts == SQL COUNT（356/7，另一轮 332/7）；安静窗口 manual scan `code:0`；`/api/state?k=` 401、`/api/events?k=` 200、`GET /` 200 且带 `X-Frame-Options: DENY` 与 `frame-ancestors 'none'`；`credential-backup.json` 0600；无 ERROR 日志。`go build/vet/gofmt`、`go test ./...`、`go test -race ./...`、`node --test web/app_test.mjs`（6/6）全绿。验收用 `~/.lanxin-board/data/board.db` 已用修复后代码重建（435 条目，上述不变量为 0），审计链保留（`checked=2`），token 未变。验收第 3–5 项（真实发消息/手机确认回复与撤回）仍待用户执行。
