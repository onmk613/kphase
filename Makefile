SHELL   := /bin/bash
BIN_DIR := bin
BINARY  := kphase

COMMIT  ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo unknown)
DATE    ?= $(shell date -u +%Y-%m-%dT%H:%M:%SZ)
LDFLAGS := -X github.com/onmk613/kphase/internal/cli/version/Commit=$(COMMIT) -X github.com/onmk613/kphase/internal/cli/version/BuildDate=$(DATE)
RELEASE_LDFLAGS := $(LDFLAGS) -s -w

.DEFAULT_GOAL := build
.PHONY: build fmt vet test test-race check-json

build:
	@mkdir -p $(BIN_DIR)
	# 编译当前主机版本, 默认只支持linux, 此版本二进制只是测试用的
	CGO_ENABLED=0 go build -trimpath \
		-ldflags "$(RELEASE_LDFLAGS)" -o $(BIN_DIR)/$(BINARY) ./cmd/kphase

	# 编译linux amd64版本
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath \
    	-ldflags "$(RELEASE_LDFLAGS)" -o $(BIN_DIR)/$(BINARY)-linux-amd64 ./cmd/kphase

	# 编译linux arm64版本
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath \
    	-ldflags "$(RELEASE_LDFLAGS)" -o $(BIN_DIR)/$(BINARY)-linux-arm64 ./cmd/kphase

fmt:
	gofmt -w ./...

vet:
	GOOS=linux go vet ./...

test:
	go test ./... -count=1

check-json:
	go test ./internal/jsonx -run TestJSONImportPolicy -count=1

test-race:
	go test -race ./... -count=1
