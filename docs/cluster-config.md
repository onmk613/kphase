# cluster.yaml 完整配置参考

本文覆盖 `cluster.yaml` 当前可写的**全部字段**，包括 `kphase config default` 不会展开的约束、默认值、相互关系和常见坑。

- 根类型：`Cluster`；配置不带 Kubernetes 风格的 `apiVersion`/`kind` 信封。
- 加载方式：严格 YAML，**未知字段直接拒绝**
- 校验：`kphase config validate -f cluster.yaml`
- 生成起点：`kphase config default > cluster.yaml`

> 命令行怎么用（每条命令的使用场景、必填/可选参数、执行流程）见 [`cli-reference.md`](cli-reference.md)；
> 组件版本、下载地址与 `bundle pack` 的物料规则见 [`offline-artifact.md`](offline-artifact.md)。
> kubelet 的 `configPatch` / `extraArgs` 完整字段、嵌套写法与优先级见 [`kubelet-config.md`](kubelet-config.md)。

**怎么读本文**：§1–§7 按段解释字段；§8 是「能改什么、怎么生效」的总览；
§9 汇总 `extraArgs`/`configPatch`；§10 是校验与常见坑；§11 是可直接复制的完整骨架。

```bash
kphase config validate -f cluster.yaml
```

> `config default` 输出的是补齐非追加型默认值后的配置模板；`node.kernelModules` / `node.sysctls`
> 只保留追加/覆盖项，默认集合在生成主机计划时合并。它不是全部可写字段的说明，本文以代码中的
> `internal/config` 类型、默认值和校验为准。

---

## 1. 顶层字段

**必填的只有一样**：`cluster.hosts`（节点清单）。其余顶层段（`node`、`controlPlane`、`worker`、`addons`）都可以整段省略，省略即由 `SetDefaults` 填入内置默认值。`cluster.network` 可省略，使用默认 Pod/Service 网络。

### 最小可用配置

```yaml
cluster:
  hosts:
    - name: m1
      address: 10.0.0.11
      roles: [master, worker]
```

这份配置可以直接通过 `kphase config validate`：`cluster.network`、`node`、`controlPlane`、`worker`、`addons` 全部按默认值生效（podCIDR `10.244.0.0/16`、serviceCIDR `10.96.0.0/12`、clusterDNS `10.96.0.10`、containerd、kube-router、kube-proxy、CoreDNS 等）；其中 `node.kernelModules` / `node.sysctls` 是追加型基线，默认集合不写回配置文件，见 §3.1。

### 全部顶层字段

```yaml
kubernetesVersion: <version>      # 可选；省略用 BOM 内置版本
cluster:                          # 必填（实质是 cluster.hosts）
  hosts:                          # 必填：至少一个节点，且至少一个含 master
    - name: m1
      address: 10.0.0.11
      roles: [master, worker]
  network: {}                     # 可选；Pod/Service 网络、CNI 与 Service 代理
node: {}                          # 可选；节点本地的主机基线（含 hooks）
controlPlane: {}                  # 可选；PKI、etcd、控制面组件与入口
worker: {}                        # 可选；worker 角色的 runtime 与 kubelet
addons: {}                        # 可选；内置附加组件
```

| 字段 | 类型 | 是否必填 | 省略时 |
|---|---|---|---|
| `kubernetesVersion` | string | 可选 | 使用内置 BOM 的 Kubernetes 版本 |
| `cluster` | object | **必填**（实质是 `cluster.hosts`） | 报错 `cluster.hosts: Required value: at least one host is required`；节点拓扑无法推导，没有默认值 |
| `cluster.hosts` | []object | **必填** | 同上；每项至少写 `name`、`address`、`roles`，且至少一个节点含 `master`（见 §2.1） |
| `cluster.network` | object | 可选 | kube-router、默认 CIDR、kube-proxy 开启（§2.2） |
| `node` | object | 可选 | 主机基线（内核模块、sysctl）全用默认值，不执行钩子（§3） |
| `controlPlane` | object | 可选 | PKI、本地 etcd、控制面参数全用默认值（§4） |
| `worker` | object | 可选 | containerd/kubelet 全用默认值（§5） |
| `addons` | object | 可选 | 安装 CoreDNS，2 副本（§6） |

顶层可选段写成 `{}` 与整段省略等价；但**段内字段**写成空值不一定等价——例如
`node.kernelModules: []` 与省略等价（仍使用按网络配置生成的默认清单），而
`cluster.network.kubeProxy.enabled: false` 会真正关闭 kube-proxy，并改变默认模块及
Service 代理行为（§3.1）。

### 为什么看起来「每段都必填」

- `config default` 会把已填的非追加型默认值展开成显式字段（`omitempty` 的空段不出现；
  `node.kernelModules` / `node.sysctls` 的默认集合不展开），看起来每段都在只是展开结果；
- 加载流程是「严格解析 → `SetDefaults` 补默认 → `Validate`」，省略的段在校验前已经是默认值，
  不会因为没写 `node` / `worker` 报错；
- 但**段可省略 ≠ 段内所有字段可省略**：下面这些是条件必填，默认值没法替用户决定。

| 位置 | 条件必填 | 见 |
|---|---|---|
| `cluster.hosts[]` | `name`、`address`、`roles`；`nodeName: address` 时 `address` 不能为空 | §2.1 |
| `worker.runtime.containerd.registries.configs.<host>` | `username` / `password` 必须成对 | §5.1 |
| `controlPlane.pki.externalCA` / `externalFrontProxyCA` / `externalEtcdCA` | `certFile` / `keyFile` 必须成对 | §4.1 |
| `controlPlane.etcd.external` | 该段任一字段非空时：`endpoints`、`caFile`、`certFile`、`keyFile` 必填 | §4.2 |

> 实践建议：只写要改的段，其余留给默认值；需要「全字段参照」时再 `kphase config default`，
> 两种写法都能通过 `config validate`。

### `kubernetesVersion`

```yaml
kubernetesVersion: <version>      # 例如 v1.31.0
```

- 它是全部 Kubernetes 组件（含 kube-proxy）的**唯一版本入口**：kube-apiserver、kube-controller-manager、kube-scheduler、kubelet、kube-proxy、kubectl 整组跟随；
- 稳定版写成 `vX.Y.Z` 或 `X.Y.Z` 均可（前导 `v` 可选），生效 BOM 中统一为 `vX.Y.Z`；
- 任意版本都允许，不限制最低 patch、小版本或兼容范围；
- 兼容性口径：理论兼容 `v1.31` 及以上，不承诺上限；当前 BOM 基线与验证上限为 `v1.37.x`，更高版本未验证；
- `extraArgs` / `worker.kubelet.configPatch` 只能调整目标版本仍存在的 flag/config 字段；上游已移除的 flag、kube-proxy 配置 schema 变化，以及 etcd/CoreDNS/kube-router 等非 k8s 组件的版本窗口，不在覆盖范围内；
- v1.31–v1.34 已 EOL，仅作理论兼容；生产建议使用上游仍支持的 minor；
- 非空且与 BOM 不同时只打印 warning；生效 BOM 的 `kubernetes` 与 `release` 会同步改写，物料归档与 `meta.json` 都使用新 release；
- 修改前必须准备对应 patch 的物料归档；版本变更通过新建集群完成，不做原地升级；
- k8s 组件不能逐个固定版本；非 k8s 组件在各自组件的 `version` 字段里覆盖（§7）。

只能在新建集群时设置。

---

## 2. `cluster`

```yaml
cluster:
  hosts: []    # 至少一个节点；整段省略或留空都会校验失败（见 §1）
  network: {}  # 可选；Pod/Service 网络约定（§2.2）
```

### 2.1 `cluster.hosts[]`

```yaml
cluster:
  hosts:
    - name: m1
      nodeName: hostname
      address: 10.0.0.11
      matchAddresses: [192.168.1.11]
      roles: [master, worker]
      labels:
        zone: a
      taints:
        - "dedicated=infra:NoSchedule"
```

| 字段 | 类型 | 默认值 | 说明 |
|---|---|---|---|
| `name` | string | 无 | 配置身份键，必填；DNS-1123 subdomain；集群内唯一 |
| `nodeName` | string | `hostname` | 实际 Kubernetes Node 名 / etcd 成员名 / 证书 CN |
| `address` | string | 无 | 节点声明地址，必填；IPv4，集群内唯一；不能是 `0.0.0.0`、回环或组播地址（IPv6 当前不支持，validation 会拒绝） |
| `matchAddresses` | []string | `[]` | 本机额外匹配地址；用于多网卡/NAT/地址漂移 |
| `roles` | []string | 无 | `master` / `worker` 的任意非空组合；不能重复 |
| `labels` | map[string]string | `{}` | 应用到 Node 的标签；key 必须是合法的 Kubernetes label key（`[prefix/]name`），value ≤ 63 字符 |
| `taints` | []string | `[]` | kubelet `register-with-taints` 格式，如 `key=value:NoSchedule`；key/value 按 Kubernetes label 规则校验 |

#### `name` 与 `nodeName` 的区别

- `name` 只是 cluster.yaml 里的身份键，用于配置引用、`--node`、join 校验等；
- 真正的 Node 名、etcd 成员名、证书 CN 由 `nodeName` 决定；
- `nodeName` 的取值：
  - `hostname`（或留空）：使用本机 hostname；
  - `address`：使用 `address`；
  - 其他值：原样作为节点名。
- 多 master 集群建议显式写 `nodeName`（`address` 或固定名字），不要依赖远端机器 hostname 才能推导 etcd/证书身份；
- `nodeName` 为 IPv6 地址时会被拒绝（Kubernetes NodeName 不接受 IPv6 字面量）；
- IPv6 节点地址、CIDR、clusterDNS 与 `controlPlane.endpoint` 当前整体不支持：
  etcd URL、CNI 与 dual-stack 尚未实现，validation 会明确报错，而不是留到运行期失败；
- 显式 `nodeName` 必须是合法 DNS-1123 subdomain，且集群内唯一。

#### `address` / `matchAddresses`

- `address` 是集群内识别该节点的声明地址，必须能通过 `netip.ParseAddr`；
- `matchAddresses` 用于本机实际地址与声明地址不同（NAT、多网卡、浮动地址）的场景；
- 所有地址（含 match）会参与重复检测，且不能落在 `cluster.network.podCIDR` / `cluster.network.serviceCIDR` 内；
- `address` 与每个 `matchAddresses[]` 都不能是未指定地址（`0.0.0.0`）、回环地址（`127.0.0.0/8`）
  或组播地址（`224.0.0.0/4`）：这些值能通过 IP 解析，却不能作为 kubelet/etcd/apiserver 的身份地址，
  一旦进入证书 SAN 与 etcd peer URL，要等组件起不来才暴露；
- 如果 `nodeName: address`，`address` 不能为空。

#### `roles`

| 写法 | 含义 |
|---|---|
| `[master]` | 纯控制面：不装 kubelet/containerd/CNI，不注册 Node |
| `[master, worker]` | 混合节点：控制面 + 工作负载；默认模板使用这个组合 |
| `[worker]` | 纯工作节点 |

- 至少一个节点必须含 `master`；
- 纯 master 没有 kubelet，因此不会运行 kube-router 等 DaemonSet；混合节点和 worker 才会；
- `host-init` 只创建当前角色需要的目录：纯 master 不创建 kubelet、containerd、CNI
  的数据目录以及 kubelet 的 `staticPodPath` 目录 `/etc/kubernetes/manifests`；
  纯 worker 不创建本地 etcd 目录以及 apiserver 使用的
  `/etc/kubernetes/audit`、`/etc/kubernetes/encryption`。混合节点按两种角色分别创建；

