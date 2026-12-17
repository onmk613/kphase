# 运维模型与边界

kphase 把集群当作**一组需要人工（或 CI）逐台触发的幂等操作**，而不是一个会被持续调谐的系统。
本文说明这套模型下的日常运维：改配置、换版本、下线节点，以及哪些事不在工具范围内。

- 命令参数与执行流程见 [`cli-reference.md`](cli-reference.md)。
- 安装/加入的主线流程见 [`getting-started.md`](getting-started.md)。
- 配置字段如何生效见 [`cluster-config.md`](cluster-config.md) 与 [`cli-reference.md` §14](cli-reference.md)。

---

## 1. 没有守护进程

kphase 在节点上只有一个二进制，没有常驻 agent/operator/timer（证书自动续期 timer 是可选项）。
变更由人或 CI 逐台触发：每台目标节点都有自己的 `cluster.yaml`（共享字段需一致，
节点本地字段可不同），在节点上执行同一条幂等命令。

- 没有配置分发链路，也**不维护集群内完整配置副本**：`cluster.yaml` 只存在于准备机和各节点本机；
  集群里的 `cluster-info` 只发布 `sharedConfigDigest` / `masterConfigDigest` 供漂移检查。
- 没有自动漂移修复：live 状态与 desired 快照的差异由下一次 `node repair` 收敛，
  或者用 `kphase status` 先看差异再决定是否收敛。
- 没有配置回滚/历史：需要回退时，回退 `cluster.yaml` 后重新 `node repair`。

---

## 2. 边界：明确不做的事

**没有**：常驻进程、自动漂移修复、默认开启的证书自动续期（可选 systemd timer）、
配置回滚/历史、`doctor` 诊断建议、CA 轮换、任何原地版本升级（含同 minor 的 patch，见 §4.1）、
Windows 节点、IPv6/dual-stack（validation 会明确拒绝 IPv6 地址、CIDR、clusterDNS 与
externalEndpoints）。只读状态汇总用 `kphase status`；堆叠 etcd 的备份/恢复用
`kphase etcd snapshot create|verify|restore`（见 [`etcd-backup.md`](etcd-backup.md)），
external etcd 仍由用户用自己的工具备份。

这些是产品边界而不是待办：每一项都会引入新的状态与生命周期，和「单二进制 + 无守护进程 +
人工编排」的模型冲突。需要这些能力时，用集群外的工具补位（见 §6）。

---

## 3. 日常变更（改 `cluster.yaml`）

kphase 不维护集群内配置副本，也没有后续的配置分发链路。变更流程是：

```bash
# 1) 在准备机上改 cluster.yaml，并做严格校验
kphase config validate -f cluster.yaml

# 2) 把新 cluster.yaml 拷到目标节点，幂等重跑已安装节点的 phase
kphase node repair -f cluster.yaml

# 3) 证书到期时在节点上续期（本机 PKI，不依赖 apiserver）
kphase cert check-expiration
kphase cert renew -f cluster.yaml --dry-run
kphase cert renew -f cluster.yaml
```

`node repair` 按与 `init/join` 相同的 phase 表重跑本机安装：主机基线、运行时、
证书、kubeconfig、kubelet、etcd/控制面（master）、网络与附属组件都是幂等的，
已完成的部分会被 `Check` 跳过。集群级对象（kube-router、kube-proxy、CoreDNS）由 master 上的
`node repair` 一并收敛；这些 phase 需要 apiserver，不可达时 `node repair` 会在本机
phase 之后失败并给出客户端错误（不会假装成功）。

改动面很小时不必重跑全表，用 `--only` 把修复收敛到本机计划内的某个 phase
（顺序按计划而不是命令行）：

```bash
# 改了 master 列表后，只把 worker 的本地代理推下去（有完整配置时）
kphase node repair -f cluster.yaml --only local-proxy

# 没有 cluster.yaml / 不想分发文件时：显式给 master 地址
kphase node repair --masters m1=10.0.0.11,m2=10.0.0.12 --only local-proxy
```

修复前想先看会改什么，用 `--diff`（只读：打印缺失/内容/权限差异，Secret 只报
状态不打印内容）：

```bash
kphase node repair -f cluster.yaml --diff
```

