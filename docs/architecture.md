# 架构与包边界

本文面向维护者，说明 kphase 的分层、依赖方向、安装调用流程以及常见改动的落点。用户使用向导见 [getting-started.md](getting-started.md)，命令与配置见 [cli-reference.md](cli-reference.md) 与 [cluster-config.md](cluster-config.md)。

## 核心模型

kphase 是单二进制、无守护进程、离线优先的 Kubernetes 安装/运维工具。核心是一条声明式流水线：

1. `cluster.yaml`、本机身份（`--node` / `node.yaml` / 网卡地址）、`BOM` 与路径约定是输入；
2. `install.Decide` 决定动作（`init` / `join` / `sync`）与本机要执行的 phase 集合；
3. 各 phase 用 `Check` 判断是否已经收敛，用 `Run` 让本机状态收敛到期望值；
4. `render` 离线、确定性地生成期望文件；`desired` 快照是本机之后 repair 的基线；
5. `install.commitInstall` 在所有 phase 成功后提交 `node.yaml`、`desired` 与配置缓存。

设计原则：

- phase 幂等、失败即停、不跨 phase 回滚；重跑同一条命令即可续跑；
- phase 顺序只由 `phase.CanonicalOrder` 决定；
- `init` / `join` / `node repair` 是同一执行路径的三种动作；
- 主机副作用集中在 phase / 组件库中；渲染与配置校验没有 Kubernetes 客户端，也不改主机。

## 分层与依赖方向

```
cmd/kphase
  └─ internal/cli                  Cobra 命令、flag 映射、输出格式
       └─ internal/install         动作/phase 计划、phase 执行、提交本机状态
            ├─ internal/phase      Phase 接口、注册表、Runner、state、等待参数
            │    └─ internal/phase/<name>   各 phase 适配层（彼此不 import）
            └─ 组件库              pki / hostinit / etcd / kubelet / controlplane /
                                   network / runtime / clusterops / join ...
                 └─ 基础库         config / bom / material / artifact / bininstall /
                                   render / systemd / identity / jsonx / util/*
```

上图按主要调用方向绘制；`render` 会被多个 phase 和组件库使用，但方向不变：

- 基础库与组件库**不得**导入 `internal/phase`、`internal/install`、`internal/cli`；
- `internal/install` 可以导入 `internal/phase` 与组件库，但**不得**导入 `internal/cli`；
- `internal/cli` 及其子包可以使用 `install`、`phase` 与组件库，子包之间也可互相使用；`internal/cli` 不得被其自身与 `cmd/` 之外的包导入；
- 各 phase 实现只导入 `internal/phase`（框架）和组件/基础库，**不得互相导入**；
- `internal/phase/builtin` 是组合根：它空导入全部 phase，使 `init()` 完成注册；
- `internal/bininstall` 是调用方中立的通用库，不得导入 `kubelet`、`phase`、`install`、`cli`。

上述方向由 [`internal/archtest`](../internal/archtest/architecture_test.go) 的测试固定；违反会直接失败，而不是靠评审记忆。现有其他跨包契约测试包括：

- `internal/cli/phase_registration_test.go`：`CanonicalOrder` 中的名字都已注册；
- `internal/install/plan_coverage_test.go`：每个内置 phase 至少被一个 action/role 计划使用；
- `internal/install/install_test.go`：计划顺序与 `CanonicalOrder` 一致；
- `internal/config/digest_coverage_test.go`：新增配置字段必须归类到 shared / master / local 摘要视图；
- `internal/cli/docs_contract_test.go`：README 命令表与 Cobra 命令树双向一致。

## 调用流程与 phase 顺序

### 一次安装的调用链

```
kphase init|join|node repair
  → internal/cli/<cmd>               参数 → install.Options
  → internal/cli/installopts.RunInstall
       → install.Decide              身份解析 + 动作校验 + phase 集合
       → install.RunPlan
            ├─ verifyMaterials       校验本次运行的物料
            ├─ prepareJoin          仅 join：获取 CA / 加密证书包
            ├─ phase.Runner.Run     按 plan.Phases 执行
            │    └─ 对每个 phase：Applies → Check → Run（dry-run 不 Run）→ 再 Check
            └─ commitInstall        node.yaml + desired 快照 + cluster.yaml 缓存
```

