# 堆叠 etcd 备份与恢复（`kphase etcd snapshot`）

本文解释 kphase 自带 etcd（stacked 形态，`controlPlane.etcd` 未配置 `external`）的快照备份、校验与恢复：
三条命令做什么、什么时候用、前置条件是什么、失败时会怎样。

- 命令参数的权威来源是 `kphase etcd snapshot <子命令> --help`；本文解释行为与边界。
- external etcd 不在范围内：它由用户自己部署，请用它自己的备份机制（`etcdctl snapshot save`）。
- 相关阅读：[命令详解](cli-reference.md)。

---

## 1. 为什么需要它

kphase 的全部集群状态（对象、RBAC、bootstrap token、`kphase-cluster` 身份）都在 etcd 里。
机器盘坏、误删对象、etcd 数据目录损坏，都需要一份“可以回到过去”的快照。etcd 官方的做法是
`etcdctl snapshot save` + `etcdutl snapshot restore`；kphase 把这两步编排进同一个二进制，并加上
安全闸门，避免最常见的两种误操作：

| 误操作 | kphase 的闸门 |
|---|---|
| 把 A 集群的快照恢复到 B 集群（PKI 不同，恢复后所有对象都对不上证书） | 快照旁边的 `.meta.json` 记录 `clusterID`，恢复时必须等于本机 `node.yaml` 的 `clusterID` |
| 在多成员集群上只恢复一个成员（cluster ID 不一致，成员之间无法组成集群） | 多成员集群默认拒绝，必须显式 `--force --cluster-quiesced`，并打印逐步指引 |

---

## 2. 三条命令

```bash
kphase etcd snapshot create <file>      # 在堆叠 etcd 的 master 上创建快照（root）
kphase etcd snapshot verify <file>      # 只读校验快照完整性（不需要 root）
kphase etcd snapshot restore <file>     # 用快照恢复本机堆叠 etcd（root，默认要求确认）
```

| 子命令 | 做什么 | 改本机 | 需要 root | 需要 cluster.yaml | 需要集群可达 |
|---|---|---|---|---|---|
| `create` | 通过 `127.0.0.1:2379` 流式拉取快照 → `etcdutl` 校验 → 写出 `<file>.meta.json` | 写快照文件 | 是 | 是（`-f` 或本机缓存） | 是（etcd） |
| `verify` | `etcdutl snapshot status`（bolt 完整性 + crc32）、可选的 `snapshot verify`、与 `.meta.json` 比对 | 否 | 否 | 否 | 否 |
| `restore` | 停 apiserver → 停 etcd → 旧数据目录改名保留 → `etcdutl snapshot restore` → 启动并等待健康 | 是（数据目录、unit） | 是 | 是 | 否（恢复场景下 etcd 可以已宕机） |

### 2.1 `snapshot create <file>`

| flag | 默认值 | 作用 |
|---|---|---|
| `-f, --config` | 本机缓存 `cluster.yaml` | 集群配置；external etcd 直接拒绝 |
| `--data-dir` | `/usr/local/kphase` | 定位 `node.yaml`（clusterID、成员名）与写锁 |
| `--dry-run` | false | 只打印将连接的 endpoint、客户端证书与输出文件，不连接 etcd、不写文件 |
| `--output` | `table` | `table\|json\|yaml` |

行为要点：

- 快照只从本机成员拉取（`https://127.0.0.1:2379`），TLS 用 `/etc/kubernetes/pki/etcd/kphase-client.{crt,key}`；
  三个证书文件缺失时直接报错并提示 `kphase node repair`。
- 写入先落同目录临时文件（`.snap.db.part*`），`fsync` 后再 `rename`，任何时刻不会出现“半个快照”。
  文件权限 `0600`：快照是集群全部数据的副本（含 Secret），请放到外部存储。
- **已有同名文件不会被覆盖**：换一个文件名，或先移走旧快照。
- 快照写完立即执行 `verify`，把 `hash`、`revision`、`totalKey`、`etcdVersion`、`size` 作为输出；
  校验不过时文件保留供排查，但不会写 `.meta.json`（`restore` 默认不接受没有 meta 的快照）。
- `<file>.meta.json` 记录：`clusterID`、`release`、`nodeName`（etcd 成员名）、`memberID`、`takenAt`、
  快照 `sha256/size/hash/revision/totalKey`、`etcdVersion`、`kubernetesVersion`。

```bash
# 日常备份（cron）：按日期命名
kphase etcd snapshot create /mnt/usb/etcd-$(date +%Y%m%d).db

# 机器可读
kphase etcd snapshot create /mnt/usb/etcd.db --output json | jq '.revision, .hash, .verified'
```

### 2.2 `snapshot verify <file>`

| flag | 默认值 | 作用 |
|---|---|---|
| `--output` | `table` | `table\|json\|yaml`；json 原样透出 etcdutl 的 `hash/revision/totalKey/totalSize/version`，并附上 `sha256/size/meta/metaMatch` |

