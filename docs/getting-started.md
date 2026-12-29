# 快速开始：把集群建起来

本文是按执行顺序写的安装向导：准备 → 构建/出包 → 写配置 → 首台 master `init` → 其余节点 `join`。

- 本文只覆盖「从零到可用集群」的主线；每条命令的参数、执行流程与报错见 [`cli-reference.md`](cli-reference.md)。
- 配置字段、默认值与约束见 [`cluster-config.md`](cluster-config.md)。
- 造包与导入物料的细节见 [`offline-artifact.md`](offline-artifact.md)，组件版本规则见 [`cluster-config.md`](cluster-config.md)。

---

## 1. 系统要求

| 项 | 要求 |
|---|---|
| OS | Debian 13（完整验证）；其他 systemd Linux 跟随上游官方二进制，未做发行版级完整验证 |
| 内核 | ≥ 5.4（以发行版实际内核为准） |
| 资源 | 建议 ≥ 2 vCPU、≥ 2 GiB 内存，数据目录留足磁盘/inode；preflight 不再自动检查资源（安装前请自行确认） |
| cgroup | 必须 v2（Kubernetes ≥ 1.35 的 kubelet 在 cgroup v1 上不会启动；preflight 直接失败） |
| 容器 | 不支持在容器内执行 host-init |
| 宿主命令 | `systemctl`、`modprobe`、`sysctl`；worker 还需要 `iptables`（bridge/portmap/kube-proxy 依赖）；配置了 `node.hooks` 时还需要 `sh`。`nftables` 模式的 `nft` 在 kube-proxy 镜像内，不要求宿主安装。preflight 会检查必需命令与端口（含 10249/10256）是否空闲 |
| 端口 | apiserver 端口（默认 6443）、2379、2380、10250、20244、10256 等；HA 入口由 kube-vip 或自备外部 LB 提供 |
| 权限 | 写命令（`init`/`join`/`node repair`/`reset`/`cert renew`/`cert timer`/`bundle load`/`etcd snapshot create\|restore`）需 root，以非 root 运行会在动手前被拒绝并提示 `sudo`；查询类不需要。集群级命令需 master 上的 `admin.conf` 或 `super-admin.conf` |

---

## 2. 构建与出包

安装/重置前的所有操作都可以在准备机上完成，产物是**一个二进制 + 一个物料归档**。

```bash
make build                # bin/kphase（当前平台）+ bin/kphase-linux-amd64 / arm64

# 构建机上出包：默认轻量包（不含镜像），--images 生成完整包
bin/kphase bundle pack --images --out-dir dist
bin/kphase bundle pack --arch linux/arm64 --images --out-dir dist

# 只需要当前平台的二进制时：
go build -o bin/kphase ./cmd/kphase
```

- 归档**不包含 kphase 自身**：二进制与物料分别发布，节点上两者都要有。
- 构建要求 Go 1.27；`make build` 已包含 linux amd64/arm64 交叉编译。
- 完整目标、发布归档与 CI 见 [`build-and-ci.md`](build-and-ci.md)。
- 更多打包参数见 [`offline-artifact.md`](offline-artifact.md)。

---

## 3. 集群拓扑与节点角色

> 外部 etcd 由用户自行部署；kphase 只读取 endpoints/证书并做启动前健康检查，
> 外部 etcd 的字段、TLS 与迁移要求见 [`cluster-config.md`](cluster-config.md) 的 `controlPlane.etcd`。

`cluster.hosts[].roles` 可以组合：

| 组合 | 含义 |
|---|---|
| `[master]` | **纯控制面**：只跑 apiserver/kcm/scheduler（本地 etcd 模式还跑 etcd），不装 kubelet/containerd/CNI，不注册 Node；不可调度业务 Pod |
| `[master, worker]` | **混合节点**：控制面 + 业务负载；有 kubelet，默认可调度（不自动加 control-plane 污点） |
| `[worker]` | 纯工作负载 |

因此可以同一集群里一部分 master 是纯控制面、一部分 master 与 worker 混合，worker 独立承载业务。
纯控制面 master 不会出现在 `kubectl get nodes`。

Service 代理统一由 **kube-proxy** 承担，kphase 以 DaemonSet 部署（hostNetwork，
使用自己的 ServiceAccount token 访问 apiserver）：

