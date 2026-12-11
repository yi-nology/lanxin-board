# 架构总览

lanxin-board 是一个**单机、单用户**的本地看板：从蓝信私有化部署拉取消息，
在本机 SQLite 里做规则分流（告警 / @我 / 待回复 / 关注 / 应用），通过本地
Web 页面与 MCP stdio 服务端消费。消息不离开本机；唯一的出网调用是可选的
AI 总结（OpenAI 兼容网关）与蓝信官方 API。

```
蓝信私有化网关
   │  SDK（OAuth + chats/fetch + messages 拉取）
   ▼
lanxinsource ──► syncer（时间游标增量同步）
                    │  规则引擎 rules（每条消息分流）
                    ▼
                 store（SQLite：messages / items / digests / meta）
                    │
                    ▼
                 service（用例层：查询/回复/审计/缓存/预算/熔断）
                    │                    │
                    ▼                    ▼
             httpapi（本地 Web+SSE）   mcpserver（stdio，AI 客户端）
                    │
                    ▼
              web/（原生 JS，embed 进二进制）
```

## 分层与职责

| 层 | 包 | 职责 |
|---|---|---|
| 装配 | `internal/daemon` | bootstrap App、hertz 服务、同步 loop、每日清理 cron、pid 锁、凭证备份 |
| 接入 | `internal/lanxinsource` | SDK 封装：OAuth 浏览器授权流、凭证库读写/备份恢复、增量消息拉取 |
| 同步 | `internal/syncer` | 全局时间游标 + overlap 窗口；失败会话记入内存 retry 集合补拉（游标绝不越过缺口）；规则失败消息进入重放集合 |
| 规则 | `internal/rules` | 每条消息分流为 alert/mention/pending/follow/app 条目；告警按相关性归并计数；@我在本人发言后自动化解；`rules.yaml` 热替换 |
| 存储 | `internal/store` | gorm + gormx；连接池上限对齐同步并发；分页读取（offset 封顶 500/页） |
| 用例 | `internal/service` | 查询/回复/撤回/忽略/日报/分诊/建议；LLM 预算（meta 计数）、缓存（pkg/cache）、熔断（breaker）策略在此 |
| 接口 | `internal/httpapi` | board-token 鉴权 + Host/Origin 白名单；`X-Board-Origin` 区分 ui/mcp 审计来源；SSE `/api/events`（Last-Event-ID 补窗） |
| AI 接入 | `internal/mcpserver` | MCP stdio：18 个只读工具 + prompts/resources；`lanxin_reply` 仅在 allow_send+白名单时注册 |
| 前端 | `web/` | 原生 JS（无构建链），纯文本渲染，embed 进二进制 |

## 关键设计

### 时间游标同步（不丢不重）
- 游标存 `meta` 表；每轮窗口 = `cursor - overlap`，受 `bootstrap_days` 下限约束
- 单会话拉取失败：记入内存 retry（取最早失败起点），本轮游标**停在缺口起点**，
  即使进程重启也能从缺口重拉；重复消息按 `Message.Key` 去重入库
- 规则处理失败：消息已入库但条目未生效，进入重放集合下一轮再试

### 并发与韧性（oekit 组件）
- 会话并发拉取：`syncx.FanInLimitCtx`（并发数可配 1-8）
- 手动/自动扫描合并：`concurrency/singleflight`（同窗口并发共享一轮结果；
  不同窗口由互斥锁快速拒绝，保证游标安全）
- LLM 上游：`httpx`（SSRF 域名豁免）+ `retry`（429/5xx 退避）+ `breaker`
  （连续 5 个逻辑请求失败即熔断，快速降级规则摘要）
- 日报/建议缓存：`pkg/cache` cache-aside + singleflight（同 key 并发只回源一次、
  只扣一次预算；`force` = 删键重生成）
- 优雅关停：`bootstrap` 生命周期（store/audit/sse/loop/cron 全部注册为资源）

### 安全模型
- 只监听 `127.0.0.1`（默认）；请求需 `X-Board-Token`（启动生成、0600 落盘），
  Host/Origin 白名单防跨源
- 页面纯文本渲染；配置/规则严格模式（未知键拒绝启动）
- 发送审计：append-only 哈希链（`pkg/auditchain`），`audit verify` 可验证
- 数据目录权限自动收紧 0700（仅当目录内容确认属于本看板）

## 配置面

全部字段见 [examples/config.example.yaml](../examples/config.example.yaml)；
规则字段见 [docs/rules.md](rules.md)。要点：

- AI 总结默认关闭：`llm.base_url/model` + key 环境变量三要素齐备才启用
- `lanxin.callback_addr`：浏览器授权回调地址（默认 127.0.0.1:8765）
- 严格模式：config.yaml / rules.yaml 未知键拒绝启动

## 可观测

- `lanxin-board doctor`：配置/权限/授权/daemon/LLM/MCP 自检
- `GET /api/llm/status`：能力开关 + 当日预算用量（不含密钥）
- `lanxin-board audit verify`：审计链校验
- 结构化日志（logx slog）：SQL 列级脱敏（消息正文/会话名/发送者）
