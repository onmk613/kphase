SHELL   := /bin/bash
BIN_DIR := bin
DIST_DIR := dist
RELEASE_DIR := $(DIST_DIR)/release
BINARY  := kphase
GO      ?= go
GOLANGCI_LINT ?= golangci-lint

VERSION ?= $(shell awk '/^release:/ {print $$2; exit}' internal/bom/bom.yaml)
COMMIT  ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo unknown)
DATE    ?= $(shell date -u +%Y-%m-%dT%H:%M:%SZ)
LDFLAGS := -X github.com/onmk613/kphase/internal/cli/version.Commit=$(COMMIT) -X github.com/onmk613/kphase/internal/cli/version.BuildDate=$(DATE)
RELEASE_LDFLAGS := $(LDFLAGS) -s -w

PLATFORMS := linux/amd64 linux/arm64

.DEFAULT_GOAL := build
.PHONY: help build build-local build-linux release stage-release fmt fmt-check vet lint test test-race check-json ci clean

help: ## 显示可用目标
	@awk 'BEGIN {FS = ":.*## "} /^[a-zA-Z0-9_-]+:.*## / {printf "  %-12s %s\n", $$1, $$2}' $(MAKEFILE_LIST)

build: build-local build-linux ## 编译本机 + linux/amd64 + linux/arm64 二进制

build-local: ## 只编译当前平台到 bin/kphase
	@mkdir -p $(BIN_DIR)
	CGO_ENABLED=0 $(GO) build -trimpath \
		-ldflags "$(RELEASE_LDFLAGS)" -o $(BIN_DIR)/$(BINARY) ./cmd/kphase

build-linux: ## 交叉编译 linux/amd64 与 linux/arm64
	@mkdir -p $(BIN_DIR)
	@set -e; for platform in $(PLATFORMS); do \
		arch="$${platform#*/}"; \
		echo "build $$platform"; \
		CGO_ENABLED=0 GOOS=linux GOARCH="$$arch" $(GO) build -trimpath \
			-ldflags "$(RELEASE_LDFLAGS)" -o "$(BIN_DIR)/$(BINARY)-linux-$$arch" ./cmd/kphase; \
	done

release: build-linux ## 重新编译 linux 二进制并复制到 dist/release/ 后生成 SHA256SUMS
	@$(MAKE) --no-print-directory stage-release

stage-release: ## 用 bin/ 中已构建的 linux 二进制生成 dist/release/（不重新编译）
	@set -euo pipefail; rm -rf "$(RELEASE_DIR)"; mkdir -p "$(RELEASE_DIR)"; \
	for platform in $(PLATFORMS); do \
		arch="$${platform#*/}"; \
		src="$(BIN_DIR)/$(BINARY)-linux-$$arch"; \
		if [ ! -f "$$src" ]; then \
			echo "missing build artifact $$src; run 'make build-linux' first" >&2; \
			exit 1; \
		fi; \
		cp "$$src" "$(RELEASE_DIR)/$(BINARY)-linux-$$arch"; \
	done; \
	cd "$(RELEASE_DIR)"; \
	if command -v sha256sum >/dev/null 2>&1; then sha256sum $(BINARY)-linux-* > SHA256SUMS; \
	else shasum -a 256 $(BINARY)-linux-* > SHA256SUMS; fi; \
	echo "release $(VERSION): $(RELEASE_DIR)/"

fmt: ## 用 gofmt -s 格式化
	@git ls-files -z --cached --others --exclude-standard -- '*.go' | while IFS= read -r -d '' f; do [ -f "$$f" ] && printf '%s\0' "$$f"; done | xargs -0 gofmt -w -s

fmt-check: ## 检查 gofmt -s 是否干净
	@unformatted="$$(git ls-files -z --cached --others --exclude-standard -- '*.go' | while IFS= read -r -d '' f; do [ -f "$$f" ] && printf '%s\0' "$$f"; done | xargs -0 gofmt -l -s)"; \
	if [ -n "$$unformatted" ]; then \
		echo "以下文件未经 gofmt -s 格式化："; echo "$$unformatted"; exit 1; \
	fi

vet: ## 以 linux 为目标运行 go vet
	GOOS=linux $(GO) vet ./...

lint: ## 以 linux 为目标运行 golangci-lint（配置见 .golangci.yml）
	GOOS=linux $(GOLANGCI_LINT) run ./...

test: ## 运行全部测试（不缓存）
	$(GO) test ./... -count=1

test-race: ## 运行带 race detector 的测试
	$(GO) test -race ./... -count=1

check-json: ## 运行 JSON 导入策略检查
	$(GO) test ./internal/jsonx -run TestJSONImportPolicy -count=1

ci: fmt-check vet lint test test-race build ## 本地复跑 CI 的核心检查

clean: ## 删除编译与打包产物（bin/、dist/）
	rm -rf $(BIN_DIR) $(DIST_DIR)
