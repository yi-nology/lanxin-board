// Package httpapi 本地 HTTP API：board-token + Host/Origin 校验，Hertz 路由，
// SSE 推送，go:embed 静态页。
package httpapi

import (
	"context"
	"crypto/subtle"
	"net"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	app "github.com/cloudwego/hertz/pkg/app"
	"github.com/cloudwego/hertz/pkg/app/server"
	async "github.com/oekit/concurrency/async"
	ohertzsse "github.com/oekit/hertz/sse"
	"github.com/oekit/hertz/validatorh"
	mw "github.com/oekit/middleware"
	oekit "github.com/oekit/oekit"

	"lanxin-board/internal/appconf"
	"lanxin-board/internal/events"
	"lanxin-board/internal/otp"
	"lanxin-board/internal/rules"
	"lanxin-board/internal/service"
	"lanxin-board/internal/store"
	"lanxin-board/web"
)

// ReauthFunc 触发一次交互式重授权（本机弹浏览器 → local-callback → 写回 token）。
// 注入而非包内实现：daemon 装配 authx/lanxinsource 流程，测试传假实现。
type ReauthFunc func(context.Context) error

type API struct {
	svc     *service.Service
	token   string
	hub     *events.Hub
	version string
	allowed map[string]struct{}
	origins map[string]struct{}
	reauth  ReauthFunc

	authMu      sync.Mutex
	authHooks   AuthHooks
	authFlow    AuthFlow
	authState   string
	authURL     string
	authErr     string
	authStarted time.Time
	authUpdated time.Time
}

// AuthFlow 是一次本地回调授权流程（*lanxinsource.LoginFlow 已满足）。
type AuthFlow interface {
	AuthURL() string
	Wait(context.Context) error
	Exchange(context.Context, string) error
	Close()
}

type AuthStarter func(context.Context) (AuthFlow, error)

// AuthHooks 由 daemon 注入：Start 启动 LoginFlow，Exchange 处理手动 code，
// Result 在流程结束时做审计/凭证备份。
type AuthHooks struct {
	Start    AuthStarter
	Exchange func(context.Context, string) error
	Result   func(error)
}

// New 构造 API。listen 为实际监听地址（含端口）；Host 白名单在它之上补
// 127.0.0.1/localhost 的同端口别名。reauth 可为 nil（未装配时仅上报未启动）。
func New(svc *service.Service, token string, hub *events.Hub, version, listen string, reauth ReauthFunc) *API {
	return &API{
		svc: svc, token: token, hub: hub, version: version,
		allowed: hostAllowlist(listen),
		origins: originAllowlist(listen),
		reauth:  reauth,
	}
}

func (a *API) Register(h *server.Hertz) {
	h.Use(a.securityHeaders())
	api := h.Group("/api", a.authMW())
	api.GET("/state", a.getState)
	api.GET("/codes", a.getCodes)
	api.GET("/app-messages", a.getAppMessages)
	api.GET("/items", a.getItems)
	api.GET("/items/:id/context", a.getItemContext)
	api.GET("/activity", a.getActivity)
	api.GET("/chats", a.getChats)
	api.GET("/chats/:chatID/messages", a.getChatMessages)
	api.GET("/chats/:chatID/live", a.getLiveChatMessages)
	api.GET("/contacts/search", a.getContactSearch)
	api.GET("/search", a.getSearch)
	api.GET("/health", a.getHealth)
	api.GET("/mcp/info", a.getMcpInfo)
	api.GET("/auth/status", a.getAuthStatus)
	api.POST("/auth/reauthorize", a.postReauthorize)
	api.POST("/auth/login/start", a.postAuthLoginStart)
	api.GET("/auth/login/status", a.getAuthLoginStatus)
	api.POST("/auth/login/cancel", a.postAuthLoginCancel)
	api.POST("/auth/login/code", a.postAuthLoginCode)
	api.GET("/rules", a.getRules)
	api.GET("/rules/form", a.getRulesForm)
	api.GET("/rules/presets", a.getRulePresets)
	api.PUT("/rules", a.putRules)
	api.PUT("/rules/form", a.putRulesForm)
	api.GET("/config", a.getConfig)
	api.PUT("/config", a.putConfig)
	api.POST("/items/dismiss-batch", a.postDismissBatch)
	api.POST("/items/:id/dismiss", a.itemAction("dismiss"))
	api.POST("/items/:id/done", a.itemAction("done"))
	api.POST("/items/:id/reopen", a.itemAction("reopen"))
	api.POST("/items/:id/suggest", a.postItemSuggest)
	api.POST("/reply", a.postReply)
	api.POST("/revoke", a.postRevoke)
	api.POST("/scan", a.postScan)
	api.POST("/triage", a.postTriage)
	api.POST("/digest", a.postDigest)
	api.GET("/digest/latest", a.getLatestDigest)
	api.GET("/llm/status", a.getLLMStatus)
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
		c.Header("Cache-Control", "no-store")
		c.Data(200, contentType, b)
	}
}