- `cluster.network.kubeRouter.enabled=true`（默认）：kube-router 只做 CNI/路由/网络策略，
  固定 `--run-service-proxy=false`，不自动替换 kube-proxy；CNI conflist 由 kube-router
  自己生成并写入 `/etc/cni/net.d`，kphase 只提供基础模板；
- `cluster.network.kubeRouter.enabled=false`：关闭 kube-router，由第三方 CNI 自己生成 CNI 配置；kphase 不写 CNI 配置，但默认仍部署 kube-proxy；
  如果第三方 CNI 自带 kube-proxy replacement（Cilium/Calico 等），把
  `cluster.network.kubeProxy.enabled` 设为 `false`。

```yaml
cluster:
  network:
    kubeRouter:
      enabled: true        # 默认 true；false 时由第三方 CNI 接管
    kubeProxy:
      enabled: true        # 默认 true
      mode: ipvs           # ipvs（默认）| iptables | nftables
      scheduler: rr        # 仅 ipvs 模式生效
```

`nftables` 模式要求每个节点内核 **>= 5.13**：`config validate` 会提示，
`preflight` 会按本机内核严格校验并阻止安装。切换到 `iptables`/`nftables` 时
kube-proxy 会自行清理另一种模式的规则。

容器运行时固定为 kphase 托管的 containerd（`runtime` phase 负责二进制、unit、
`config.toml` 与 CNI 插件）；第三方 CNI（`cluster.network.kubeRouter.enabled: false`）以及 Service 代理
的完整写法见 [`cluster-config.md`](cluster-config.md) 的 `worker.runtime` /
`cluster.network.kubeRouter` / `cluster.network.kubeProxy`，命令行用法见
[`cli-reference.md`](cli-reference.md)。

---

## 4. 准备配置

```bash
kphase config default > cluster.yaml       # 生成带注释的默认配置
kphase config validate -f cluster.yaml     # 严格校验（未知字段会报错）
```

从 [`../cluster.yaml`](../cluster.yaml) 复制并按环境修改：`cluster.hosts`、`address`、`roles`、
`controlPlane.endpoint`、`cluster.network.podCIDR/serviceCIDR` 等。

纯 worker，以及多 master 集群里的 worker 角色（含混合节点），都必须通过稳定的
`controlPlane.endpoint` 访问 apiserver。两种提供方式：

- **kube-vip（kphase 托管）**：`controlPlane.endpoint` 写 kubelet 使用的完整入口 URL（如
  `https://api.example.com:6443`），并设置 `controlPlane.kubeVip.enabled: true` 与
  `controlPlane.kubeVip.address: 10.0.0.100`；endpoint 是 kubelet 使用的入口，与 VIP 不必字面相同
  （例如通过 DNS 关联）。kphase 会在每台 master 上以宿主二进制 +
  systemd 部署 kube-vip。要求 master 与访问 VIP 的 worker 在同一二层广播域（ARP 模式），
  VIP 需要提前预留；ARP 默认是 leader 单活 VIP，不是跨 master 轮询负载均衡。
- **外部 LB/VIP/DNS（用户自备）**：把完整入口 URL 写进 `controlPlane.endpoint`，不要配置 `kubeVip`。
  支持 DNS 和与 apiserver 不同的对外端口（例如 `https://vip.example.com:16443`），由外部 LB 转到
  `controlPlane.apiServer.port`。

kubelet 只使用 `controlPlane.endpoint` 这一个地址。多 master 下这里必须是稳定 VIP/DNS，
不能填某台 master 的地址；入口主机也不能是回环/链路本地/组播/广播地址或 `localhost`。
单 master 可以填自己的地址，但不会获得故障切换。kube-vip 模式
要求 endpoint 端口等于 `controlPlane.apiServer.port`；master 本机组件固定访问
`127.0.0.1:<apiServer.port>`。apiserver 端口用
`controlPlane.apiServer.port` 配置（默认 6443）。完整规则见
[`cluster-config.md`](cluster-config.md) §4.5。

配置只有一种来源：**每个节点本地都有一份 `cluster.yaml`**，`init`/`join` 用 `-f` 指定或使用默认路径。每个节点都可以有自己的文件，但必须遵守：