- 只读；不需要本机是 master，也不需要 root（读得快照文件即可）。
- 校验项：① `etcdutl snapshot status`（etcd 官方的“快照能否读取”判据）；② `etcdutl snapshot verify`
  （该版本 etcdutl 支持时；v3.7.2 不提供，会提示并只做 ①）；③ 旁边存在 `.meta.json` 时比对
  `sha256`/`size`/`hash`/`revision`——文件在快照后被改动、覆盖或 meta 属于另一份快照都会失败。
- 任何一项不过都返回非零；`restore` 以它为前置条件。
- 找不到 `etcdutl` 时提示先执行 `kphase bundle load`（etcdutl 随 BOM 的 etcd 组件安装到 `/usr/local/bin`）。

### 2.3 `snapshot restore <file>`

| flag | 默认值 | 作用 |
|---|---|---|
| `-f, --config` | 本机缓存 `cluster.yaml` | 读取数据目录、成员列表、apiserver 端口 |
| `--data-dir` | `/usr/local/kphase` | 定位 `node.yaml` 与写锁 |
| `-y, --assume-yes` | false | 跳过交互确认 |
| `--dry-run` | false | 打印将执行的步骤，不改动本机（也会跳过确认） |
| `--force` | false | ① 快照 `.meta.json` 的 `clusterID` 与本机不一致或缺失时仍恢复；② 允许多成员集群恢复 |
| `--cluster-quiesced` | false | 确认已停止所有 master 的 `kube-apiserver`、恢复期间没有写入；多成员集群还需本 flag |
| `--output` | `table` | `table\|json\|yaml` |

前置条件（任何一项不满足都在动本机之前拒绝）：

1. 本机 `cluster.yaml` 是堆叠 etcd，且本机是 master（`node.yaml` 必须存在）；
2. 快照通过 `verify`；
3. 快照 `.meta.json` 的 `clusterID` 等于本机 `node.yaml` 的 `clusterID`（`--force` 跳过）；
4. 配置里只有一个 master。多成员集群必须 `--force --cluster-quiesced`（见 §4）。

执行步骤（每步打印，失败即停）：

| 步骤 | 动作 | 失败时 |
|---|---|---|
| 1 | `systemctl stop kube-apiserver.service`（恢复期间不允许任何写入） | 中止，apiserver 未停则不重启 |
| 2 | `systemctl stop etcd.service` | 中止，单成员 apiserver 自动重新启动；多成员保持停止 |
| 3 | `mv /var/lib/etcd /var/lib/etcd.pre-restore-<ts>`（保留，供回退） | 中止，单成员 apiserver 自动重新启动；多成员保持停止 |
| 4 | `etcdutl snapshot restore <file> --data-dir … --name <成员名> --initial-cluster … --initial-advertise-peer-urls …`，数据目录收敛为 `0700` | **回滚**：旧目录放回，etcd 重新启动，apiserver 重新启动 |
| 5 | `systemctl start etcd.service`，等待 `http://127.0.0.1:2381/health`（5 分钟） | **回滚**（同上）；恢复出的目录移到 `<dataDir>.restored-<ts>` 供排查 |
| 6 | 单成员：`systemctl start kube-apiserver.service`，等待 `/readyz`（90 秒）；多成员：保持停止，由运维在全部成员恢复后统一启动 | 单成员不回滚：etcd 里已是快照数据，排障即可；旧目录仍保留 |

说明：

- kphase 的控制面（apiserver/controller-manager/scheduler/etcd）都是 systemd unit，不是静态 Pod，
  因此“停 apiserver”就是 `systemctl stop`，不存在移动 manifest 的步骤；步骤 2–5 的任何失败都会在返回前
  把本命令停掉的 apiserver 拉回来。
- 成员名（`--name`）取自 `node.yaml` 的 `nodeName`，与 unit 的 `--name` 一致；`--initial-cluster` 列出
  `cluster.yaml` 里的全部 master，单成员时只有本机。
- 成功输出包含：恢复前的数据目录位置（回退用）、恢复到的 revision、以及“快照之后创建的对象已丢失 /
  encryption config 必须一致”的告警。

```bash
# 恢复前先看清会做什么
kphase etcd snapshot restore /mnt/usb/etcd-20261204.db --dry-run

# 单成员集群恢复（交互确认）
sudo kphase etcd snapshot restore /mnt/usb/etcd-20261204.db

# 脚本化
sudo kphase etcd snapshot restore /mnt/usb/etcd-20261204.db -y
```

---

## 3. 前置条件与工具

| 项 | 要求 |
|---|---|
| 执行位置 | `create`/`restore` 必须在**堆叠 etcd 的 master 本机**执行；`verify` 任意机器 |
| 工具 | `etcdutl`（BOM 的 etcd 组件，`kphase bundle load` 安装到 `/usr/local/bin`）；`create` 还需要 `/etc/kubernetes/pki/etcd/` 的客户端证书 |
| 权限 | `create`/`restore` 需要 root；`verify` 只需要读快照文件 |
| 写锁 | `create`/`restore` 持有 `<data-dir>/state/kphase.lock`，与 `init`/`join`/`node repair`/`cert renew`/`reset`/`bundle load` 互斥；`--dry-run` 不加锁；`verify` 不加锁 |