#### `labels` / `taints`

```yaml
labels:
  topology.kubernetes.io/zone: az1
  node-role.example.com/infra: ""
taints:
  - "dedicated=infra:NoSchedule"
  - "temporary=true:PreferNoSchedule"
```

- labels 与 taints 都会写入 Node 对象；kphase 还会维护自己的
  `node-role.kubernetes.io/control-plane` 等标签；
- taints 同时进入 kubelet 的 `--register-with-taints`，保证注册时就生效；后续的
  新增、改值由 `mark-control-plane` 对账，不碰云厂商/CNI 的 taint；
- `mark-control-plane` 默认使用本机 kubelet 凭据（`kubelet.conf`），受
  NodeRestriction 限制不能修改自身 taints：修改 taints 时需要显式
  `--kubeconfig /etc/kubernetes/admin.conf`，否则会明确报错（不会静默不生效）；
- 这两个字段按 Kubernetes 的 label 规则校验：label key 必须是 qualified name
  （`[DNS-1123 子域前缀/]名称`，名称 ≤ 63 字符），label value ≤ 63 字符；
  taint 的 key/value 用同一套规则，effect 只能是
  `NoSchedule`/`PreferNoSchedule`/`NoExecute`（省略 effect 时按 `NoSchedule`）；
  不合法的值在 `config validate` 阶段被拒绝，不会等到 `mark-control-plane` 被 apiserver 拒绝；
- label key 使用 `kubernetes.io/` 或 `node-role.kubernetes.io/` 前缀时 `config validate` 会给出
  warning：这些键由 kphase/控制面维护（如 `node-role.kubernetes.io/control-plane`），
  你写的值可能在下次对账时被覆盖；
- 从配置里删掉一个 label/taint 不会主动从 Node 移除（避免误删他人写入的项），
  需要时用 `kubectl label` / `kubectl taint` 手工清理。

### 2.2 `cluster.network`

```yaml
cluster:
  network:
    podCIDR: 10.244.0.0/16
    serviceCIDR: 10.96.0.0/12
    clusterDNS: 10.96.0.10
    dnsDomain: cluster.local
    nodeCIDRMaskSize: 24
    kubeRouter:
      enabled: true
    kubeProxy: {}
```

| 字段 | 类型 | 默认值 | 说明 |
|---|---|---|---|
| `podCIDR` | string | `10.244.0.0/16` | Pod CIDR，不可变 |
| `serviceCIDR` | string | `10.96.0.0/12` | Service CIDR，不可变 |
| `clusterDNS` | string | 由 serviceCIDR 第 10 个地址推导，默认 `10.96.0.10` | DNS Service IP，必须在 serviceCIDR 内 |
| `dnsDomain` | string | `cluster.local` | 集群 DNS 域名，必须是 DNS-1123 子域（小写字母/数字/`-`/`.`） |
| `nodeCIDRMaskSize` | int | `24` | 每节点 Pod 子网前缀长度，必须大于 Pod CIDR 前缀且不超过 32 |
| `kubeRouter` | object | | kube-router（CNI）配置 |
| `kubeProxy` | object | | kube-proxy（Service 代理）配置 |

注意：

- `podCIDR` 与 `serviceCIDR` 不能重叠；
- 节点地址（含 matchAddresses）不能落在 Pod/Service CIDR；
- `nodeCIDRMaskSize` 必须大于 Pod CIDR 前缀长度且不超过 32（IPv4 上限）；
- `podCIDR` / `serviceCIDR` / `clusterDNS` 当前只支持 IPv4；IPv6 配置会被 validation 拒绝；
- `kubeProxy.scheduler` 只接受 `rr`/`lc`/`dh`/`sh`/`sed`/`nq`（与 kube-proxy 的 IPVS 调度器一致）；
- `kubeRouter.mtu` 为 0（自动）或 576–65536；`kubeRouter.clusterAsn` 为 1–4294967295；
- `mtu: 0` 表示由 kube-router 的 `--auto-mtu` 自动探测（含 overlay 开销）；显式值会写入
  kube-router 的 CNI 模板并关闭 `--auto-mtu`；
- **network phase 不生成、不检查、不删除 CNI conflist**：`kubeRouter.enabled: true` 时由 kube-router
  自己读取 ConfigMap 模板并写入 `/etc/cni/net.d/10-kuberouter.conflist`；关闭时由第三方 CNI
  自己写。`network` phase 只维护 kube-router/kube-proxy 集群对象；
- `podCIDR` / `serviceCIDR` / `clusterDNS` 等网段字段只能在新建集群时设置；
  `kubeRouter.enabled` 可通过 `node repair` 切换，但第三方 CNI 的安装/卸载与节点 CNI 配置需自行完成；
- `cluster.network.kubeRouter.enabled: false` 表示用户自行部署 CNI：kphase 不创建 kube-router，也不写
  `/etc/cni/net.d`；Service 代理默认仍由 kube-proxy 承担（见 2.2.2），使用自带
  kube-proxy replacement 的 CNI 时再关闭它。写法与接入步骤见 2.2.3。

#### 2.2.1 `cluster.network.kubeRouter`

| 字段 | 类型 | 默认值 | 说明 |
|---|---|---|---|
| `enabled` | bool | `true` | 是否部署 kphase 托管的 kube-router；关闭后交由第三方 CNI |
| `runRouter` | bool | `true` | 运行 kube-router 路由 |
| `runFirewall` | bool | `true` | 运行 kube-router 网络策略/防火墙 |
| `enableOverlay` | bool | `true` | 启用 overlay |
| `overlayType` | string | `subnet` | `subnet` / `full`（上游 kube-router 只支持这两种） |
| `clusterAsn` | int | `64512` | BGP Cluster ASN，1–4294967295（0 是保留值，会被拒绝） |
| `mtu` | int | `0` | overlay MTU；0 表示由 kube-router 自动探测，否则必须在 576–65536 之间 |
| `extraArgs` | map[string]string | `{}` | kube-router CLI flag 透传 |

```yaml
kubeRouter:
  enabled: true
  runRouter: true
  runFirewall: true
  enableOverlay: true
  overlayType: subnet
  clusterAsn: 64512
  mtu: 0
  extraArgs: {}
```

注意：

- `enabled: false` 时不创建任何 kube-router 集群对象，其余 `kubeRouter.*` 字段不生效；
- kube-router 只做 CNI/路由/网络策略：`--run-service-proxy` 固定为 `false`，
  Service 代理由 kube-proxy 承担；不能通过 `extraArgs` 把它改成 `true`（校验会拒绝）；
- `enableOverlay=false` 时要求底层网络能路由 Pod CIDR；
- 上游 kube-router v2.12 没有 `--bgp-peers`：需要 BGP peer 时用
  `extraArgs.peer-router-ips` 与 `extraArgs.peer-router-asns`。配置里已没有
  `bgpPeers` 字段（旧写法会被严格解码拒绝）；`overlay-type=vxlan` 同样不受支持；
- `enable-cni`、`auto-mtu`、`run-service-proxy`、`hostname-override`、`kubeconfig` 是保留 flag，
  `extraArgs` 覆盖会在 `config validate` 阶段被拒绝（`enable-cni` 固定 true，`auto-mtu` 由
  `kubeRouter.mtu` 推导）；
- 这些字段修改后重跑 `node repair` 生效；涉及 overlay/MTU 的改动建议重建节点。

#### 2.2.2 `cluster.network.kubeProxy`

Service 代理统一由 kphase 部署的 kube-proxy DaemonSet 承担（hostNetwork，
使用自己的 ServiceAccount token 访问 apiserver）。

| 字段 | 类型 | 默认值 | 说明 |
|---|---|---|---|
| `enabled` | bool | `true` | 是否部署 kube-proxy；自带 replacement 的 CNI 置为 `false` |
| `mode` | string | `ipvs` | `ipvs` / `iptables` / `nftables` |
| `scheduler` | string | `rr` | IPVS 调度器，只能是 `rr`/`lc`/`dh`/`sh`/`sed`/`nq`；仅 `mode=ipvs` 时生效，其他模式下写非默认值会被校验拒绝 |

```yaml
kubeProxy:
  enabled: true
  mode: ipvs
  scheduler: rr
```

注意：

- 默认 `ipvs`；`iptables` 仅作为兼容选项，`nftables` 是上游的新实现；
- 上游从 Kubernetes 1.35 起已把 kube-proxy 的 `ipvs` 模式标记为 deprecated
  （1.37 仍可用），长期建议切到 `nftables`（内核满足 5.13+ 时）；
- `nftables` 要求每个节点内核 **>= 5.13**：`config validate` 会提示，`preflight`
  会按本机内核严格校验（不满足时安装被阻止）；
- kube-proxy 在模式切换时会自行清理另一种模式的规则；
- 修改后重跑 master 上的 `node repair`；DaemonSet 会滚动更新，节点逐个切换。

#### 2.2.3 `cluster.network.kubeRouter.enabled: false`（第三方 CNI）

kphase 不是 CNI 插件框架；第三方 CNI 通过关闭 kube-router 接入，不需要也不能写
`kubeRouter.type: calico` 之类的值。

```yaml
cluster:
  network:
    kubeRouter:
      enabled: false
    podCIDR: 10.244.0.0/16        # 必须与第三方 CNI 的实际 Pod 网段一致
    serviceCIDR: 10.96.0.0/12     # 必须与外部 Service 代理一致
    clusterDNS: 10.96.0.10
    dnsDomain: cluster.local
    nodeCIDRMaskSize: 24
```

关闭 kube-router 时：

- `cluster.network.kubeRouter` 中除 `enabled` 外的字段不生效；
- kphase 不写 CNI 配置、不创建 kube-router DaemonSet/RBAC/ConfigMap；
- kphase 仍会安装 CNI 插件二进制、由 KCM 分配 Node PodCIDR、
  渲染 kubelet 配置；kube-proxy 仍默认部署，使用 Cilium/Calico 等 replacement
  时设置 `cluster.network.kubeProxy.enabled: false`；
- 节点在第三方 CNI 就绪前会 `NotReady`，CoreDNS 等 Pod 可能 Pending/ContainerCreating；
- 第三方 CNI 的部署、升级、卸载、防火墙端口由用户负责；`kphase reset`
  不会清理它。

接入步骤：

1. 用 `kubeRouter.enabled: false` 新建集群：`init/join` 会成功，但节点先 `NotReady`，CoreDNS 等 Pod
   可能一直 `ContainerCreating`，直到 CNI 就绪；
2. 按 CNI 官方文档部署，并把 Pod CIDR、Service CIDR 分别对齐 `cluster.network.podCIDR`、
   `cluster.network.serviceCIDR`（Service 代理的 `clusterCIDR` 也应取 `podCIDR`）；
3. 决定 Service 代理：CNI 只做 Pod 网络时保留 `cluster.network.kubeProxy.enabled: true`；
   CNI 自带 kube-proxy replacement（Cilium/Calico eBPF 等）时设为 `false`；
4. 等节点 `Ready`，用测试 Pod 验证跨节点 Pod 互通、DNS、ClusterIP/NodePort。

接入要点：

- 关闭 kube-router 时 kphase 仍把 CNI 插件装到 `/opt/cni/bin`，但不写 `/etc/cni/net.d`；
  第三方 CNI 的配置目录与插件目录由它自己决定；启用 kube-router 时同样由
  kube-router 自己写 CNI 配置，kphase 不维护最终 conflist；
