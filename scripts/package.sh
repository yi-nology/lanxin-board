#!/usr/bin/env bash
# 构建可分发归档：每个平台一个 tar.gz，内含二进制、README、安装文档、SKILL、
# 安装脚本与 vendor 的 shellkit。纯 Go SQLite 驱动，支持交叉编译；产物在 dist/。
set -euo pipefail

SCRIPT_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
ROOT_DIR="$(cd -- "$SCRIPT_DIR/.." && pwd)"
SHELLKIT_MODULES="${SHELLKIT_MODULES:-error log fs run trap os}"
export SHELLKIT_MODULES
# shellcheck source=../third_party/shellkit/lib/bootstrap.sh
. "$ROOT_DIR/third_party/shellkit/lib/bootstrap.sh"
require_bash 3 2 || exit $?
require_cmd go tar || exit $?

VERSION="${VERSION:-$(git -C "$ROOT_DIR" describe --tags --always --dirty 2>/dev/null || echo dev)}"
OUT="$ROOT_DIR/dist"
STAGE="$(mktemp -d "${TMPDIR:-/tmp}/lanxin-board-dist.XXXXXX")"
trap_push "rm -rf -- '$STAGE'"
trap_install

fs_ensure_dir "$OUT" || die "$SK_ERR" "无法创建输出目录: $OUT"

# 能力探测用“实际试跑”而非 --help：libarchive bsdtar 支持 --no-xattrs
# 但 --help 不列出该选项（实测 grep 会漏判）。
TAR_EXTRA=()
if tar --no-xattrs -cf /dev/null -T /dev/null 2>/dev/null; then
	TAR_EXTRA+=(--no-xattrs)
fi

targets=(
	"darwin arm64"
	"darwin amd64"
	"linux amd64"
	"linux arm64"
)

for target in "${targets[@]}"; do
	read -r goos goarch <<<"$target"
	name="lanxin-board_${VERSION}_${goos}_${goarch}"
	dir="$STAGE/$name"
	fs_ensure_dir "$dir" || die "$SK_ERR" "无法创建暂存目录: $dir"
	log_section "构建 $name"
	run env CGO_ENABLED=0 GOOS="$goos" GOARCH="$goarch" \
		go -C "$ROOT_DIR" build -trimpath -ldflags "-s -w -X main.version=$VERSION" \
		-o "$dir/lanxin-board" ./cmd/lanxin-board
	fs_atomic_copy "$ROOT_DIR/README.md" "$dir/README.md" || die "$SK_ERR" "复制 README 失败"
	fs_atomic_copy "$ROOT_DIR/LICENSE" "$dir/LICENSE" || die "$SK_ERR" "复制 LICENSE 失败"
	fs_ensure_dir "$dir/examples" || die "$SK_ERR" "创建 examples 目录失败"
	fs_atomic_copy "$ROOT_DIR/examples/config.example.yaml" "$dir/examples/config.example.yaml" ||
		die "$SK_ERR" "复制配置示例失败"
	fs_atomic_copy "$ROOT_DIR/.env.example" "$dir/.env.example" ||
		die "$SK_ERR" "复制环境变量示例失败"
	fs_ensure_dir "$dir/docs" || die "$SK_ERR" "创建 docs 目录失败"
	fs_atomic_copy "$ROOT_DIR/CONTRIBUTING.md" "$dir/CONTRIBUTING.md" ||
		die "$SK_ERR" "复制贡献指南失败"
	fs_atomic_copy "$ROOT_DIR/docs/install.md" "$dir/docs/install.md" || die "$SK_ERR" "复制安装文档失败"
	fs_atomic_copy "$ROOT_DIR/docs/architecture.md" "$dir/docs/architecture.md" ||
		die "$SK_ERR" "复制架构文档失败"
	fs_atomic_copy "$ROOT_DIR/docs/rules.md" "$dir/docs/rules.md" || die "$SK_ERR" "复制规则文档失败"
	fs_atomic_copy "$ROOT_DIR/docs/user-guide.md" "$dir/docs/user-guide.md" || die "$SK_ERR" "复制使用手册失败"
	fs_ensure_dir "$dir/examples/rules" || die "$SK_ERR" "创建规则示例目录失败"
	run cp "$ROOT_DIR"/examples/rules/*.yaml "$dir/examples/rules/"
	fs_ensure_dir "$dir/skills/lanxin-board" || die "$SK_ERR" "创建 skills 目录失败"
	fs_atomic_copy "$ROOT_DIR/skills/lanxin-board/SKILL.md" "$dir/skills/lanxin-board/SKILL.md" ||
		die "$SK_ERR" "复制 SKILL 失败"
	fs_ensure_dir "$dir/scripts" || die "$SK_ERR" "创建 scripts 目录失败"
	fs_atomic_copy "$ROOT_DIR/scripts/install.sh" "$dir/scripts/install.sh" 0755 ||
		die "$SK_ERR" "复制安装脚本失败"
	fs_atomic_copy "$ROOT_DIR/scripts/get.sh" "$dir/scripts/get.sh" 0755 ||
		die "$SK_ERR" "复制一键安装入口失败"
	fs_ensure_dir "$dir/third_party" || die "$SK_ERR" "创建 third_party 目录失败"
	run cp -R "$ROOT_DIR/third_party/shellkit" "$dir/third_party/shellkit"
	fs_atomic_copy "$ROOT_DIR/third_party/README.md" "$dir/third_party/README.md" ||
		die "$SK_ERR" "复制 third_party 说明失败"
	fs_atomic_copy "$ROOT_DIR/third_party/plist.LICENSE" "$dir/third_party/plist.LICENSE" ||
		die "$SK_ERR" "复制 plist 许可证失败"
	# macOS bsdtar 默认写入 AppleDouble/xattr 扩展头，GNU tar 解压时会刷屏
	# "Ignoring unknown extended header keyword"；COPYFILE_DISABLE 消除
	# AppleDouble，--no-xattrs（tar 支持时）消除 xattr 扩展头。
	run env COPYFILE_DISABLE=1 tar ${TAR_EXTRA[@]+"${TAR_EXTRA[@]}"} -czf "$OUT/$name.tar.gz" -C "$STAGE" "$name"
	log_ok "$OUT/$name.tar.gz"
done

log_section "发布包已生成"
log_info "$OUT"
run ls -lh "$OUT"/*.tar.gz