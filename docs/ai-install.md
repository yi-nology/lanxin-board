# 让 AI 帮你安装与接入(AI 安装指南)

两条路线:①你自己跑一条命令安装;②把提示词复制给任意 AI 客户端(Claude Code / Codex / Cursor / VS Code / Gemini CLI / ZCode 等),AI 替你完成 安装 → doctor 自检 → MCP 注册 → 引导授权。全程消息不出本机,AI 不读取你的凭证。

## 1 一键安装(自己跑)

```bash
curl -fsSL https://raw.githubusercontent.com/yi-nology/lanxin-board/main/scripts/get.sh | bash
```

说明:自动匹配平台/架构、下载最新 Release、SHA256 校验、安装到 `~/.local/bin/lanxin-board`,配置与数据目录 `~/.lanxin-board/`(0700)。交互终端会引导蓝信授权;想稍后授权加 `--no-auth`。

前置:向蓝信管理员申请 app_id/app_secret 与网关地址;见 [docs/install.md](install.md)「蓝信凭证」。

## 2 一键 AI 安装(交给 AI)

```bash
curl -fsSL https://raw.githubusercontent.com/yi-nology/lanxin-board/main/scripts/get.sh | bash -s -- --ai
```

`--ai` 模式说明:强制 `--no-auth`(不弹浏览器),装完自动运行 doctor 并打印「待办清单」(授权命令/启动命令/MCP 片段位置/开启 AI 总结命令),适合 AI 客户端按清单接续执行。

### 安装提示词(复制给 AI 客户端)

把下面整段提示词复制给你的 AI 客户端即可(与官网 AI 安装页「通用 AI」标签内容一致);各客户端专用的 MCP 注册写法见第 3 节。

```text
请在本机为我安装并配置 lanxin-board（蓝信关注看板；本地单机运行，消息不出本机；开源仓库 https://github.com/yi-nology/lanxin-board）。

一、安装
1. 确认系统为 macOS 或 Linux；若当前是 Windows，提醒我改在 WSL2 中执行。
2. 执行官方一键安装（AI 代理模式：不弹浏览器授权，装完自动 doctor 自检并打印待办清单）：
   curl -fsSL https://raw.githubusercontent.com/yi-nology/lanxin-board/main/scripts/get.sh | bash -s -- --ai
3. 按 doctor 输出补齐前置。若提示缺凭证：向蓝信管理员申请 app_id/app_secret 与网关地址，运行 lanxin-board auth init 录入（支持 flags 非交互，见 auth init --help）；机器上已有 lansenger CLI 凭证的会自动迁移，无需重复录入。
4. 把 lanxin-board 的 MCP 注册进你所在客户端（方式见下），注册后你可通过 MCP 读取看板：18 个只读工具（待关注/待回复/动态/搜索/摘要/分诊/起草回复草稿）。
5. 引导我完成授权与启动：
   lanxin-board auth login   # 浏览器完成一次蓝信授权
   lanxin-board daemon       # 启动看板，地址形如 http://127.0.0.1:8787/#k=…

二、MCP 注册
在你的 MCP 配置中添加（command 用绝对路径）:
  "lanxin-board": { "command": "<你的HOME>/.local/bin/lanxin-board", "args": ["mcp"] }

三、安全约束（必须遵守）
- 不读取、不打印、不移动我的凭证与令牌文件（~/.lanxin-board/、~/.lansenger/）。
- 绝不开启发送能力：不修改 mcp.allow_send，不注册/调用 lanxin_reply。
- 不修改我的 shell 配置文件；设置环境变量前先征得我同意。
```

## 3 各客户端 MCP 注册

### Claude Code

```bash
claude mcp add -s user lanxin-board -- ~/.local/bin/lanxin-board mcp
```

### Codex

```bash
codex mcp add lanxin-board -- ~/.local/bin/lanxin-board mcp
```

或编辑 `~/.codex/config.toml`:

```toml
[mcp_servers.lanxin-board]
command = "/绝对路径/lanxin-board"
args = ["mcp"]
```

### Cursor

把 JSON 粘贴到 `~/.cursor/mcp.json`:

```json
{ "lanxin-board": { "command": "<你的HOME>/.local/bin/lanxin-board", "args": ["mcp"] } }
```

或使用 deeplink(在 Cursor 内打开,`config` 为 URL 编码后的上述 JSON):

```text
cursor://anysphere.cursor-deeplink/mcp/install?name=lanxin-board&config=<URL编码的 JSON>
```

### VS Code

```bash
code --add-mcp '{"name":"lanxin-board","command":"/绝对路径/lanxin-board","args":["mcp"]}'
```

(或 `settings.json` 的 `mcp.servers`)

### Gemini CLI

```bash
gemini mcp add -s user lanxin-board -- ~/.local/bin/lanxin-board mcp
```

(或 `~/.gemini/settings.json` 的 `mcpServers`)

### ZCode

编辑 `~/.zcode/cli/config.json`,在 `mcp` 键下添加:

```json
{ "lanxin-board": { "command": "/绝对路径/lanxin-board", "args": ["mcp"] } }
```

注:MCP 进程连接的是本机 daemon HTTP API,daemon 必须先运行(`lanxin-board daemon`)。MCP 默认 18 个只读工具;发送能力默认关闭。

## 4 开启 AI 总结(可选,--configure-ai)

```bash
curl -fsSL https://raw.githubusercontent.com/yi-nology/lanxin-board/main/scripts/get.sh | bash -s -- --configure-ai
```

向导:选预设(DeepSeek / Kimi / 通义千问 / 智谱 GLM / OpenAI / 自定义 OpenAI 兼容)→ 确认模型与每日预算 → 写入 `config.yaml` 的 `llm:` 块;密钥只从环境变量读取(`api_key_env`,默认 `LANXIN_BOARD_LLM_KEY`),绝不写入配置文件。

非交互(AI/脚本)直配:

```bash
LANXIN_BOARD_LLM_BASE_URL=… LANXIN_BOARD_LLM_MODEL=… ./scripts/install.sh --configure-ai
```

支持 `LANXIN_BOARD_LLM_KEY_ENV` / `BUDGET` / `INCLUDE_PRIVATE`。已安装用户可随时重跑更换网关;旧 `llm` 块会被整块替换。

## 5 安全边界

- AI 只装软件,不读消息;MCP 默认 18 个只读工具。
- 发送默认关闭:`lanxin_reply` 未注册;开启需 `mcp.allow_send=true` + `send_allowlist` 白名单 + 对话内二次确认;审计哈希链 `audit verify` 可验证。
- 数据目录 0700;看板地址自带访问令牌;凭证库 `~/.lanxin-board/credentials.json` 0600。

## 6 常见问题(指向主安装文档)

- 凭证申请/迁移 → [docs/install.md](install.md) 1.5
- 内网/离线安装(`LANXIN_BOARD_BASE` 镜像) → [docs/install.md](install.md) 2.4
- 卸载 → [docs/install.md](install.md) 8
- doctor 自检 → [docs/install.md](install.md) 7