- kphase 不创建/升级/删除第三方 CNI 的 DaemonSet、CRD、RBAC、ConfigMap，也不替它开防火墙；
- `kphase reset` 只清理 kphase 自己的网络文件，不会删除第三方 CNI。

---

### 2.3 多节点的一致性与 `sharedConfigDigest`

从 v2 起，每个节点都有自己的 `cluster.yaml`，其中包含该节点的身份与角色。
不同节点的文件不是随便哪个字段都能不同，分三类：

| 范围 | 字段 | 约束 |
|---|---|---|
| 所有节点必须一致 | 全部 master 的 `cluster.hosts` 条目（整条一致，含 labels/taints/nodeName/matchAddresses）、`controlPlane.endpoint`、`controlPlane.apiServer.port`、`kubernetesVersion`、`cluster.network.*`，以及 `worker.runtime` 的版本/镜像覆盖（containerd、runc、cniPlugins、pause 的 version/image） | `join`/`node repair` 比较 `sharedConfigDigest`，不同即拒绝 |
| 所有 master 必须一致 | 完整的 `controlPlane.*`（PKI、etcd、apiServer/kcm/scheduler、审计、certSANs 等）与 `addons.*` | master join 比较 `masterConfigDigest`；master 用 `node repair` 发布新值 |
| 可按节点不同 | `node.*`（含 `node.hooks`）、`worker.kubelet`、`worker.runtime` 里的本机设置（root/registries/configPatch 等）、worker 自己的 `cluster.hosts` 条目并可省略 | 属本节点配置 |

`kube-public/cluster-info` 会发布当前 `sharedConfigDigest` 与 `masterConfigDigest`
（SHA-256，不包含任何 secret）。master 的 `cluster-init` 在 init/repair 时更新；`join`
在写入 CA 或证书材料之前比较本机摘要；worker `node repair` 摘要不一致会拒绝，`status`
会把它列为 `configDigestDrift` 并让 `--check` 失败。`cluster.yaml` 的 master 列表改动
需要先把同一份 master 条目同步到所有节点，再先让 master `node repair` 发布新摘要。
摘要按生效语义归一化：未启用的 kube-vip 与显式 `enabled: false` 等价；禁用的
kube-router/kube-proxy 的残留字段、external etcd 下的 `local.*` 以及启用状态的同义写法
不会制造假漂移。

worker 可以在 `cluster.hosts` 里省略自己：`join --name/--address` 可以添加未登记的
worker；两者都不给且本机地址没有匹配现有 host 时，自动以本机 hostname 和首个候选地址
生成默认 worker 身份（`roles: [worker]`，无 labels/taints），成功后随配置缓存一起落盘。
master 必须预先在 `cluster.hosts` 中声明，不能用 flag 新增。worker 的角色、nodeName、
labels、taints 等不能再通过命令行覆盖。

---

## 3. `node`

`node` 是节点本地的主机基线：内核模块、sysctl 与钩子。这些字段可按节点不同，
不进入 shared digest；worker 角色专用的 runtime/kubelet 在 §5 `worker` 下。

```yaml
node:
  kernelModules: [...]
  sysctls: {...}
  hooks: {...}
```

### 3.1 `node.kernelModules` 与 `node.sysctls`

| 字段 | 类型 | 默认集合 | 说明 |
|---|---|---|---|
| `kernelModules` | []string | 按网络配置生成（见下） | 在默认清单后**追加**用户项并去重 |
| `sysctls` | map[string]string | 见下 | 在默认集合上**追加**；同名键以用户配置为准 |

kphase 只做 Kubernetes 必需的主机基线：内核模块、sysctl、集群目录与 hooks。
主机名、`/etc/security/limits.d`、swap、SELinux、时区、NTP、防火墙、`/etc/hosts`
都不修改；需要这些主机策略时用 `hooks` 或镜像层完成。

两个字段都可以省略，生效集合始终是「默认集合 + 用户配置」：

- `kernelModules`：默认项在前，用户项按声明顺序追加，重复项去重（保留首次出现）；
- `sysctls`：先放入默认键值，再合并用户配置；同名键以用户值覆盖，其余用户键追加。

显式写 `kernelModules: []` 或 `sysctls: {}` 与省略等价，只表示没有额外项，
**不会关闭默认基线**。默认模块/参数不能通过空集合关闭；`sysctls` 只能覆盖同名键的值，
内核模块要减少默认项只能改变触发它的网络配置。

#### `kernelModules`

默认集合按当前网络配置推导，顺序如下：

| 条件 | 默认模块 |
|---|---|
| 始终 | `overlay`、`br_netfilter`、`nf_conntrack` |
| kube-proxy 启用且 `mode=ipvs`（默认） | `ip_vs`、`ip_vs_rr`、`ip_vs_wrr`、`ip_vs_sh` |
| kube-proxy 启用且 `mode=nftables` | `nf_tables` |
| kube-proxy 启用且 `mode=iptables` | 无额外模块 |
| kube-router 启用且 `enableOverlay=true`（默认） | `ipip` |

默认配置（kube-proxy 启用、`mode=ipvs`，kube-router 启用且 `enableOverlay=true`）下，
完整默认清单为：

```yaml
kernelModules:
  - overlay
  - br_netfilter
  - nf_conntrack
  - ip_vs
  - ip_vs_rr
  - ip_vs_wrr
  - ip_vs_sh
  - ipip
```

用户只需写额外模块，例如：

```yaml
kernelModules:
  - zfs
```

若用户项里也写了默认已有的 `overlay`，它会被去重，最终仍位于默认项的位置。
`kernelModules: []` 只表示没有额外模块，默认清单仍然生效。

- 逐个执行 `modprobe`，并把**合并后的完整生效清单**写入
  `/etc/modules-load.d/kphase.conf`，重启后再次加载；
- 只接受模块名，不支持 `modprobe` 参数/options：名字不能含空白、`/`，也不能以 `-` 开头
  （`modprobe` 会把它当成选项，例如 `-r` 变成"卸载"）；
- 模块加载失败不会中止 host-init：前台输出警告后继续，持久化列表仍会写入。

> 默认清单在生成主机计划时按当前网络配置计算，`config default` 和新写的 cluster.yaml
> 不需要展开它。若旧 cluster.yaml 里显式写出了旧默认项，之后再改 `kubeProxy.mode`、
> `kubeRouter.enabled` 或 `enableOverlay`，这些显式项会被视为用户追加项，可能让旧默认项
> 继续生效。需要默认项跟随网络配置变化时，请删除 `node.kernelModules` 中显式写出的旧默认项，
> 只保留真正的额外模块。

#### `sysctls`

默认集合固定为：

```yaml
sysctls:
  net.ipv4.ip_forward: "1"
  net.bridge.bridge-nf-call-iptables: "1"
  fs.inotify.max_user_instances: "8192"
  fs.inotify.max_user_watches: "524288"
```

用户配置会追加到默认集合；同名键以用户配置为准：

```yaml
sysctls:
  net.ipv4.ip_forward: "0"      # 覆盖默认值，最终生效 0
  vm.max_map_count: "262144"    # 默认集合中没有，追加
```

- 生效集合 = 默认集合 + 用户配置；同名键**以 `node.sysctls` 中的值为准**，
  其他用户键继续追加；`sysctls: {}` 只表示没有额外/覆盖项，默认集合仍然生效；
- 运行时逐个设置，并把合并后的完整生效集合按键名排序写入
  `/etc/sysctl.d/99-kphase.conf`，重启后由 systemd-sysctl 重放；
- 不能通过删掉默认键来取消默认项，但可以用同名键覆盖其值；
- 运行时设置失败会警告并继续，持久化文件仍会写入；
- 值必须写成字符串，避免 YAML 把数字/布尔转成非字符串；
- key 必须带命名空间（含 `.` 或 `/`），只允许字母、数字、`_`、`-`、`.`、`/`，
  且不能含 `..`、首尾分隔符或空段（这些键会被映射到 `/proc/sys` 下）；
- 值不能含换行或 NUL（会破坏 `/etc/sysctl.d` 的行结构）。


### 3.2 `node.hooks`

每个节点自己的自定义 shell 钩子。`hooks` 在 `node` 下，和其他 `node.*` 一样属于
节点本地配置，不同节点的同一字段可以不同；纯控制面 master 也会执行其中适用的钩子。

```yaml
node:
  hooks:
    preHostInit:
      - "echo pre-host-init >> /var/log/kphase-hooks.log"
    postRuntime:
      - "systemctl restart my-agent.service"
    postInstall:
      - "/usr/local/bin/register-node.sh"
```

| 字段 | 执行时机 |
|---|---|
| `preHostInit` | host-init 主机初始化之前 |
| `postRuntime` | containerd 就绪之后 |
| `postInstall` | 本节点安装完成、desired 快照写入之后 |

注意事项：

- 通过 `sh -c` 执行，每个钩子超时 10 分钟；
- 以 root 执行，失败会中止当前安装/阶段；
- kphase **不会回滚钩子的副作用**；钩子必须自己保证幂等和可重入；
- `preHostInit` 在 host-init 的内核模块、sysctl、目录创建之前执行；host-init 已完成且没有漂移时不会重跑；
- 钩子只属于这一份节点配置；同一节点或不同节点执行到对应 phase 时都会跑自己文件里的钩子；
- 不注入 kphase 专用环境变量，也不保证工作目录；脚本内使用绝对路径；
- `postInstall` 在每次完整 `init`/`join`/`node repair` 成功后执行；带 `--only` 时跳过；
- 不要在钩子里做交互式操作；
- 命令内容会进入集群配置；`hostinit.json` journal 只记录命令的 sha256 摘要与前 64 个字符预览，执行输出仍会进入终端/日志——两处都避免写入明文密码；
- 钩子以独立进程组运行：超时（10 分钟）时整个进程组被终止，不会留下孤儿进程；
- 实际影响由钩子内容决定。

## 4. `controlPlane`

```yaml
controlPlane:
  pki: {}
  etcd: {}
  endpoint: ""
  apiServer:
    port: 6443
    extraArgs: {}
  controllerManager: {}
  scheduler: {}
  audit:
    enabled: true
    logMaxAge: 7
    logMaxBackup: 10
    logMaxSize: 100
    policy: ""
    policyFile: ""
  kubeVip: {}
  certSANs: []
```

### 4.1 `controlPlane.pki`

| 字段 | 类型 | 默认值 | 说明 |
|---|---|---|---|
| `keyAlgorithm` | string | `rsa2048` | `rsa2048`、`rsa3072`、`rsa4096`、`ecdsa-p256`、`ecdsa-p384` |
| `caValidity` | duration | `87600h`（10 年） | CA 有效期 |
| `certValidity` | duration | `8760h`（1 年） | 叶子证书有效期 |
| `externalCA.certFile` | string | 空 | kubernetes-ca 外部 CA 证书路径（可含中间 CA + 根链） |
| `externalCA.keyFile` | string | 空 | kubernetes-ca 外部 CA 私钥路径 |
| `externalFrontProxyCA.certFile` | string | 空 | front-proxy-ca 外部 CA 证书路径 |
| `externalFrontProxyCA.keyFile` | string | 空 | front-proxy-ca 外部 CA 私钥路径 |
| `externalEtcdCA.certFile` | string | 空 | 本地 etcd 的 etcd-ca 外部 CA 证书路径 |
| `externalEtcdCA.keyFile` | string | 空 | 本地 etcd 的 etcd-ca 外部 CA 私钥路径 |