// securityHeaders 给所有响应加防点击劫持头。只设置响应头、不包装写流，
// SSE（/api/events）不受影响。
func (a *API) securityHeaders() app.HandlerFunc {
	return func(ctx context.Context, c *app.RequestContext) {
		c.Response.Header.Set("X-Frame-Options", "DENY")
		c.Response.Header.Set("Content-Security-Policy", "frame-ancestors 'none'")
		c.Next(ctx)
	}
}

func (a *API) authMW() app.HandlerFunc {
	return func(ctx context.Context, c *app.RequestContext) {
		// 空 token 必须 fail closed：ConstantTimeCompare("", "") == 1，显式
		// 拒绝才能避免「未配置 token = 全部放行」。
		if a.token == "" {
			abortJSON(c, 401, "unauthorized")
			return
		}
		// Host 取实际请求头（DNS rebinding 的攻击面），不回退到 URI 的派生值。
		host := string(c.Request.Header.Peek("Host"))
		if host == "" {
			host = string(c.Host())
		}
		if !hostAllowed(host, a.allowed) {
			abortJSON(c, 403, "host not allowed")
			return
		}
		if origin := string(c.Request.Header.Peek("Origin")); origin != "" && !originAllowed(origin, a.origins) {
			abortJSON(c, 403, "origin not allowed")
			return
		}
		tok := string(c.Request.Header.Peek("X-Board-Token"))
		// 浏览器 EventSource 不能自定义请求头，只有 SSE 端点接受 ?k=；
		// 其他路由一律要求 X-Board-Token，避免 token 进入普通请求 URL/日志。
		if tok == "" && string(c.Path()) == "/api/events" {
			tok = c.Query("k")
		}
		if subtle.ConstantTimeCompare([]byte(tok), []byte(a.token)) != 1 {
			abortJSON(c, 401, "unauthorized")
			return
		}
		// 来源头对所有 /api 路由统一校验：非法值直接 400，避免读接口
		// 静默忽略一个本该被拒绝的写请求头（写 handler 仍会再解析一次）。
		if _, ok := requestOrigin(c); !ok {
			abortJSON(c, 400, "X-Board-Origin 只能是 ui 或 mcp")
			return
		}
		c.Next(ctx)
	}
}

func abortJSON(c *app.RequestContext, code int, msg string) {
	c.AbortWithStatusJSON(code, map[string]any{"code": code, "message": msg})
}

// X-Board-Origin 的合法取值（spec §7.9 审计来源）。
const (
	originUI  = "ui"
	originMCP = "mcp"
)

// requestOrigin 解析 X-Board-Origin 请求头：缺省视为 ui（网页），MCP 客户端
// 显式发送 mcp。只接受这两个精确值；其他非空值返回 ok=false，调用方按 400
// 拒绝（审计来源不允许第三态，也不接受大小写/空白变体）。
func requestOrigin(c *app.RequestContext) (string, bool) {
	switch origin := string(c.Request.Header.Peek("X-Board-Origin")); origin {
	case "":
		return originUI, true
	case originUI, originMCP:
		return origin, true
	default:
		return "", false
	}
}

