#!/usr/bin/env bash
# lanxin-board 一键安装入口（可直接 curl | bash）：
#
#   curl -fsSL https://raw.githubusercontent.com/yi-nology/lanxin-board/main/scripts/get.sh | bash
#
# 流程：解析平台 → 解析版本（默认最新 Release）→ 下载发布包与 SHA256SUMS
# → 校验 → 解压 → 交由包内 scripts/install.sh 完成安装（参数原样透传）。
#
# 环境变量：
#   LANXIN_BOARD_VERSION   固定版本（如 1.0.0 / v1.0.0）；默认 latest
#   LANXIN_BOARD_BASE      下载基址，默认 GitHub Release；内网镜像需保持
#                          {BASE}/{tag}/{filename} 布局（见 docs/install.md 2.4）
#   PREFIX / LANXIN_BOARD_HOME  透传给 install.sh
#
# 也可先下载审阅再执行：
#   curl -fsSL <上述地址> -o get.sh && less get.sh && bash get.sh
set -euo pipefail

REPO="${LANXIN_BOARD_REPO:-yi-nology/lanxin-board}"
BASE="${LANXIN_BOARD_BASE:-https://github.com/$REPO/releases/download}"
WANT_VERSION="${LANXIN_BOARD_VERSION:-latest}"

say() { printf '==> %s\n' "$*"; }
die() { printf '错误: %s\n' "$*" >&2; exit 1; }

# 平台 → 发布包三元组（与 scripts/package.sh 的 targets 保持一致）
os="$(uname -s)"
arch="$(uname -m)"
case "$os" in
Darwin) goos=darwin ;;
Linux) goos=linux ;;
*) die "不支持的操作系统: $os（支持 macOS / Linux）" ;;
esac
case "$arch" in
arm64 | aarch64) goarch=arm64 ;;
x86_64 | amd64) goarch=amd64 ;;
*) die "不支持的 CPU 架构: $arch（支持 x86_64 / arm64）" ;;
esac

# 版本解析：latest 时跟随 releases/latest 的 302 拿到真实 tag（免 API、无速率限制）
if [ "$WANT_VERSION" = "latest" ]; then
	say "解析最新版本…"
	final_url="$(curl -fsSL -o /dev/null -m 30 -w '%{url_effective}' \
		"https://github.com/$REPO/releases/latest" 2>/dev/null || true)"
	tag="$(basename "${final_url:-}")"
	[ -n "$tag" ] && [ "$tag" != "latest" ] ||
		die "无法解析最新版本（GitHub 不可达？）。可设置 LANXIN_BOARD_VERSION=1.0.0 固定版本，或用 LANXIN_BOARD_BASE 指向内网镜像；离线安装见 docs/install.md 2.4"
else
	tag="$WANT_VERSION"
	case "$tag" in v*) ;; *) tag="v$tag" ;; esac
fi

file="lanxin-board_${tag#v}_${goos}_${goarch}.tar.gz"
url="$BASE/$tag/$file"
say "目标: $url"

tmp="$(mktemp -d "${TMPDIR:-/tmp}/lanxin-get.XXXXXX")"
trap 'rm -rf "$tmp"' EXIT

say "下载发布包…（慢速网络可能需要 1-3 分钟）"
# --progress-bar：单行进度条；管道场景下不刷屏
curl -fL --progress-bar --retry 3 --retry-delay 2 -m 600 -o "$tmp/$file" "$url" || {
	printf '错误: 下载失败 %s\n' "$url" >&2
	printf '  · GitHub 不可达时：设置 LANXIN_BOARD_BASE 指向内网镜像（保持 {BASE}/{tag}/{文件名} 布局）\n' >&2
	printf '  · 或使用离线发布包安装，见 docs/install.md「内网 / 离线安装」\n' >&2
	exit 1
}

say "校验 SHA256…"
if curl -fsSL --retry 2 -m 60 -o "$tmp/SHA256SUMS" "$BASE/$tag/SHA256SUMS" 2>/dev/null; then
	want="$(grep "  $file\$" "$tmp/SHA256SUMS" | awk '{print $1}' | head -1 || true)"
	if [ -z "$want" ]; then
		printf '警告: SHA256SUMS 中未找到 %s，跳过校验\n' "$file" >&2
	elif command -v shasum >/dev/null 2>&1; then
		got="$(shasum -a 256 "$tmp/$file" | awk '{print $1}')"
		[ "$got" = "$want" ] || die "SHA256 校验失败（期望 $want，实际 $got）"
		say "SHA256 校验通过"
	elif command -v sha256sum >/dev/null 2>&1; then
		got="$(sha256sum "$tmp/$file" | awk '{print $1}')"
		[ "$got" = "$want" ] || die "SHA256 校验失败（期望 $want，实际 $got）"
		say "SHA256 校验通过"
	else
		printf '警告: 本机无 shasum/sha256sum，跳过校验\n' >&2
	fi
else
	printf '警告: 无法下载 SHA256SUMS，跳过校验（镜像未托管校验文件？）\n' >&2
fi

say "解压…"
mkdir -p "$tmp/x"
tar -xzf "$tmp/$file" -C "$tmp/x" 2>/dev/null ||
	die "解压失败（文件可能损坏，重新执行即可）"
inner="$(find "$tmp/x" -name install.sh -type f | head -1)"
[ -n "$inner" ] || die "发布包内未找到 scripts/install.sh"

# curl | bash 会把 stdin 变成管道，安装脚本的交互读不到键盘；恢复到控制终端。
# 先在子 shell 里探测 /dev/tty 是否可打开（无终端的环境会失败但不退出主脚本）。
if [ ! -t 0 ] && ( : < /dev/tty ) 2>/dev/null; then
	exec < /dev/tty
fi

say "运行安装脚本…"
cd "$(dirname "$inner")/.."
exec ./scripts/install.sh "$@"
