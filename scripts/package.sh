#!/usr/bin/env bash
# 构建可分发归档：每个平台一个 tar.gz，内含二进制、README、SKILL 与安装脚本。
# 纯 Go SQLite 驱动，支持交叉编译；产物在 dist/。
set -euo pipefail

ROOT_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)"
VERSION="${VERSION:-$(git -C "$ROOT_DIR" describe --tags --always --dirty 2>/dev/null || echo dev)}"
OUT="$ROOT_DIR/dist"
STAGE="$(mktemp -d "${TMPDIR:-/tmp}/lanxin-board-dist.XXXXXX")"
trap 'rm -rf "$STAGE"' EXIT

mkdir -p "$OUT"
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
	mkdir -p "$dir"
	echo "构建 $name ..."
	(
		cd "$ROOT_DIR"
		CGO_ENABLED=0 GOOS="$goos" GOARCH="$goarch" \
			go build -trimpath -ldflags "-s -w -X main.version=$VERSION" \
			-o "$dir/lanxin-board" ./cmd/lanxin-board
	)
	cp "$ROOT_DIR/README.md" "$dir/README.md"
	mkdir -p "$dir/docs"
	cp "$ROOT_DIR/docs/install.md" "$dir/docs/install.md"
	mkdir -p "$dir/skills/lanxin-board"
	cp "$ROOT_DIR/skills/lanxin-board/SKILL.md" "$dir/skills/lanxin-board/SKILL.md"
	mkdir -p "$dir/scripts"
	cp "$ROOT_DIR/scripts/install.sh" "$dir/scripts/install.sh"
	chmod +x "$dir/lanxin-board" "$dir/scripts/install.sh"
	tar -czf "$OUT/$name.tar.gz" -C "$STAGE" "$name"
done

echo
echo "发布包已生成: $OUT"
ls -lh "$OUT"/*.tar.gz