```yaml
pki:
  keyAlgorithm: rsa2048
  caValidity: 87600h
  certValidity: 8760h
  # 三个信任域可分别导入企业 CA；建议使用三套独立中间 CA，不要复用同一把根。
  # externalCA:
  #   certFile: /usr/local/kphase/pki/kubernetes-ca-chain.crt
  #   keyFile: /usr/local/kphase/pki/kubernetes-ca.key
  # externalFrontProxyCA:
  #   certFile: /usr/local/kphase/pki/front-proxy-ca-chain.crt
  #   keyFile: /usr/local/kphase/pki/front-proxy-ca.key
  # externalEtcdCA:
  #   certFile: /usr/local/kphase/pki/etcd-ca-chain.crt
  #   keyFile: /usr/local/kphase/pki/etcd-ca.key
```

注意：

- duration 只接受**带单位的字符串**：支持 `h`、`d`、`w`（例如 `365d`、`52w`、`87600h`）；
  裸数字（`caValidity: 87600`）会被拒绝，而不会被当成纳秒静默接受；
- `caValidity` 与 `certValidity` 都必须 **≥ 1h**，且 `certValidity` 不能超过 `caValidity`；
- 三个 `external*CA` 的 `certFile` 与 `keyFile` 必须成对出现，且必须是不含空白的**绝对路径**
  （相对路径的解析结果取决于组件的工作目录）；
- `certFile` 可以包含“签发 CA + 中间 CA + 根 CA”的证书链；kphase 会把整条链写入 `ca.crt`，签名使用第一张；
- `externalEtcdCA` 只对本地 etcd 生效；`etcd.external` 任一字段非空时 etcd 由用户管理，使用 `controlPlane.etcd.external.caFile/certFile/keyFile`；
- 外部 CA 文件需要在执行 `certs` phase 的 master 上可读；加入 master 时证书包会分发 CA，但 `external*CA` 校验仍会读取配置路径；
- 导入外部 CA 只能在集群创建时做；已有 CA 的 TTL 不能修改；
- 当前不支持 CA 轮换；`cert renew` 只重签叶子证书，CA 指纹必须保持不变；
- `keyAlgorithm` 决定新建集群时 kphase 生成的三套 CA，以及由 CA 现场生成密钥的叶子证书的算法与规格（RSA 位数一致、ECDSA 曲线一致）；导入外部 CA 后由 kphase 生成叶子时，外部 CA 私钥需属于上述受支持算法之一，并按私钥实际的 RSA 位数/ECDSA 曲线生成同规格叶子密钥；
- kubelet serving 证书由 kubelet 自己生成密钥并通过 CSR 签发，其叶子密钥算法不由 `keyAlgorithm` 决定；ServiceAccount 签名密钥固定为 RSA 2048，也不受该字段控制；
- RSA-3072/4096 的密钥生成和签名比 RSA-2048 更慢、证书更大；`ecdsa-p384` 在安全强度与性能之间更均衡，切换前请确认所有客户端、负载均衡与网关支持对应算法；
- `keyAlgorithm`、`caValidity`、三个 `external*CA` 只能在集群创建时设置；`certValidity` 影响后续重签与续期。

> Secret 静态加密固定开启；审计配置见 4.4。不提供 `controlPlane.security` 配置项。

### 4.2 `controlPlane.etcd`

| 字段 | 类型 | 默认值 | 说明 |
|---|---|---|---|
| `local.version` | string | 空（BOM 默认） | etcd 二进制版本覆盖 |
| `local.dataDir` | string | `/var/lib/etcd` | 本地 etcd 数据目录 |
| `local.extraArgs` | map[string]string | `{}` | etcd CLI flag 透传 |
| `external.endpoints` | []string | `[]` | external etcd endpoint，必须是 URL |
| `external.caFile` | string | 空 | external etcd CA |
| `external.certFile` | string | 空 | external etcd 客户端证书 |
| `external.keyFile` | string | 空 | external etcd 客户端私钥 |

```yaml
etcd:
  local:
    dataDir: /var/lib/etcd
    extraArgs: {}
  # external:                        # 任一字段非空即切换为外部 etcd
  #   endpoints: ["https://10.0.0.31:2379"]
  #   caFile: /usr/local/kphase/etcd-ca.crt
  #   certFile: /usr/local/kphase/etcd-client.crt
  #   keyFile: /usr/local/kphase/etcd-client.key
```

注意：

- 没有 `type`：`external` 任一字段非空即使用外部 etcd，否则使用本地 etcd；
- local 与 external 同时配置时 external 优先，`local` 会被忽略并给出 warning；
- `local.version` 只对本地 etcd 生效；版本与对应离线物料要一致；
- 外部 etcd 必须提供 endpoints 和三个文件，且 endpoint 必须以 `http://` 或 `https://` 开头；
- `endpoints` 的每一项是 `http(s)://host[:port]`：不能有首尾空白、路径（`/` 结尾除外）、
  userinfo（`user:pass@`）、查询串或 fragment，端口范围 1–65535——它们会原样进入 apiserver 的
  `--etcd-servers`；`caFile`/`certFile`/`keyFile` 必须是不含空白的绝对路径；
- external etcd 由用户部署和升级，kphase 只做启动前健康检查；
- `local.dataDir` 修改需要迁移已有 etcd 数据；preflight、host-init、`reset` 都会使用这个路径；
- `/etc/kubernetes/pki/etcd` 只在本机运行本地 etcd 时创建；纯 worker 与 external etcd 不创建，
  如果该目录为空，会在下次 `install`/`node repair` 成功后自动删除（非空目录保留）；
- `etcd.local.extraArgs` 会重启 etcd，同名 flag 会覆盖 kphase 默认值；
- 外部 etcd 由用户部署、升级、备份与监控；kphase 只读取 endpoints/证书并在启动前做健康检查；
- endpoints 会原样进入 apiserver 的 `--etcd-servers`（多个用逗号连接），必须是 `http://` 或 `https://` URL；
- `caFile` 用于校验 etcd 服务端证书，`certFile`/`keyFile` 是 apiserver 的客户端证书；三者都必填；
- 外部 etcd 模式下 `controlPlane.pki.externalEtcdCA` 不生效（它只用于本地 etcd）；
- `local.dataDir` 的迁移：停 etcd → 拷贝数据 → 改配置 → `node repair` → 验证成员健康。

### 4.3 控制面组件参数

```yaml
apiServer:
  port: 6443
  extraArgs:
    profiling: "false"
controllerManager:
  extraArgs: {}
scheduler:
  extraArgs: {}
```

| 字段 | 说明 |
|---|---|
| `controlPlane.apiServer.port` | apiserver HTTPS 监听端口，默认 `6443` |
| `controlPlane.endpoint` | 集群稳定 API 入口完整 URL（`https://host:port`），供 kubelet 等客户端连接；与 `kubeVip.address` 解耦 |
| `controlPlane.apiServer.extraArgs` | apiserver CLI flag |
| `controlPlane.controllerManager.extraArgs` | controller-manager CLI flag |
| `controlPlane.scheduler.extraArgs` | scheduler CLI flag |

注意：

- `apiServer.port` 取值 1024–65535，
  且不能与固定组件端口冲突（etcd 2379/2380/2381、
  kubelet 10250/10248、kcm 10257、scheduler 10259、kube-proxy 10249/10256、
  kube-router 20244/179），否则 `config validate` 直接拒绝；
- master 上的本机组件、本机 kubeconfig 与 kube-vip 健康检查固定使用 `https://127.0.0.1:<port>`；worker 的
  kubelet 使用 `controlPlane.endpoint`（kube-vip VIP 或外部 LB/DNS）；
- `secure-port` 仍是保留 flag，只能通过 `apiServer.port` 修改；
- `bind-address` 是保留 flag，固定监听 `0.0.0.0`：master 上的 kube-controller-manager /
  kube-scheduler / kubelet 本地 kubeconfig 都指向 `127.0.0.1`，把 apiserver 绑到其它地址
  会让它们连不上，`control-plane` phase 的健康检查也会失败。限制暴露面请用防火墙/安全组，
  不要改 bind-address；
- 修改端口会改变本机 kubeconfig、kube-vip 的 VIP 端口/健康检查与 worker 的 kubelet 入口，需要全量 `node repair`，
  期间有短暂控制面中断；建议在新建集群时确定；
- 只写 flag 名（不带 `--`），value 不能为空、不能含空白（布尔 flag 请写 `true`/`false`，
  空值会被 `config validate` 拒绝而不是静默丢弃）；
- 同名 flag 覆盖 kphase 生成的默认值；
- 审计相关 flag 是例外：请使用 `controlPlane.audit`，不要写在 `extraArgs`；
- `--config`、`--kubeconfig`、`--cert-dir`、`--data-dir`、`--root-dir`、运行时 endpoint
  等由 kphase 管理的 flag 会被校验拒绝（见 9.1 的保留清单）；
- 修改后需要重启对应组件（仅 master）。

### 4.4 `controlPlane.audit`

```yaml
controlPlane:
  audit:
    enabled: true          # 默认 true
    logMaxAge: 14          # 天；默认 7
    logMaxBackup: 20       # 默认 10
    logMaxSize: 200        # MiB；默认 100
    # policy 与 policyFile 二选一；都不写时使用内置默认策略。
    policy: |
      apiVersion: audit.k8s.io/v1
      kind: Policy
      rules:
        - level: Metadata
    # policyFile: /etc/kphase/audit-policy.yaml
```

| 字段 | 类型 | 默认值 | 说明 |
|---|---|---|---|
| `enabled` | bool | `true` | 是否启用 apiserver 审计 |
| `logMaxAge` | int | `7` | 审计日志保留天数，`>= 0` |
| `logMaxBackup` | int | `10` | 保留的审计日志备份数，`>= 0` |
| `logMaxSize` | int | `100` | 单个审计日志文件最大 MiB，`> 0` |
| `policy` | string | `""` | 完整 `audit.k8s.io/v1` Policy YAML；为空使用内置策略 |
| `policyFile` | string | `""` | 保存完整 `audit.k8s.io/v1` Policy YAML 的文件绝对路径；与 `policy` 二选一 |

注意：

- `policy` 里的 `apiVersion` / `kind` 是 Kubernetes 审计对象自己的格式，不是 cluster.yaml 信封；
- `policy` 与 `policyFile` 只能写一个；两个都写会校验失败，两个都不写时使用内置默认策略；
- `policyFile` 必须是不含空白的绝对路径，在每台 master 的渲染/摘要（以及 `config validate`）
  时读取；文件必须存在、可读、非空，且通过和 `policy` 相同的策略校验。读失败或校验失败会
  直接报错，**不会**静默回退到内置策略。普通的 `LoadCluster`、worker join/status、`bundle pack`
  不读取它，所以 worker 与打包机不需要这份 master 本机文件；
- `policyFile` 的实际内容参与 master 之间的配置摘要（摘要按内容计算，不按文件路径）；
  文件内容变化后执行 `node repair` 会重写策略并触发 apiserver 重启。文件必须持续存在，
  kphase 不会把它复制进 `cluster.yaml` 缓存或物料归档，需要自行同步到每台 master；
- 输入的 `policyFile` 应与 kphase 管理的输出 `/etc/kubernetes/audit/policy.yaml` 分开，不要指向输出文件；
- 内置策略：准入/RBAC 写操作记 `Request`，Secret/ServiceAccount/CSR 读取记 `Metadata`，
  其余请求记 `Metadata`；生效的策略统一写到 `/etc/kubernetes/audit/policy.yaml`；
