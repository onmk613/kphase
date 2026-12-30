# 离线物料：造包与消费

kphase 的发布形态只有一个二进制 `kphase`；造包（`bundle pack`）与消费（`bundle load`）都在它里面。
本文说明物料归档怎么造、怎么导入、放在哪、怎么校验。

- 组件版本与镜像覆盖见 [`cluster-config.md`](cluster-config.md) §7；`--bom` 与 `source` URL 的用法见本文 §1、§5。
- 命令参数与报错见 [`cli-reference.md`](cli-reference.md) §8。
- 安装时如何使用物料见 [`getting-started.md`](getting-started.md)。

---

## 1. 常用命令

```bash
# 构建机：默认轻量包（不含镜像）；加 --images 生成完整包
kphase bundle pack -f cluster.yaml                     # → ./dist/kphase-<material>-linux-amd64-lite.tar.zst
kphase bundle pack -f cluster.yaml --images            # → ./dist/kphase-<material>-linux-amd64.tar.zst
kphase bundle pack -f cluster.yaml --bom ./bom.yaml    # 自定义组件列表/获取 URL

# 严格离线：构建机出包，节点只消费
kphase bundle pack --images --out-dir dist             # 完整 amd64 包；默认不带 --images 是轻量包
kphase bundle load /mnt/usb/kphase/kphase-...tar.zst --check   # 传输后只校验归档，不导入
kphase bundle load /mnt/usb/kphase/kphase-...tar.zst      # 读取旁边的 .sha256；没有摘要默认拒绝
kphase bundle load /mnt/usb/kphase/pkg.tar.zst --sha256 <hex>   # 没带 .sha256 时显式给摘要

# 其它
kphase bundle list -f cluster.yaml                    # 需要什么、本地有没有
kphase bundle list /mnt/usb/kphase/kphase-...tar.zst    # 归档里有什么
kphase bundle verify -f cluster.yaml                  # 本机物料齐备性
```

| 命令 | 用途 |
|---|---|
| `pack` | 唯一造包入口：按 BOM 获取物料并写出归档；`-f` 控版本，`--bom` 换组件/URL，默认 `linux/amd64` 轻量包，`--images` 出完整包，`--refresh` 强制刷新组件缓存，`--offline` 只用缓存，`--allow-insecure-download` 允许明文 http 的 source |
| `list` | 按 cluster.yaml/BOM 列出组件、版本与本地状态；`list <archive>` 只读归档 meta |
| `load` | 从本地归档导入物料库；release/arch/images 以 meta 为准，不联网、不构建；归档摘要默认必须校验（`--sha256` 或旁边的 `.sha256`），否则拒绝，`--allow-unverified` 显式放行；`--check` 只校验归档、不导入 |
| `verify` | 校验本机物料库：存在、大小、权限、sha256、ELF 架构、OCI layout；校验归档用 `load <archive> --check` |

---

## 2. 目录与布局

- **唯一根目录**：`/usr/local/kphase/` 下集中 `node.yaml`、`cluster.yaml`、`desired/`、
  `artifacts/`、`backup/`、`state/`、`hostinit.json`；用各命令的 `--data-dir` 可以把整个目录换到
  其他位置（不是 root 继承的全局 flag）。
- 物料布局：`/usr/local/kphase/artifacts/<material>/<os>-<arch>[-lite]/` 下 `meta.json`、`bin/<category>/<name>`、
  可选 `images/`；kphase 二进制不在这里，单独发布。物料目录权限固定为 `0755`（物料不是
  秘密；非 root 的 `bundle list/verify` 也要能读 `meta.json`）。
- **运行二进制不在物料目录**：安装 phase 把组件二进制直接复制到 `/usr/local/bin/<name>`，
  CNI 插件平铺到 `/opt/cni/bin/<name>`；没有 `/usr/local/kphase/bin`、没有版本目录、没有二进制软链。
  systemd unit 直接引用这些路径，因此安装完成后删除 `/usr/local/kphase` 不会影响运行中的集群
  （`node repair` 仍需要物料重新复制）。