`RunPlan` 针对 `init` 在没有 clusterID 时生成集群身份；`--diff` 在运行 phase 前返回；`--only` 只允许用在 `sync`（`node repair`）上，且不会提交完整安装记录。

### 内置 phase 与顺序

`phase.CanonicalOrder` 当前为：

```
preflight → host-init → runtime → certs → kubeconfig → etcd → etcd-health
→ control-plane → cluster-init → control-plane-vip → kubelet → serving-csr
→ mark-control-plane → network → addon
```

顺序表达依赖，三条硬约束：

1. etcd / control-plane 是宿主 systemd unit，必须先于需要 apiserver 的 phase；
2. `control-plane-vip` 必须先于 worker 通过入口做 TLS Bootstrap；
3. kubelet 必须先于 Node 注册（`mark-control-plane`）与 CNI（`network`）。

实际执行集合由 `internal/install/install.go` 的 `phaseBases` / `phasePlans` 按动作 × 角色决定，顺序统一交给 `phase.SortCanonical`。纯控制面 master 不运行 `runtime` / `kubelet` / `mark-control-plane`；worker 不运行 `etcd` / `control-plane` / `cluster-init`。每个 phase 的 `Applies` 再做运行时确认。
`join` 除不执行 `cluster-init` 外，也不应用 `network` / `addon` 的集群级对象；`network` 在 join 中只做本机网络组件的健康检查。集群级对象由首次 `init` 建立，之后只在 master 的 `node repair` 中收敛。

### phase 契约

`phase.Phase` 只有四个方法：`Name`、`Applies`、`Check`、`Run`。Runner 的语义：

- `Applies=false`：跳过；
- `Check=true`：已收敛，跳过；
- `--dry-run`：只调用 `Check`（并用可选的 `DryRunDescriber` 给出预览），永不调用 `Run`；
- `Run` 返回错误：立即停止，后续 phase 不执行；
- `Run` 成功后再 `Check`，仍未收敛记入 `Pending`，不是失败；下一次 repair 会继续。

`Name()` 是唯一标识，用作注册表 key、`--only` 选择、日志、续跑状态与 `desired` 归属；重名会在 `init` 阶段 panic。状态按 scope（如 `install`）记录在 `internal/phase/state.go` 的 `FileStore`。

## 通用二进制安装

二进制安装分两层，均在 `internal/bininstall`：

```
ComponentInstaller（组件级）
  ├─ 从 BOM 查组件 → 二进制清单 / category
  ├─ materialKey + GOOS/GOARCH → artifact.ResolveMaterialDir
  ├─ 读取 meta.json（校验摘要）→ Locate（定位 + 校验）
  ├─ 逐个目标 → Matches（内容/权限/软链）→ Install（流式原子复制）
  └─ 汇总 changed，输出面向运维的错误与进度
        ↓ 复用
Locate / Matches / Install（单二进制原语）
```

- `ComponentInstaller` 安装一个 BOM 组件的全部二进制到 `Paths.LocalBin()`，供 kubelet / etcd / control-plane / kube-vip 等 phase 使用；`InstallComponent` 是一次性便捷函数；
- `Locate` / `Matches` / `Install` 只处理已经定位好的单个二进制，也直接被 `internal/runtime` 用于 containerd（版本化/软链布局）和 CNI 插件的自定义安装布局；
- 物料身份优先使用 `MaterialKey`，仅在为空时回退到 `Release`；两者都为空时显式报错。错误信息、`changed` 语义与失败处理都在组件级 installer 内，而不是散落在各 phase；
- kubelet 包只负责 kubelet 的 unit / 配置检查、节点等待与 serving CSR，不再承载通用安装器。

## 主机初始化的边界

`hostinit` 分两层：

- `internal/hostinit`：声明式计划（`Plan`）、应用/校验/还原（`Apply` / `Verify` / `Reset`）、journal，以及生产实现 `SystemApplier`（文件、sysctl、模块、命令、目录）；
- `internal/phase/hostinit`：只实现 phase 的 `Applies` / `Check` / `Run`，决定何时应用计划、如何处理已经就位的步骤与损坏的 journal。

`reset` 还原主机改动、`install --diff` 校验主机基线时直接使用 `hostinit.SystemApplier`，不依赖 `internal/phase/hostinit`。这样 phase 与运维命令复用同一套主机行为，但依赖仍指向领域包。

