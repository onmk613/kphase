# kphase

kphase 是一个面向 Linux 的 Kubernetes 安装与运维工具：**单二进制、无守护进程、离线优先**。它负责集群初始化、节点加入、主机基线、PKI、网络、附加组件，以及离线物料的打包与导入。

## 特性

- 单/多 master、本地或外部 etcd、kube-router（默认启用，自管 CNI 配置；`cluster.network.kubeRouter.enabled: false` 时交给第三方 CNI）
- 控制面 API 入口支持 kube-vip（宿主机二进制 + systemd，ARP VIP）或用户自备的外部 LB/VIP/DNS
- 容器运行时固定为 kphase 托管的 containerd（二进制、unit、config.toml、CNI 插件）
- `init` / `join` / `node repair` / `reset` 等幂等命令，逐台执行
- `bundle pack` / `list` / `load` / `verify` 离线物料闭环
- 本机证书检查、续期，以及用已有 CA 离线签发证书
- 堆叠 etcd 快照的创建、校验与本机恢复

## 快速开始

```bash
make build          # 生成 bin/kphase（当前平台）及 linux amd64/arm64 版本

# 节点：导入离线物料（root；归档旁需有 .sha256，或显式 --sha256/--allow-unverified）
sudo bin/kphase bundle load /mnt/usb/kphase/kphase-<release>-linux-amd64-lite.tar.zst

# 首台 master：生成配置、校验并初始化
sudo bin/kphase config default > cluster.yaml
sudo bin/kphase config validate -f cluster.yaml
sudo bin/kphase init -f cluster.yaml

# 签发 join 命令（默认 worker，默认 2 小时、硬上限 24 小时）
sudo bin/kphase token create
```

每个节点都要有一份自己的 `cluster.yaml`（共享字段一致，节点本地字段可不同）；
其他节点先 `bundle load`，准备文件后再执行 `token create` 打印出的 `join` 命令。
worker 可以在 `cluster.hosts` 中省略自己，join 时用 `--name/--address` 指定或使用默认身份。
存在纯 worker，或多 master 集群中存在 worker 角色时，必须配置 `controlPlane.endpoint`：可以设置
`controlPlane.kubeVip.enabled: true` + `kubeVip.address` 启用 kube-vip，也可以指向用户自备的外部 LB/VIP/DNS；
示例见 [cluster.yaml](cluster.yaml)。

## 命令一览

| 命令 | 作用 |
|---|---|
| `init` | 初始化集群 |
| `token` | `create` / `revoke` / `prune`：签发 join 凭证 / 撤销 bootstrap token / 清理过期 token 的 cluster-info 条目 |
| `join` | 以加入者身份安装本节点 |
| `node` | `repair`：幂等重跑已安装节点的 phase |
| `config` | `default` / `validate`：生成配置模板 / 严格校验配置 |
| `bundle` | `pack` / `list` / `load` / `verify`：造包、查看、导入、校验离线物料 |
| `etcd` | `snapshot`：堆叠 etcd 快照创建、校验、恢复 |
| `cert` | `check-expiration` / `renew` / `timer` / `pki`：证书检查、续期、自动续期 timer、离线 PKI（issue / show） |
| `reset` | 退群并重置本机 |
| `status` | 本机状态（含身份解析） |
| `version` | 版本信息 |

## 文档

- [架构与包边界](docs/architecture.md)
- [快速开始](docs/getting-started.md)
- [cluster.yaml 配置参考](docs/cluster-config.md)
- [kubelet 调优（configPatch / extraArgs）](docs/kubelet-config.md)
- [命令与参数](docs/cli-reference.md)
- [离线物料](docs/offline-artifact.md)
- [etcd 备份与恢复](docs/etcd-backup.md)
- [构建、测试与 CI](docs/build-and-ci.md)

## License

MIT，见 [LICENSE](LICENSE)。