- 审计日志固定写 `/var/log/kubernetes/audit.log`，不提供自定义路径；
- `enabled: false` 时不生成 `--audit-*` flag 和策略文件；已经存在的审计日志不会自动删除；
- 策略或参数变更后需要重启 apiserver（`node repair` 会按文件变更触发重启）；
- 审计相关 flag 不允许写在 `controlPlane.apiServer.extraArgs`，请使用本段配置，避免两个来源；
- `config validate` 会检查策略 YAML、`apiVersion`/`kind`、至少一条规则和 `level` 合法性。

### 4.5 `controlPlane.endpoint`、`kubeVip` 与 `certSANs`

worker 没有本机代理。纯 worker，以及多 master 下的 worker 角色（含混合节点），都必须能访问
一个稳定的集群 API 入口，来源二选一：

1. `controlPlane.endpoint` 指向用户自备的外部 LB/VIP/DNS（不启用 `kubeVip`）；
2. `controlPlane.kubeVip.enabled: true`：kphase 在每台 master 上以宿主机二进制（systemd）运行
   kube-vip，绑定 `kubeVip.address`；`controlPlane.endpoint` 是 kubelet 使用的独立入口，二者不必字面相同。

| 字段 | 类型 | 默认值 | 说明 |
|---|---|---|---|
| `controlPlane.endpoint` | string | `""` | 集群稳定 API 入口完整 URL，必须为 `https://host:port`；为空时内部回退到第一台 master（存在纯 worker、多 master 且有 worker 角色，或启用 `kubeVip` 时必须配置） |
| `kubeVip` | object | 无 | 由 kphase 在 master 上部署 kube-vip；不写或 `enabled: false` 表示入口由用户自备 |
| `kubeVip.enabled` | bool | `false` | 是否部署 kube-vip（默认 ARP + leader election，可用 `kubeVip.extraArgs` 覆盖上游 flag） |
| `kubeVip.version` | string | 空（BOM 默认） | kube-vip 二进制版本覆盖 |
| `kubeVip.address` | string | 无 | kube-vip 绑定的 IPv4 VIP；`kubeVip.enabled: true` 时必填 |
| `kubeVip.interface` | string | `auto` | 绑定 VIP 的网卡；`auto` 交给 kube-vip 选择默认路由网卡 |
| `kubeVip.healthCheck` | object | 开启 | 探测本机 apiserver `/readyz`，失败达到阈值后放弃领导权 |
| `kubeVip.healthCheck.enabled` | bool | `true` | 是否启用 |
| `kubeVip.healthCheck.periodSeconds` | int | `5` | 探测周期 |
| `kubeVip.healthCheck.timeoutSeconds` | int | `3` | 单次超时 |
| `kubeVip.healthCheck.failureThreshold` | int | `3` | 连续失败阈值 |
| `kubeVip.extraArgs` | map[string]string | `{}` | 透传/覆盖 `kube-vip manager` 的上游 CLI flag；规则与通用 `extraArgs` 相同 |
| `certSANs` | []string | `[]` | 追加到 apiserver 证书的 DNS/IP SAN |

```yaml
controlPlane:
  endpoint: https://k8s.example.com:6443
  apiServer:
    port: 6443
  kubeVip:
    enabled: true
    address: 10.0.0.100
    interface: eth0
    healthCheck:
      enabled: true
      periodSeconds: 5
      timeoutSeconds: 3
      failureThreshold: 3
    extraArgs: {}
  certSANs:
    - "api.example.com"
```

**kube-vip 模式的前提与行为**

- 存在**纯 worker**、或**多 master 且存在 worker 角色**，或启用 `kubeVip` 时，`controlPlane.endpoint` 不能为空；
  未启用 `kubeVip` 时由用户提供外部 LB/VIP/DNS；
- `kubeVip.enabled: true` 时必须：
  - `kubeVip.address` 是 IPv4 字面量，且不能被任何节点的地址占用，也不能是回环/组播/链路本地/广播地址，
    并且不能落在 `cluster.network.podCIDR` 或 `cluster.network.serviceCIDR` 内；
  - `controlPlane.endpoint` 是完整 URL；其端口必须等于 `controlPlane.apiServer.port`；
  - `controlPlane.endpoint` 是 kubelet 等客户端使用的入口，`kubeVip.address` 是 kube-vip 实际绑定的
    地址；二者不强制相等，例如 endpoint 可以是解析到 VIP 的域名，或由外层解析/转发关联；
  - VIP 预留、不要交给 DHCP；ARP 模式下 master 与需要访问 VIP 的 worker/客户端必须在同一二层
    广播域，虚拟化/交换网络要允许 ARP 更新。跨网段或需要跨 master 分发时请使用外部 LB
    （`controlPlane.endpoint` 指向外部入口且不启用 `kubeVip`）；kube-vip 的 ARP 模式是 leader 单活 VIP，
    不是跨 master 轮询负载均衡；
- kube-vip 安装到**每台 master**（纯控制面与混合 master 都包括），不安装到纯 worker。
  它由 systemd 管理，不依赖 kubelet/containerd；纯控制面 master 也能提供 VIP；
- kube-vip 使用专用 kubeconfig（`/etc/kubernetes/kube-vip.conf`）与最小 RBAC 证书，
  不读取 `admin.conf`；本机组件、本机 kubeconfig 与健康检查默认访问 `https://127.0.0.1:<apiServer.port>`，
  不依赖 `controlPlane.endpoint`，VIP 起来前也能完成 leader election；
- `interface: auto` 等价于不写 interface，让 kube-vip 使用默认路由网卡；多网卡环境建议显式指定。
  配置校验只检查名称格式；网卡是否 UP 由 kube-vip 启动时检查，失败会在 `control-plane-vip`
  phase 的等待中暴露；
- 健康检查 URL 恒为本机 `/readyz`，CA 使用集群 CA；启用时探测失败会主动放弃领导权，
  缩短故障切换时间。关闭后仍由 leader election/Lease 决定漂移，只是没有本机健康探测；
- kube-vip 版本由 BOM 固定（当前是 v1.3.3），`controlPlane.kubeVip.version` 可覆盖但必须
  自行保证对应 Release 提供二进制且配置字段兼容；
- `kubeVip.extraArgs` 会按 flag 名排序后追加到 `kube-vip manager --config-file ...` 的命令行，
  形式为 `--flag=value`；kube-vip 的命令行 flag 优先于配置文件，可用于日志、租约时序、
  Service 模式或其他上游参数。key 不带前导 `--`，value 不能为空或包含空白；
  决定接线、VIP 模式或身份的 flag 是保留项（`config-file`、`address`、`kubeVip`、`port`、`interface`、
  `arp`/`bgp`/`wireguard`/`table`、`leaderElection`/`leaderElectionType`、`leaseName`、`namespace`、
  `k8sConfigPath`、`nodeName`、`controlplane` 与全部 `controlPlaneHealthCheck*`），
  请使用对应的专门字段，`config validate` 会拒绝这些 flag；
- 关闭 `kubeVip`（删除整个 `kubeVip` 块或设置 `kubeVip.enabled: false`）会让每台 master 的 `control-plane-vip` repair 停止并禁用
  kube-vip、删除其配置与专用证书。如果此时仍有纯 worker，或多 master 下存在 worker 角色，`controlPlane.endpoint` 必须继续指向可用的
  外部 LB/VIP/DNS，否则 `config validate` 会拒绝。

**外部入口模式（不启用 `kubeVip`）**

- `controlPlane.endpoint` 必须是完整 URL（`https://host:port`），例如 `https://api.example.com:6443`；
  kubelet、DaemonSet、join 与 cluster-info 都使用它；
- 入口主机必须是 IPv4 或合法 DNS 名；回环、未指定、链路本地、组播、广播地址、
  `localhost` 及其子域会被拒绝；
- 多 master 且存在 worker 角色时，入口必须是稳定 VIP/DNS，不能是某台 master 的地址，否则该 master
  故障后 worker 不会切换；配置会给出 warning；
- 单 master 可以把自己的地址写进 `controlPlane.endpoint`（会有“该地址不是 VIP”的告警）；
- `controlPlane.endpoint` 支持 DNS 和与 apiserver 不同的对外端口（如 `https://vip.example.com:16443`），
  由外部 LB 负责转到 `apiServer.port`；kube-vip 模式不支持这种端口映射；
- 主机只支持 IPv4 或 DNS 名；必须显式写 `https://` 与端口；
  带路径/查询串、userinfo、非法端口、`http://`、IPv6 都会被拒绝。

**证书与 SAN**

- `controlPlane.endpoint` 的主机名/IP、`kubeVip.address` 与 `certSANs` 都会进入每台 master 的 apiserver 证书 SAN；
- `certSANs` 只接受 IPv4 或 DNS 名：带端口/路径、通配符、空白、IPv6 会被拒绝；
- `kubeVip.address` 自动进入 SAN，不需要在 `certSANs` 重复添加；
- 修改这些字段后由 master 的 `certs` phase 重签并重启 apiserver，再重启/更新 kube-vip 配置。

**修改入口（IP、端口、`kubeVip.enabled` 或 `kubeVip.address`）**：

1. 在准备机改配置并 `config validate`，把新 `cluster.yaml` 同步到所有节点（master 必须一致）；
2. 每台 master 执行 `kphase node repair -f cluster.yaml`：`certs` 重签 SAN，`control-plane-vip`
   安装/更新或禁用 kube-vip，`cluster-init` 刷新 cluster-info 与 RBAC，`network` 更新 DaemonSet
   kubeconfig；
3. 每台 worker 也执行 `node repair`：`kubelet` phase 把 `kubelet.conf` 改指新的 `controlPlane.endpoint`
   并重启 kubelet；
4. 验证新入口后重新 `token create`；已打印的旧 join 命令不会自动更新 endpoint。

仅改端口、IP 不变时 apiserver 证书 SAN 不变，但 cluster-info、worker 的 `kubelet.conf`、
DaemonSet kubeconfig 与 kube-vip 配置中的端口都会变，仍需执行第 2–3 步。修改 VIP 会影响所有
worker 和外部客户端，建议在维护窗口执行。新增 master 而不换 VIP 时，只需保证新 master 的配置
包含同一份 `kubeVip` 与 `controlPlane.endpoint` 并完成 join；worker 不需要因 master 数量变化而 repair。

**apiserver 证书 SAN 的范围**：每台 master 的 apiserver 证书只包含

- 本节点身份：该节点的 `cluster.hosts[].name`、`nodeName` 与全部地址；
- 公共名字：`kubernetes` / `kubernetes.default` / `kubernetes.default.svc` /
  `kubernetes.default.svc.<dnsDomain>`、Service IP、`127.0.0.1`、`localhost`；
- 本配置里的 `controlPlane.endpoint` 主机部分、`kubeVip.address` 与 `certSANs`。

**不会**包含其它 master 的名字或地址——证书只应断言持有者实际能服务的端点。
由此带来两点：

- 如果需要用**另一台 master 的 hostname** 访问（DNS 轮询、SNI 透传的代理、
  NAT/端口映射），必须把这些名字/IP 显式写进 `certSANs`，否则 TLS 校验失败；
  VIP/DNS/LB 这类共享入口写 `controlPlane.endpoint` 或 `certSANs` 即可，它们会进入
  每台 master 的证书。
- 新增或删除 master 不改变存量 master 的 SAN，`node repair` 不会把它们的
  apiserver 证书判成漂移，因此扩容不需要全量重签、重启所有 apiserver。


## 5. `worker`

`worker` 配置带 worker 角色的节点（纯 worker 以及 `[master, worker]` 混合节点）上的
runtime 与 kubelet。纯控制面 master 不执行这两个 phase，这些字段对它不生效。

```yaml
worker:
  runtime: {}
  kubelet: {}
```

### 5.1 `worker.runtime`