- 归档以 `meta.json` 开头：`load` 只解压一遍就能先拿到清单，再逐文件校验并落盘。
- 完整性：归档旁的 `.sha256` 作为传输摘要；`meta.json` 里的逐文件 sha256 在 `verify`/`load` 时校验，
  节点安装阶段（kubelet 与 runtime 两条路径）复制二进制前再按 `meta.json` 校验一次。
  归档与物料以 `meta.json` 为权威。

---

## 3. 归档内容与版本

- **Kubernetes patch 用单个 `kubernetesVersion` 控制**：例如 `kubernetesVersion: <version>`，
  全部 k8s 组件（含 kube-proxy）整组跟随它，不能逐个指定。生效 BOM 的 `kubernetes`/`release`
  同步改写为 `<version>` / `<version>-kp.<n>.<m>`。任意版本都允许，与默认版本不同时只打印 warning。
- **版本号 `v<k8s>-kp.<N>.<M>`**：`N` 是物料线，物料内容（默认组件版本、打包规则）变化才递增并让
  `M` 归 0；`M` 只用于不改变物料内容的变更（kphase 自身修复、CLI、cluster.yaml 结构等）。
  同一物料线 `kp.N.*` 默认共用一份物料。
- **物料身份（material key）与 release 分开**：
  - 官方默认物料（生效 BOM 与内嵌默认 BOM 指纹相同）：`v<k8s>-kp.<N>`，与完整 release 无关；
  - 站点物料（cluster.yaml 覆盖了任意组件版本/镜像/`kubernetesVersion`，或用 `--bom`）：
    `v<k8s>-x-<12 位指纹>`，前缀取生效的 kubernetes 版本，不带 kp 号。站点物料按内容寻址，
    任何版本的 kphase 只要由生效 BOM 算出同一个 key 就能复用。
  - 归档名 `kphase-<material>-<os>-<arch>[-lite].tar.zst`；落盘目录
    `artifacts/<material>/<os>-<arch>[-lite]/`（完整包优先，其次轻量包）。
  - `meta.json` 同时记录 `release`（打出它的 kphase 版本，仅作来源）与 `materialKey`。
  - `bundle load`/`verify` 与 `install` 按 material key 匹配；`node repair` 只在物料 key
    变化时才把组件当作“二进制变了”要求 `--allow-release-mismatch` 并重启，纯 kp 修订不动物料。
- **下载缓存全局共享**：`<cache-dir>/<component>/<arch>/<source-hash>` 与
  `<cache-dir>/_sources/<arch>/<source-hash>`，不再按 release 分层，同一组件跨物料复用。
- **物料内只有二进制**：打包时解开组件压缩包，只保留 `bin/<category>/<name>`；CNI 默认保留上游
  归档里的全部 18 个插件（`bin/cni/`）。节点 `bundle load` 后按 BOM 白名单逐个复制到
  `/opt/cni/bin`，不解压任何组件压缩包。
- **镜像可选（默认关）**：默认生成 `-lite` 轻量包，不拉取也不携带 OCI layout；加 `--images`
  才生成完整包并允许拉取缺失镜像。load 只落盘，镜像导入仍由 runtime phase 在 containerd
  就绪后执行，不需要 `ctr`。
- **归档不含 `kphase` 自身**：kphase 二进制是独立发布物（`make build-linux` 产物），
  物料归档只包含 BOM 声明的组件与可选 OCI layout；BOM 出现 `kphase` 组件会被拒绝。
  目标架构用 `--arch linux/amd64`（默认）或 `linux/arm64`。

---

## 4. 缓存与输出目录

- **目录边界**：`--cache-dir` 是下载缓存根目录（单文件在 `<component>/<arch>/<source-hash>`，Kubernetes
  这类多组件共享的 tarball 在 `_sources/<arch>/<source-hash>`，只下载一次，跨 release 共享）；`--out-dir` 只接收最终归档与
  `.sha256`，输出目录不能与缓存目录互相包含；组装暂存目录建在 `--out-dir` 所在的
  文件系统（避免把几 GiB 物料压进可能是 tmpfs 的系统临时目录），打包结束后删除，不留在输出目录里。
- 缓存 key 含展开后的 source URL 哈希，改 BOM URL/版本不会命中旧文件；`--refresh` 可强制重下组件。
- 内置 BOM 的 k8s 组件共用一个 `kubernetes-server-linux-<arch>.tar.gz`，缓存位于
  `_sources/<arch>/...`；从旧版本升级后，原来按组件存的 k8s 二进制不会命中，首次打包需要联网
  （或把共享 tarball 预置到对应 `_sources` 路径）重新获取一次。
