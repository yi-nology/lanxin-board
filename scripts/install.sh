#!/usr/bin/env bash
# lanxin-board 一键安装：构建二进制、准备数据目录、生成配置/MCP 片段，
# 可选授权与 macOS launchd / Linux systemd 用户服务。
#
# 使用 shellkit（https://github.com/yi-nology/shellkit）的日志、错误、原子
# 文件写入、trap 清理与 run/dry-run 约定；不读取或打印 app_secret/token/LLM key。
set -euo pipefail

SCRIPT_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
ROOT_DIR="$(cd -- "$SCRIPT_DIR/.." && pwd)"
SHELLKIT_MODULES="${SHELLKIT_MODULES:-error log fs run trap os svc}"
export SHELLKIT_MODULES
# shellcheck source=../vendor/shellkit/lib/bootstrap.sh
. "$ROOT_DIR/third_party/shellkit/lib/bootstrap.sh"
require_bash 3 2 || exit $?

PREFIX="${PREFIX:-$HOME/.local}"
BIN_DIR="$PREFIX/bin"
BIN="$BIN_DIR/lanxin-board"
DATA_DIR="${LANXIN_BOARD_HOME:-$HOME/.lanxin-board}"
CONFIG="$DATA_DIR/config.yaml"
MCP_JSON="$DATA_DIR/mcp.json"
DO_AUTH=1
DO_SERVICE=0
DO_MCP_CLAUDE=0
UNINSTALL=0
PURGE=0
BUILD_BIN=""

print_usage() {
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

while (($#)); do
	case "$1" in
	--prefix)
		PREFIX="${2:?--prefix 需要目录}"
		shift 2
		;;
	--data-dir)
		DATA_DIR="${2:?--data-dir 需要目录}"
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
	--dry-run)
		SHELLKIT_DRY_RUN=1
		SHELLKIT_DRY_RUN_FILES=1
		export SHELLKIT_DRY_RUN SHELLKIT_DRY_RUN_FILES
		shift
		;;
	--uninstall) UNINSTALL=1; shift ;;
	--purge) PURGE=1; shift ;;
	-h | --help) print_usage; exit 0 ;;
	*)
		print_usage >&2
		die "$SK_USAGE" "未知参数: $1"
		;;
	esac
done

if ((PURGE && !UNINSTALL)); then
	die "$SK_USAGE" "--purge 只能与 --uninstall 一起使用"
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

xmlescape() {
	printf '%s' "$1" | sed 's/&/\&amp;/g; s/</\&lt;/g; s/>/\&gt;/g'
}

jsonescape() {
	printf '%s' "$1" | sed 's/\\/\\\\/g; s/"/\\"/g'
}

stop_service() {
	if [ "$(svc_platform)" = "launchd" ]; then
		local plist="$HOME/Library/LaunchAgents/com.lanxin-board.daemon.plist"
		if [ -f "$plist" ]; then
			run --no-die launchctl bootout "gui/$(id -u)" "$plist" || true
			run rm -f "$plist"
			log_info "已移除 launchd 服务: $plist"
		fi
	else
		local unit="${XDG_CONFIG_HOME:-$HOME/.config}/systemd/user/lanxin-board.service"
		if [ -f "$unit" ]; then
			run --no-die systemctl --user disable --now lanxin-board.service || true
			run rm -f "$unit"
			run --no-die systemctl --user daemon-reload || true
			log_info "已移除 systemd 用户服务: $unit"
		fi
	fi
}

if ((UNINSTALL)); then
	log_section "卸载 lanxin-board"
	stop_service
	if [ -e "$BIN" ]; then
		run rm -f "$BIN"
		if [ "${SHELLKIT_DRY_RUN:-0}" = "1" ]; then
			log_info "将删除: $BIN"
		else
			log_info "已删除: $BIN"
		fi
	else
		log_info "未找到已安装二进制: $BIN"
	fi
	if ((PURGE)); then
		run rm -rf "$DATA_DIR"
		if [ "${SHELLKIT_DRY_RUN:-0}" = "1" ]; then
			log_info "将删除数据目录: $DATA_DIR"
		else
			log_info "已删除数据目录: $DATA_DIR"
		fi
	else
		log_info "数据目录保留: $DATA_DIR（如需删除加 --purge）"
	fi
	exit 0
