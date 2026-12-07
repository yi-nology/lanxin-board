VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
PREFIX ?= $(HOME)/.local
BINARY ?= lanxin-board
LDFLAGS := -s -w -X main.version=$(VERSION)

.PHONY: all build test install uninstall service dist clean

all: build

build:
	go build -trimpath -ldflags '$(LDFLAGS)' -o $(BINARY) ./cmd/lanxin-board

# 完整测试：Go 全仓 + 前端 node:test
test:
	go test ./...
	node --test web/app_test.mjs

# 构建后安装到 $(PREFIX)/bin；数据目录默认 ~/.lanxin-board。
install: build
	./scripts/install.sh --binary ./$(BINARY) --prefix '$(PREFIX)'

# 只删除二进制与用户服务，保留数据；make uninstall PURGE=1 才会删数据。
uninstall:
	./scripts/install.sh --uninstall --prefix '$(PREFIX)' $(if $(PURGE),--purge,)

service:
	./scripts/install.sh --service --no-auth --prefix '$(PREFIX)'

# 生成 darwin/linux 四个平台的发布包（纯 Go，可交叉编译）。
dist:
	./scripts/package.sh

clean:
	rm -f $(BINARY)
	rm -rf dist