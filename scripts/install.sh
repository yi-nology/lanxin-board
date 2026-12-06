#!/usr/bin/env bash
# lanxin-board 一键安装：构建二进制、准备数据目录、生成配置/MCP 片段，
# 可选授权与 macOS launchd / Linux systemd 用户服务。
#
# 不读取或打印 app_secret/token/LLM key；不会修改 ~/.lansenger/ 下的凭证库
# （除 lanxin-board auth login 的正常授权写回）。
set -euo pipefail

ROOT_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)"
PREFIX="${PREFIX:-$HOME/.local}"
BIN_DIR="$PREFIX/bin"
BIN="$BIN_DIR/lanxin-board"
DATA_DIR="${LANXIN_BOARD_HOME:-$HOME/.lanxin-board}"
CONFIG="$DATA_DIR/config.yaml"
MCP_JSON="$DATA_DIR/mcp.json"
DO_AUTH=1
DO_SERVICE=0
DO_MCP_CLAUDE=0
DRY_RUN=0
UNINSTALL=0
PURGE=0
BUILD_BIN=""

usage() {
	cat <<'USAGE'
用法: ./scripts/install.sh [选项]

  --prefix DIR       安装到 DIR/bin（默认 ~/.local）
  --data-dir DIR     数据目录（默认 ~/.lanxin-board）
  --binary PATH      使用已构建的二进制，跳过 go build
  --no-auth          不执行蓝信授权
  --service          安装并启动用户级后台服务（macOS launchd / Linux systemd）
  --no-service       不安装服务（默认）
  --mcp-claude       若存在 claude 命令，自动执行 claude mcp add
  --dry-run          只打印将执行的操作，不写文件
  --uninstall        停止服务并删除已安装的二进制（保留数据）
  --purge            与 --uninstall 连用，同时删除数据目录
  -h, --help         显示本帮助

环境变量: PREFIX, LANXIN_BOARD_HOME, VERSION
USAGE
}

say() { printf '%s\n' "$*"; }
warn() { printf '警告: %s\n' "$*" >&2; }
die() { printf '错误: %s\n' "$*" >&2; exit 1; }
run() {
	if ((DRY_RUN)); then
		printf '+ %s\n' "$*"
	else
		"$@"
	fi
}

# write_heredoc 把 stdin 写到文件并设权限；dry-run 只打印路径。
write_heredoc() {
	local path="$1" mode="$2"
	if ((DRY_RUN)); then
		printf '+ 写入 %s（%s）\n' "$path" "$mode"
		cat >/dev/null
	else
		cat >"$path"
		chmod "$mode" "$path"
	fi
}

xmlescape() {
	printf '%s' "$1" | sed 's/&/\&amp;/g; s/</\&lt;/g; s/>/\&gt;/g'
}

jsonescape() {
	printf '%s' "$1" | sed 's/\\/\\\\/g; s/"/\\"/g'
}

while (($#)); do
	case "$1" in
	--prefix)
		PREFIX="${2:?--prefix 需要目录}"
		BIN_DIR="$PREFIX/bin"
		BIN="$BIN_DIR/lanxin-board"
		shift 2
		;;
	--data-dir)
		DATA_DIR="${2:?--data-dir 需要目录}"
		CONFIG="$DATA_DIR/config.yaml"
		MCP_JSON="$DATA_DIR/mcp.json"
		shift 2
		;;
	--binary)
		BUILD_BIN="${2:?--binary 需要文件}"
		shift 2
		;;
	--no-auth) DO_AUTH=0; shift ;;
	--service) DO_SERVICE=1; shift ;;
	--no-service) DO_SERVICE=0; shift ;;
	--mcp-claude) DO_MCP_CLAUDE=1; shift ;;
	--dry-run) DRY_RUN=1; shift ;;
	--uninstall) UNINSTALL=1; shift ;;
	--purge) PURGE=1; shift ;;
	-h | --help) usage; exit 0 ;;
	*) usage >&2; die "未知参数: $1" ;;
	esac
done

if ((PURGE && !UNINSTALL)); then
	die "--purge 只能与 --uninstall 一起使用"
fi