- 所有节点的文件都包含完整的全部 master host 条目；
- 所有节点一致：master hosts、`controlPlane.endpoint`、`controlPlane.apiServer.port`、`kubernetesVersion`、`cluster.network.*`、`worker.runtime` 的版本/镜像覆盖（containerd、runc、cniPlugins、pause）；
- 所有 master 一致：完整 `controlPlane.*` 与 `addons.*`；
- 可以因节点不同：`node.*`（含 `node.hooks`）、`worker.kubelet`、`worker.runtime` 的本地设置、worker 自己的 host 条目。

详见 [`cluster-config.md`](cluster-config.md) §2.3。master 会发布 `sharedConfigDigest` / `masterConfigDigest`，`join`、worker 的 `node repair` 以及 `status` 都能发现共享字段漂移。

worker 可以在 `cluster.hosts` 中省略自己：join 时用 `--name`/`--address` 追加；两者都不给时会按本机 hostname 和首个候选地址生成默认 worker 身份，并在安装成功后写入配置缓存。master 必须预先在 `cluster.hosts` 中声明。

`cluster.yaml` 不会上传到集群；`cluster-info` 只发布 CA/kubeconfig、clusterID 与配置摘要（不含 secret）。`kphase bundle load` 只导入物料，不要求也不改写本机配置；安装成功后 kphase 会把实际使用的配置写到 `/usr/local/kphase/cluster.yaml`（之后 `status`、`node repair` 等可省略 `-f`）。

---

## 5. 初始化第一台 master

```bash
kphase bundle load /mnt/usb/kphase/kphase-<release>-linux-amd64-lite.tar.zst   # 归档旁要有 pack 生成的同名 .sha256

# 在 m1 上，root 执行（-f 必填，或使用默认路径的 cluster.yaml）
kphase init -f cluster.yaml
```

`bundle load` 默认只导入**带摘要**的归档：把 `bundle pack` 生成的 `<归档>.sha256` 与归档一起
拷过来即可；没有摘要时需 `--sha256 <hex>`，或确认归档来源可信后显式 `--allow-unverified`（会告警）。
写命令以非 root 运行会在动手前被拒绝并提示 `sudo`。

`init` 只负责把集群建起来：执行
preflight/host-init/runtime/certs/kubeconfig/etcd/etcd-health/control-plane/cluster-init/kubelet/mark-control-plane/network/addon，
写本机身份与集群级资源。**init 不生成任何 join 凭证**。

master 上还会创建 `~/.kube/config -> /etc/kubernetes/admin.conf` 软链，之后直接执行 `kubectl` 即可，
不需要每次带 `--kubeconfig`。如果 `~/.kube/config` 已存在且不是 kphase 管理的 admin.conf 软链，
kphase 不会覆盖它。

初始化完成后立刻检查收敛状态：

```bash
kphase status                 # 身份/release/desired 漂移/phase/证书/unit/Node Ready
kubectl get nodes -o wide
```

---

## 6. 签发 join 凭证并加入节点

在已初始化的 master 上按角色签发（凭证不落盘）：

```bash
# worker
kphase token create

# 新增控制面/master（会轮换 certificateKey）
kphase token create --role master
```

`token create` 只保留 `--role`、`--ttl` 与通用全局选项；不再支持节点绑定参数。默认签发
worker 凭证，只注册 bootstrap token，并打印一条 worker join 命令；它不会碰 `certificateKey`
和 `kube-system/kphase-certs`。`--role master` 才签发 master 凭证，同时轮换 certificateKey、
刷新加密证书包，并打印一条 master join 命令。每次调用只打印一条命令；进度和告警在 stderr。

节点身份、角色、nodeName、labels、taints 只来自每个节点自己的 `cluster.yaml`。**所有节点
都必须先有文件**，并且全部 master host 条目位于每个节点的 `cluster.hosts` 中。worker 可以
不登记自己：join 时用 `--name`/`--address` 追加，或两者都不给而自动使用默认 worker 身份。
master 必须预先在 `cluster.hosts` 中声明，不能用 flag 新增。