fi

# 1) 构建/准备二进制
# 发布包根目录自带二进制（没有 .git）；源码仓库里优先现场构建，避免误用旧产物。
if [ -z "$BUILD_BIN" ] && [ -x "$ROOT_DIR/lanxin-board" ] && [ ! -e "$ROOT_DIR/.git" ]; then
	BUILD_BIN="$ROOT_DIR/lanxin-board"
	log_info "使用随包二进制: $BUILD_BIN"
fi
TEMP_BIN=""
if [ -z "$BUILD_BIN" ]; then
	if ! require_cmd go; then
		die "$SK_PRECOND" "未找到 go。请安装 Go 1.26+，或先用 --binary 指定已构建的二进制。"
	fi
	TEMP_BIN="$(mktemp "${TMPDIR:-/tmp}/lanxin-board.XXXXXX")"
	trap_push "rm -f -- '$TEMP_BIN'"
	BUILD_BIN="$TEMP_BIN"
	log_section "构建 lanxin-board $VERSION"
	run go -C "$ROOT_DIR" build -trimpath -ldflags "-s -w -X main.version=$VERSION" -o "$BUILD_BIN" ./cmd/lanxin-board
elif [ ! -f "$BUILD_BIN" ]; then
	die "$SK_PRECOND" "二进制不存在: $BUILD_BIN"
fi
trap_install

fs_ensure_dir "$BIN_DIR" || die "$SK_ERR" "无法创建目录: $BIN_DIR"
fs_atomic_copy "$BUILD_BIN" "$BIN" 0755 || die "$SK_ERR" "安装二进制失败: $BIN"
log_ok "二进制: $BIN"

# 2) 数据目录与配置
fs_ensure_dir "$DATA_DIR" 700 || die "$SK_ERR" "无法创建数据目录: $DATA_DIR"
if [ -e "$CONFIG" ]; then
	log_info "配置已存在，保留: $CONFIG"
else
	DATA_DIR_YAML="$(printf '%s' "$DATA_DIR" | sed 's/\\/\\\\/g; s/"/\\"/g')"
	CONFIG_CONTENT="$(cat <<YAML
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
# AI 总结为可选能力：默认关闭（base_url 留空）。需要时取消注释并填入
# OpenAI 兼容网关与模型名，再设置 LANXIN_BOARD_LLM_KEY。
#llm:
#  base_url: https://api.openai.com/v1
#  model: gpt-4o-mini
#  api_key_env: LANXIN_BOARD_LLM_KEY
#  include_private: true
#  daily_call_budget: 200
mcp:
  allow_send: false
lanxin:
  profile: default
YAML
)"
	fs_atomic_write "$CONFIG" "$CONFIG_CONTENT" 600 || die "$SK_ERR" "写入配置失败: $CONFIG"
	log_ok "配置: $CONFIG"
fi

# 3) MCP 配置片段（只生成文件，不替用户改客户端）
BIN_JSON="$(jsonescape "$BIN")"
MCP_CONTENT="$(cat <<JSON
{
  "mcpServers": {
    "lanxin-board": {
      "command": "$BIN_JSON",
      "args": ["mcp"]
    }
  }
}
JSON
)"
fs_atomic_write "$MCP_JSON" "$MCP_CONTENT" 600 || die "$SK_ERR" "写入 MCP 配置失败: $MCP_JSON"
log_ok "MCP 配置片段: $MCP_JSON"
CLAUDE_CMD="claude mcp add lanxin-board -- $(printf '%q' "$BIN") mcp"
log_info "Claude Code 可执行: $CLAUDE_CMD"
if ((DO_MCP_CLAUDE)); then
	if command -v claude >/dev/null 2>&1; then
		log_info "注册到 Claude Code ..."
		if ! run --no-die claude mcp add lanxin-board -- "$BIN" mcp; then
			log_warn "claude mcp add 失败；可手动执行上面的命令"
		fi
	else
		log_warn "未找到 claude 命令，跳过自动注册"
	fi
fi