```yaml
worker:
  runtime:
    containerd: {}
```

kphase 只支持托管的 containerd：运行时二进制、systemd unit（`containerd.service`）、
`config.toml` 与 `certs.d` 都由 kphase 安装/渲染，不支持自定义 CRI。CRI socket
固定为 `unix:///run/containerd/containerd.sock`。

| 字段 | 类型 | 默认值 | 说明 |
|---|---|---|---|
| `containerd` | object | | kphase 托管 containerd 的配置 |

#### `containerd`

| 字段 | 类型 | 默认值 | 说明 |
|---|---|---|---|
| `version` | string | 空（BOM 默认） | containerd 二进制版本覆盖；需准备对应物料 |
| `root` | string | `/var/lib/containerd` | containerd 数据目录 |
| `systemdCgroup` | bool | `true` | 使用 systemd cgroup 驱动 |
| `registries.mirrors` | map[string][]string | `{}` | 仓库 host → mirror URL 列表 |
| `registries.configs` | map[string]RegistryAuth | `{}` | 仓库 host → CA/认证配置 |
| `configPatch` | string | 空 | 内联 TOML，深度合并进生成配置 |

`worker.runtime` 下直接设置另外几个运行时组件的版本/镜像：

| 字段 | 类型 | 默认值 | 说明 |
|---|---|---|---|
| `runc.version` | string | 空（BOM 默认） | runc 版本覆盖 |
| `cniPlugins.version` | string | 空（BOM 默认） | CNI 插件版本覆盖 |
| `pause.version` | string | 空（BOM 默认） | pause 版本覆盖 |
| `pause.image` | string | 空（BOM 默认） | pause 的完整镜像引用覆盖（含 registry host 与 tag） |

这些 version/image 覆盖会影响 BOM 与离线物料，属于所有节点必须一致的内容
（进入 shared digest）；`root`、registries、`configPatch` 等仍是节点本地设置。

`registries.mirrors` / `registries.configs` 的键必须是域名或 IPv4（可带端口，如
`registry.example.com:5000`）：键会直接作为 `certs.d` 下的目录名，含 `/`、`..`
或空白的键会被校验拒绝。

`registries.mirrors` 的每个值必须是 `http(s)://host[:port]`，**不能带路径**、查询串、
userinfo 或空白（例如 `https://mirror.example.com:5000` 合法，
`https://mirror.example.com/v2` 会被拒绝）：containerd 只按 host 级别匹配 mirror，
带路径的写法只会被当成另一个 host。

`registries.configs` 的每个条目：

| 字段 | 类型 | 说明 |
|---|---|---|
| `caFile` | string | 私有仓库 CA 文件路径 |
| `insecureSkipVerify` | bool | 跳过 TLS 校验，仅测试/明确接受风险时使用 |
| `username` | string | 仓库用户名 |
| `password` | string | 仓库密码；会进入集群配置，注意明文风险 |

`registries.mirrors` 示例：

```yaml
registries:
  mirrors:
    registry.k8s.io: ["https://mirror.example.com"]
    docker.io: ["https://docker-mirror.example.com"]
  configs:
    registry.example.com:5000:
      caFile: /usr/local/kphase/registry-ca.crt
      username: kphase
      password: change-me
```

注意：

- mirror 的 key 是镜像仓库 host；
- `configs` 会渲染成 containerd `certs.d/<host>/hosts.toml`；mirror 的 TLS/认证用 mirror URL 的 host 作为
  key 单独配置（上游仓库的认证仍用仓库 host）；mirror 始终排在 `server` 兜底之前；
- 同一 host 同时有 mirror 与 `configs` 时，上游认证会挂到最后一个 host 上写入，不会丢；
- `username`/`password` 必须成对出现（只写一个会被 `config validate` 拒绝），
  渲染成 `[host."<url>".header]` 下的 `authorization = "Basic <base64>"`；
- 因此 `hosts.toml` 以 **0600** 落盘（其中含明文凭据），生产环境仍应尽量使用
  最小权限账号或外部凭据机制；
- `root` 改变需要迁移已有镜像数据；
- `systemdCgroup` 需要重启 containerd；
- `configPatch` 是 TOML 字符串（不是 map），`config validate` 会做语法解析；例如：

```yaml
configPatch: |
  [plugins."io.containerd.grpc.v1.cri".containerd]
    default_runtime_name = "runc"
```

- `configPatch` 不能覆盖 kphase 管理的键，`config validate` 会拒绝：
  `version`、`root`（请用 `worker.runtime.containerd.root`）、
  `plugins."io.containerd.grpc.v1.cri".sandbox_image`（由 BOM 的 pause 镜像决定，换镜像请用
  `worker.runtime.pause.image`）、runc 的
  `plugins."io.containerd.grpc.v1.cri".containerd.runtimes.runc.options.SystemdCgroup`
  （请用 `systemdCgroup`，必须与 kubelet 的 cgroup 驱动一致）；
- 覆盖 containerd 配置前确认字段属于当前 BOM 固定的 containerd schema。

运行时的固定约定：

| 项 | 取值 / 行为 |
|---|---|
| CRI socket | `unix:///run/containerd/containerd.sock` |
| systemd unit | `containerd.service`（`/etc/systemd/system/containerd.service`） |
| cgroup 驱动 | `systemdCgroup: true` → `systemd`；`false` → `cgroupfs`（kubelet 与 containerd 保持一致） |
| CNI 插件 | 按 BOM 安装到 `/opt/cni/bin`，`/etc/cni/net.d` 由 CNI 插件/配置管理 |

`runtime` phase 会安装 containerd（含 containerd-shim-runc-v2、ctr）、runc 与 CNI 插件，
写 unit 与 `config.toml`、
在 `config.toml` 变化时重启 containerd（只有 `certs.d` 变化时热加载）、等待 CRI
就绪，并用 `ctr` 导入物料镜像。运行时健康且配置未变时 `node repair` 会跳过它。

常见失败：

| 现象 | 原因与处理 |
|---|---|
| `containerd 未就绪：socket ... 在 60s 内没有应答` | unit 没启动、socket 路径异常、磁盘空间不足或 `config.toml` 有错：看 `journalctl -u containerd` 与 `/var/lib/containerd` 所在分区剩余空间 |
| kubelet 反复重启，日志提示 cgroup 相关错误 | `systemdCgroup` 与 kubelet 的 cgroup 驱动不一致：修正配置后 `node repair` |
| 节点 `NotReady`，日志 `cni plugin not initialized` | CNI 插件缺失或 `/etc/cni/net.d` 没有有效配置；先 `bundle load` 再 `node repair` |

变更边界：

- kphase 只管理托管的 containerd；需要其他 CRI 的集群不适用；
- 改 `worker.runtime.containerd.*` 后重跑 `kphase node repair`（`root` 需先迁移数据）；
- containerd 自身的升级随 release 的 BOM 二进制进行。

命令用法与更多排错见 [`cli-reference.md`](cli-reference.md)（`init`/`join`/`node repair` 章节）。

### 5.2 `worker.kubelet`

| 字段 | 类型 | 默认值 | 说明 |
|---|---|---|---|
| `rootDir` | string | `/var/lib/kubelet` | kubelet 数据目录（`--root-dir`） |
| `configPatch` | map[string]any | `{}` | 深度合并进 kubelet 配置 YAML |
| `extraArgs` | map[string]string | `{}` | kubelet CLI flag 透传 |

```yaml
kubelet:
  rootDir: /var/lib/kubelet
  configPatch:
    maxPods: 250
    evictionHard:
      memory.available: "500Mi"
    mergeDefaultEvictionSettings: true
  extraArgs:
    v: "2"
```

注意：

- `rootDir` 同时影响 `--root-dir`、`--config`、`--cert-dir` 与 kubelet 数据目录；修改需迁移已有数据；
- `rootDir` 不是 kubelet 所有路径的总根：上游仍有固定路径不随 `--root-dir` 移动，例如设备插件注册
  socket 固定为 `/var/lib/kubelet/device-plugins/kubelet.sock`（v1.37 既没有对应 flag，也没有
  `KubeletConfiguration` 字段）；即使 `rootDir` 设为 `/data/kubelet`，该 socket 仍在
  `/var/lib/kubelet/device-plugins/`。需要整体迁移这类路径时只能在宿主机用 bind mount/符号链接处理，
  kphase 不会自动迁移；`plugins`、`plugins_registry` 这两个通用节点插件目录则在 `rootDir` 下，
  使用自定义 `rootDir` 时 CSI/DRA 插件 DaemonSet 的对应 hostPath 也要同步调整；
- `rootDir`、`containerd.root`、`etcd.local.dataDir` 必须是**可被 kphase 整体删除的规范绝对路径**：
  不含空白、`.`/`..`/重复分隔符/尾部 `/`，不在系统/用户根目录子树下（`/etc`、`/home`、`/root`、`/usr` 等），
  且至少两层深（`/data` 不行，`/data/kubelet` 可以）。`config validate` 与 `reset` 用同一道
  规则：校验通过就意味着 `reset` 能对它执行；
- `reset` 只清理本机安装角色实际会使用的数据目录：external etcd 下被忽略的 `local.dataDir`、
  纯控制面 master 上被忽略的 `worker.*` 数据目录即使残留在配置里也不会被删除；
- `configPatch` 在 kubelet 配置渲染后合并，嵌套 map 递归覆盖；
- 不做字段级 schema 校验，最终由 kubelet 启动时校验；
- 完整字段、嵌套写法、保留键与 `extraArgs` 优先级见 [`kubelet-config.md`](kubelet-config.md)；
- `extraArgs` 的 key 不以 `-` 开头，value **不能为空**、不能含空白；同名 flag 覆盖 kphase 默认 flag；
  空值（例如 `leader-elect: ""`）会被拒绝而不是静默丢弃：布尔 flag 请显式写 `true`/`false`；
- 覆盖 `--config`、`--root-dir`、kubeconfig、cgroup 等关键项可能破坏 kphase 的假设；数据目录请用 `rootDir`；
- `rootDir` 修改需迁移已有数据；`configPatch`/`extraArgs` 会重启 kubelet。

#### 核心数据目录

| 目录 | 配置字段 | 默认值 | 修改注意 |
|---|---|---|---|
| containerd | `worker.runtime.containerd.root` | `/var/lib/containerd` | 先停 containerd、迁移数据，再改配置并 `node repair`；否则已有镜像/快照不可见 |
| kubelet | `worker.kubelet.rootDir` | `/var/lib/kubelet` | 同时决定 `--root-dir`、`--config`、`--cert-dir`；换目录要迁移数据，否则 Pod/证书状态丢失 |
| etcd | `controlPlane.etcd.local.dataDir` | `/var/lib/etcd` | 停 etcd → 拷贝数据 → 改配置 → `node repair`；多成员逐个迁移 |

迁移前先备份；不要只改配置而不搬数据。`reset` 会把 PKI 与静态加密配置备份到
`<data-dir>/backup/<timestamp>/`。

## 6. `addons`

### 6.1 `addons.coredns`

| 字段 | 类型 | 默认值 | 说明 |
|---|---|---|---|
| `enabled` | bool | `true` | 安装 CoreDNS |
| `version` | string | 空（BOM 默认） | CoreDNS 版本覆盖 |
| `image` | string | 空（BOM 默认） | CoreDNS 的完整镜像引用覆盖（含 registry host 与 tag） |
| `replicas` | int | `2` | 副本数；不可为负 |
| `upstream` | []string | `["/etc/resolv.conf"]`（启用且为空时） | 上游 DNS 解析器 |
| `hosts` | []string | `[]` | `IP host [alias]` 形式的 hosts 条目 |
| `quiet` | bool | `false` | 关闭启动时的版本/初始化输出 |