```bash
# 在 worker / 新 master 上，root 执行（归档旁同样要有 .sha256）
kphase bundle load /mnt/usb/kphase/kphase-<release>-linux-amd64-lite.tar.zst

# worker：复制 token create 打印的命令，确认 -f 是当前节点自己的 cluster.yaml
kphase join 10.0.0.1 --token abcdef.0123456789abcdef \
  --discovery-token-ca-cert-hash sha256:... -f /usr/local/kphase/cluster.yaml

# worker 未在 cluster.hosts 中登记时，可指定身份
kphase join 10.0.0.1 --token abcdef.0123456789abcdef \
  --discovery-token-ca-cert-hash sha256:... -f /usr/local/kphase/cluster.yaml \
  --name w1 --address 10.0.0.21

# master / etcd：命令里会额外带 --control-plane 与 --certificate-key
kphase join 10.0.0.1 --token abcdef.0123456789abcdef \
  --discovery-token-ca-cert-hash sha256:... -f /usr/local/kphase/cluster.yaml \
  --control-plane --certificate-key <64 位 hex>
# runtime phase 会在 containerd 就绪后自动导入离线镜像（pause/kube-router/kube-proxy/CoreDNS）
```

- worker 从 `kube-public/cluster-info` 取得并校验 CA，比较本机 `sharedConfigDigest` 后
  再走 TLS Bootstrap 获取 kubelet 凭据；master 还要比较 `masterConfigDigest`，并额外用
  `--certificate-key` 解密证书包；
- `--certificate-key` 只用于 master；纯 worker 传了会被拒绝；master 不传也会被拒绝。
- token 只代表一个角色，不再绑定节点或下发配置快照。同角色的多个节点可在有效期内共用一条
  join 命令；master token 属于 master 引导组并带读取 `kube-system/kphase-certs` 的权限，
  不要拿它当 worker 凭证；
- bootstrap token 默认 **2h** 有效，硬上限 **24h**（`--ttl`）；命令在有效期内可复用，过期后不能再用。
  打印出去不再需要的 join 命令可用 `kphase token revoke <token-id>` 撤销；
- worker 的 kubelet serving 证书需要 master 审批 CSR：join 本身会打印一条提示（节点已可用，仅影响
  `kubectl logs/exec/port-forward`），在任一 master 上执行一次 `kphase node repair`（或人工
  `kubectl certificate approve`）即可，否则这些请求会被 apiserver 拒绝。

### 6.1 join 命令过期 / 很久以后加节点

bootstrap token 默认有效期 **2h**，硬上限 **24h**；过期后不能再用，但**不需要重建集群**。
在任意一台已初始化、有 `admin.conf` 和集群 PKI 的 master 上按角色重新签发：

```bash
# 只加 worker
kphase token create

# 加 master / 控制面（会轮换 certificateKey）
kphase token create --role master
```

注意：

- `token create` 只签发凭证，不重跑安装 phase，不影响已运行节点；
- **worker 凭证不会碰 certificateKey**，所以不会让已有的 master 命令失效；
- **master 凭证会轮换 certificateKey**，已签发的 master join 命令立即失效；已有的 worker 命令不受影响；
- 命令不是一次性的：同角色的多个节点都可以在有效期内使用同一条命令；过期后残留内容不可用；
- 如果所有 master 都不可用，先恢复一台 master 的 `admin.conf` 和 PKI，再执行签发。

加入完成后的验证：

```bash
kubectl get nodes -o wide                 # 混合/纯 worker 节点应为 Ready
kubectl -n kube-system get pods          # kube-router / kube-proxy / CoreDNS 正常
kphase status                           # 本机状态：身份（配置名/NodeName/地址/角色/集群 ID）、证书、unit
```

---

## 7. 集群起来之后

| 要做的事 | 看哪里 |
|---|---|
| 节点下线、`reset`、彻底清理 |[`cli-reference.md`](cli-reference.md)|
| 证书巡检与续期 | [`cli-reference.md`](cli-reference.md)|
| 造包/补物料/校验归档 | [`offline-artifact.md`](offline-artifact.md) |
| 每条命令的参数与报错 | [`cli-reference.md`](cli-reference.md) |
| 配置字段与常见坑 | [`cluster-config.md`](cluster-config.md) |