# 4) 授权（仅交互终端；非交互环境留给用户稍后执行）
if ((DO_AUTH)); then
	if [ ! -f "$HOME/.lansenger/sdk_state.json" ]; then
		log_warn "未找到 ~/.lansenger/sdk_state.json；请先安装 lansenger CLI 并写入 app 凭证（步骤见包内 docs/install.md「蓝信凭证」一节）"
	fi
	if [ ! -t 0 ]; then
		log_info "非交互终端，跳过授权；稍后执行: $BIN auth login"
	elif [ "${SHELLKIT_DRY_RUN:-0}" = "1" ]; then
		log_info "[dry-run] $BIN auth status（未授权时执行 auth login）"
	elif "$BIN" auth status 2>/dev/null | grep -q 'needs_auth=false'; then
		log_info "蓝信授权仍然有效，跳过 auth login"
	else
		log_info "开始蓝信授权（浏览器完成）..."
		if ! "$BIN" auth login; then
			log_warn "授权未完成；稍后可执行: $BIN auth login"
		fi
	fi
fi

# 5) 可选：用户级后台服务
if ((DO_SERVICE)); then
	LOG_DIR="$DATA_DIR/logs"
	fs_ensure_dir "$LOG_DIR" 700 || die "$SK_ERR" "无法创建日志目录: $LOG_DIR"
	if [ "$(svc_platform)" = "launchd" ]; then
		PLIST="$HOME/Library/LaunchAgents/com.lanxin-board.daemon.plist"
		fs_ensure_dir "$(dirname "$PLIST")" || die "$SK_ERR" "无法创建 LaunchAgents 目录"
		BIN_XML="$(xmlescape "$BIN")"
		LOG_XML="$(xmlescape "$LOG_DIR/daemon.log")"
		PLIST_CONTENT="$(cat <<PLIST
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
)"
		fs_atomic_write "$PLIST" "$PLIST_CONTENT" 600 || die "$SK_ERR" "写入 launchd plist 失败"
		log_ok "launchd: $PLIST"
		run --no-die launchctl bootout "gui/$(id -u)" "$PLIST" || true
		if [ "${SHELLKIT_DRY_RUN:-0}" = "1" ]; then
			log_info "将启动 launchd 服务（dry-run）"
		elif run --no-die launchctl bootstrap "gui/$(id -u)" "$PLIST"; then
			run --no-die launchctl kickstart -k "gui/$(id -u)/com.lanxin-board.daemon" || true
			log_ok "服务已启动；日志: $LOG_DIR/daemon.log"
		else
			log_warn "launchctl bootstrap 失败（SSH/无 GUI 会话常见）；可前台运行: $BIN daemon"
		fi
	elif [ "$(svc_platform)" = "systemd" ] && command -v systemctl >/dev/null 2>&1; then
		UNIT_DIR="${XDG_CONFIG_HOME:-$HOME/.config}/systemd/user"
		UNIT="$UNIT_DIR/lanxin-board.service"
		fs_ensure_dir "$UNIT_DIR" || die "$SK_ERR" "无法创建 systemd 用户目录"
		UNIT_CONTENT="$(cat <<UNIT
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
)"
		fs_atomic_write "$UNIT" "$UNIT_CONTENT" 600 || die "$SK_ERR" "写入 systemd unit 失败"
		log_ok "systemd 用户服务: $UNIT"
		run --no-die systemctl --user daemon-reload || true
		if [ "${SHELLKIT_DRY_RUN:-0}" = "1" ]; then
			log_info "将启动 systemd 用户服务（dry-run）"
		elif run --no-die systemctl --user enable --now lanxin-board.service; then
			log_ok "服务已启动；查看日志: journalctl --user -u lanxin-board -f"
		else
			log_warn "systemctl --user 启动失败；可前台运行: $BIN daemon"
		fi
	else
		log_warn "未找到 launchd/systemd；跳过服务安装"
	fi
	log_info "提示: 服务模式不会继承 shell 的 LANXIN_BOARD_LLM_KEY；需要 LLM 时请配置服务环境或前台运行。"
fi

log_section "安装完成"
log_info "启动: $BIN daemon"
log_info "看板: 终端打印的 http://127.0.0.1:8787/#k=... 链接"
log_info "自检: $BIN doctor"
log_info "MCP : $MCP_JSON"
if ((DO_SERVICE)); then
	log_info "服务已安装；改配置后重启服务，或前台运行排查。"
fi