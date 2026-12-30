# 构建、测试与 CI

构建需要 Go 1.27、GNU Make 和 bash；交叉编译默认关闭 cgo，不依赖目标平台的 C 工具链。
运行 `make lint` / `make ci` 还需要安装 golangci-lint v2（配置见仓库根目录的 `.golangci.yml`）。

## 本地构建

```bash
make help            # 列出可用目标
make build           # bin/kphase（当前平台）+ bin/kphase-linux-{amd64,arm64}
make build-linux     # 只交叉编译 linux/amd64 与 linux/arm64
make release         # 重新编译 linux 二进制并生成 dist/release/
make stage-release   # 仅用 bin/kphase-linux-* 生成 dist/release/（不重新编译）
make clean           # 删除 bin/ 与 dist/
```

`make build` 通过 `-ldflags -X` 把 `COMMIT`（当前 git 短哈希）与 `DATE`（UTC
构建时间）写入 `bin/kphase`，可以用 `./bin/kphase version` 核对。变量可在命令行覆盖：

```bash
make build COMMIT=abc1234 DATE=2026-12-17T00:00:00Z
```

`make release` 先执行 `make build-linux`，再调用 `make stage-release`，把编译好的
Linux 二进制复制到 `dist/release/` 并生成校验和。`make stage-release` 本身不编译，
只使用 `bin/kphase-linux-{amd64,arm64}` 中已有的文件。发布产物包括：

- `dist/release/kphase-linux-amd64`
- `dist/release/kphase-linux-arm64`
- `dist/release/SHA256SUMS`

发布产物只包含这两个二进制和 `SHA256SUMS`；源码包由 GitHub Release 按 tag
自动生成，离线物料包（`kphase bundle pack` 的 `.tar.zst`）体积大，不随
Release 上传。`<release>` 取自 `internal/bom/bom.yaml` 的 `release` 字段
（当前为 `v1.37.4-kp.1.0`）。

## 本地测试

```bash
make fmt-check       # 检查 gofmt -s 是否干净
make fmt             # 就地格式化
make vet             # GOOS=linux go vet ./...
make lint            # GOOS=linux golangci-lint run ./...（只检查生产代码）
make test            # go test ./... -count=1
make test-race       # go test -race ./... -count=1
make check-json      # JSON 导入策略专项检查
make ci              # CI 的本地等价检查：fmt-check vet lint test test-race build
```

### 测试代码组织

- 测试与实现同目录、同 package。一个测试文件只覆盖一类行为，文件名用主题
  （如 `check_test.go`、`run_test.go`、`restart_test.go`、`dry_run_test.go`），
  不按编写顺序把无关测试堆在同一文件。
- 多个文件共享的 fake、fixture 与断言 helper 放在 `helpers_test.go` 或
  `fakes_test.go`，只定义一次。
- 测试名保持 `Test<对象><行为>`；同一行为的多个输入优先用表驱动子测试，
  失败消息写出实际值与期望值。
- 临时目录用 `t.TempDir()`；修改环境变量、当前目录或包级状态的测试要在
  `t.Cleanup` 中恢复，不依赖测试执行顺序。
- 单元测试不要求 root；Linux 专属行为使用文件名后缀或 build tag
  （例如已有的 `*_linux_test.go`）。
- 改完某个包至少运行 `go test ./<pkg> -count=1`；提交前运行 `make ci`。

## GitHub Actions

工作流位于 `.github/workflows/`，不需要额外 secrets；Go 版本从 `go.mod` 读取。

### CI（`ci.yml`）

在 push 到 `main`、pull request 和手动触发时运行，包含三个独立 job：

| Job | 内容 |
|---|---|
| Format, vet and lint | `make fmt-check`、`make vet`、`make lint`（golangci-lint v2.16.0） |
| Unit tests | `make test`、`make test-race` |
| Build linux binaries | `make build`；校验 `version` 的 Commit/Built 输出与两个目标架构，并上传 7 天期二进制 artifact |

### 发布（`release.yml`）

只在推送 `v*` 标签时触发：先调用 `ci.yml` 跑完全部检查，再核对
`GITHUB_REF_NAME` 与 `internal/bom/bom.yaml` 的 `release` 字段一致；随后下载 CI
build job 上传的 `kphase-linux-binaries` artifact，执行 `make stage-release`
（不重新编译），校验 `SHA256SUMS`，最后用内置 `GITHUB_TOKEN` 创建 GitHub Release
并上传两个 Linux 二进制和校验和。发布的就是 CI 本次构建并验证的同一份二进制。
已存在同名 Release 时工作流直接失败，不覆盖已发布资产；如需重新发布，应先人工删除旧
Release，再重新运行工作流（会重新执行 CI 并重新生成待发布二进制）。

发布流程：

1. 更新 `internal/bom/bom.yaml` 的 `release` 并提交；
2. 推送与 `release` 完全一致的标签，例如 `git tag v1.37.4-kp.1.0 && git push origin v1.37.4-kp.1.0`；
3. 在 Actions 页确认 `Release` 工作流通过。

标签与 BOM 的 `release` 不一致时工作流会直接失败。若仓库禁止
`GITHUB_TOKEN` 写入，需在仓库 Settings → Actions → General → Workflow
permissions 中允许 Read and write permissions，或使用具备 `contents: write`
权限的 token 重新运行 Release 工作流。