---

## 4. 多成员集群的恢复流程

多成员集群（`cluster.yaml` 里多于一个 master）的恢复是一个**集群级**动作。`kphase` 只能
停本机 apiserver，不能阻止其它 master 继续接收写入，所以必须先人工完成“全集群停写”：

1. 在**全部 master** 上执行 `systemctl stop kube-apiserver`，并确认没有任何写入流量。
   在全部成员恢复完成之前，不要启动任何 apiserver。
2. 把**同一份**快照文件复制到每个 master（`kphase etcd snapshot verify` 的 `sha256` 必须一致）。
   任一成员用了不同的快照，恢复出的 cluster ID 不一致，成员之间不会组成集群。
3. 在每个 master 上依次执行
   `kphase etcd snapshot restore <file> --force --cluster-quiesced`。
   没有 `--cluster-quiesced` 会被拒绝。前几个成员的 etcd 启动后会等待其余成员形成 quorum；
   多成员模式**不会自动启动 kube-apiserver**，避免已恢复的成员又形成 quorum 接收写入。
4. 全部成员恢复后，在各 master 启动 `kube-apiserver`；用 `kphase status` 与
   `etcdctl endpoint health` 确认。

`--force` 同时跳过 `clusterID` 校验：请只在本集群的快照上使用。

---

## 5. 风险说明

| 风险 | 说明与做法 |
|---|---|
| 快照之后的数据丢失 | 恢复会把集群状态退回到 `takenAt`。之后创建的 Secret、Deployment、Node 对象等全部消失；Node 会由 kubelet 重新注册，但其他对象需要重新应用。恢复前先用 `kphase status`/`kubectl get` 记录现状。 |
| encryption config 必须一致 | 启用 encryption-at-rest 后，etcd 里的 Secret 是用 `/etc/kubernetes/encryption/config.yaml` 的密钥加密的。恢复不会改这个文件，但若快照之后轮换过密钥，旧密文将无法解密——密钥与快照要一起备份。 |
| PKI 不变 | 恢复只替换 etcd 数据目录，不触碰 `/etc/kubernetes/pki`。证书、kubeconfig、bootstrap token 的签名 CA 都与恢复前一致，节点不需要重新 join。这也是拒绝“外集群快照”的原因。 |
| 多成员 | 见 §4：必须同一份快照、先停所有 apiserver、再加 `--cluster-quiesced` 全部成员依次恢复；恢复期间不自动启动 apiserver。 |
| 快照文件本身 | 含集群全部数据（含 Secret 密文）。`0600` 落盘，传输与保管按敏感文件对待。 |
| 失败语义 | etcd 健康之前的任何失败都会回滚到旧数据目录；单成员重新启动 apiserver，多成员保持 apiserver 停止；旧目录永远只改名、不删除。 |

---

## 6. 与 `kphase reset` 的 PKI 备份的区别

| | `etcd snapshot create` | `reset` 的 PKI 备份（`<data-dir>/backup/<ts>/pki`） |
|---|---|---|
| 内容 | etcd 里的全部集群数据 | `/etc/kubernetes/pki` 的证书与私钥 |
| 用途 | 把集群状态退回到某个时间点、恢复损坏的 etcd | 重置后重新初始化时复用 CA，避免节点重新信任 |
| 恢复方式 | `kphase etcd snapshot restore` | 需要时由运维手工复制回 `/etc/kubernetes/pki`；kphase 不会自动复用 |
| 保留策略 | 由用户管理（建议离线、按日期保留） | `backup/` 只保留最近 10 份 |

两者互补：PKI 备份保住“身份”，etcd 快照保住“数据”。要在新机器上完整重建一个集群，需要两者同时具备。

---

## 7. 排障

| 现象 | 处理 |
|---|---|
| `etcdutl not found` | 执行 `kphase bundle load` 导入物料（见 [离线物料](offline-artifact.md)） |
| `本机缺少 etcd 客户端证书` | 本机不是堆叠 etcd 的 master，或 certs phase 未完成：执行 `kphase node repair` |
| `refusing to restore: the snapshot is from cluster ...` | 快照不是本集群的。确认后 `--force`，或换正确的快照 |
| `refusing to restore: the cluster has N stacked etcd members` | 按 §4 在每个成员上执行并加 `--force` |
| `rolled back to the pre-restore data directory` | 看 `journalctl -u etcd` 与 `<dataDir>.restored-<ts>`；旧数据仍在 `<dataDir>.pre-restore-<ts>`，也可手工换回：`systemctl stop etcd && mv <dataDir>.pre-restore-<ts> <dataDir> && systemctl start etcd` |
| `etcd has been restored but kube-apiserver is not ready` | etcd 数据已是快照状态，不要回滚；`journalctl -u kube-apiserver` 排查（常见：encryption config 与快照不一致） |