// originOrFail 解析来源；非法时写入 400 响应并返回 ok=false。
func originOrFail(c *app.RequestContext) (string, bool) {
	origin, ok := requestOrigin(c)
	if !ok {
		mw.ErrorResp(c, 400, "X-Board-Origin 只能是 ui 或 mcp")
		return "", false
	}
	return origin, true
}

// hostAllowlist 构造 Host 白名单：配置的 host:port 或裸主机名，外加同一
// 端口的 loopback 别名（本地部署）。
func hostAllowlist(listen string) map[string]struct{} {
	allowed := map[string]struct{}{}
	add := func(h string) {
		if h != "" {
			allowed[strings.ToLower(h)] = struct{}{}
		}
	}
	add(listen)
	if host, port, err := net.SplitHostPort(listen); err == nil {
		add(host)
		add(net.JoinHostPort("127.0.0.1", port))
		add(net.JoinHostPort("localhost", port))
	}
	return allowed
}

// hostAllowed：允许配置的 host:port 或裸主机名（loopback 部署）。
// 空 Host 一律拒绝——HTTP/1.1 请求必带 Host，缺失不是合法浏览器请求。
func hostAllowed(host string, allowed map[string]struct{}) bool {
	h := strings.ToLower(host)
	if h == "" {
		return false
	}
	if _, ok := allowed[h]; ok {
		return true
	}
	if hostname, _, err := net.SplitHostPort(h); err == nil {
		_, ok := allowed[hostname]
		return ok
	}
	return false
}

// originAllowlist 构造完整 Origin 白名单（scheme://host:port）。服务本身只
// 提供 plain HTTP；再补同一端口的 loopback 别名。只比较主机名会让
// http://host:9999 冒充 http://host:8787 的页面通过，端口必须参与比较。
func originAllowlist(listen string) map[string]struct{} {
	origins := map[string]struct{}{}
	add := func(origin string) {
		if key, ok := normalizeOrigin(origin); ok {
			origins[key] = struct{}{}
		}
	}
	host, port, err := net.SplitHostPort(listen)
	if err != nil {
		add("http://" + listen)
		return origins
	}
	add("http://" + net.JoinHostPort(host, port))
	add("http://127.0.0.1:" + port)
	add("http://localhost:" + port)
	return origins
}

// normalizeOrigin 把 Origin 归一为 scheme://host:port（缺省端口补齐）。
// 浏览器发送的 Origin 只有 scheme://host[:port]，带路径/凭据的形态不是合法
// Origin，一律拒绝。
func normalizeOrigin(origin string) (string, bool) {
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" || u.User != nil {
		return "", false
	}
	if u.Path != "" && u.Path != "/" {
		return "", false
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", false
	}
	port := u.Port()
	if port == "" {
		if scheme == "https" {
			port = "443"
		} else {
			port = "80"
		}
	}
	return scheme + "://" + net.JoinHostPort(strings.ToLower(u.Hostname()), port), true
}

