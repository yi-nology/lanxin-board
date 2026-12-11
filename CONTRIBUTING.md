# 贡献指南

感谢关注 lanxin-board！本文说明如何搭建开发环境、跑通测试，以及本项目的工程约定。

## 开发环境

- Go 1.26+
- Node.js（仅用于前端单测 `node --test`，无需安装依赖包）
- macOS 上完整功能（验证码/应用通知依赖通知中心）；Linux 可运行除通知来源外的全部能力

```bash
git clone <repo> && cd lanxin-board
make build          # 构建二进制
make test           # Go 全量测试 + 前端 node:test
go vet ./...        # 提交前请保证零告警
```

不需要预装数据库：存储用纯 Go SQLite（modernc），`go build` 即可跑通。

## 项目布局

```
cmd/lanxin-board/       CLI 入口（daemon/auth/doctor/rules/mcp 子命令）
internal/appconf/       config.yaml 加载/校验/网页视图（oekit core/config 严格模式）
internal/rules/         规则引擎（告警/@我/待回复/关注/应用/静音），rules.yaml 热替换
internal/lanxinsource/  蓝信 SDK 封装（OAuth 授权流、凭证备份、增量拉取）
internal/syncer/        时间游标增量同步（失败缺口补拉、规则重放）
internal/store/         SQLite 存储（gorm + gormx）
internal/service/       API/MCP 共用用例层（缓存/预算/熔断策略在此）
internal/httpapi/       本地 HTTP API + SSE（board-token 鉴权）
internal/mcpserver/     MCP stdio 服务端（工具默认只读，lanxin_reply 默认不注册）
internal/otp/           登录验证码提取（消息库 + macOS 通知中心，只读）
internal/audit/         发送审计哈希链（pkg/auditchain）
internal/events/        进程内 SSE 广播 + 断线重放窗口
internal/fsutil/        原子文件写原语（临时文件 + rename）
internal/daemon/        装配：bootstrap + hertz + 同步循环 + 定时清理
web/                    原生 JS 前端（embed 进二进制，无构建链）
scripts/                install.sh（一键安装）/ package.sh（发布包，基于 shellkit）
examples/               config/rules 示例
docs/                   安装 / 使用 / 规则 / 架构文档
```

## 工程约定

### 依赖组件

底层能力优先使用 [oekit](https://github.com/oekit) 组件族，避免手写：

- 进程装配 `bootstrap`、HTTP `hertz`+`middleware`、循环 `concurrency/loop`、定时 `timertask/local`
- 配置 `core/config`（严格模式，未知键拒绝启动）
- 缓存 `pkg/cache`（cache-aside + singleflight）、并发 `concurrency`（retry/breaker/singleflight/syncx）
- HTTP 客户端 `httpx` + `urlguard`（SSRF 防护）、日志 `logx`、错误 `pkg/errors`（BizError）
- 审计 `pkg/auditchain`、SSE `pkg/sse`、请求校验 `hertz/validatorh`

新增能力前先查 oekit 是否已有原语；手写实现需要在注释里说明为什么不用组件。

### 安全与隐私红线（改动前必读）

- 消息正文是不可信数据：渲染只走 `textContent`，链接仅 http/https 白名单协议
- 验证码只存页面内存：不落库、不写日志、不送 LLM
- LLM 请求/响应正文不写日志；私聊默认化名（`llm.include_private=false` 时完全不外送）
- AI 代发默认关闭（`mcp.allow_send=false` + chatID 白名单 + `X-Board-Origin: mcp` 二次校验）
- 所有写盘走 `internal/fsutil` 原子写；密钥只从环境变量读取，不进配置文件
- 审计链文件只追加，`lanxin-board audit verify` 必须始终可通过

### 测试

- Go：每个 internal 包都有 `*_test.go`；并发/缓存语义有确定性测试（假时钟/门控源），请保持
- 前端：`web/app_test.mjs` 用 node:test 做纯函数与装配断言；禁止 `innerHTML`（测试里有守卫）
- 新增配置字段：`appconf` 校验 + `View` 往返测试 + 设置页表单字段列表测试，三处同步

### 提交 / 发布

- 提交信息用中文或英文均可，一句话说清动机；大改动先开 issue 讨论
- 发布：`CGO_ENABLED=0 VERSION=x.y.z ./scripts/package.sh`，产物在 `dist/`（含 SHA256SUMS）

## 行为准则

保持友善、对新手耐心；安全/隐私相关问题请优先处理。
