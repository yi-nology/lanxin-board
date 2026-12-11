# 安装与首次运行

本文覆盖从一台干净机器到「看板可用 + MCP 可接入」的完整流程，以及常见故障排查。
更短的命令速查见 README「安装（从 0 到 1）」。

## 1. 前置条件

| 项 | 要求 |
| --- | --- |
| 系统 | macOS 12+ 或 Linux（x86_64 / arm64） |
| Go（源码安装） | 1.26+，`go version` 可用 |
| 蓝信凭证 | 管理员发放的 app 凭证（`app_id`/`app_secret` 与网关地址），运行 `auth init` 录入（见 [1.5 蓝信凭证](#15-蓝信凭证app-凭证)） |
| 蓝信 | 已有可登录账号；首次授权需要浏览器 |
| 网络 | 能访问蓝信网关；如用 AI 总结，还需访问所配的 OpenAI 兼容网关 |
| 端口 | 默认 `127.0.0.1:8787` 未被占用 |

## 1.5 蓝信凭证（app 凭证）

`lanxin-board` 使用自有凭证库 `~/.lanxin-board/credentials.json`（0600），
不再依赖 lansenger CLI。该文件里有两类数据：

| 内容 | 说明 |
| --- | --- |
| `profiles.<name>.app_id / app_secret / api_gateway_url / passport_url` | **app 凭证**：构造 OAuth 授权链接用，一次配置长期有效 |
| `profiles.<name>.user_tokens.*` | **用户授权**：`auth login` 后写入，约 30 天需续期 |

获取方式（三选一）：

1. **`lanxin-board auth init`（推荐）**：向蓝信管理员/运维申请本应用的
   `app_id + app_secret` 与 `api_gateway_url` / `passport_url`，按提示录入；
   脚本/AI 向导可用 flags 非交互写入（`--app-id` 等，见 `auth init --help`）。
2. **机器上已有 lansenger CLI 凭证**：任意 board 命令首次运行时自动把
   `~/.lansenger/sdk_state.json` 整份迁移到自有凭证库（含用户 token，授权
   不丢）；旧文件保留不动，lansenger CLI 不受影响。迁移后两边各自续期，
   互不影响。
3. **复制其他机器的 `credentials.json`**（0600）。

> ⚠️ 多机共用同一份 `user_tokens` 时，任一机器刷新 token 可能使另一台的
> 登录态失效。新机器推荐只录入 app 凭证、再在新机上重新 `auth login`
> （或使用独立 profile），互不影响。

没有凭证时的报错对照：`未找到蓝信 app 凭证（profile ...）` —— 即本节的
app 凭证缺失，先执行 `lanxin-board auth init`，再 `lanxin-board auth login`。

## 2. 安装

### 2.0 一键安装（curl，推荐）

```bash
curl -fsSL https://raw.githubusercontent.com/yi-nology/lanxin-board/main/scripts/get.sh | bash
```

`get.sh` 做四件事：识别 OS/CPU → 解析版本（默认跟随最新 Release，也可
`LANXIN_BOARD_VERSION=1.2.0` 固定）→ 下载发布包并**校验 SHA256** → 调用包内
`scripts/install.sh` 完成安装。要点：

- **参数透传**：`| bash -s -- --service`、`--no-auth`、`--prefix DIR` 等
  与 2.1/2.2 的选项完全一致
- **先审阅再执行**：`curl -fsSL <地址> -o get.sh && less get.sh && bash get.sh`
- **内网镜像**：`LANXIN_BOARD_BASE=https://mirror.example.com/lanxin-board/releases/download`
  （需保持 `{BASE}/{tag}/{文件名}` 布局，可连同 `SHA256SUMS` 一起镜像）
- GitHub 不可达时脚本会明确报错并给出镜像/离线两条出路（见 2.4）
- **网络抖动**：管道中断（如 `curl: (56) Recv failure`）时直接重跑即可，
  安装脚本是幂等的；不稳定网络可用重试循环：

  ```bash
  for i in 1 2 3; do curl -fsSL https://raw.githubusercontent.com/yi-nology/lanxin-board/main/scripts/get.sh | bash && break; sleep 2; done
  ```

### 2.1 源码一键安装

```bash
cd lanxin-board
./scripts/install.sh
```

安装脚本是幂等的：重复执行只会更新二进制；已有 `config.yaml` 不会被覆盖。

### 2.2 发布包安装

```bash
tar -xzf lanxin-board_<version>_<os>_<arch>.tar.gz
cd lanxin-board_<version>_<os>_<arch>
./scripts/install.sh
```

包内已有二进制；脚本检测到没有 `.git` 时会直接使用它，不会调用 Go。

### 2.3 安装了哪些文件

| 路径 | 说明 |
| --- | --- |
| `~/.local/bin/lanxin-board` | 二进制（可用 `--prefix` 改） |
| `~/.lanxin-board/config.yaml` | 配置，0600；不存在时用内置默认值；也可在「设置 → 系统配置」编辑 |
| `~/.lanxin-board/mcp.json` | MCP 客户端配置片段，0600 |
| `~/.lanxin-board/data/board.db` | SQLite（首次 daemon 启动创建） |
| `~/.lanxin-board/board-token` | 本地 API token（daemon 创建） |
| `~/.lanxin-board/credential-backup.json` | 蓝信 app 凭证备份（授权后） |
| `~/.lanxin-board/logs/daemon.log` | 仅服务模式 |

`~/.lanxin-board/credentials.json` 是 board 自有凭证库（0600），安装脚本不会
改写它；只有 `auth init` / `auth login` 会写回。机器上存在旧的
`~/.lansenger/sdk_state.json` 且新库缺凭证时，首次运行会自动迁移，旧文件保留。

### 2.4 内网 / 离线安装

内网机器常无法访问 GitHub（`git clone` 与 Release 下载都会失败）。三种可用路径：

1. **发布包直传（推荐）**：在能上网的机器下载 Release 包， scp 到目标机后按
   2.2 节安装：

   ```bash
   scp lanxin-board_1.2.0_linux_arm64.tar.gz user@host:~
   ssh user@host 'tar -xzf lanxin-board_1.2.0_linux_arm64.tar.gz && cd lanxin-board_1.2.0_linux_arm64 && ./scripts/install.sh'
   ```

2. **内网 Git 镜像**：若组织有 GitHub 镜像（如 gitea/gitlab mirror），用镜像地址
   clone 后按 2.1 节源码安装。

3. **源码 + 国内 Go 代理**：模块下载被墙时换 GOPROXY：

   ```bash
   GOPROXY=https://goproxy.cn,direct go build -o lanxin-board ./cmd/lanxin-board
   ```

> 离线环境验证：`lanxin-board doctor` 全绿（LLM 项 WARN 可忽略，AI 是可选能力）
> 即安装成功。

## 3. 首次授权

```bash
lanxin-board auth login
```

- macOS 会自动打开浏览器；Linux 会打印授权 URL，在任意浏览器完成即可。
- 等待本机回调，看到「授权成功」即完成。
- **SSH / 无浏览器环境**：回调落在**运行命令的机器**的 `127.0.0.1:8765`。
  在自己电脑上开端口转发后远程执行，回调经隧道回到目标机：
  ```bash
  ssh -L 8765:127.0.0.1:8765 user@目标机 'lanxin-board auth login'
  ```
  然后在自己电脑的浏览器打开打印的授权 URL 即可。目标机有常驻 GUI 登录会话
  （如 Mac mini）时，`auth login` 弹出的浏览器可能直接自动完成授权。
  目标机连回调端口都不通时，取授权后回调地址里的 `code=` 参数，
  执行 `lanxin-board auth code <CODE>` 手动完成。
- 检查：

```bash
lanxin-board auth status
# needs_auth=false 且 remaining_days > 0 即正常
```

- 看板「设置 → 蓝信授权」也有完整流程：显示授权状态/到期时间，点击「浏览器授权」
  会在 `127.0.0.1:8765` 起本地回调并轮询；浏览器没回调成功时可手动粘贴授权码，
  也可以取消等待。和终端 `auth login` / `auth code` 使用同一套凭证库（`~/.lanxin-board/credentials.json`）。

refresh token 约 30 天硬过期，无法自动续期；到期后重新 `auth login`，或在看板
「设置 → 重新授权」。

## 3.5 开启 AI 总结（可选）

看板不配置 AI 也能完整使用（规则摘要兜底）。要开启：

1. 复制示例：`cp examples/config.example.yaml ~/.lanxin-board/config.yaml`（已有则编辑），
   取消 `llm:` 段注释并填入网关地址与模型名：

   ```yaml
   llm:
     base_url: https://api.openai.com/v1   # 任意 OpenAI 兼容网关
     model: gpt-4o-mini
   ```

2. 设置密钥环境变量（变量名默认 `LANXIN_BOARD_LLM_KEY`，可用 `llm.api_key_env` 改）：
   `export LANXIN_BOARD_LLM_KEY=sk-...`（launchd/systemd 服务需写入服务环境）。

3. 重启 daemon；「设置 → AI 总结」显示已启用模型即成功。未开启时所有 AI 按钮
   自动隐藏，概览「今日总结」仍可一键生成规则摘要。

内网 IP 直连网关时才需要 `llm.allow_domains`（域名网关留空即可，自动放行
base_url 的主机名）。`lanxin.callback_addr` 仅在默认回调端口 8765 被占用或
开放平台登记了其他 redirect 时需要改。

## 4. 启动与首次同步

```bash
lanxin-board daemon
```

终端会打印形如 `http://127.0.0.1:8787/#k=<token>` 的地址。第一次启动会回看
`sync.bootstrap_days`（默认 7 天）建立基线，可能需要一两分钟；页面会自动刷新。

`#k=` 里的 token 会被页面保存到 localStorage 并从地址栏清除。**不要把这个链接
发到群里或截图外发**；它是本机 API 的访问凭证。丢了可以在设置页重新粘贴
`~/.lanxin-board/board-token`，或重启 daemon 看新链接。

## 5. 服务模式（可选）

```bash
./scripts/install.sh --service
# 或
make service
```

安装服务前请先停止前台运行的 daemon（Ctrl-C），避免 8787 端口与单实例锁冲突。

- macOS：`launchctl bootstrap gui/$UID ~/Library/LaunchAgents/com.lanxin-board.daemon.plist`
- Linux：`systemctl --user enable --now lanxin-board.service`
- 查看状态：
  - macOS：`launchctl print gui/$UID/com.lanxin-board.daemon`
  - Linux：`systemctl --user status lanxin-board`
- 卸载服务：`./scripts/install.sh --uninstall`（保留数据）。

服务环境不继承 shell 变量。需要 LLM 时二选一：

1. 前台运行 `lanxin-board daemon` 并 `export LANXIN_BOARD_LLM_KEY=...`；
2. 在 launchd plist 的 `EnvironmentVariables` 或 systemd 的
   `systemctl --user edit lanxin-board` 里配置 key（注意文件权限）。

## 6. 接入 MCP

安装脚本生成 `~/.lanxin-board/mcp.json`。以 Claude Code 为例：

```bash
claude mcp add lanxin-board -- "$HOME/.local/bin/lanxin-board" mcp
# 或安装时自动注册：
./scripts/install.sh --mcp-claude
```

ZCode/其他客户端把 `mcp.json` 里的 `mcpServers` 合并进自己的配置即可。MCP 进程
只调用本机 daemon 的 HTTP API，所以 **daemon 必须先运行**。

MCP 默认 18 个工具（开启发送后 19 个）、4 个资源、4 个提示词；看板「MCP」页会
展示当前实际注册清单。

## 7. doctor 自检

```bash
lanxin-board doctor
lanxin-board doctor -json
```

输出项：

| 检查 | 含义 | 处理 |
| --- | --- | --- |
| `config` | 配置能加载 | 看错误行，严格模式不接受未知键 |
| `data_dir` | 数据目录存在且 0700 | 首次安装可 WARN；`install -d -m 700` |
| `database` | SQLite 存在且 0600 | 首次启动前 WARN；启动 daemon 后复查 |
| `board_token` | 本地 API token 存在 | WARN 表示 daemon 尚未启动 |
| `lanxin_credentials` | 蓝信凭证库存在 | 缺失时执行 `auth init` 录入；录入后缺授权则执行 `auth login` |
| `auth` | 授权有效/到期 | `needs_auth=true` 或剩余 <24h 时重新授权 |
| `daemon` | `/api/health` 可访问 | 看 daemon 日志 |
| `port` | `server.listen` 端口可用 | 被其他服务占用时改 `server.listen` 换端口 |
| `llm` | `LANXIN_BOARD_LLM_KEY` 是否设置 | WARN 不影响规则摘要，只影响 AI 功能 |
| `mcp` | 打印 MCP 命令与 token 路径 | 复制到客户端配置 |

`FAIL` 退出码非 0；`WARN` 退出码 0。

## 8. 常见问题

### `go: command not found`

源码安装需要 Go；或使用发布包，或先用 `--binary` 指定已有二进制。

### `listen tcp 127.0.0.1:8787: bind: address already in use`

已有进程占用端口：

```bash
lsof -nP -iTCP:8787 -sTCP:LISTEN
```

停掉旧 daemon，或改 `config.yaml` 的 `server.listen`（同时记得改 MCP/页面地址）。

### 页面显示“未授权”

- 打开的是不带 `#k=` 的地址，或 localStorage 被清理。
- 设置页「本机访问令牌」粘贴 `~/.lanxin-board/board-token` 并保存；或重启 daemon
  使用新打印的链接。
- `doctor` 的 `daemon`/`board_token` 项可确认。

### `needs_auth=true` / refresh 到期

执行 `lanxin-board auth login`。refresh token 不能自动续期；到期前 24 小时
`auth status` 就会提示。

### 服务模式启动失败（macOS）

SSH/无 GUI 会话下 `launchctl bootstrap gui/...` 可能失败；先前台运行确认配置没
问题，再在桌面会话执行 `./scripts/install.sh --service`。查看
`~/Library/LaunchAgents/com.lanxin-board.daemon.plist` 与
`~/.lanxin-board/logs/daemon.log`。

### 服务模式启动失败（Linux）

确认使用 systemd 用户实例：

```bash
systemctl --user status lanxin-board
journalctl --user -u lanxin-board -n 100 --no-pager
```

注销后仍要运行：`loginctl enable-linger "$USER"`。

### LLM 一直显示未配置

`LANXIN_BOARD_LLM_KEY` 只在进程环境里读；服务模式不会继承 shell。前台运行时
`export` 后重启 daemon；或按第 5 节配置服务环境。没有 key 时功能不阻塞，
日报/分诊会自动降级或返回明确 503。

### 想彻底卸载

```bash
./scripts/install.sh --uninstall           # 停服务 + 删二进制，保留数据/配置
./scripts/install.sh --uninstall --purge   # 连 ~/.lanxin-board 一起删
```

不会删除 `~/.lanxin-board/credentials.json`（board 自有凭证库）；如需注销蓝信
授权，删除该文件或其中的用户 token 字段即可（app 凭证可保留）。
## 附：手工调试 MCP

`lanxin-board mcp` 是 stdio 服务端，靠 AI 客户端保持管道打开。用管道手工测试时
请在输入 JSON 后保持 stdin 不关闭（例如 `(echo '...'; sleep 3) | lanxin-board mcp`），
否则进程会随 stdin EOF 直接退出。