// originAllowed：Origin 的完整 scheme://host:port 必须落在允许集合
// （跨源请求 fail-closed）；不同端口即不同源。
func originAllowed(origin string, allowed map[string]struct{}) bool {
	key, ok := normalizeOrigin(origin)
	if !ok {
		return false
	}
	_, ok = allowed[key]
	return ok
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
	limit, ok := queryInt(c, "limit", 0)
	if !ok {
		return
	}
	offset, ok := queryInt(c, "offset", 0)
	if !ok {
		return
	}
	items, err := a.svc.ItemsPage(ctx, c.Query("kind"), c.Query("state"), limit, offset)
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

// getChats 返回最近活跃会话及消息数，供 MCP/页面做会话导航。
func (a *API) getChats(ctx context.Context, c *app.RequestContext) {
	days, ok := queryInt(c, "days", 0)
	if !ok {
		return
	}
	limit, ok := queryInt(c, "limit", 0)
	if !ok {
		return
	}
	chats, err := a.svc.Chats(ctx, days, limit)
	if err != nil {
		mw.Fail(ctx, c, err)
		return
	}
	mw.SuccessResp(c, chats)
}

// getContactSearch 搜索企业通讯录（姓名/手机/邮箱）。需要 board-token；
// 关键词只在内存中传递，不写日志。
func (a *API) getContactSearch(ctx context.Context, c *app.RequestContext) {
	contacts, err := a.svc.SearchContacts(ctx, c.Query("q"))
	if err != nil {
		mw.Fail(ctx, c, err)
		return
	}
	mw.SuccessResp(c, map[string]any{"contacts": contacts})
}

// getChatMessages 返回某会话最近消息（倒序）。
func (a *API) getChatMessages(ctx context.Context, c *app.RequestContext) {
	days, ok := queryInt(c, "days", 0)
	if !ok {
		return
	}
	limit, ok := queryInt(c, "limit", 0)
	if !ok {
		return
	}
	msgs, err := a.svc.ChatHistory(ctx, c.Param("chatID"), days, limit)
	if err != nil {
		mw.Fail(ctx, c, err)
		return
	}
	mw.SuccessResp(c, msgs)
}

// getLiveChatMessages 直接从蓝信拉取某会话最近消息（不落库），用于通讯录
// 里尚未同步的联系人/群。query: days(1..30), limit(1..200), group=1, name。
func (a *API) getLiveChatMessages(ctx context.Context, c *app.RequestContext) {
	days, ok := queryInt(c, "days", 0)
	if !ok {
		return
	}
	limit, ok := queryInt(c, "limit", 0)
	if !ok {
		return
	}
	group := c.Query("group") == "1" || c.Query("group") == "true"
	msgs, err := a.svc.LiveChatHistory(ctx, c.Param("chatID"), c.Query("name"), group, days, limit)
	if err != nil {
		mw.Fail(ctx, c, err)
		return
	}
	if msgs == nil {
		msgs = []store.Message{}
	}
	mw.SuccessResp(c, msgs)
}

// getItemContext 返回条目及其最后出现时间之前的会话消息（正序）。
func (a *API) getItemContext(ctx context.Context, c *app.RequestContext) {
	limit, ok := queryInt(c, "limit", 0)
	if !ok {
		return
	}
	res, err := a.svc.ItemContext(ctx, c.Param("id"), limit)
	if err != nil {
		mw.Fail(ctx, c, err)
		return
	}
	mw.SuccessResp(c, res)
}

// days/limit 缺省走 service 默认值；非整数直接 400，不做静默回退。
func (a *API) getSearch(ctx context.Context, c *app.RequestContext) {
	days, ok := queryInt(c, "days", 0)
	if !ok {
		return
	}
	limit, ok := queryInt(c, "limit", 0)
	if !ok {
		return
	}
	msgs, err := a.svc.Search(ctx, c.Query("q"), days, limit)
	if err != nil {
		mw.Fail(ctx, c, err)
		return
	}
	mw.SuccessResp(c, msgs)
}

// queryInt 读取可选整数查询参数；缺省返回 def，非法值写入 400 并返回
// ok=false（调用方立即返回）。
func queryInt(c *app.RequestContext, name string, def int) (int, bool) {
	v := c.Query(name)
	if v == "" {
		return def, true
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		mw.ErrorResp(c, 400, name+" 必须是整数")
		return 0, false
	}
	return n, true
}

func (a *API) getHealth(_ context.Context, c *app.RequestContext) {
	versions := oekit.Versions()
	mw.SuccessResp(c, map[string]any{
		"version":        a.version,
		"oekit_modules":  len(versions),
		"oekit_versions": versions,
		"auth":           a.svc.AuthStatus(),
		"sync":           a.svc.SyncStatus(),
	})
}

func (a *API) getAuthStatus(_ context.Context, c *app.RequestContext) {
	mw.SuccessResp(c, a.svc.AuthStatus())
}

// getRules 返回 rules.yaml 内容；文件不存在时返回内嵌默认规则。
func (a *API) getRules(ctx context.Context, c *app.RequestContext) {
	info, err := a.svc.Rules()
	if err != nil {
		mw.Fail(ctx, c, err)
		return
	}
	mw.SuccessResp(c, info)
}

// getRulePresets 返回内嵌的团队预设（运维/个人/发布），供设置页一键载入。
func (a *API) getRulePresets(_ context.Context, c *app.RequestContext) {
	mw.SuccessResp(c, rules.Presets())
}

// getRulesForm 返回设置页可视化表单所需的规则子集（已合并默认值）。
func (a *API) getRulesForm(ctx context.Context, c *app.RequestContext) {
	form, err := a.svc.RulesForm()
	if err != nil {
		mw.Fail(ctx, c, err)
		return
	}
	mw.SuccessResp(c, form)
}

// putRulesForm 接收可视化表单，保留高级字段后序列化保存并热替换。
func (a *API) putRulesForm(ctx context.Context, c *app.RequestContext) {
	var form rules.Form
	if err := validatorh.BindJSON(c, &form); err != nil {
		mw.ErrorResp(c, 400, err.Error())
		return
	}
	restartRequired, err := a.svc.SaveRulesForm(form)
	if err != nil {
		mw.Fail(ctx, c, err)
		return
	}
	mw.SuccessResp(c, map[string]any{"saved": true, "restart_required": restartRequired})
}

// putRules 校验并保存规则文件；空 content 表示恢复默认（删除自定义文件）。
// daemon 装配了 syncer 时会热替换规则引擎，下一轮同步使用新规则。
func (a *API) putRules(ctx context.Context, c *app.RequestContext) {
	var req struct {
		Content string `json:"content"`
	}
	if err := validatorh.BindJSON(c, &req); err != nil {
		mw.ErrorResp(c, 400, err.Error())
		return
	}
	restartRequired, err := a.svc.SaveRules(req.Content)
	if err != nil {
		mw.Fail(ctx, c, err)
		return
	}
	mw.SuccessResp(c, map[string]any{"saved": true, "restart_required": restartRequired})
}

// getCodes 返回仍在有效期内的登录验证码（本机消息库 + macOS 通知中心）。
// 验证码是敏感短期凭证：接口仍走 board-token，响应不落日志，不进 MCP。
func (a *API) getCodes(ctx context.Context, c *app.RequestContext) {
	codes, err := a.svc.Codes(ctx)
	if err != nil {
		mw.Fail(ctx, c, err)
		return
	}
	if codes == nil {
		codes = []otp.Code{}
	}
	mw.SuccessResp(c, map[string]any{"codes": codes})
}

// getAppMessages 返回「关注的应用」的最近本机通知；只读，不落库。
func (a *API) getAppMessages(ctx context.Context, c *app.RequestContext) {
	result, err := a.svc.AppMessages(ctx)
	if err != nil {
		mw.Fail(ctx, c, err)
		return
	}
	mw.SuccessResp(c, result)
}

// getConfig 返回 config.yaml 的完整可编辑视图；LLM key 只返回环境变量名与
// 是否已配置，绝不返回密钥本身。
func (a *API) getConfig(ctx context.Context, c *app.RequestContext) {
	view, err := a.svc.ConfigView()
	if err != nil {
		mw.Fail(ctx, c, err)
		return
	}
	mw.SuccessResp(c, view)
}

// putConfig 校验后原子写入 config.yaml。监听地址、数据库、同步器和 LLM
// 客户端都在启动时装配，因此返回 restart_required=true，由页面提示重启。
func (a *API) putConfig(ctx context.Context, c *app.RequestContext) {
	var view appconf.View
	if err := validatorh.BindJSON(c, &view); err != nil {
		mw.ErrorResp(c, 400, err.Error())
		return
	}
	if err := a.svc.SaveConfig(view); err != nil {
		mw.Fail(ctx, c, err)
		return
	}
	mw.SuccessResp(c, map[string]any{"saved": true, "restart_required": true})
}

// getMcpInfo 返回 MCP 接入信息（可执行文件、参数、token 路径、工具清单）。
// 与 /api 其他路由一样需要 board token：token 路径与工具白名单属于本机
// 配置，不能匿名读取。
func (a *API) getMcpInfo(_ context.Context, c *app.RequestContext) {
	mw.SuccessResp(c, a.svc.McpInfo())
}

// postReauthorize 在后台启动交互式重授权并立即返回；浏览器流程可能持续数
// 分钟，不能占用请求。nil 回调（未装配）时明确返回 started=false。
func (a *API) postReauthorize(_ context.Context, c *app.RequestContext) {
	if a.reauth == nil {
		mw.SuccessResp(c, map[string]bool{"started": false})
		return
	}
	reauth := a.reauth
	async.GoSafe(func() { _ = reauth(context.Background()) })
	mw.SuccessResp(c, map[string]bool{"started": true})
}

func (a *API) itemAction(action string) app.HandlerFunc {
	return func(ctx context.Context, c *app.RequestContext) {
		origin, ok := originOrFail(c)
		if !ok {
			return
		}
		if err := a.svc.ItemAction(ctx, c.Param("id"), action, origin); err != nil {
			mw.Fail(ctx, c, err)
			return
		}
		mw.SuccessResp(c, map[string]bool{"ok": true})
	}
}

func (a *API) postReply(ctx context.Context, c *app.RequestContext) {
	origin, ok := originOrFail(c)
	if !ok {
		return
	}
	var req service.ReplyReq
	if err := validatorh.BindJSON(c, &req); err != nil {
		mw.ErrorResp(c, 400, err.Error())
		return
	}
	msgID, err := a.svc.Reply(ctx, req, origin)
	if err != nil {
		mw.Fail(ctx, c, err)
		return
	}
	mw.SuccessResp(c, map[string]string{"msgID": msgID})
}

func (a *API) postRevoke(ctx context.Context, c *app.RequestContext) {
	origin, ok := originOrFail(c)
	if !ok {
		return
	}
	var req service.RevokeReq
	if err := validatorh.BindJSON(c, &req); err != nil {
		mw.ErrorResp(c, 400, err.Error())
		return
	}
	if err := a.svc.Revoke(ctx, req, origin); err != nil {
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

// postTriage 对待回复条目做 advisory 分诊。请求体为 {}；无待回复条目时
// 返回 triaged=0，LLM 未配置 503、预算用完 429。
func (a *API) postTriage(ctx context.Context, c *app.RequestContext) {
	var req struct{}
	if err := validatorh.BindJSON(c, &req); err != nil {
		mw.ErrorResp(c, 400, err.Error())
		return
	}
	res, err := a.svc.Triage(ctx)
	if err != nil {
		mw.Fail(ctx, c, err)
		return
	}
	mw.SuccessResp(c, res)
}

// postItemSuggest 为单条待回复条目生成建议回复草稿。草稿只返回/持久化，
// 绝不自动发送；itemID 对应的条目状态由 service 校验（404/400）。
func (a *API) postItemSuggest(ctx context.Context, c *app.RequestContext) {
	suggestions, err := a.svc.Suggest(ctx, c.Param("id"))
	if err != nil {
		mw.Fail(ctx, c, err)
		return
	}
	mw.SuccessResp(c, map[string]any{"suggestions": suggestions})
}

// postDigest 生成今日总结。force=true 跳过缓存并重新调用 LLM；无 key、
// 超预算或网关失败时 service 返回规则摘要（llm_used=false）。
func (a *API) postDigest(ctx context.Context, c *app.RequestContext) {
	var req struct {
		Force bool `json:"force"`
	}
	if err := validatorh.BindJSON(c, &req); err != nil {
		mw.ErrorResp(c, 400, err.Error())
		return
	}
	res, err := a.svc.Digest(ctx, req.Force)
	if err != nil {
		mw.Fail(ctx, c, err)
		return
	}
	mw.SuccessResp(c, res)
}

// dismissBatchReq 是批量忽略的请求体。kinds 缺省由 service 归一为
// alert+mention；pending 等其他 kind 由 service 拒绝（400）。
type dismissBatchReq struct {
	ChatID string   `json:"chatID" validate:"required"`
	Kinds  []string `json:"kinds"`
}

// postDismissBatch 一键清理某会话的关注条目。只改本地看板状态，不外发。
func (a *API) postDismissBatch(ctx context.Context, c *app.RequestContext) {
	origin, ok := originOrFail(c)
	if !ok {
		return
	}
	var req dismissBatchReq
	if err := validatorh.BindJSON(c, &req); err != nil {
		mw.ErrorResp(c, 400, err.Error())
		return
	}
	n, err := a.svc.DismissBatch(ctx, req.ChatID, req.Kinds, origin)
	if err != nil {
		mw.Fail(ctx, c, err)
		return
	}
	mw.SuccessResp(c, map[string]int{"dismissed": n})
}

// latestDigestResp 是 GET /api/digest/latest 的固定响应形状：没有日报时
// found=false、digest 为零值对象（而不是 null），前端无需做 null 判断。
type latestDigestResp struct {
	Found      bool                       `json:"found"`
	Digest     service.LatestDigestResult `json:"digest"`
	LLMEnabled bool                       `json:"llm_enabled"`
}

// getLatestDigest 返回最近一次持久化的日报；从未生成过时仍是 200，
// 以 found=false 表达「暂无」，避免 UI 把 404 当成错误。
func (a *API) getLatestDigest(ctx context.Context, c *app.RequestContext) {
	d, err := a.svc.LatestDigest(ctx)
	if err != nil {
		mw.Fail(ctx, c, err)
		return
	}
	resp := latestDigestResp{LLMEnabled: a.svc.LLMEnabled()}
	if d != nil {
		resp.Found = true
		resp.Digest = *d
	}
	mw.SuccessResp(c, resp)
}

// getLLMStatus 返回 LLM 能力开关与当日用量；需要 board token，与 /api 其他
// 路由一致。响应不含 API key。
func (a *API) getLLMStatus(ctx context.Context, c *app.RequestContext) {
	mw.SuccessResp(c, a.svc.LLMStatus(ctx))
}

// SetAuthHooks 由 daemon 在 Register 前注入授权流程。nil 表示不支持 Web 授权。
func (a *API) SetAuthHooks(h AuthHooks) {
	a.authMu.Lock()
	a.authHooks = h
	a.authMu.Unlock()
}

// AuthLoginStatus 是 Web 授权流程的状态快照。
type AuthLoginStatus struct {
	State     string    `json:"state"`
	AuthURL   string    `json:"auth_url,omitempty"`
	Error     string    `json:"error,omitempty"`
	StartedAt time.Time `json:"started_at,omitempty"`
	UpdatedAt time.Time `json:"updated_at,omitempty"`
}

func (a *API) authStatusSnapshot() AuthLoginStatus {
	a.authMu.Lock()
	defer a.authMu.Unlock()
	state := a.authState
	if state == "" {
		state = "idle"
	}
	return AuthLoginStatus{State: state, AuthURL: a.authURL, Error: a.authErr,
		StartedAt: a.authStarted, UpdatedAt: a.authUpdated}
}

// getAuthLoginStatus 轮询当前授权流程状态。
func (a *API) getAuthLoginStatus(_ context.Context, c *app.RequestContext) {
	mw.SuccessResp(c, a.authStatusSnapshot())
}

// postAuthLoginStart 启动一次本地回调授权，立即返回授权 URL；后台等待回调。
func (a *API) postAuthLoginStart(ctx context.Context, c *app.RequestContext) {
	a.authMu.Lock()
	if a.authState == "pending" && a.authFlow != nil {
		url := a.authURL
		a.authMu.Unlock()
		mw.SuccessResp(c, map[string]any{"started": false, "already": true, "auth_url": url})
		return
	}
	hooks := a.authHooks
	a.authMu.Unlock()
	if hooks.Start == nil {
		mw.ErrorResp(c, 503, "daemon 未装配 Web 授权流程，请使用 lanxin-board auth login")
		return
	}
	flow, err := hooks.Start(ctx)
	if err != nil {
		a.setAuthError(err)
		mw.ErrorResp(c, 502, "启动授权失败: "+err.Error())
		return
	}
	a.authMu.Lock()
	a.authFlow = flow
	a.authState = "pending"
	a.authURL = flow.AuthURL()
	a.authErr = ""
	a.authStarted = time.Now()
	a.authUpdated = a.authStarted
	a.authMu.Unlock()
	async.GoSafe(func() {
		werr := flow.Wait(context.Background())
		flow.Close()
		a.finishAuth(flow, werr, hooks.Result)
	})
	mw.SuccessResp(c, map[string]any{"started": true, "auth_url": flow.AuthURL(), "state": "pending"})
}

func (a *API) setAuthError(err error) {
	a.authMu.Lock()
	a.authState = "error"
	a.authErr = err.Error()
	a.authUpdated = time.Now()
	a.authMu.Unlock()
}

func (a *API) finishAuth(flow AuthFlow, err error, result func(error)) {
	a.authMu.Lock()
	if a.authFlow != flow {
		a.authMu.Unlock()
		return
	}
	a.authFlow = nil
	if err == nil {
		a.authState = "ok"
		a.authErr = ""
	} else {
		a.authState = "error"
		a.authErr = err.Error()
	}
	a.authUpdated = time.Now()
	a.authMu.Unlock()
	if result != nil {
		result(err)
	}
}

// postAuthLoginCancel 取消当前等待中的授权流程（不关闭已完成的授权）。
func (a *API) postAuthLoginCancel(_ context.Context, c *app.RequestContext) {
	a.authMu.Lock()
	flow := a.authFlow
	if flow == nil {
		a.authMu.Unlock()
		mw.SuccessResp(c, map[string]bool{"cancelled": false})
		return
	}
	a.authFlow = nil
	a.authState = "cancelled"
	a.authErr = "已取消等待"
	a.authUpdated = time.Now()
	a.authMu.Unlock()
	flow.Close()
	mw.SuccessResp(c, map[string]bool{"cancelled": true})
}

// postAuthLoginCode 处理手动输入授权码（等价 CLI auth code）。有等待中的
// 回调流程时复用同一个 source；没有时走 daemon 注入的 Exchange。
func (a *API) postAuthLoginCode(ctx context.Context, c *app.RequestContext) {
	var req struct {
		Code string `json:"code"`
	}
	if err := validatorh.BindJSON(c, &req); err != nil {
		mw.ErrorResp(c, 400, err.Error())
		return
	}
	code := strings.TrimSpace(req.Code)
	if code == "" {
		mw.ErrorResp(c, 400, "授权码不能为空")
		return
	}
	a.authMu.Lock()
	flow := a.authFlow
	hooks := a.authHooks
	a.authMu.Unlock()
	var err error
	if flow != nil {
		err = flow.Exchange(ctx, code)
	} else if hooks.Exchange != nil {
		err = hooks.Exchange(ctx, code)
	} else {
		mw.ErrorResp(c, 503, "daemon 未装配手动授权码兑换")
		return
	}
	if err != nil {
		a.authMu.Lock()
		a.authErr = err.Error()
		a.authUpdated = time.Now()
		a.authMu.Unlock()
		mw.ErrorResp(c, 400, "授权码兑换失败: "+err.Error())
		return
	}
	// 先摘掉 flow/标记成功，再 Close：否则 Wait goroutine 可能先看到
	// ErrLoginCancelled，把成功覆盖成 error 并重复触发 Result。
	a.authMu.Lock()
	if a.authFlow == flow {
		a.authFlow = nil
	}
	a.authState = "ok"
	a.authErr = ""
	a.authUpdated = time.Now()
	a.authMu.Unlock()
	if flow != nil {
		flow.Close()
	}
	if hooks.Result != nil {
		hooks.Result(nil)
	}
	mw.SuccessResp(c, map[string]bool{"ok": true})
}