CoreDNS 的配置主体是 Corefile；受管区块之外的用户扩展在 addon phase 重跑时保留。
这里不开放通用 `extraArgs`：`conf`、`version`、`plugins` 等 flag 会破坏 Corefile 或让容器直接退出。

```yaml
coredns:
  enabled: true
  replicas: 2
  upstream:
    - /etc/resolv.conf
  hosts:
    - "10.0.0.50 registry.local"
  quiet: false
```

注意：

- `cluster.network.clusterDNS` 留空时由 Service 网段自动推导（第 10 个可用地址）；
- `replicas=0` 合法但会导致没有 DNS Pod；
- `upstream` 可以是文件路径或解析器地址；使用 `/etc/resolv.conf` 时由节点解析。
  每一项是**单个** forward 目标（不含空格），不能含制表符/换行或 Corefile 的结构字符
  `{`、`}`、`#`（会被 `config validate` 拒绝，否则 CoreDNS 解析 Corefile 会失败）；
- `hosts` 条目格式为 `IP host [alias...]`，字段之间用单个空格分隔；不能是空白条目，
  不能含首尾空白、制表符/换行或 `{`/`}`/`#`；
- `version` / `image` 为空时使用 BOM 默认值；显式覆盖后要准备或同步对应物料；
- CoreDNS 没有进程级日志格式 flag（上游只认
  `-conf`/`-dns.port`/`-p`/`-pidfile`/`-plugins`/`-quiet`/`-version`），因此不提供
  `logFormat`；旧配置里的该字段会被严格字段校验拒绝，删掉即可。


### 6.2 kube-proxy

kube-proxy 是 `cluster.network` 的一部分，不放在 `addons` 下：

- 配置入口是 `cluster.network.kubeProxy`（见 2.2.2），由 kphase 渲染
  DaemonSet/ConfigMap/ServiceAccount/ClusterRoleBinding 并随 `node repair` 收敛；
- `cluster.network.kubeRouter.enabled=true` 时 kube-router 只做 CNI，不自动接管 Service；
- `cluster.network.kubeRouter.enabled=false` 时默认仍部署 kube-proxy；使用 Cilium/Calico 的
  kube-proxy replacement 时把 `cluster.network.kubeProxy.enabled` 设为 `false`；
- 不接受 `addons.kubeProxy` 字段（严格字段校验会拒绝）。

---

## 7. 组件版本与镜像覆盖

没有顶层 `images` 段。版本/镜像覆盖写在组件自己的配置下，字段为空即使用 BOM 默认值：

| 组件 | version 字段 | image 字段 |
|---|---|---|
| containerd | `worker.runtime.containerd.version` | — |
| runc | `worker.runtime.runc.version` | — |
| CNI 插件 | `worker.runtime.cniPlugins.version` | — |
| pause | `worker.runtime.pause.version` | `worker.runtime.pause.image` |
| kube-router | `cluster.network.kubeRouter.version` | `cluster.network.kubeRouter.image` |
| kube-proxy | 跟随 `kubernetesVersion`，不可单独覆盖 | `cluster.network.kubeProxy.image` |
| CoreDNS | `addons.coredns.version` | `addons.coredns.image` |
| 本地 etcd | `controlPlane.etcd.local.version` | — |
| kube-vip | `controlPlane.kubeVip.version` | — |
| Kubernetes 组件组 | 顶层 `kubernetesVersion` | 除 kube-proxy 外无独立 image 字段 |

### 7.1 版本覆盖

- 版本写带不带前导 `v` 都可以：会按组件规范化成 BOM 声明的唯一形式（例如 CoreDNS 写
  `v1.14.6`，pause 写 `3.10.2`；输入 `1.14.6` / `v3.10.2` 也会被规范成前者）。
  下载 URL、镜像 tag、告警和共享摘要都使用规范化后的值；`image` 字段不做这种改写；
- 任意非空版本都允许，不检查最低版本/兼容范围；与默认版本不同时只打印 warning；
- k8s 组件只能通过顶层 `kubernetesVersion` 整组固定；kube-vip、etcd、containerd、runc、
  cni-plugins、pause、kube-router、coredns 在各自组件下覆盖；
- 非默认版本需要先准备对应离线物料；非 k8s 组件版本变更需要先准备物料并重建节点；
- `kube-vip` 默认 v1.3.3，覆盖版本必须保证对应 Release 提供静态二进制且配置字段兼容；
- 写全空白（例如 `version: " "`）会被 `config validate` 拒绝，不会悄悄回退到默认版本；
- 版本、下载地址（`source`）、镜像与架构的完整规则，以及 `bundle pack --bom` 的边界，
  见 [`offline-artifact.md`](offline-artifact.md) §5。

### 7.2 镜像覆盖

`image` 必须写完整引用（含 registry host 与 tag/digest），不依赖隐式 Docker Hub。
BOM 中声明了镜像的组件就是可写 image 的组件（当前为 pause、kube-proxy、kube-router、coredns）。
空值表示继续使用 BOM 的完整引用。覆盖后出包与节点侧都使用同一个引用；改镜像后必须重新出包/同步镜像，
否则节点会拉不到镜像。

镜像与版本覆盖的共享范围：

- `cluster.network.*` 下的 kube-router/kube-proxy 覆盖属于所有节点一致的内容；
- `worker.runtime` 的版本/镜像覆盖（containerd、runc、cniPlugins、pause）虽然写在 worker 下，
  也进入 shared digest，所有节点必须一致；`root`、registries、`configPatch` 等仍是节点本地设置；
- `addons.coredns` 与 `controlPlane.etcd.local` / `controlPlane.kubeVip` 属于 master 之间一致的内容。

#### 私有仓库的认证

镜像引用只负责"去哪里拉"，认证仍按 registry host 配在 containerd：

```yaml
worker:
  runtime:
    containerd:
      registries:
        configs:
          registry.example.com:
            caFile: /usr/local/kphase/registry-ca.crt
            username: robot
            password: "******"
```

- 同一个 host 下的多个镜像共用一份认证，不需要在每个 `image` 里重复写账号；
- 不要把用户名/密码写进各组件的 `image` 字段；
- 认证文件以 0600 落盘；cluster.yaml 本身也应按 0600 保护；
- 需要多个私有仓库时，为每个 host 各写一条 `configs`。

#### pull-through mirror（不改镜像引用）

```yaml
worker:
  runtime:
    containerd:
      registries:
        mirrors:
          registry.k8s.io: ["https://mirror.example.com"]
```

- mirror 不改变镜像引用，只改变 containerd 的拉取路径；
- 与各组件的 `image` 字段是两套机制：前者改"引用"，后者改"拉取路径"。

### 7.3 离线物料一致性

各组件的 `image` / `version` 会改变节点期望的镜像引用与二进制版本。物料归档必须按同一组
生效值生成；改镜像后需要重新打包/推送，否则节点会拉不到镜像。`kphase bundle pack`
（`-f cluster.yaml`）与节点命令使用同一份生效 BOM。

---

## 8. 可自定义项一览

按段汇总「用户可写、且会产生实际效果」的字段。详细规则见各节；表中的 repair 指
`kphase node repair`，master 上会额外收敛集群级对象。

### 8.1 集群与节点

| 段 | 可自定义项 | 作用 / 典型用途 | 生效方式 |
|---|---|---|---|
| 顶层 | `kubernetesVersion` | 整组固定 Kubernetes 版本 | 仅新建集群；物料需按新 release 准备 |
| `cluster.hosts[]` | `name` / `nodeName` / `address` / `matchAddresses` / `roles` | 节点身份、地址与角色 | 新增/替换节点走 `join`；改名用 `repair --rebind-identity`；worker 地址变化用 `repair`；运行本地 etcd 的 master 地址变化不是原地操作（etcd peer URL 需 `etcdctl member update`），按替换节点处理 |
| `cluster.hosts[]` | `labels` / `taints` | Node 标签与污点 | `repair`（worker 改 taints 需要 admin 凭据） |
| `node.hooks` | `preHostInit` / `postRuntime` / `postInstall` | 三个时点的 root shell 钩子 | 下次 `init`/`join`/`repair`；带 `--only` 时不跑 `postInstall` |
| `node` | `kernelModules` / `sysctls` | 主机基线（默认集合 + 追加；sysctls 同名覆盖） | `repair` |
| `worker.runtime.containerd` | `version` / `root` / `systemdCgroup` / `registries` / `configPatch` | 托管 containerd | `repair`；`root` 需迁移数据；版本需对应物料 |
| `worker.runtime` | `runc.version` / `cniPlugins.version` / `pause.version` / `pause.image` | 运行时组件版本/镜像覆盖 | 准备对应物料 + `repair` |
| `worker.kubelet` | `rootDir` / `configPatch` / `extraArgs` | kubelet | `repair`；`rootDir` 需迁移数据 |

### 8.2 控制面

| 段 | 可自定义项 | 作用 / 典型用途 | 生效方式 |
|---|---|---|---|
| `controlPlane.pki` | `keyAlgorithm` / `caValidity` / `external*CA` | CA 算法、有效期、导入企业 CA | 仅新建集群 |
| `controlPlane.pki` | `certValidity` | 叶子证书有效期 | `repair`（certs）或 `cert renew` |
| `controlPlane.etcd.local` | `version` / `dataDir` / `extraArgs` | 本地 etcd | `repair`；`dataDir` 需迁移数据 |
| `controlPlane.etcd.external` | `endpoints` / `caFile` / `certFile` / `keyFile` | 外部 etcd | `repair`；local ↔ external 需重建 |
| `controlPlane.apiServer` / `controllerManager` / `scheduler` | `extraArgs` | 控制面组件 flag | `repair`（master） |
| `controlPlane.apiServer` | `port` | apiserver 监听端口（kube-vip VIP 与健康检查同端口） | `repair`（master + worker；有短暂中断） |
| `controlPlane` | `controlPlane.endpoint` / `kubeVip`（含 `version`）/ `certSANs` | 稳定入口、kube-vip 提供者与额外证书 SAN | `repair`（master 重签/重启、更新或清理 kube-vip；worker 也要 repair 以更新 kubelet 入口；换 VIP 有中断） |

### 8.3 网络

| 段 | 可自定义项 | 作用 | 生效方式 |
|---|---|---|---|
| `cluster.network` | `podCIDR` / `serviceCIDR` | Pod/Service 网段 | 仅新建集群 |
| `cluster.network` | `clusterDNS` / `dnsDomain` / `nodeCIDRMaskSize` | DNS 与节点子网 | 仅新建集群 |
| `cluster.network.kubeRouter` | `enabled` / `version` / `image` / `runRouter` / `runFirewall` / `enableOverlay` / `overlayType` / `clusterAsn` / `mtu` / `extraArgs` | 内置 CNI/路由/网络策略（`enabled=false` 由第三方 CNI 接管） | `repair`；overlay/MTU 改动建议重建节点 |
| `cluster.network.kubeProxy` | `enabled` / `image` / `mode` / `scheduler` | Service 代理 | `repair`（master，DaemonSet 滚动） |

### 8.4 附加组件与版本/镜像覆盖

