# 构建、测试与 CI

构建需要 Go 1.27、GNU Make 和 bash；交叉编译默认关闭 cgo，不依赖目标平台的 C 工具链。

## 本地构建

```bash
make help            # 列出可用目标
make build           # bin/kphase（当前平台）+ bin/kphase-linux-{amd64,arm64}
make build-linux     # 只交叉编译 linux/amd64 与 linux/arm64
make release         # 打包发布归档到 dist/release/
make clean           # 删除 bin/ 与 dist/
```

`make build` 通过 `-ldflags -X` 把 `COMMIT`（当前 git 短哈希）与 `DATE`（UTC
构建时间）写入 `bin/kphase`，可以用 `./bin/kphase version` 核对。变量可在命令行覆盖：

```bash
make build COMMIT=abc1234 DATE=2026-12-17T00:00:00Z
```

`make release` 先执行 `make build-linux`，然后生成：

- `dist/release/kphase-<release>-linux-amd64.tar.gz`
- `dist/release/kphase-<release>-linux-arm64.tar.gz`
- `dist/release/SHA256SUMS`

归档内是 `kphase`、`README.md`、`LICENSE`。`<release>` 取自
`internal/bom/bom.yaml` 的 `release` 字段（当前为 `v1.37.4-kp.1`）。

## 本地测试

```bash
make fmt-check       # 检查 gofmt -s 是否干净
make fmt             # 就地格式化
make vet             # GOOS=linux go vet ./...
make test            # go test ./... -count=1
make test-race       # go test -race ./... -count=1
make check-json      # JSON 导入策略专项检查
make ci              # CI 的本地等价检查：fmt-check vet test test-race build
```

## GitHub Actions

工作流位于 `.github/workflows/`，不需要额外 secrets；Go 版本从 `go.mod` 读取。

### CI（`ci.yml`）

在 push 到 `main`、pull request 和手动触发时运行，包含三个独立 job：

| Job | 内容 |
|---|---|
| Format and vet | `make fmt-check`、`make vet` |
| Unit tests | `make test`、`make test-race` |
| Build linux binaries | `make build`；校验 `version` 的 Commit/Built 输出与两个目标架构，并上传 7 天期二进制 artifact |

### 发布（`release.yml`）

只在推送 `v*` 标签时触发：先调用 `ci.yml` 跑完全部检查，再核对
`GITHUB_REF_NAME` 与 `internal/bom/bom.yaml` 的 `release` 字段一致，执行
`make release`，校验 `SHA256SUMS`，最后用内置 `GITHUB_TOKEN` 创建 GitHub
Release 并上传两个归档和校验和。已存在同名 Release 时会覆盖上传其中的资源。

发布流程：

1. 更新 `internal/bom/bom.yaml` 的 `release` 并提交；
2. 推送与 `release` 完全一致的标签，例如 `git tag v1.37.4-kp.1 && git push origin v1.37.4-kp.1`；
3. 在 Actions 页确认 `Release` 工作流通过。

标签与 BOM 的 `release` 不一致时工作流会直接失败。若仓库禁止
`GITHUB_TOKEN` 写入，需在仓库 Settings → Actions → General → Workflow
permissions 中允许 Read and write permissions，或使用具备 `contents: write`
权限的 token 重新运行 Release 工作流。