- **缓存命中也会校验**：缓存文件必须非空；单文件来源必须是对目标 `os/arch` 的可执行文件
  （读 ELF/Mach-O 头），归档来源必须能读出 tar 头。不合格视为未命中重新下载；下载完成后同样
  校验一次（HTTP 200 的错误页、被截断的响应在这里暴露）。放进物料的每个二进制还会再过一次架构
  检查，错架构的 mirror 内容在造包时就被拦住。
- **下载只允许 https**：`source` 使用明文 `http` 直接拒绝（`127.0.0.1`/`localhost`/`::1` 的回环
  地址例外，供本机镜像站与测试使用）；重定向最多 5 跳，拒绝 `https→http` 降级，重定向目标同样
  受协议检查；单个组件下载上限 4 GiB。内网明文镜像站必须显式加 `--allow-insecure-download`
  （命令会告警，链路上的任何一跳都能替换二进制）。

---

## 5. 与 BOM 的关系

物料内容是 BOM 与 `cluster.yaml` 覆盖合并后的结果：

- 组件清单、版本、下载地址由 BOM 决定（`internal/bom/bom.yaml`，可用 `--bom` 整体替换）。
- `cluster.yaml` 只能做少量覆盖：`kubernetesVersion`，以及各组件自己的 `version` / `image` 字段。
- `version` 覆盖可带或不带前导 `v`，会按 BOM 组件的 `versionPrefix`（`v` 或空）规范成唯一形式；
  下载 URL 与镜像 tag 使用规范化后的版本。
- `pack` 的合并与校验规则、自定义发行版的改法见 [`cluster-config.md`](cluster-config.md)。

---

## 6. 校验与排错

```bash
kphase bundle load <archive> --check   # 传输后先校验归档，不导入
kphase bundle load <archive>     # 导入；失败会指出具体文件
kphase bundle verify -f cluster.yaml   # 本机物料齐备性（不读归档）
```

### 6.1 归档摘要：`load` 默认拒绝

`bundle load` 导入的物料会直接变成节点上的 `/usr/local/bin/*`，所以归档本身的来源必须可验证：

| 情形 | `bundle load` | `bundle load --check` |
|---|---|---|
| 传了 `--sha256 <hex>` | 按该摘要校验，不符即失败 | 同左 |
| 归档旁有 pack 生成的 `<archive>.sha256` | 读取并校验（`sha256sum` 格式：`<hex>  <文件名>`） | 同左 |
| `.sha256` 存在但格式不对 | **报错**（不能当成"没有"跳过）：请修好 sidecar 或显式 `--sha256` | 报错 |
| 既没有 `--sha256` 也没有 `.sha256` | **默认拒绝**，错误里给出两条出路 | 同左（只读不等于放松摘要） |
| 确认归档可信、但没有摘要 | `--allow-unverified` 显式放行，并打印告警 | 同左 |

`--dry-run` 同样执行摘要校验与默认拒绝，只是不落盘。

### 6.2 并发与幂等

- `bundle load` **全程持有数据目录的写锁**（与 `init`/`join`/`reset`/`cert renew` 同一把锁）：
  解包与目录替换期间不会有其它 kphase 进程同时写物料库；锁被占用时会提示等待另一个操作结束。
  `--dry-run` / `--check` 不加锁。
- 同一归档重复 `load` 是幂等的：`.complete` 记录的摘要与归档名都对得上、`meta.json` 可解析、
  声明的每个文件都在且大小一致时跳过解包；目录被删了一半会重新解包修复。`--overwrite` 强制重做。
- 导入是目录级原子替换：旧目录先改名为 `<release>.old`，成功后删除；替换失败会回滚，
  回滚也失败时错误里会指出旧物料仍在 `<release>.old`。

### 6.3 常见错误

归档级 `.sha256` 不匹配、逐文件 sha256 不匹配、ELF 架构不符、OCI layout 损坏都会在校验阶段
失败。BOM 相关的报错（版本缺失、组件非法、URL 占位符错误、缓存校验、下载协议）见
[`cluster-config.md`](cluster-config.md)。