| 段 | 可自定义项 | 作用 | 生效方式 |
|---|---|---|---|
| `addons.coredns` | `enabled` / `version` / `image` / `replicas` / `upstream` / `hosts` / `quiet` | 内置 DNS | `repair`（master） |
| 各组件下的 `version` / `image` | 完整镜像引用与非 k8s 组件版本 | 私有仓库/镜像重写、组件版本覆盖 | 重新出包/准备物料 + `repair`，见 §7 |
| `bom.yaml`（不是 cluster.yaml） | 组件版本 / `source` URL / 镜像模板 / 架构 | 自定义发行版与物料来源 | 只影响 `bundle pack`/`list`，见 [`offline-artifact.md`](offline-artifact.md) |

### 8.5 不可自定义（固定项）

- Secret 静态加密固定开启，没有 `controlPlane.encryption`/`controlPlane.security` 配置项：
  密钥只在本机生成并以 0600 保存；关闭或轮换会让已有加密 Secret 不可读，因此不提供
  在线开关；
- apiserver 审计默认开启，通过 `controlPlane.audit` 配置；`policy` 与 `policyFile` 都为空时使用内置安全策略；
- apiserver 的 `authorization-mode=Node,RBAC`、`NodeRestriction`、bootstrap token auth、
  aggregator routing、`allow-privileged` 是安全/启动基线，不开放配置；
- kubelet 的 `readOnlyPort=0`、匿名认证关闭、webhook 认证/授权是安全基线，不开放配置；
- kubelet serving TLS 默认启用：kubelet 配置固定 `serverTLSBootstrap: true`（serving 证书通过
  CSR 由集群 CA 签发并自动轮换），apiserver 固定 `--kubelet-certificate-authority=<集群 CA>`，
  apiserver→kubelet 的 exec/logs/port-forward 通道校验 kubelet 的服务证书；这两项不能通过
  `worker.kubelet.configPatch` 或 apiserver `extraArgs` 关闭；
- 审计日志路径固定为 `/var/log/kubernetes/audit.log`；生效策略的输出路径固定为
  `/etc/kubernetes/audit/policy.yaml`，因为两者与 apiserver 的 systemd unit 使用的宿主路径绑定
  （输入策略文件 `policyFile` 可以放在其他绝对路径）；
- 没有可配置的集群名：集群身份是安装时生成的 `clusterID`；
- `addons` 下只有 CoreDNS，没有 `addons.kubeProxy` 等字段；
- k8s 组件不能逐组件固定版本，只能整组跟随 `kubernetesVersion`；
- kphase 自身版本属于 release，不能被覆盖。

版本优先级：`cluster.yaml` 的 `kubernetesVersion` / 各组件 `version`、`image` 覆盖内置 BOM；合并后的
生效 BOM 决定组件版本、镜像引用与 `release`。完整规则与打包边界见 [`offline-artifact.md`](offline-artifact.md)。

---

## 9. 自定义参数总览

### 9.1 `extraArgs`

适用于：

- `controlPlane.apiServer.extraArgs`
- `controlPlane.controllerManager.extraArgs`
- `controlPlane.scheduler.extraArgs`
- `controlPlane.etcd.local.extraArgs`
- `worker.kubelet.extraArgs`
- `cluster.network.kubeRouter.extraArgs`
- `controlPlane.kubeVip.extraArgs`

规则：

- key 是 flag 名，不带前导 `--`；
- value 是字符串；不能为空、不能包含空白（渲染只支持 `--k=v` 形式：空值会被静默丢弃，
  所以 `config validate` 直接拒绝；布尔 flag 请写 `true`/`false`）；
- 同名 flag 覆盖 kphase 默认值；
- 但决定集群身份/信任根/数据目录/端口的 flag 是**保留项**，覆盖会在 `config validate`
  阶段被拒绝（例如 apiserver 的 `authorization-mode`、`bind-address`、
  `disable-admission-plugins`、`requestheader-*`、`kubelet-certificate-authority`、
  `encryption-provider-config`、`enable-aggregator-routing`、etcd 的 `data-dir`、kubelet 的
  `kubeconfig`、`anonymous-auth`、`authorization-mode`、`read-only-port`、kube-router 的
  `enable-cni`/`auto-mtu`/`hostname-override` 等）；
- kube-vip 的保留项包括 `config-file`、`address`、`vip`、`port`、`interface`、
  `k8sConfigPath`、`nodeName`、`controlplane` 以及 `controlPlaneHealthCheck*` 的主要参数，
  对应配置请使用 `controlPlane.kubeVip` 下的专门字段；
- 未知 flag 由组件启动时拒绝；
- 不是所有配置字段都有对应 CLI flag；先查组件文档再写 `extraArgs`。

### 9.2 `configPatch`

适用于：

- `worker.kubelet.configPatch`：合并进 kubelet YAML；
- `worker.runtime.containerd.configPatch`：内联 TOML 合并。

规则：

- `worker.kubelet.configPatch` 的完整字段清单、嵌套结构与 `extraArgs` 的优先级见 [`kubelet-config.md`](kubelet-config.md)；
- 嵌套 map 递归合并，标量覆盖；
- 不做 schema 校验；
- `kubelet.configPatch` 的 `authentication`、`authorization`、`serverTLSBootstrap`、
  `staticPodURL`、`staticPodPath`、`port`、`readOnlyPort`、`healthzPort`、`healthzBindAddress`、
  `containerRuntimeEndpoint`、`cgroupDriver`、`clusterDomain` 是保留键，校验会拒绝
  （它们决定安全基线或 kphase 的接线：健康检查端口、apiserver 的 exec 通道等）；
- `containerd.configPatch` 的 `version`、`root`、`plugins."io.containerd.grpc.v1.cri".sandbox_image`
  与 runc 的 `SystemdCgroup` 是保留键（见 5.1）；
- 覆盖 kphase 管理的路径（kubeconfig、集群 CIDR、健康检查端口等）可能破坏安装；
- 修改后先 `kphase config validate`，再在单节点验证。

### 9.3 `hooks`

见 3.2；钩子不是“配置补丁”，是 root shell 命令，失败会中止安装，且不会自动回滚。

---

## 10. 校验与常见坑

### 10.1 严格字段

- 未知字段会报错，不会静默忽略；
- 所有 duration 只接受带单位的字符串（`h`/`d`/`w`），裸数字会被拒绝；
- 数值型 sysctls/extraArgs 建议加引号，避免 YAML 类型转换。

### 10.2 常见错误

1. **试图逐个覆盖 k8s 组件版本**：应使用顶层 `kubernetesVersion`；没有其它 k8s 版本字段。
2. **给没有镜像的组件写 `image`**：containerd/runc/etcd/kubelet 等二进制组件没有镜像字段，不要写。
3. **把 `clusterDNS` 写到 serviceCIDR 外**：校验失败或 DNS 不通。
4. **`nodeName: hostname` 且多 master**：etcd/证书身份依赖各机器 hostname，跨节点推导困难；显式写 `nodeName`。
5. **关闭 kube-router 后以为 kphase 会装 CNI**：kphase 不写 `/etc/cni/net.d`；节点会一直
   `NotReady`，直到第三方 CNI 就绪。CNI 的 Pod/Service 网段必须与 `cluster.network` 一致。
6. **改了 `worker.runtime.containerd.root` 却没迁移数据**：containerd 会在新目录重新拉镜像、
   建 snapshotter；先停服务迁移数据，再 `node repair`。
7. **切换到 `nftables` 但内核太旧**：`cluster.network.kubeProxy.mode=nftables` 要求节点内核
    >= 5.13；`config validate` 只提示，`preflight` 会阻止安装。
8. **想原地切换 etcd local/external**：只能新建集群并迁移工作负载。`cluster.network.kubeRouter.enabled` 可由
   `node repair` 收敛集群对象，但第三方 CNI 的安装、卸载与节点 CNI 配置需自行完成。
9. **改了镜像引用但没重新生成物料**：节点仍按旧引用拉取，导致 ImagePullBackOff。
10. **`configPatch` 覆盖 kubeconfig/clusterCIDR/healthz 端口**：kphase 的其他组件仍按默认假设工作，可能直接启动失败。
11. **用 `worker.kubelet.extraArgs.root-dir` 改数据目录**：只会改 flag，`--config`/`--cert-dir`/kubeconfig 仍在原路径；请用 `worker.kubelet.rootDir`。
12. **`extraArgs` 写了空值**（`leader-elect: ""`）：`config validate` 会拒绝——空值会被静默丢弃，布尔 flag 请写 `true`。
13. **`systemdCgroup` 与 kubelet 的 cgroup 驱动不一致**：kubelet 会反复重启；修正配置后 `node repair`。
14. **mirror 写成 `https://mirror.example.com/v2`**：mirror 只能是 `http(s)://host[:port]`，不能带路径。
15. **还在写顶层 `images` / `hooks` 或旧的 `node.runtime` / `network` 路径**：这些旧字段已经删除，严格校验会拒绝；改为组件下的 `version`/`image`、`node.hooks`、`worker.runtime`、`cluster.network`。

---

## 11. 完整骨架

下面是「全字段展开」形态（相当于 `kphase config default` 的内容再补上少量可选项；
`node.kernelModules` / `node.sysctls` 只列追加/覆盖入口，默认集合见 §3.1）；
实际书写只需 §1 的最小配置，其余段按需增删，未写的字段一律取默认值。

```yaml
kubernetesVersion: <version>

cluster:
  hosts:
    - name: m1
      nodeName: address
      address: 10.0.0.11
      matchAddresses: []
      roles: [master, worker]
      labels: {}
      taints: []
    - name: w1
      nodeName: hostname
      address: 10.0.0.21
      roles: [worker]
  network:
    podCIDR: 10.244.0.0/16
    serviceCIDR: 10.96.0.0/12
    clusterDNS: 10.96.0.10
    dnsDomain: cluster.local
    nodeCIDRMaskSize: 24
    kubeRouter:
      enabled: true
      version: ""
      image: ""
      runRouter: true
      runFirewall: true
      enableOverlay: true
      overlayType: subnet
      clusterAsn: 64512
      mtu: 0
      extraArgs: {}
    kubeProxy:
      enabled: true
      image: ""
      mode: ipvs
      scheduler: rr

node:
  # 追加/覆盖项；省略或空值都只使用 §3.1 的默认集合。
  kernelModules: []
  sysctls: {}
  hooks:
    preHostInit: []
    postRuntime: []
    postInstall: []

controlPlane:
  pki:
    keyAlgorithm: rsa2048
    caValidity: 87600h
    certValidity: 8760h
    externalCA: {}
    externalFrontProxyCA: {}
    externalEtcdCA: {}
  etcd:
    local:
      version: ""
      dataDir: /var/lib/etcd
      extraArgs: {}
    external: {}
  controllerManager: {}
  scheduler: {}
  audit:
    enabled: true
    logMaxAge: 7
    logMaxBackup: 10
    logMaxSize: 100
    policy: ""
    policyFile: ""
  apiServer:
    port: 6443
    extraArgs: {}
  endpoint: https://10.0.0.100:6443
  kubeVip:
    enabled: true
    version: ""
    address: 10.0.0.100
    interface: auto
    healthCheck:
      enabled: true
      periodSeconds: 5
      timeoutSeconds: 3
      failureThreshold: 3
    extraArgs: {}
  certSANs: []

worker:
  runtime:
    containerd:
      version: ""
      root: /var/lib/containerd
      systemdCgroup: true
      registries:
        mirrors: {}
        configs: {}
      configPatch: ""
    runc:
      version: ""
    cniPlugins:
      version: ""
    pause:
      version: ""
      image: ""
  kubelet:
    rootDir: /var/lib/kubelet
    configPatch: {}
    extraArgs: {}

addons:
  coredns:
    enabled: true
    version: ""
    image: ""
    replicas: 2
    upstream: [/etc/resolv.conf]
    hosts: []
    quiet: false
```