# 统一转绝对路径：MCP 配置/服务文件里的 command 不能依赖当前目录。
abspath() {
	case "$1" in
	/*) printf '%s' "$1" ;;
	*) printf '%s/%s' "$PWD" "$1" ;;
	esac
}
PREFIX="$(abspath "$PREFIX")"
DATA_DIR="$(abspath "$DATA_DIR")"
BIN_DIR="$PREFIX/bin"
BIN="$BIN_DIR/lanxin-board"
CONFIG="$DATA_DIR/config.yaml"
MCP_JSON="$DATA_DIR/mcp.json"

VERSION="${VERSION:-$(git -C "$ROOT_DIR" describe --tags --always --dirty 2>/dev/null || echo dev)}"

stop_service() {
	if [[ "$(uname -s)" == "Darwin" ]]; then
		local plist="$HOME/Library/LaunchAgents/com.lanxin-board.daemon.plist"
		if [[ -f "$plist" ]]; then
			run launchctl bootout "gui/$(id -u)" "$plist" || true
			run rm -f "$plist"
			say "已移除 launchd 服务: $plist"
		fi
	elif command -v systemctl >/dev/null 2>&1; then
		local unit="${XDG_CONFIG_HOME:-$HOME/.config}/systemd/user/lanxin-board.service"
		if [[ -f "$unit" ]]; then
			run systemctl --user disable --now lanxin-board.service || true
			run rm -f "$unit"
			run systemctl --user daemon-reload || true
			say "已移除 systemd 用户服务: $unit"
		fi
	fi
}

if ((UNINSTALL)); then
	stop_service
	if [[ -e "$BIN" ]]; then
		run rm -f "$BIN"
		say "已删除: $BIN"
	else
		say "未找到已安装二进制: $BIN"
	fi
	if ((PURGE)); then
		run rm -rf "$DATA_DIR"
		say "已删除数据目录: $DATA_DIR"
	else
		say "数据目录保留: $DATA_DIR（如需删除加 --purge）"
	fi
	exit 0
fi

# 1) 构建/准备二进制
# 发布包根目录自带二进制（没有 .git）；源码仓库里优先现场构建，避免误用旧产物。
if [[ -z "$BUILD_BIN" && -x "$ROOT_DIR/lanxin-board" && ! -e "$ROOT_DIR/.git" ]]; then
	BUILD_BIN="$ROOT_DIR/lanxin-board"
	say "使用随包二进制: $BUILD_BIN"
fi
if [[ -z "$BUILD_BIN" ]]; then
	command -v go >/dev/null 2>&1 || die "未找到 go。请安装 Go 1.26+，或先用 --binary 指定已构建的二进制。"
	BUILD_BIN="$(mktemp "${TMPDIR:-/tmp}/lanxin-board.XXXXXX")"
	cleanup() { rm -f "$BUILD_BIN"; }
	trap cleanup EXIT
	say "构建 lanxin-board $VERSION ..."
	if ((DRY_RUN)); then
		printf '+ (cd %q && go build -trimpath -ldflags %q -o %q ./cmd/lanxin-board)\n' \
			"$ROOT_DIR" "-s -w -X main.version=$VERSION" "$BUILD_BIN"
	else
		(cd "$ROOT_DIR" && go build -trimpath -ldflags "-s -w -X main.version=$VERSION" -o "$BUILD_BIN" ./cmd/lanxin-board)
	fi
elif [[ ! -f "$BUILD_BIN" ]]; then
	die "二进制不存在: $BUILD_BIN"
fi

run mkdir -p "$BIN_DIR"
if ((DRY_RUN)); then
	printf '+ install -m 0755 %q %q\n' "$BUILD_BIN" "$BIN"
else
	install -m 0755 "$BUILD_BIN" "$BIN"
fi
say "二进制: $BIN"

# 2) 数据目录与配置
run install -d -m 700 "$DATA_DIR"
if [[ -e "$CONFIG" ]]; then
	say "配置已存在，保留: $CONFIG"
else
	DATA_DIR_YAML="$(printf '%s' "$DATA_DIR" | sed 's/\\/\\\\/g; s/"/\\"/g')"
	write_heredoc "$CONFIG" 600 <<YAML
# lanxin-board 配置（install.sh 生成；删掉文件即使用内置默认值）
server:
  listen: 127.0.0.1:8787
sync:
  interval: 120s
store:
  dsn: "$DATA_DIR_YAML/data/board.db"
  retention_days: 30
pending:
  max_age: 72h
llm:
  base_url: https://tokens.kylinos.cn/v1
  model: cec-ds-flash
  api_key_env: LANXIN_BOARD_LLM_KEY
  include_private: true
  daily_call_budget: 200
  allow_domains: ["kylinos.cn"]
mcp:
  allow_send: false
lanxin:
  profile: default
YAML
	say "配置: $CONFIG"
fi

# 3) MCP 配置片段（只生成文件，不替用户改客户端）
BIN_JSON="$(jsonescape "$BIN")"
write_heredoc "$MCP_JSON" 600 <<JSON
{
  "mcpServers": {
    "lanxin-board": {
      "command": "$BIN_JSON",
      "args": ["mcp"]
    }
  }
}
JSON
say "MCP 配置片段: $MCP_JSON"
CLAUDE_CMD="claude mcp add lanxin-board -- $(printf '%q' "$BIN") mcp"
say "Claude Code 可执行: $CLAUDE_CMD"
if ((DO_MCP_CLAUDE)); then
	if command -v claude >/dev/null 2>&1; then
		say "注册到 Claude Code ..."
		run claude mcp add lanxin-board -- "$BIN" mcp || warn "claude mcp add 失败；可手动执行上面的命令"
	else
		warn "未找到 claude 命令，跳过自动注册"
	fi
fi

# 4) 授权（仅交互终端；非交互环境留给用户稍后执行）
if ((DO_AUTH)); then
	if [[ ! -f "$HOME/.lansenger/sdk_state.json" ]]; then
		warn "未找到 ~/.lansenger/sdk_state.json；请先安装并配置 lansenger CLI（app 凭证）"
	fi
	if [[ ! -t 0 ]]; then
		say "非交互终端，跳过授权；稍后执行: $BIN auth login"
	elif ((DRY_RUN)); then
		printf '+ %q auth status（未授权时执行 auth login）\n' "$BIN"
	elif "$BIN" auth status 2>/dev/null | grep -q 'needs_auth=false'; then
		say "蓝信授权仍然有效，跳过 auth login"
	else
		say "开始蓝信授权（浏览器完成）..."
		if ! "$BIN" auth login; then
			warn "授权未完成；稍后可执行: $BIN auth login"
		fi
	fi
fi

# 5) 可选：用户级后台服务
if ((DO_SERVICE)); then
	LOG_DIR="$DATA_DIR/logs"
	run install -d -m 700 "$LOG_DIR"
	if [[ "$(uname -s)" == "Darwin" ]]; then
		PLIST="$HOME/Library/LaunchAgents/com.lanxin-board.daemon.plist"
		run mkdir -p "$(dirname "$PLIST")"
		BIN_XML="$(xmlescape "$BIN")"
		LOG_XML="$(xmlescape "$LOG_DIR/daemon.log")"
		write_heredoc "$PLIST" 600 <<PLIST
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key><string>com.lanxin-board.daemon</string>
  <key>ProgramArguments</key>
  <array><string>$BIN_XML</string><string>daemon</string></array>
  <key>RunAtLoad</key><true/>
  <key>KeepAlive</key><true/>
  <key>StandardOutPath</key><string>$LOG_XML</string>
  <key>StandardErrPath</key><string>$LOG_XML</string>
</dict>
</plist>
PLIST
		say "launchd: $PLIST"
		if ((DRY_RUN)); then
			printf '+ launchctl bootstrap gui/%s %q\n' "$(id -u)" "$PLIST"
		else
			launchctl bootout "gui/$(id -u)" "$PLIST" >/dev/null 2>&1 || true
			if launchctl bootstrap "gui/$(id -u)" "$PLIST"; then
				launchctl kickstart -k "gui/$(id -u)/com.lanxin-board.daemon" || true
				say "服务已启动；日志: $LOG_DIR/daemon.log"
			else
				warn "launchctl bootstrap 失败（SSH/无 GUI 会话常见）；可前台运行: $BIN daemon"
			fi
		fi
	elif command -v systemctl >/dev/null 2>&1; then
		UNIT_DIR="${XDG_CONFIG_HOME:-$HOME/.config}/systemd/user"
		UNIT="$UNIT_DIR/lanxin-board.service"
		run mkdir -p "$UNIT_DIR"
		write_heredoc "$UNIT" 600 <<UNIT
[Unit]
Description=lanxin-board daemon
After=network-online.target

[Service]
Type=simple
ExecStart="$BIN" daemon
Restart=on-failure
RestartSec=5s

[Install]
WantedBy=default.target
UNIT
		say "systemd 用户服务: $UNIT"
		run systemctl --user daemon-reload
		if run systemctl --user enable --now lanxin-board.service; then
			say "服务已启动；查看日志: journalctl --user -u lanxin-board -f"
		else
			warn "systemctl --user 启动失败；可前台运行: $BIN daemon"
		fi
	else
		warn "未找到 systemd；跳过服务安装"
	fi
	say "提示: 服务模式不会继承 shell 的 LANXIN_BOARD_LLM_KEY；需要 LLM 时请配置服务环境或前台运行。"
fi

say ""
say "安装完成。"
say "  启动: $BIN daemon"
say "  看板: 终端打印的 http://127.0.0.1:8787/#k=... 链接"
say "  自检: $BIN doctor"
say "  MCP : $MCP_JSON"
if ((DO_SERVICE)); then
	say "  服务已安装；改配置后重启服务，或前台运行排查。"
fi