通用轮询（等待 etcd/apiserver/节点就绪等）的唯一实现在 `internal/util/waitx`。`phase.Poll` 只是给 phase 实现使用的便利别名；不实现 phase 的组件（例如 `etcdbackup`）直接使用 `waitx`。

## 主要包职责

| 包 | 负责 | 不负责 |
|---|---|---|
| `internal/cli`、`internal/cli/<cmd>` | 参数解析、flag 映射、输出、退出码 | 安装决策与主机状态变更 |
| `internal/install` | 身份/动作/phase 集合、执行顺序、提交与续跑记录 | CLI 展示；具体组件实现 |
| `internal/phase` | Phase 契约、注册表、CanonicalOrder、Runner、状态、phase 等待参数 | 具体组件逻辑 |
| `internal/phase/<name>` | 把组件库的能力接成相位步骤：检查/应用/清理/等待 | 跨 phase 调用；通用基础库 |
| `internal/bininstall` | 物料二进制 → 运行目录（原语 + 组件级 installer） | BOM/物料内容生成；任何调用方领域逻辑 |
| `internal/render` | 离线期望文件（`Spec`）、builder、快照、文件 diff/应用 | Kubernetes 客户端、不可确定性的输入 |
| `internal/config` | cluster.yaml schema、默认值、校验、摘要 | 主机操作；phase 调度 |
| `internal/bom` / `material` / `artifact` / `pack` | 组件清单、物料身份、归档/meta 读写、打包 | 安装顺序与主机状态 |
| `internal/pki` / `kubeconfig` / `bootstrap` / `discovery` / `join` | 证书、凭据、引导信任链 | phase 编排 |
| `internal/etcd` / `kubelet` / `controlplane` / `network` / `runtime` / `hostinit` / `clusterops` | 各领域组件能力 | phase 接口实现 |
| `internal/reset` / `certrenew` / `etcdbackup` | 运维操作与相应等待/重启行为 | 安装主线编排 |

## 常见变更落点

### 新增一个 phase

1. 在 `internal/phase/<name>` 实现 `Name` / `Applies` / `Check` / `Run`（需要时实现 `DryRunDescriber`）；
2. 在包的 `init()` 中调用 `phase.MustRegister(&Phase{})`；
3. 在 `internal/phase/builtin/imports.go` 增加空导入；
4. 在 `internal/phase/registry.go` 的 `CanonicalOrder` 放到满足依赖的位置；
5. 在 `internal/install/install.go` 的 `phaseBases` / `phasePlans` 中声明适用组合；
6. 补注册、可达、顺序与行为测试；不要在 phase 之间直接 import。

### 新增或修改配置字段

1. `internal/config` 的结构体字段与 JSON/YAML tag（字段是 Go 代码的名字来源）；
2. 默认值（`defaults.go`）与校验（`validate*.go`）；
3. `internal/config/shared_digest.go` 的共享摘要分类（`digest_coverage_test.go` 会提醒）；
4. 使用它的 `render` builder 与 phase / 组件库；
5. `cluster.yaml` 示例与 `docs/cluster-config.md`；若 `config default` 输出会变化，确认生成路径仍由 `DefaultCluster` 驱动。

### 新增一个宿主二进制组件

1. 在 `internal/bom/bom.yaml` 注册组件、二进制名与类别；
2. 需要渲染配置时在 `render` 的对应 builder 中生成 unit/配置；
3. 在 phase 中通过 `bininstall.ComponentInstaller` 或 `bininstall.InstallComponent` 安装，不要复制安装/校验逻辑；
4. 添加 installer 测试（物料存在/缺失/损坏/权限/软链/幂等）。

### 提升依赖边界

- 先运行 `go test ./internal/archtest`；
- 检查 `go list -f '{{.ImportPath}}: {{join .Imports " "}}' ./internal/...` 中是否出现反向依赖；
- 需要放宽规则时，先说明它是否是新的领域分层；不要把例外直接加进测试。

## 验证

修改边界或迁移代码后至少运行：

```bash
gofmt -w <changed files>
go test ./internal/archtest
go test ./internal/bininstall ./internal/hostinit ./internal/kubelet ./internal/etcdbackup
go test ./internal/phase/... ./internal/install ./internal/reset ./internal/cli/...
make ci
```

`make ci` 包含格式化检查、vet、lint、全量测试、race 测试与构建（见 [build-and-ci.md](build-and-ci.md)）。