`--timeout 30m` 限制整轮修复时长（0 表示不限制）；`--diff` 与 `--only` 不能同时使用，
与 `--dry-run` 同用也会直接报错（`--diff` 本身就是只读预览）。
`--only` 只接受本机计划里存在的 phase（worker 上没有 `etcd`，master 上没有
`local-proxy`），`init/join` 不支持；带 `--only` 时不会重跑 `postInstall` 钩子。
修复会先把内容与磁盘比较一次，只有真的不同才写文件/重启组件——这对控制面 unit、etcd、kubelet
与 containerd 同样成立（以前控制面每次 repair 都会无条件重启）；上一次写完文件却没重启成功的
（`state/restart-*.json` 待重启标记）也会在本次补上。所以清理生成文件里的注释这类一次性变更，
只会在第一次修复时触发重启；唯一的例外是 `--allow-release-mismatch` 的跨 release 修复（§4.1）：二进制随 release 变了
（`node.yaml` 的 release ≠ 运行中的 release），即使配置未变也会重启 etcd/控制面/kubelet/containerd。
带 `--only` 的部分运行不会提交 node.yaml 的 release/节点身份，也不会更新 `desired` 快照与
`cluster.yaml` 缓存（避免把没执行的文件写成“已应用”）；下一次完整 repair 仍会按旧 release
重新判断并补齐未完成的升级。

`init --dry-run`（以及 `join`/`node repair` 的 `--dry-run`）除了计划，还会逐 phase 打印只读预览：
`preflight` 直接给出检查结果，`control-plane` 列出哪些 unit 会写入、哪些会重启，不写任何文件也不加锁。
想在动手前知道「会不会重启 apiserver」，看这里而不是猜。

> 故障期需要重跑网络层（例如 kube-router DaemonSet 被误删）或修复安装遗留问题时，
> 在 master 上执行 `node repair`（整表幂等重跑）。

### 3.1 节点增减

- 新增节点按 [`getting-started.md`](getting-started.md) 的 `join` 流程；每个节点都必须有
  `cluster.yaml`，且文件中包含完整的全部 master host 条目。worker 可在文件里省略自己，
  join 时用 `--name/--address` 指定或使用默认 worker 身份；master 必须先写进文件。
  master join 成功后会把它自己增量合并进 `kube-system/kphase-cluster` 的 topology。
- 新增 master 的 etcd 加入（learner → 追平 → promote）失败即回滚：停本机 etcd、删除本次写入的数据目录、
  把 learner 移出集群，修复原因后重新执行同一条 `join`。重装 master 前若旧成员仍在集群里（本机数据目录
  却已丢失），join 会拒绝并提示先 `etcdctl member remove <id>`。
- 移除节点：master 上先 `kubectl drain`，再在目标节点执行 `kphase reset --leave`，
  最后从 `cluster.yaml` 删除该节点条目。
- worker 的 `address` 变化可以原地 `node repair`（其他 worker 上的 `local-proxy` 后端会跟着
  更新；无 `-f` 时用 `--masters` 显式更新 master 列表）；**运行本地（stacked）etcd 的 master 不能靠改 address + repair 搬家**：etcd 成员的
  peer URL 需要用 `etcdctl member update` 修改，kphase 不提供这条路径，请按替换节点处理
  （新增 master → etcd 追上 → 下线旧节点）。

### 3.2 改控制面访问入口（`externalEndpoints` / LB 端口）

apiserver 监听端口由 `controlPlane.apiServer.port` 决定（默认 6443），对外入口由
`controlPlane.externalEndpoints` 决定，LB 端口可以不同（如 `vip.example.com:16443`）。
改外网 IP / LB 端口后：

1. 准备机改配置并 `config validate`，把新 `cluster.yaml` 同步到**所有**节点（join 时
   bootstrap kubeconfig 由节点按本机配置渲染，配置不一致会连到旧入口）；
2. 每台 master 执行 `node repair`：`certs` 按需重签 SAN 并重启 apiserver，`cluster-init`
   刷新 cluster-info 公布的入口，`network` 更新 DaemonSet 的 kubeconfig；
3. 每台 worker 执行 `node repair`：`local-proxy` 更新 haproxy 后端；externalEndpoints
   模式下 `kubelet` 会把 `kubelet.conf` 改指新入口并重启 kubelet；
4. 新入口验证后再 `token create`；已经打印出去的 join 命令不会自动更新 endpoint。

只改 LB 端口、IP 不变时 apiserver 证书 SAN 不变，但 cluster-info、worker 的 `kubelet.conf`
和 DaemonSet kubeconfig 里存的是完整 URL，所以第 2–3 步仍要做。

如果改的是 `controlPlane.apiServer.port` 本身（不是 LB 端口），影响面更大：所有节点的
本机 kubeconfig、worker 本地代理监听端口、cluster-info 与 DaemonSet kubeconfig 都会变，
`node repair` 期间控制面会短暂中断。存量集群建议按维护窗口执行，新集群直接在建集群时定好。

---
### 3.3 安装/修复的等待判据与主机钩子

几个容易误判的「什么时候算完成」：

- `local-proxy` phase 不再等待 haproxy `/stats`：haproxy 是 kubelet 拉起的静态 Pod，在它之前等待会让每个
  worker 的首次安装以 Pending 收尾。就绪由 `kubelet` phase 在切换入口前等待（`waitLocalProxyReady`）；
- external etcd 的 `etcd-health` 判据是**法定数量可达**，不是全部 endpoint 健康：3 节点 etcd 允许挂 1 个，
  例行维护不会卡住整台 master 的安装/修复；
- master 加入时 etcd 走 learner → 追平 → promote，**失败即回滚**：停本机 `etcd.service`、删除本次写入的
  数据目录、把 learner 从集群移除。重试是重新加入，不是原地续跑；本机数据目录丢失但集群里仍有同名投票成员时
  会拒绝并提示 `etcdctl member remove <id>`（见 §3.1）；
- worker 的 kubelet serving 证书需要 master 审批 CSR（`kubelet` phase）：新 worker 加入后 `kubectl logs/exec`
  在任一 master 执行过一次 `node repair` 或人工 `kubectl certificate approve` 之前会被拒绝；worker 的 join
  会提示这一点并视为本地完成，不会留下“kubelet 未收敛”。

`hooks` 三类钩子的触发条件不同，不要指望它们「每次 repair 都跑」：

| 钩子 | 什么时候跑 | `--only` 时 |
|---|---|---|
| `preHostInit` | 作为 host-init 的一个步骤随漂移重跑：首次、命令文本变化或 `hostinit.json` 丢失时；其余 repair 跳过 | 不含 `host-init` 时不跑 |
| `postRuntime` | `runtime` phase 的 `Run` 被调用时每次都跑（`Check` 已通过的 repair 不会触发） | 只在选了 `runtime` 时 |
| `postInstall` | 每次 `init`/`join`/`node repair` **完整**成功后必跑 | 不跑 |

钩子以独立进程组执行，超时会结束整个进程组；journal 只记命令摘要与 sha256。`reset` 默认会还原
host-init 改动，`--keep-hostinit` 保留它们（`--purge` 不能与 `--keep-hostinit` 同用）。

其它两处行为变化：kube-router 的 `kphase.io/config-hash` 现在把渲染后的配置内容（含内嵌 kubeconfig）也算进
输入（与 kube-proxy 口径一致，改 apiserver 端点时 kube-router 才会跟着滚动），因此升级到本版本后 kube-router
DaemonSet 会滚动一次；从配置里删除某个 registry
host 后，它的 `hosts.toml` **不再**被 `node repair` 清理（避免误删用户自己放进去的凭据），需要时用
`reset --purge` 或手工删除。

---

## 4. 版本变更策略

**appliance 模式：换版本 = 新建集群 + 迁移工作负载。** kphase 不支持任何原地升级
（跨 minor/major 和同 minor 的 patch 都不支持），`kubernetesVersion` 只在新建集群时生效；
已有集群要改它只能按新配置重装。

同一 kphase 版本内，`kubernetesVersion` 可以在**新建集群**时固定任意 Kubernetes 版本
（见 [`cluster-config.md`](cluster-config.md)）；与 BOM 默认版本不同时只打印 warning，兼容性由操作者负责。
已有集群要换这个值，仍然只能新建集群后迁移。

对外口径：理论兼容 `v1.31` 及以上；当前 BOM 基线与验证上限为 `v1.37.x`，更高版本未验证，
不承诺上限。flag 级差异优先用 `extraArgs` / `node.kubelet.configPatch` 调整，但它们不能弥补
上游已移除的 flag、配置 schema 变化或 etcd/CoreDNS/kube-router 等非 k8s 组件的版本差异。

这样做是有意的产品边界，不是缺失功能：生产集群很少变动控制面版本，跨大版本通常也走
“新建集群 + 迁移”，原地升级的复杂度与回滚风险不划算。

### 4.1 没有原地升级命令

kphase 不提供 `node upgrade`。同 minor 的 patch 变化也按“新建集群 + 迁移”处理：
`kubernetesVersion` 与 release 只在新建集群时固定，已有集群要换只能重装。

唯一的口子是排障/一次性替换：用新二进制 `bundle load` 目标 release 的归档后，在节点上执行
`kphase node repair -f cluster.yaml --allow-release-mismatch`。它不做 drain、不校验
worker 与控制面的版本先后，且跨 release 的配置/物料契约可能不同；失败时用旧 release 的二进制
再 `node repair` 回退。生产变更请安排维护窗口，或直接按新集群迁移。

---

## 5. 节点退出与重置

```bash
kphase reset --leave      # 退群（cordon、移除 etcd 成员、删除 Node）后重置本机
kphase reset --dry-run    # 只预览将删除/还原什么
kphase reset --keep-data  # 保留 etcd/kubelet 数据目录
kphase reset --purge -y   # 彻底清理：二进制/CNI/containerd 数据/配置/服务/物料
```

`reset` 会先把 PKI 与 `/etc/kubernetes/encryption`（若存在）备份到
`/usr/local/kphase/backup/<timestamp>/`，备份失败即中止删除；加密集群的 encryption key
与 PKI 同等重要。reset 只停止/禁用服务并删除配置与 unit，**不删除** `/usr/local/bin`、
`/opt/cni/bin` 下的运行二进制，也不删除 `/usr/local/kphase/artifacts` 物料。

`reset --purge` 是显式的彻底清理：额外删除 `/usr/local/bin` 中 BOM 声明的二进制
（含 kphase 自身，如果在 `/usr/local/bin`）、`/opt/cni/bin` 中 kphase 安装的插件、
`/etc/containerd`、containerd 数据目录、`/usr/local/kphase` 与运行时 unit。
PKI/加密配置先备份到 `/usr/local/kphase/backup/<timestamp>/`；成功 purge 后备份随根目录
一起删除，失败时保留用于恢复。`--purge` 不能与 `--keep-data`/`--keep-hostinit` 同用；
`-y/--assume-yes` 只负责跳过确认（确认提示写 stderr，`--purge` 的提示会列出将整体删除的目录）。

几个容易踩的边界：默认 `cluster.yaml` **存在但解析失败**时 `reset`/`reset --leave` 直接报错，不会按默认
目录去清理（自定义数据目录的集群靠这一点避免删错目录）；IPVS 规则是**整体清空**的，
本机上非 kphase 创建的 IPVS 服务也会被删（`--dry-run` 清单会写明）；接口只按精确名字删，不碰
`tun-*`；kubelet 根目录是独立挂载点时只清空内容、不卸载也不删目录本身；`iptables`/`ip6tables`/`nft`/
`ipset` 缺失按跳过处理；清理网络前会先停 containerd，清理后把 `/etc/cni/net.d` 重建为空目录
（`--purge` 除外）。
`reset` 也是清理已从配置删除的 registry `hosts.toml` 的正规途径（`node repair` 不再删它）。

完整的参数、执行内容与常见错误见 [`cli-reference.md`](cli-reference.md) §10。

---

## 6. 例行任务与排障

**因此**：

- 同一 `--data-dir` 的写操作（init/join/node repair/cert renew/reset/bundle load/
  etcd snapshot create|restore）由 `state/kphase.lock` 互斥；备份只保留最近 10 份，退役节点请用
  `reset --purge` 清掉 PKI 备份。
- 配置改了要逐台 `node repair`；证书到期默认逐台 `cert renew`（可用
  `--cert apiserver,etcd-server` 只续期指定证书，`--validity` 指定新有效期），也可以在 master 上安装一次
  `kphase cert timer install`，由 systemd timer 每天执行。
- 版本变更（含同 minor 的 patch）用新版本物料新建集群，工作负载迁移与切换节奏由运维或 CI 负责；
  应急的跨 release 替换见 §4.1，不作为常规升级路径。
- 堆叠 etcd 的备份用 `kphase etcd snapshot create`（建议 cron 按日期命名、放到外部存储），恢复前先
  `etcd snapshot verify`，恢复用 `etcd snapshot restore`（见 [`etcd-backup.md`](etcd-backup.md)）；
  external etcd 用它自己的 `etcdctl snapshot save`/`etcdutl`。节点/工作负载排障用 `kubectl`、
  `systemctl`、`journalctl`。

| 想知道 | 看哪里 |
|---|---|
| 本机收敛状态（身份/release/desired 漂移/phase/证书/unit/Node Ready） | `kphase status`，见 [`cli-reference.md`](cli-reference.md) §10.6 |
| 证书巡检、续期、自动 timer | [`cli-reference.md`](cli-reference.md) §6 |
| etcd 快照备份与恢复 | [`cli-reference.md`](cli-reference.md) §6.6、[`etcd-backup.md`](etcd-backup.md) |
| 故障恢复速查 | [`cli-reference.md`](cli-reference.md) §13.6 |
| 常见错误信息 | [`cli-reference.md`](cli-reference.md) §15 |
