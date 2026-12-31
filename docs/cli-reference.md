# kphase 命令与参数详解

本文是 `cluster.yaml` 之外的另一半：**每条命令做什么、什么时候用、参数怎么填、会改什么**。
配合 [`cluster-config.md`](cluster-config.md) 阅读：那份文档解释配置字段与默认值，这份文档解释操作动作与命令行参数。

- 适用对象：`kphase` 单二进制（版本由 BOM 的 `release` 决定），无守护进程、无常驻 agent。
- 执行位置：安装/修复/重置/证书命令都在**目标节点本机**执行；`bundle pack` 在构建机执行；
  `config default`、`cert pki show`、`cert pki issue` 是离线命令，不需要集群。
- 权限：安装、修复、重置、证书、`bundle load`、`etcd snapshot create|restore` 等写命令需要 **root**
  （非 root 会在动手前被拒绝并提示 `sudo`，见 §1.7）；集群级对象需要 master 上的
  `/etc/kubernetes/admin.conf`（或 `--kubeconfig` 指定）。
- 权威来源：命令、flag、默认值以 `kphase <命令> --help` 与本文为准；配置字段以
  `cluster-config.md` 为准。两者冲突时以代码为准，并请提 issue。

---

## 1. 通用约定

### 1.1 命令形态与帮助

```bash
kphase <命令> [<子命令>] [flags]     # 日常形态
kphase --help                        # 顶层命令列表
kphase help <命令>                   # 等价于 kphase <命令> --help
kphase <命令> --help                 # 查看该命令的全部 flag
kphase completion bash               # 生成补全脚本（bash|zsh|fish|powershell）
```

- 参数顺序无关紧要；flag 支持 `--flag value` 与 `--flag=value`，短 flag 用 `-f cluster.yaml`。
- 字符串列表 flag（`--only`、`--cert`、`--san`、`--organization`）可**重复给出或逗号分隔**。
- 命令组（`node`、`token`、`cert`）不带子命令时会打印帮助；`node`/`token`/`cert`
  还会返回错误（退出码 1），`config`/`bundle` 只打印帮助（退出码 0）。脚本里请总是写全子命令。

### 1.2 全局 flag 只有 `-v`

kphase 刻意**没有**一长串全局 flag：只有下面这个 persistent flag 对所有命令生效，
其余共享 flag 都按命令挂载——避免 `kphase version --wait` 这类调用被静默忽略。

| flag | 默认值 | 作用 |
|---|---|---|
| `-v, --verbose` | false | 输出调试信息（调试行带 `·` 前缀） |

### 1.3 共享 flag

这些 flag 由多个命令共用，语义一致；每个命令实际支持哪些见 §12 矩阵。

| flag | 默认值 | 作用 | 关键细节 |
|---|---|---|---|
| `-f, --config` | `/usr/local/kphase/cluster.yaml` | 指定集群配置文件 | 显式给出但文件读不到 → 直接报错；省略且默认文件不存在时，各命令行为不同（见各命令「前置条件」） |
| `--data-dir` | `/usr/local/kphase` | kphase 自身数据目录 | 只影响 `node.yaml`、配置缓存、`artifacts/`、`state/`、`backup/`、`desired/`；**不**改变 `/etc/kubernetes`、`/var/lib/*`。它是 `reset --purge` 会整体删除的目录，所以必须是规范的绝对路径（无 `..`、`.`、尾部 `/`），不是系统目录，并且以 `kphase` 命名或至少 3 层深；`/`、`/etc`、`/home`、`/data` 这类值会在动手前被拒绝 |
| `--node` | 空 | 显式指定本机在配置中的身份键 | 取值为 `cluster.hosts[].name`，不是 `nodeName`；优先级最高（见 §1.4） |
| `--allow-address-mismatch` | false | 允许 `--node` 的地址不在本机网卡上 | 只对 `--node` 的地址校验生效，NAT 场景使用；单独使用没有意义 |
| `-y, --assume-yes` | false | 跳过交互确认 | **只**跳过确认，不改变检查范围、不改变续期/清理范围 |
| `--dry-run` | false | 只报告将要执行的动作 | 深度因命令而异：安装类打印计划并逐 phase 输出只读预览，`reset` 打印删除清单，`cert renew` 打印续期表 |
| `--wait` | `30m` | 阻塞操作的最长等待时间 | 目前只挂在 `join`：等待集群/apiserver 可达，只重试瞬时错误 |
| `--kubeconfig` | `/etc/kubernetes/admin.conf` | 集群级命令使用的凭据 | 挂在 `reset`、`node repair`、`token create`、`token revoke`、`token prune` 与 `status`；`reset` 中**只在 `--leave` 时**允许 |
| `--output` | `table` | 结果输出格式 `table\|json\|yaml` | 仅部分命令支持；`json/yaml` 时进度消息改走 stderr，stdout 只留机器可读正文；`config default` 的取值是 `yaml\|json`（文档格式） |

### 1.4 本机身份如何确定

所有需要「本机是哪台节点」的命令（`init`、`join`、`node repair`、`status`、`reset --leave`）
都按同一优先级解析：

1. `--node <name>`（显式指定，最高优先级）；
2. `/usr/local/kphase/node.yaml`（上次安装写入的身份）；
3. 用本机网卡地址匹配 `cluster.hosts[].address` / `matchAddresses`。

由此得到两个实用结论：

- 节点装好后 `node.yaml` 会「钉住」身份。主机名变了、网卡加了地址，都**不会**自动改成另一台节点；
- 要把已安装节点改名（`cluster.yaml` 里 `hosts[].name` 改了），必须
  `kphase node repair --node <新名> --rebind-identity`，否则会被拒绝；
- 如果 `node.yaml` 记录的节点已从配置里删除，命令会直接报错（`本机身份文件 ... 声明的节点 ... 不在当前配置中`），
  不会退回网卡匹配；按提示 `reset` 清除本机身份，或用 `--node` 指定正确条目。

`hosts[].nodeName` 决定真正的 Kubernetes NodeName（hostname/address/显式名），与
`--node` 的配置身份不是一回事；详见 `cluster-config.md` 的 `cluster.hosts[]`。

### 1.5 输出、进度与退出码

| 流 | 内容 |
|---|---|
| stdout | 命令正文：表格、JSON/YAML、`token create` 打印的 join 命令、安装计划 |
| stderr | `warning:`、`error:`、以及 `--output json\|yaml` 时的全部进度消息 |

- 退出码：**0 成功，1 失败**（含参数错误、校验失败、用户取消、检查发现异常）。
- 取消操作时返回 `canceled`，退出码 1；确认之前的破坏性动作不会执行。
- 以下命令会因「检查结果」返回非零：
  - `cert check-expiration`：有证书过期/无法解析/与 kubeconfig 引用不一致；
    加 `--fail-on-warn` 后进入告警窗口也返回非零；
  - `bundle load --check` / `bundle verify`：归档或物料库校验不通过；
  - `status --check`：未安装/漂移/待重启/证书过期/Node 未 Ready/required unit 未运行，
    以及**该检查但无法可靠完成**（配置读不到、desired 快照缺失/损坏、证书扫描或 Node 查询失败）；
  - `token revoke`：要撤销的令牌不存在；
  - `cert timer remove`：unit 已安装却停不掉/禁不掉（见 §6.5）。
- 警告（`warning:`）不影响退出码。
- 交互终端中，较长的人类可读消息（进度、告警）会按终端宽度自动折行，
  续行缩进到正文起始列；重定向、管道和 CI 日志不自动折行，保持逐行稳定。
  消息里用反引号包裹的行内命令/代码片段不会被折行拆开，可以直接复制；
  只有片段本身超过行宽时才会硬折。
  `--output json|yaml` 时只有 stdout 的机器可读正文不受影响。
- `init`/`join`/`node repair` 先打印一行 `Plan: ...` 摘要，phase 顺序、原因与警告
  各自成区并折行（终端按实际宽度，非终端按 100 列）；全部结束时再打印一行结果摘要
  （如 applied/already current 计数）。
- `token create` 的 join 命令按参数组分行，并用 `\` 续行，整段复制即可执行；
  角色与安全提醒合并成一段 `warning:`，stdout 仍只包含标题和 join 命令。
- 终端中 `init`/`join`/`node repair` 的每个 phase 开始会打印加粗标题和序号
  （如 `→ phase control-plane (8/14)`），成功结束后打印 `✓ phase control-plane (8/14) completed in 1.2s`；
  非终端不加 ANSI 颜色，但仍显示标题与结束行。
- phase 内产生的进度、告警和结果（如 `generated CA`、`[ok] applied 3 addons`）统一缩进两格，
  与 phase 标题/完成行形成层级；嵌套 `Step` 继续逐级缩进，结束时恢复。
- 非 root 执行需要 root 的写命令，会在动手前以 `... must run as root ... use sudo kphase with the same arguments` 拒绝，退出码 1（见 §1.7）。

### 1.5.1 并发写锁

同一 `--data-dir` 下的写操作（`init`、`join`、`node repair`、`cert renew`、`reset`、
`reset --leave`、`bundle load`、`etcd snapshot create`、`etcd snapshot restore`）通过
`<data-dir>/state/kphase.lock` 的 `flock` 互斥。第二个进程会直接失败，而不是两个进程同时改
unit/证书/物料库/desired 快照；进程退出/崩溃时内核自动释放锁。`--dry-run` 不获取锁；
`bundle pack`/`bundle verify`/`bundle list`、`bundle load --check`、`etcd snapshot verify` 等只读命令不在这把锁的范围内
（`token create`/`token revoke`/`token prune` 只写 apiserver，也不占此锁）。
如果看到 “another kphase operation is already running on this data directory”，等前一个命令结束再重试即可，不需要删锁文件；
锁文件不可写通常是没有以 root 运行。

### 1.5.2 状态、备份与敏感文件

- `backup/<timestamp>/` 只保留最近 10 份（`render`/`reset` 共用裁剪逻辑）；旧备份自动删除。
- `desired/files/` 只镜像非 Secret 文件；`containerd` 的 `hosts.toml` 等含 registry
  凭据的文件不会写入 desired 快照，`status`/`--diff` 只报路径与状态。
- 切换 registry 后，`desired/files/` 中不再声明的旧文件会被清理。
- 普通 `reset` 会把 PKI 备份到 `backup/<timestamp>/pki` 后保留；**退役/转用节点请用
  `reset --purge`**，否则旧 CA 私钥仍在该目录。

### 1.6 交互确认

`reset`、`cert renew` 与 `etcd snapshot restore` 是破坏性操作，默认要求输入 `y` 确认：

- `-y/--assume-yes` 跳过确认（适合脚本/CI）；
- `--dry-run` 也会跳过确认（反正不写）；
- stdin 关闭或没有输入时读不到确认 → 按「拒绝」处理，返回 `canceled`。
  所以非交互环境执行这些命令必须显式加 `-y`；
- 确认提示与 `[y/N]` 一律写到 **stderr**，`--output json|yaml` 的 stdout 不会被污染；
- `reset --purge` 的提示会列出将整体删除的目录（数据目录与 containerd 数据目录），看清再确认。

### 1.7 执行前提速查

root 守卫：下表「root」为「是」的写命令在**动手之前**统一检查 `geteuid()`，非 root 直接报错
`<command> must run as root (it writes /etc/kubernetes and /usr/local/kphase and manages system services): use sudo kphase with the same arguments`，
不会先跑几步再在第一个写操作处失败。它只是体验守卫，不是安全边界——真正的边界是文件权限
（`/etc/kubernetes`、`/usr/local/kphase` 为 root 所有）。命令层测试直接构造子命令或去掉
命令树上的 requires-root 注解，不依赖任何环境变量放行。查询类命令（`status`、`cert pki show`、
`config default|validate`、`cert pki issue`、`bundle pack|list|verify`、`etcd snapshot verify`）与
`token create`/`token revoke`/`token prune`、`cert check-expiration` 没有守卫，但读取 PKI/物料库或 admin kubeconfig
仍需要相应文件可读（通常是 root）。

| 命令 | root | `cluster.yaml` | 集群可达 | 说明 |
|---|---|---|---|---|
| `config default` | 否 | 否 | 否 | 纯模板输出 |
| `config validate` | 否 | 是 | 否 | 只读文件 |
| `bundle pack` | 否 | 否（可选） | 否（下载物料时需要网络） | 构建机执行；source 只允许 https（回环地址例外），内网 http 镜像站需 `--allow-insecure-download` |
| `bundle list` / `verify` | 否 | 否（库模式建议有） | 否 | 只读；`verify` 只校验已导入的物料库 |
| `bundle load` | 是（root 守卫；`--check` 不要求 root） | 否 | 否 | 导入物料；默认拒绝无摘要归档；全程持写锁；`--check` 只校验、不加锁 |
| `init` | 是 | 是 | 否（但会探测配置的 apiserver 端口是否已被占用） | master 角色；不生成 join 凭证 |
| `token create` | 通常需要（读 admin kubeconfig 与 PKI） | 是 | 是 | 在 master 上签发 join 凭证；需要 admin kubeconfig |
| `token revoke` | 通常需要（读 admin kubeconfig） | 否 | 是 | 删除 bootstrap token Secret 并清理 cluster-info 的按 token 键；不存在返回非零 |
| `token prune` | 通常需要（读 admin kubeconfig） | 否 | 是 | 清理已过期/失效 token 留下的 cluster-info 条目；不删除 Secret |
| `join` | 是 | 是 | 是（等待上限 `--wait`） | 需要 `--token`；endpoint 拒绝 `http://` |
| `node repair` | 是 | 是 | master 上的集群级 phase 需要 | 需要 `node.yaml` |
| `status` | 否 | 可选 | 否（集群级信息需要） | 只读；接受 `--kubeconfig`/`--node`/`--allow-address-mismatch` |
| `cert check-expiration` | 通常需要（读 PKI） | 否 | 否 | 只读 |
| `cert renew` | 是 | 可选 | 否 | 需 CA 私钥（master） |
| `cert timer install` / `remove` | 是 | `install` 需要 | 否 | 仅 master；systemd unit 操作 |
| `cert pki issue` | 否 | 否 | 否 | 离线签发 |
| `cert pki show` | 否 | 否 | 否 | 只读 PEM |
| `reset` | 是 | 可选（`--leave` 需要） | `--leave` 需要 | 本机清理；默认配置「存在但解析失败」时报错 |
| `etcd snapshot create` | 是 | 是（`-f` 或本机缓存） | 是（本机 etcd） | 堆叠 etcd 的 master；持写锁 |
| `etcd snapshot verify` | 否 | 否 | 否 | 只读校验快照文件；任意机器 |
| `etcd snapshot restore` | 是 | 是 | 否（etcd 可已宕机） | 堆叠 etcd 的 master；默认确认；持写锁 |
| `version` | 否 | 否 | 否 | 只读 |

---

## 2. 命令总览

| 顶层命令 | 子命令 | 一句话用途 | 会改主机 | 会改集群 |
|---|---|---|---|---|
| `init` | — | 引导新集群（不生成 join 凭证） | 是 | 是 |
| `token` | `create` `revoke` | 签发 join 凭证并打印 join 命令（默认 worker）；撤销一个 bootstrap token | 否 | 是 |
| `join` | — | 以加入者身份安装本节点 | 是 | 是 |
| `node` | `repair` | 幂等重跑已安装节点的 phase（日常变更唯一入口） | 是 | master 上会 |
| `config` | `default` `validate` | 生成模板与严格校验 | 否 | 否 |
| `cert` | `check-expiration` `renew` `timer` `pki` | 证书巡检、续期、自动续期 timer；`pki` 子组负责离线签发/查看 | `renew`/`timer` 是 | 否 |
| `bundle` | `pack` `list` `load` `verify` | 造包、查看、导入、校验物料 | `load` 是 | 否 |
| `etcd` | `snapshot` | 堆叠 etcd 快照的创建、校验与本机恢复（§6.6） | `create` 写快照文件；`restore` 改数据目录 | 否 |
| `reset` | —（`--leave`） | 本机重置；`--leave` 先退群 | 是 | `--leave` 时是 |
| `status` | — | 只读汇总本机收敛状态（含身份解析） | 否 | 否（可查询 Node Ready） |
| `version` | — | 版本与固定组件版本 | 否 | 否 |

「我要做什么」速查：

| 目标 | 命令 |
|---|---|
| 生成一份可用的 `cluster.yaml` | `kphase config default > cluster.yaml` |
| 安装前检查配置 | `kphase config validate -f cluster.yaml` |
| 离线造包 / 导入包 | `kphase bundle pack` / `kphase bundle load <archive>` |
| 初始化第一台 master | `kphase init -f cluster.yaml` |
| 签发节点加入凭证 | `kphase token create`（worker）/ `kphase token create --role master`（控制面） |
| 撤销泄露/不再需要的 join 凭证 | `kphase token revoke <token-id>` |
| 加入新节点 | `kphase join <endpoint> --token <id.secret> --discovery-token-ca-cert-hash sha256:<hex> -f cluster.yaml` |
| 应用 `cluster.yaml` 变更 | `kphase node repair -f cluster.yaml` |
| 只看某一步要改什么 | `kphase node repair -f cluster.yaml --diff` |
| 只重跑一个 phase | `kphase node repair -f cluster.yaml --only <phase>` |
| 替换 release（应急，无原地升级） | `bundle load` 新物料 → `kphase node repair -f cluster.yaml --allow-release-mismatch`（维护窗口） |
| 查证书到期 | `kphase cert check-expiration` |
| 续期证书 | `kphase cert renew -f cluster.yaml` |
| 查看证书内容 | `kphase cert pki show /etc/kubernetes/pki/ca.crt` |
| 给外部 etcd 签客户端证书 | `kphase cert pki issue --ca ... --ca-key ... --cn ... --profile client` |
| 备份 / 校验 / 恢复堆叠 etcd | `kphase etcd snapshot create <file>` / `kphase etcd snapshot verify <file>` / `kphase etcd snapshot restore <file>`（§6.6） |
| 节点退出集群并清理 | `kphase reset --leave` |
| 重装节点前彻底清理 | `kphase reset --purge -y` |
| 排查「本机被当成哪台节点」 | `kphase status`（看 configName/nodeName/installedNodeName 与警告） |
| 一眼看收敛/证书/unit/Node 状态 | `kphase status` |

---

## 3. `kphase init`

### 3.1 使用场景

- **第一次建立集群**：在第一台 master 上执行，创建控制面、网络与附加组件；
- **从中断的 init 继续**：生成 `clusterID` 后、第一个有副作用的 phase 前，kphase 会写入
  `<data-dir>/state/install-intent.json`；同一节点、同一份共享/控制面配置下重跑原来的 `init`
  命令即可复用原 clusterID（即使 etcd 已有数据、node.yaml 尚未写成）。身份或配置不匹配会
  明确拒绝；成功完成或本机 `reset` 后会清除该记录。续跑或 join 重试时，如果被占用的端口
  对应的 kphase 托管 unit 仍 active（上一轮启动的 etcd、apiserver、kubelet 等），预检只给
  告警；其他进程占用端口仍然失败；
- **灾难恢复重建**：本机残留旧 etcd 数据时用 `--force-init`；已有 apiserver 仍可达时用
  `--allow-existing-cluster` 明确表示要重建。

`init` **不生成任何 join 凭证**；加节点时用 `kphase token create`。它也不是日常变更入口：
已安装节点改配置应使用 `node repair`。

### 3.2 语法与前置条件

```bash
kphase init -f cluster.yaml [flags]
```

| 前置条件 | 说明 |
|---|---|
| 角色 | 必须是 `roles` 含 `master` 的主机；纯 worker 会报错 |
| 权限 | root |
| 配置 | 必须有 `cluster.yaml`（`-f` 或本机默认路径）；节点身份不能再从 flag 构造 |
| 物料 | 运行组件来自 `/usr/local/kphase/artifacts/<release>`；干净节点应先 `bundle load` |
| 端口 | `controlPlane.apiServer.port`（默认 6443）未被占用：任一 master 的 `address:<port>` 可连通即视为「已有集群」，会拒绝 init |
| etcd 数据 | 本机 `/var/lib/etcd` 有残留数据时拒绝，需 `--force-init` |
| 网络 | 不需要外网；容器镜像由 runtime phase 从物料导入（纯控制面 `[master]` 不跑 runtime） |

### 3.3 参数

| flag | 必填 | 默认值 | 作用 | 说明 |
|---|---|---|---|---|
| `-f, --config` | 否 | `/usr/local/kphase/cluster.yaml` | 集群配置 | 显式 `-f` 读不到会失败 |
| `--node` | 否 | 空 | 指定本机配置身份 | 最高优先级 |
| `--allow-address-mismatch` | 否 | false | 允许 `--node` 地址不在本机网卡 | NAT 场景 |
| `--dry-run` | 否 | false | 只打印计划 | 不写任何文件、不加锁；除计划外还逐 phase 输出只读预览（如 `preflight` 的检查结果、`control-plane` 哪些 unit 会写/会重启），便于动手前确认 |
| `--data-dir` | 否 | `/usr/local/kphase` | 数据目录 | 同时决定配置缓存/身份文件目录 |
| `--force-init` | 否 | false | 已安装节点或有残留 etcd 数据仍执行 | 仅灾难恢复；已安装节点不加该 flag 会被拒绝 |
| `--allow-existing-cluster` | 否 | false | 跳过「已有 apiserver 可达」检查 | 重建集群时使用 |

### 3.4 它做了什么

1. 解析本机身份 → 打印计划（`节点/角色/动作/执行顺序`）；
2. 生成不可变的集群身份 `clusterID`；
3. 按角色执行 phase：**在 §5.4 的 repair 表最前面加 `preflight`**（init 的
   `cluster-init` 已包含在该表内）。纯控制面 `[master]` 不安装 kubelet/containerd/CNI，
   不注册 Node；表中的 runtime/kubelet/mark-control-plane 只出现在 worker 行；
4. `cluster-init` 发布 `kube-public/cluster-info` 的静态部分、写入
   `kube-system/kphase-cluster`；**不注册引导令牌，也不上传证书包**；
5. 成功后写本机身份 `node.yaml`、配置缓存 `cluster.yaml`、`desired/` 快照，并执行
   `postInstall` 钩子（若配置了），最后提示用 `kphase token create` 签发加入凭证。

### 3.5 初始化之后：签发 join 凭证

`init` 只把集群建起来，不生成任何加入凭证。在任意一台已初始化、有 `admin.conf`
和集群 PKI 的 master 上执行：

```bash
# 只加 worker（默认；不碰 certificateKey / 证书包）
kphase token create

# 加 master / 控制面：必须显式指定 --role master
kphase token create --role master
```

| 角色 | 生成的物料 | 对集群的改动 | stdout |
|---|---|---|---|
| worker（默认） | 1 个 bootstrap token + cluster-info JWS | 只注册 token Secret | 1 段 worker join 命令（参数分行、`\` 续行） |
| master（`--role master`） | 1 个 bootstrap token + 1 个 certificateKey + cluster-info JWS | 注册 token Secret、轮换 certificateKey、刷新 `kube-system/kphase-certs` | 1 段 master join 命令（参数分行、`\` 续行） |

参数：

| flag | 默认值 | 作用 |
|---|---|---|
| `--role` | `worker` | 签发角色；master 必须显式写 `--role master` |
| `--ttl` | `2h` | bootstrap token 有效期；硬上限 24h |
| `-f, --config` | `/usr/local/kphase/cluster.yaml` | 集群配置（决定 join 命令 endpoint 与命令里的 `-f` 路径） |
| `--kubeconfig` | `/etc/kubernetes/admin.conf` | 集群级凭据；可指向其他 master |
| `--dry-run` | false | 只预演，不创建 token、不刷新证书包 |
| `--data-dir` | `/usr/local/kphase` | 数据目录（PKI、配置缓存） |

- 命令不落盘；stdout 只有标题和 join 命令块（按参数组分行、`\` 续行，可直接整段复制），
  进度与告警在 stderr；角色专属提醒与明文令牌提醒合并成一段 `warning:`；
- token 只代表角色，不绑定节点，也不再下发加密配置快照；节点身份、角色、nodeName、
  labels、taints 都来自每个节点自己的 `cluster.yaml`。join 命令总是带 `-f`；
- 节点必须先有 cluster.yaml；worker 可在 `cluster.hosts` 中省略自己，join 时用
  `--name`/`--address` 指定，或都省略时自动生成默认 worker 身份；
- bootstrap token 默认 2h 有效、硬上限 24h，同角色的多个节点可在有效期内**复用同一条**命令；
- 未过期、距离到期至少 5 分钟、角色相同且剩余有效期不超过本次 `--ttl` 的 token 才会被复用：
  不新增 token Secret，也不新增 cluster-info 键；复用会刷新该 token 的 JWS，但**不延长**其到期时间
  （输出里的 `token valid until` 不变）；
- 每次执行前会清理过期/失效 token 留在 cluster-info 的按 token 条目（清理失败只告警，不阻断签发）；
- **worker 凭证不会碰 certificateKey**，因此不会让已有的 master 命令失效；
- **master 凭证会轮换 certificateKey**，已签发的 master join 命令立即失效，已有的 worker
  命令不受影响；复用的 master token 同样会轮换 certificateKey 并刷新证书包；
- **master 命令不是 worker 命令**：master token 属于 master 引导组，带读取
  `kube-system/kphase-certs` 的权限。需要 worker 请重新执行 `kphase token create`，不要混用；
- 该命令还可用 `--ttl` 缩短有效期（旧 token 剩余时间更长时会新签一条，而不是复用它），
  `--kubeconfig` 指定其他 master 的凭据，`--dry-run` 只预演；
- `--role master` 中途失败（例如上传新证书包失败）会回滚：删除刚注册的 token、把 `kphase-certs`
  恢复成之前的证书包，不会留下「token 已生效但证书包解不开」的半成品；回滚本身失败会随错误一起报出。

join 命令里的 endpoint 取 `controlPlane.endpoint`（kube-vip 启用时通常是解析到 VIP 的入口，不要求和 `kubeVip.address` 字面相同；
未设置时取第一台 master），
统一规范成 `host:port`（`controlPlane.endpoint` 必须写全 `https://host:port`，带
`https://` 会被去掉；回退到 master 时按 `controlPlane.apiServer.port` 补齐）。endpoint 来自执行 `token create` 的 master 的本地配置；配置变更后
重新签发即可，已打印的旧命令不会自动更新。

### 3.5.1 `kphase token revoke`：撤销一个 bootstrap token

```bash
kphase token revoke <token-id> [--kubeconfig /etc/kubernetes/admin.conf] [--dry-run]
```

| 参数/flag | 必填 | 默认值 | 作用 | 说明 |
|---|---|---|---|---|
| `<token-id>` | **是** | 无 | 要撤销的令牌 | 6 位 id（如 `abcdef`），也可直接传完整令牌 `abcdef.0123456789abcdef` |
| `--kubeconfig` | 否 | `/etc/kubernetes/admin.conf` | 集群级凭据 | 需要删除 Secret 与更新 `kube-public/cluster-info` 的权限；worker 没有 admin.conf，请在 master 上执行或显式指定 |
| `--dry-run` | 否 | false | 只打印将撤销的 token | 不连接 apiserver |
| `--data-dir` | 否 | `/usr/local/kphase` | 数据目录 | |

行为：

- 删除 `kube-system/bootstrap-token-<id>` Secret——之后任何 join 都不能再通过该令牌认证；
- 清理 `kube-public/cluster-info` 里该令牌的全部按 token 键（`jws-kubeconfig-<id>`、
  `jws-cluster-id-<id>`）——
  留着它们不会让令牌重新生效（鉴权只看 Secret），但会误导排障；
- 已经用该令牌完成 TLS Bootstrap 的节点不受影响（它们的 kubelet 凭据由集群 CA 签发，与令牌无关）；
  令牌吊销只阻止**新的** join。

退出码：成功 0 并打印 `Revoked bootstrap token <id>`；令牌不存在 → `join-token: bootstrap token not found: kube-system/bootstrap-token-<id> is not in the cluster`，退出码 1（仍会顺手清理残留签名）；没有 admin kubeconfig / apiserver
不可达 → 退出码 1。Secret 已删除但 cluster-info 签名清理失败时返回非零并说明「不影响撤销」（KCM 稍后也会清理）。

```bash
# 撤销一条已打印出去、不再需要的 join 命令
kphase token revoke abcdef
```

### 3.5.2 `kphase token prune`：清理过期/失效 token 的 cluster-info 条目

```bash
kphase token prune [--kubeconfig /etc/kubernetes/admin.conf] [--dry-run]
```

`token prune` 只清理 `kube-public/cluster-info` 中按 token 区分的键
（`jws-kubeconfig-<id>`、`jws-cluster-id-<id>`），条件是：该 token 的
`kube-system/bootstrap-token-<id>` Secret 已不存在，或 Secret 里的过期时间已经过去。
静态 `kubeconfig` 与 `kphase-cluster-id` 不变；仍然有效（未过期）的 token 不会被改动。
过期 bootstrap token Secret 由 kube-controller-manager 的 token-cleaner 删除；本命令不删除 Secret。

| 参数/flag | 必填 | 默认值 | 作用 | 说明 |
|---|---|---|---|---|
| `--kubeconfig` | 否 | `/etc/kubernetes/admin.conf` | 集群级凭据 | 需要读取 Secret 与更新 `kube-public/cluster-info` 的权限 |
| `--dry-run` | 否 | false | 只打印将清理的 token | 不更新 cluster-info |
| `--data-dir` | 否 | `/usr/local/kphase` | 数据目录 | |

退出码：成功 0；没有可清理条目也返回 0 并打印提示；权限、连接或更新失败返回非零。

`kphase token create` 每次签发前也会执行同样的过期清理（清理失败只告警，不阻断签发）。
未过期、距离到期至少 5 分钟且角色相同的 token 会被 `token create` 复用，不会新增 token Secret 或 cluster-info 键；
复用会刷新该 token 的 JWS，且不延长其到期时间。master token 被复用时仍会轮换
`certificateKey` 并刷新 `kube-system/kphase-certs`（因此之前打印的 master join 命令仍会立即失效）。

### 3.6 示例

```bash
# 首次初始化（混合节点）
kphase config validate -f cluster.yaml
kphase bundle load /mnt/usb/kphase/kphase-v<release>-linux-amd64.tar.zst
kphase init -f cluster.yaml

# 先预演：确认身份、角色、phase 顺序
kphase init -f cluster.yaml --dry-run

# 初始化后签发 worker / master 凭证
kphase token create
kphase token create --role master

# 灾难恢复：确认要重建本机控制面
kphase init -f cluster.yaml --force-init --allow-existing-cluster
```

### 3.7 常见错误

| 报错 | 原因与处理 |
|---|---|
| `cluster configuration ... not found: pass -f cluster.yaml` | 默认路径没有配置；用 `-f` 指定 |
| `init 只能在 master 上执行` | 本机角色不是 master；换节点或改 `roles` |
| `本机存在 etcd 数据（/var/lib/etcd）；确认要重建时使用 --force-init` | 先确认是否误跑；确要重建加 `--force-init`，或先 `reset` |
| `检测到已有 apiserver 可达（...）：本机可能已属于运行中的集群` | 正常情况应改用 `join`；确要重建加 `--allow-existing-cluster` |
| `集群尚未初始化：缺少 kube-system/kphase-cluster` | `token create` 在尚未完成 `init` 的集群上执行；先完成初始化 |

---

## 4. `kphase join`

### 4.1 使用场景

- 新增 worker 或 master；
- 节点重装后重新加入；
- 替换故障节点（先让旧节点 `reset --leave`，新节点用新的 join 命令）。

### 4.2 语法与前置条件

```bash
# worker
kphase join [api-server-endpoint] --token <id.secret> \
  --discovery-token-ca-cert-hash sha256:<hex> -f cluster.yaml [flags]

# master / etcd：追加
kphase join ... --control-plane --certificate-key <64 位 hex>
```

| 前置条件 | 说明 |
|---|---|
| 角色匹配 | 默认 worker；master/etcd 加 `--control-plane`，且必须带 `--certificate-key`。纯 worker 传 `--control-plane`/`--certificate-key` 会被拒绝 |
| 配置 | 必须有 `cluster.yaml`（`-f` 或本机默认路径）；token 不提供配置或身份绑定 |
| CA pin | 默认必须提供 `--discovery-token-ca-cert-hash`；无法提前获取时显式加 `--discovery-token-unsafe-skip-ca-verification` |
| 有效期 | bootstrap token 默认 2h 内有效（硬上限 24h）；过期用 `kphase token create`（worker）或 `kphase token create --role master` 重新签发；遗留条目用 `kphase token prune` 清理 |
| 集群可达 | join 需要访问 master 的 apiserver 端口（默认 6443，见 `controlPlane.apiServer.port`）或 `controlPlane.endpoint`；不可达时按 `--wait` 重试 |
| 权限 | root |
| 物料 | 本机需有对应 release 的物料（`bundle load`），否则 runtime phase 无法导入镜像 |

### 4.3 参数

| flag | 必填 | 默认值 | 作用 | 说明 |
|---|---|---|---|---|
| `--token` | **是**（或 `--token-file`） | 无 | bootstrap token | `<6 位 id>.<16 位 secret>` |
| `--token-file` | 否 | 无 | 从文件读取 bootstrap token | 避免 token 出现在 argv/`/proc/<pid>/cmdline`；与 `--token` 互斥 |
| `--control-plane` | 否 | false | 以 master/control-plane 身份加入 | 必须同时给 `--certificate-key` |
| `--certificate-key` | master 必填（或 `--certificate-key-file`） | 无 | 解密 `kphase-certs` 证书包 | 64 位 hex；worker 不能带 |
| `--certificate-key-file` | 否 | 无 | 从文件读取 certificate-key | 与 `--certificate-key` 互斥 |
| `--discovery-token-ca-cert-hash` | 是（除非 skip） | 无 | CA 公钥 pin | 格式 `sha256:<hex>`，可重复 |
| `--discovery-token-unsafe-skip-ca-verification` | 否 | false | 跳过 CA pin 校验 | 不推荐；仅在无法提前获取 hash 时用 |
| `-f, --config` | 否 | `/usr/local/kphase/cluster.yaml` | 集群配置 | 每个节点必须有文件；不接受 token 提供配置 |
| `--name` | 否 | 空 | 未登记 worker 的 Host.Name | 仅用于 cluster.hosts 中没有条目的 worker |
| `--address` | 否 | 空 | 未登记 worker 的地址 | 新 worker 需要；已有 host 时不得与文件冲突 |
| `--node` | 否 | 空 | 指定本机配置身份 | 与 `--name` 同用时必须一致 |
| `--allow-address-mismatch` | 否 | false | 允许 `--node` 地址不在本机网卡 | NAT |
| `--replace-pki` | 否 | false | 允许用集群证书包覆盖本机已有且不同的 CA 私钥 | 仅用于重装/灾难恢复的 master。被替换的 CA 所签发的本机叶子证书与 kubeconfig 会随之失效：随后的 `certs`/`kubeconfig` phase 会按新 CA 重签；本机旧的 bootstrap token 等由旧 CA 背书的内容不再可信 |
| `--wait` | 否 | `30m` | 等待集群可达的最长时间 | 只重试传输层错误，身份/JWS 错误立即失败 |
| `--dry-run` | 否 | false | 只打印计划与逐 phase 只读预览 | 不取证书、不写文件、不重启 |
| `--data-dir` | 否 | `/usr/local/kphase` | 数据目录 | |

`[api-server-endpoint]` 是可选位置参数（如 `10.0.0.1` 或 `10.0.0.1:6443`）；
不传时从 `cluster.yaml` 的 master / `controlPlane.endpoint` 推导。

`join` **没有** `--kubeconfig`：加入过程中会先拿到 CA（worker）或证书包（master），
再用集群内身份完成后续 phase。

### 4.4 它做了什么

1. 解析身份、校验 join 凭证角色（`--control-plane`）；
2. `prepareJoin`：worker 匿名读取公开的 `kube-public/cluster-info`（不发送 bootstrap token），
   用 token 的 JWS 校验 CA、比较本机摘要是否与集群发布的 `sharedConfigDigest` 一致，再取回集群 CA；
   master 另比较 `masterConfigDigest`；
   master 用 `--certificate-key` 解密 `kube-system/kphase-certs` 证书包；
3. 按角色执行 phase：以 §5.4 的 repair 表为基线，最前面加 `preflight`。
   **join 不执行 `cluster-init`**（加入者不重放集群初始化），也**不会应用集群级
   `network`/`addon` 对象**：`network` phase 在 join 中只做本机网络组件的健康检查，
   kube-router/kube-proxy/CoreDNS 由首次 `init` 创建、之后只在 master 的 `node repair`
   中收敛，避免加入者用本地（可能过期的）`cluster.yaml` 覆盖集群现状；其余与 repair 相同；
   纯 worker 通过 `controlPlane.endpoint`（kube-vip VIP 或外部 LB/DNS）做 TLS Bootstrap；
4. 成功后同样写 `node.yaml`、配置缓存与 `desired/` 快照，并执行 `postInstall` 钩子。

master 加入时的 etcd 成员加入（learner → 追平 → promote）是**失败即回滚**的：`AddLearner` 之后任何
一步失败，kphase 会停掉本机 `etcd.service`、删除本次写入的 etcd 数据目录、把 learner 从集群移除；
重试时是从头重新加入，不是原地续跑。若本机数据目录已丢失但集群里仍有同名投票成员，join 会拒绝并提示
先在任一 master 上执行 `etcdctl member remove <id>`。

discovery 首跳不携带 bootstrap token：`cluster-info` 是公开信息，匿名读取后才用 token 验证 JWS/CA；
不能在校验 TLS 前发送带 `Authorization: Bearer` 的 token。`http://` 端点是硬错误（后续 token 会明文传输），
只接受 `https://`；cluster-info 里有多个 cluster 时按其 kubeconfig 的 `current-context` 选取，
没有 `current-context` 或它指向的条目不存在时直接报错。

### 4.5 示例

```bash
# 复制 token create 输出的命令；每个节点用自己那份 cluster.yaml
kphase join 10.0.0.1:6443 --token abcdef.0123456789abcdef \
  --discovery-token-ca-cert-hash sha256:... -f /usr/local/kphase/cluster.yaml

# worker 在 cluster.hosts 中省略自己：可显式给身份
kphase join 10.0.0.1:6443 --token abcdef.0123456789abcdef \
  --discovery-token-ca-cert-hash sha256:... -f /usr/local/kphase/cluster.yaml \
  --name w1 --address 10.0.0.21

# 不给 --name/--address 时，默认 worker 身份取本机 hostname 与首个候选地址

# 第二台 master 加入（必须在 cluster.hosts 中预先声明）
kphase join 10.0.0.1:6443 --token abcdef.0123456789abcdef \
  --discovery-token-ca-cert-hash sha256:... -f /usr/local/kphase/cluster.yaml \
  --control-plane --certificate-key <64 位 hex>

# 预演：只确认身份与 phase 顺序
kphase join 10.0.0.1:6443 --token abcdef.0123456789abcdef \
  --discovery-token-ca-cert-hash sha256:... --dry-run

# master 还没起来：多等 10 分钟
kphase join 10.0.0.1:6443 --token abcdef.0123456789abcdef \
  --discovery-token-ca-cert-hash sha256:... --wait 10m
```

### 4.6 常见错误

| 报错 | 原因与处理 |
|---|---|
| `加入集群需要 --token` | 没给 join 凭证；从 `kphase token create` 输出复制命令 |
| `纯 worker 不能以 master 身份加入` | 在 worker 上用了 `--control-plane`；去掉它 |
| `纯 worker 不能携带 certificateKey` | 在 worker 上用了 `--certificate-key`；去掉它 |
| `master/etcd 加入需要 --control-plane 与 --certificate-key` | master 漏了 `--control-plane` 或 `--certificate-key` |
| `必须提供 --discovery-token-ca-cert-hash` | 没给 CA pin；从 `kphase token create` 输出复制，或显式 `--discovery-token-unsafe-skip-ca-verification` |
| `等待集群加入应答超时` | master/apiserver 不可达或未就绪；检查 `--wait`、端口、`controlPlane.endpoint` |
| `引导令牌无效` | token 抄错/损坏；重新签发 |
| `cluster.yaml 的共享字段与集群发布值不一致` | 本机共享字段与集群 `sharedConfigDigest` 不一致；先在 master 上统一并 repair 发布，再同步本机 cluster.yaml |
| `CA 私钥冲突: ... 已存在且与集群 CA 不同` | 本机残留旧 PKI；确认要重建本机 PKI 时加 `--replace-pki`，否则先 `reset`。替换后本机叶子证书与 kubeconfig 会在后续 phase 按新 CA 重签 |
| `refusing to join via plaintext http:// endpoint ...` | join 的 endpoint 写成了 `http://`；改成 `https://host:port` 或只写 `host:port` |
| `本机 etcd 数据目录 ... 不存在，但集群里仍有同名投票成员 ...：请先在任一 master 上执行 etcdctl member remove ...` | 重装 master 时旧成员仍在集群里；先按提示移除旧成员，再重新 join |
| `join 失败（...），开始回滚 learner ...` | master 加入 etcd 失败后已自动回滚（停 etcd、删数据目录、移除 learner）；修复原因后重新执行同一条 join 命令即可 |

---

## 5. `kphase node repair`

### 5.1 使用场景

- **应用 `cluster.yaml` 变更**：改节点标签/污点、kubelet 参数、控制面参数、网络参数、
  镜像仓库、CoreDNS 等，都用它幂等重跑；
- **安装中途失败后恢复**：同一个命令从断点继续，已完成的 phase 会被 `Check` 跳过；
- **只推某一个 phase**：改动面很小时用 `--only`，避免整表重跑；
- **只看差异不动手**：用 `--diff` 先确认会改哪些文件。

它不是 `init`/`join` 的替代：未安装节点（没有 `node.yaml`）会被拒绝。

### 5.2 语法与前置条件

```bash
kphase node repair -f cluster.yaml [flags]
```

| 前置条件 | 说明 |
|---|---|
| 已安装 | 必须有 `/usr/local/kphase/node.yaml`（`init`/`join` 写入） |
| 配置 | `cluster.yaml` 必须存在且可加载 |
| 权限 | root；master 上的集群级 phase 需要 admin 凭据 |
| 角色 | 按本机角色执行对应 phase 表；worker 上没有 `etcd`，只有 master 运行 `control-plane-vip` |

### 5.3 参数

| flag | 必填 | 默认值 | 作用 | 说明 |
|---|---|---|---|---|
| `-f, --config` | 否 | `/usr/local/kphase/cluster.yaml` | 集群配置 | 日常修复通常显式给 `-f` |
| `--node` | 否 | 空 | 指定本机配置身份 | 与已安装身份不一致会拒绝，除非 `--rebind-identity` |
| `--only` | 否 | 空 | 只执行指定 phase | 逗号分隔/可重复；只能选**本机计划内且 `Applies` 为真**的 phase；顺序按计划而不是命令行；至少一个；不执行 `postInstall` 钩子，也不更新 node.yaml、desired 快照与 cluster.yaml 缓存 |
| `--masters` | 否 | 空 | 显式更新 master 列表 | `name=address`，可重复；只增/改 master，不删除；用于更新本机配置中的 master 条目 |
| `--diff` | 否 | false | 只读比较期望状态与磁盘 | 打印缺失/内容/权限差异，Secret 只报状态不打印内容；不做任何写入；**不能与 `--only` 同用**，也**不能与 `--dry-run` 同用**（`--diff` 本身只读，同用直接报错 `--diff is already read-only and writes nothing; do not combine it with --dry-run`） |
| `--rebind-identity` | 否 | false | 允许 `--node`/NodeName 改写本机已有身份 | 仅用于节点改名迁移（§5.7）；改名会留下旧 Node 对象与旧证书，需要人工 `kubectl delete node <旧名>` |
| `--allow-release-mismatch` | 否 | false | 允许用不同 release 的 kphase 修复已安装节点 | 默认拒绝，避免半改节点；kphase 不提供原地升级，这个 flag 只用于排障或一次性替换（§5.10） |
| `--exit-code` | 否 | false | `--diff` 发现差异时返回非 0 | 只能与 `--diff` 同用 |
| `--timeout` | 否 | `0`（不限制） | 整轮修复的最长时长 | 超时后当前 phase 中断并返回错误；phase 内部超时仍生效 |
| `--kubeconfig` | 否 | `/etc/kubernetes/admin.conf` | 集群级 phase 的凭据 | master 上默认即可；worker 上集群级对象由 master 维护 |
| `--api-server-endpoint` | 否 | 空 | 覆盖 kubeconfig 里的 apiserver 地址 | worker 的 `kubelet.conf` 默认指向 `controlPlane.endpoint`（kube-vip VIP/外部 LB）； VIP 或入口故障时用它直连一台 master（`host:port`），先恢复 API 再修入口 |
| `--dry-run` | 否 | false | 只打印计划与逐 phase 只读预览 | 不写文件、不重启 |
| `--data-dir` | 否 | `/usr/local/kphase` | 数据目录 | |

### 5.4 执行哪些 phase

`node repair` 的 phase 表按角色固定（顺序即依赖）：

| 角色 | phase 顺序 |
|---|---|
| `[master]`（纯控制面） | `host-init` → `certs` → `kubeconfig` → `etcd` → `etcd-health` → `control-plane` → `cluster-init` → `control-plane-vip` → `serving-csr` → `network` → `addon` |
| `[master, worker]` | `host-init` → `runtime` → `certs` → `kubeconfig` → `etcd` → `etcd-health` → `control-plane` → `cluster-init` → `control-plane-vip` → `kubelet` → `mark-control-plane` → `network` → `addon` |
| `[worker]` | `host-init` → `runtime` → `kubeconfig` → `kubelet` → `mark-control-plane` → `network` |

与 `init`/`join` 的关系：init 与 join 都在本表前加 `preflight`；join 不执行
`cluster-init`，也不会应用 `network`/`addon` 的集群级对象（`network` 在 join 中只检查
本机网络组件健康），其余相同。三者都不生成 join 材料（由 `kphase token create` 负责），
已完成的 phase 由 `Check` 跳过。

phase 含义（也用于 `--only` 取值）：

| phase | 作用 |
|---|---|
| `host-init` | 内核模块、sysctl 等主机基线 |
| `runtime` | 托管 containerd（二进制、unit、config.toml、certs.d）与 CNI 插件 |
| `certs` | PKI 生成/按配置重签、证书轮转 |
| `kubeconfig` | `/etc/kubernetes/*.conf` |
| `etcd` / `etcd-health` | 本地 etcd 配置、成员与健康检查（仅本地 etcd） |
| `control-plane` | apiserver/kcm/scheduler 的 systemd unit 渲染、安装与重启（不是静态 Pod） |
| `cluster-init` | 引导 RBAC、`cluster-info`、集群状态 ConfigMap（repair 不碰令牌与证书包） |
| `control-plane-vip` | kube-vip 控制面 VIP：安装二进制、渲染配置与 unit、启动/重启并等待 VIP 的 `/readyz` 可达；`controlPlane.kubeVip.enabled=false` 时停止、禁用并清理 |
| `kubelet` | kubelet 配置与 unit（在控制面之后、CNI 之前） |
| `serving-csr` | 纯控制面 master 审批集群积压的 kubelet serving CSR（校验逻辑与 kubelet phase 相同，不需要本机 kubelet） |
| `mark-control-plane` | 把 `hosts[].labels` / `taints` 写到 Node（只增改，不删除配置里已移除的项） |
| `network` | kube-router / kube-proxy 集群对象（CNI 配置由插件自己维护） |
| `addon` | CoreDNS（apply-only：不等待 Deployment 就绪，运行状态交给运维/`status` 观察） |

### 5.5 `--only` 的规则

```bash
# 多选：逗号分隔或重复给出，实际顺序仍按计划
kphase node repair -f cluster.yaml --only runtime --only kubelet

# 只重签证书（SAN 已定稿，其余阶段已收敛时）
kphase node repair -f cluster.yaml --only certs
```

- 只接受**本机计划内**的 phase；非法名称会报错并列出本机可用的 phase；
- 顺序由计划决定，命令行顺序不生效（存在依赖，例如稳定 API 入口必须先于 worker 的 `kubelet` 启动）；
- 修改 `controlPlane.endpoint` / `kubeVip` 时**不要**只跑 `control-plane-vip`：必须在所有 master 和 worker 上
  执行完整 `node repair`，覆盖 `certs`、`kubeconfig`、`cluster-init`、`control-plane-vip` 与各节点 `kubelet`；
- `init`/`join` 不支持 `--only`；`--only` 不能与 `--rebind-identity` 同用；
- 带 `--only` 时不会执行 `postInstall` 钩子（局部修复不应触发业务动作），也不提交
  node.yaml 的 release/节点身份；下一次完整 repair 仍会看到旧的已安装 release；

### 5.6 `--diff` 的语义

```bash
kphase node repair -f cluster.yaml --diff
```

- 只渲染本机期望状态并与磁盘比较：缺失、内容不同、权限不同；
- Secret 类内容只报告状态，不打印明文；
- 不做任何写入，不重启组件；
- 需要已安装节点（同样是 `node repair` 的前置条件）；
- 与 `--only` 互斥：`--diff` 永远比较整机受管文件；与 `--dry-run` 同用直接报错（它本身就是只读的）。

漂移判据：`desired/files/checksums.json` 记录每个受管文件的 sha256，`--diff` 与 `status` 逐文件比对；
受管文件被替换成软链（或目录、FIFO 等非常规文件）一律视为漂移，哪怕软链指向的内容恰好相同——
修复时原子写入的 `rename` 替换的是软链本身，不会写穿到它指向的文件。
例外：etcd 数据目录已初始化（`member/snap/db` 存在）后，etcd 不再读取 `--initial-cluster` /
`--initial-cluster-state`，这两个 flag 的差异不算漂移（与 etcd phase 的 Check 同一判据）；
否则多 master 或扩容后 `--diff` 会声称要改写 `etcd.service`，而 `node repair` 实际会跳过它。

### 5.7 节点改名（`--rebind-identity`）

```bash
# cluster.yaml 中把 hosts[].name 从 w1 改成 worker-a 后
kphase node repair -f cluster.yaml --node worker-a --rebind-identity
```

不加 `--rebind-identity` 而 `--node` 与 `node.yaml` 记录不一致时会被拒绝，避免误改身份。

### 5.8 示例

```bash
# 1) 先看会改什么
kphase node repair -f cluster.yaml --diff

# 2) 再应用（幂等，可重复执行）
kphase node repair -f cluster.yaml

# 3) 只修运行时（例如换了 containerd 镜像仓库配置）
kphase node repair -f cluster.yaml --only runtime

# 4) 限制整轮时长，避免卡在等待循环
kphase node repair -f cluster.yaml --timeout 30m
```

### 5.9 注意

- 集群级对象（kube-router、kube-proxy、CoreDNS）由首次 `init` 创建，之后由 **master** 上的
  `repair` 收敛；join 不会用加入者本地的 `cluster.yaml` 重写它们，worker 上这些 phase 会跳过
  集群对象；
- master 不可达时，本机 phase 会先执行完，随后在集群级 phase 失败并给出客户端错误
  （不会假装成功）；
- 修复会先比较内容，只有真的不同才写文件/重启；清理生成文件里的注释这类一次性变更，
  只会在第一次修复时触发重启。例外是 `--allow-release-mismatch` 的跨 release 修复：二进制随
  release 变了，即使配置未变也会重启 etcd/控制面/kubelet/containerd（§5.10）；
- `host-init` 只重跑未通过校验的步骤（文件比内容、目录比权限、sysctl 比当前值、模块看
  `/sys/module`、钩子比 journal 里的命令摘要），已就位的步骤不会重复执行；三类钩子的触发条件见
  `cluster-config.md` §2.2；
- 审批 `kubernetes.io/kubelet-serving` CSR 由 master 负责：混合节点（`[master, worker]`）在
  `kubelet` phase 中审批本机及集群里其它节点积压的 CSR；纯控制面 master 由 `serving-csr`
  phase 审批全集群积压的 CSR，不需要本机 kubelet。两种路径复用同一套校验：
  请求者 `system:node:<name>` 与 CSR 的 CN/O 一致；**Node 对象必须存在**；
  DNS SAN 只能是 localhost、节点名或 Node 上报的 Hostname/InternalDNS/ExternalDNS，不能是
  wildcard、任意子域或 Kubernetes Service 名；IP SAN 属于 Node 地址/podCIDR 且不能落在 ServiceCIDR 内。
  worker 没有审批权限：worker 的 join 会打印一条提示，并把该 phase
  在本地视为完成（审批是 master 的外部动作）；新加入 worker 的 `kubectl logs/exec` 在任一 master
  执行过一次 `node repair`（纯 master 也可用 `--only serving-csr`）或人工
  `kubectl certificate approve` 之前会被 apiserver 拒绝；
- 运行时的 CRI socket（`unix:///run/containerd/containerd.sock`）与 unit
  （`containerd.service`）是固定值：kphase 只管理托管的 containerd。

---

## 5.10 版本变更：没有原地升级命令

kphase 按 appliance 模式管理版本：**换 Kubernetes minor/major 一律新建集群后迁移工作负载**，
同一 minor 也不提供一键 patch 升级（原 `node upgrade` 已删除）。版本替换只有应急路径：

1. 用新二进制 `bundle load` 目标 release 的归档；
2. 在目标节点执行 `kphase node repair -f cluster.yaml --allow-release-mismatch`；
3. 该 flag 是显式逃生口：跨 release 的配置/物料契约可能不同，失败时用旧 release 的二进制
   重新 `node repair` 回退。

`--allow-release-mismatch` 会按“二进制变了”重启 etcd/控制面/kubelet/containerd（与旧升级路径
相同的重启判定），但**不 drain、不检查 worker 与控制面的版本先后**；生产变更请安排维护窗口。

---

## 6. `kphase cert` 与 `kphase etcd snapshot`

### 6.1 cert 的子命令

| 子命令 | 用途 | 改文件 | 需要 root | 需要集群 |
|---|---|---|---|---|
| `check-expiration` | 扫描本机证书，报告剩余有效期 | 否 | 通常需要（读 PKI） | 否 |
| `renew` | 重签本机叶子证书并重启组件 | 是 | 是 | 可选（缺配置走应急路径） |
| `timer` | 安装/移除证书续期 systemd timer（§6.5） | 是（unit 文件） | 是 | 否 |
| `pki` | 离线 PKI 子组：`issue` 签发、`show` 查看（§7） | 视子命令 | 否 | 否 |

### 6.2 `cert check-expiration`

```bash
kphase cert check-expiration [flags]
```

| flag | 必填 | 默认值 | 作用 | 说明 |
|---|---|---|---|---|
| `--warn-before` | 否 | 30 天 | 告警窗口 | 接受 Go duration（`720h`）或天数（`30d`）；非法/非正数报错 |
| `--fail-on-warn` | 否 | false | 进入告警窗口也返回非零 | 用于 cron/监控；已过期/无法解析/不一致会非零 |
| `--output` | 否 | `table` | `table\|json\|yaml` | JSON 是证书状态数组 |
| `--data-dir` | 否 | `/usr/local/kphase` | 数据目录 | |

扫描范围与判定：

- `/etc/kubernetes/pki/*.crt`、`/etc/kubernetes/pki/etcd/*.crt`、`/etc/kubernetes/*.conf` 引用的证书；
- 结果按「证书身份（路径 + 指纹）」聚合，同一张 CA 被多个 kubeconfig 引用只出一行，
  `USED BY` 列给出引用数量；
- kubeconfig 引用与 kphase 期望不一致（路径不对、内嵌证书不同、集群 CA 不同）会单独成行并标
  `mismatch`，表格下方给出原因；
- 表格列：`SOURCE`、`PATH`、`CN`、`NOT AFTER`、`REMAINING`、`STATUS`、`USED BY`。

```bash
# 人工巡检
kphase cert check-expiration

# 监控：进入 30 天窗口就告警；放宽到 45 天
kphase cert check-expiration --fail-on-warn --warn-before 45d

# 机器可读
kphase cert check-expiration --output json | jq '.[] | select(.expired)'
```

### 6.3 `cert renew`

```bash
kphase cert renew -f cluster.yaml [flags]
```

| flag | 必填 | 默认值 | 作用 | 说明 |
|---|---|---|---|---|
| `--cert` | 否 | 空（全部） | 只续期指定证书 | 可重复/逗号分隔；取值是 catalogue ID、证书文件名或去掉 `.crt` 的名字；**只缩小范围，不改变有效期判定**（窗口外仍会跳过，需要强制时加 `--all`）；点名但本机不存在会失败 |
| `--all` | 否 | false | 重签全部证书 | 默认只重签 30 天内到期或已过期的；与 `--cert` 同用表示「强制重签点名的证书」 |
| `--validity` | 否 | `controlPlane.pki.certValidity`（缺配置时 365 天） | 重签后的有效期 | Go duration（`8760h`）或天数（`365d`）；超过 CA 剩余有效期时自动钳制到 CA 到期时间并打印告警，CA 本身已过期仍是硬错误 |
| `-y, --assume-yes` | 否 | false | 跳过确认 | 只影响确认，不改变续期范围 |
| `--dry-run` | 否 | false | 只报告将续期的证书 | 不写文件、不重启；仍会校验 CA 指纹 |
| `-f, --config` | 否 | `/usr/local/kphase/cluster.yaml` | 集群配置 | 提供 `controlPlane.pki.certValidity` 与角色判断；读不到时**警告后按默认值继续**（应急路径） |
| `--output` | 否 | `table` | `table\|json\|yaml` | JSON 报告含 `results`/`renewed`/`skipped`/`failed`/`restarted` |
| `--data-dir` | 否 | `/usr/local/kphase` | 数据目录 | |

可用 `--cert` 取值：

```text
apiserver  apiserver-kubelet-client  apiserver-etcd-client  front-proxy-client
controller-manager  scheduler  admin  super-admin  kube-vip  kubelet-client
etcd-server  etcd-peer  etcd-kphase-client
```

行为要点：

- **只能在持有 CA 私钥的 master 上执行**（有 `cluster.yaml` 时会校验角色）；worker 的客户端证书
  由 TLS Bootstrap 自动轮换，不在此处理；
- 默认只处理进入续期窗口（30 天）或已过期的证书；`--all` 强制全部重签，
  `--cert` 只缩小范围（`--cert` 与 `--all` 同用才强制重签点名的那几张）；
- 重签保留原证书的 Subject、SAN 与 EKU；CA 与 ServiceAccount 密钥**不变**
  （续期前后会校验 CA 指纹，变化即报错）；
- 有效期取 `--validity`，未给出时取 `controlPlane.pki.certValidity`（缺配置时 365 天）；超过 CA 剩余有效期时
  钳制到 CA 到期时间并告警，避免签出一张比签发者更长寿的证书；CA 已过期则直接报错；
- 证书与私钥成组原子落盘：不会出现「新证书 + 旧私钥」的半成品被组件读到；
- 续期后按证书影响滚动重启组件：systemd 组件用 `systemctl restart` 并等待有健康端点的
  组件恢复（最长 90s）；kube-vip 续期后也会被重启以加载新的客户端证书；
- kubeconfig 引用证书文件而不是内嵌，因此续期不需要重写 kubeconfig；
- `--dry-run` 可以放进 cron 做预演；非交互环境执行真实续期必须显式加 `-y`。

```bash
# 1) 预演
kphase cert renew -f cluster.yaml --dry-run

# 2) 只续期 apiserver 与 etcd-server
kphase cert renew -f cluster.yaml --cert apiserver,etcd-server -y

# 3) 全部重签（例如有效期策略变化后）
kphase cert renew -f cluster.yaml --all
```

常见错误：

| 报错 | 原因与处理 |
|---|---|
| `no CA private key on this host (... does not exist); cannot renew` | 在 worker 上执行了；到 master 上执行 |
| `cert renew can only run on a master (it needs the CA private key)` | 同上；或本机在配置里不是 master |
| `unknown certificate "..."; use --cert with a catalogue ID or certificate file name` | 拼写错误；用上文列表中的 ID |
| `CA "..." 已于 ... 过期` | 签发用的 CA 已过期，无法再签叶子证书；kphase 不支持 CA 轮换，边界处理：新建集群或人工接管 PKI |
| `warning: 证书 ... 请求有效期至 ...，超过 CA ... 的到期时间 ...：有效期已钳制到 CA 到期时间` | `--validity` 超过 CA 剩余期限，实际有效期被缩短到 CA 到期时间；属告警不是失败，但意味着该 CA 下的所有证书最迟到那时都要重新处理 |
| 组件重启后 90s 未就绪 | 看该组件日志；证书已写入，可手工重启后继续 |

修改 `controlPlane.certSANs` / `controlPlane.endpoint` 后**不要**用 `cert renew`（它保留原 SAN），
应执行 `node repair`，由 master 的 `certs` phase 按新配置重签。

### 6.4 证书查看已移到 `cert pki show`

原来的 `kphase cert show` 改为 `kphase cert pki show`，契约见 §7.3。

---

### 6.5 `kphase cert timer`

可选地安装 systemd timer，每天执行一次 `kphase cert renew`；它不是常驻守护进程，
续期逻辑仍是同一条命令。

```bash
kphase cert timer install    # 仅 master；写入 service/timer 并 enable --now
kphase cert timer install --dry-run
kphase cert timer remove     # 停止/禁用并删除 unit
```

- 只允许已安装的 master（worker 没有 CA 私钥）；`install`/`remove` 都受 root 守卫；
- service 的 `ExecStart` 使用当前 kphase 可执行文件、`-f` 指定的 cluster.yaml，并**透传 `--data-dir`**：
  自定义数据目录的节点上 timer 也能找到 `node.yaml` 与 PKI；参数默认写成无外层双引号的 token
  （`$`→`$$`、`%`→`%%`，引号与反斜杠按 systemd 规则转义），路径含空白时才会用双引号包住，
  不会被 systemd 展开；
- timer 时间 `03:17`，随机延迟最多 30 分钟，`Persistent=true`；
- 续期失败会保留待重启标记，下次 timer 或人工 `cert renew` 重试；
- 安装/移除需要 root 与 systemd；`kphase status` 会显示该 timer 的 active/enabled/result/nextRun，`status --check` 在 `kphase-cert-renew.service` 上次 `Result=failed` 时返回非 0；
- `remove` 是幂等的：unit 文件本来就不存在时只记一条信息；但 unit **已安装却停不掉/禁不掉**时返回非零——
  此时不要手工删 unit 文件，先看 `systemctl status kphase-cert-renew.timer`；
- 更换 kphase 二进制、配置路径或 `--data-dir` 后，请重跑一次 `cert timer install`，unit 会用当前参数重写。

### 6.6 `kphase etcd snapshot`

堆叠 etcd（`controlPlane.etcd` 未配置 `external`）的备份与恢复；external etcd 请用它自己的备份机制。
完整的风险说明、多成员恢复流程与排障见 [`etcd-backup.md`](etcd-backup.md)，这里只列命令契约。

```bash
kphase etcd snapshot create <file>       # 在堆叠 etcd 的 master 上创建快照（root）
kphase etcd snapshot verify <file>       # 只读校验快照（任意机器，不需要 root）
kphase etcd snapshot restore <file>      # 用快照恢复本机堆叠 etcd（root，默认要求确认）
```

| 子命令 | 做什么 | 改本机 | 写锁 |
|---|---|---|---|
| `create` | 通过 `127.0.0.1:2379` 流式拉取快照 → `etcdutl` 校验 → 写出 `<file>.meta.json`（clusterID、成员、revision、hash） | 写快照文件 | 持有 |
| `verify` | `etcdutl snapshot status`（bolt 完整性 + crc32）、可选的 `snapshot verify`、与 `.meta.json` 比对 sha256/size/hash/revision | 否 | 不持有 |
| `restore` | 停 apiserver → 停 etcd → 旧数据目录改名为 `<dataDir>.pre-restore-<ts>` → `etcdutl snapshot restore` → 启动 etcd 等 `/health` → 启动 apiserver 等 `/readyz` | 是 | 持有 |

| flag | `create` | `verify` | `restore` | 说明 |
|---|---|---|---|---|
| `<file>` | **是** | **是** | **是** | 快照文件；`create` 不覆盖已有同名文件 |
| `-f, --config` | ✓ | — | ✓ | 堆叠 etcd 判定、成员列表、apiserver 端口；默认本机缓存 `cluster.yaml` |
| `--data-dir` | ✓ | ✓ | ✓ | 定位 `node.yaml`（clusterID、成员名）与写锁 |
| `-y, --assume-yes` | — | — | ✓ | 跳过恢复确认 |
| `--force` | — | — | ✓ | 跳过 clusterID 校验；允许多成员恢复的前置许可（还须 `--cluster-quiesced`，见下） |
| `--cluster-quiesced` | — | — | ✓ | 确认已停止所有 master 的 kube-apiserver；多成员恢复的额外必填确认 |
| `--dry-run` | ✓ | — | ✓ | 只打印将连接的 endpoint/证书或将执行的步骤，不连接 etcd、不改本机，也不加锁 |
| `--output` | ✓ | ✓ | ✓ | `table\|json\|yaml`；`verify --output json` 原样透出 etcdutl 字段并附 kphase 摘要 |

前置条件与流程要点：

- `create`/`restore` 必须在**堆叠 etcd 的 master 本机**执行（root 守卫；external etcd 直接拒绝）；
  `etcdutl` 由 `bundle load` 随 BOM 的 etcd 组件安装到 `/usr/local/bin`，`create` 还需要
  `/etc/kubernetes/pki/etcd/kphase-client.{crt,key}`；
- `restore` 在动本机之前检查：快照通过 `verify`、`.meta.json` 的 clusterID 等于本机 `node.yaml` 的
  clusterID（`--force` 跳过）、配置里只有一个 master（多成员需 `--force --cluster-quiesced`）；
- **多成员集群**：先停止**全部** master 的 kube-apiserver 并确认没有写入流量，再把同一份快照
  （`verify` 的 sha256 一致）复制到每个 master，依次执行
  `restore <file> --force --cluster-quiesced`。本命令只停本机 apiserver，无法阻止其它成员继续
  接收写入；没有 `--cluster-quiesced` 会直接拒绝。多成员恢复期间也**不会**自动启动
  kube-apiserver（避免恢复出的成员重新形成 quorum 后接收写入），全部成员恢复后再逐台手工启动；
- 风险：快照之后创建的对象会丢失（Node 会由 kubelet 重新注册，其他对象需重新应用）；启用
  encryption-at-rest 时 `/etc/kubernetes/encryption/config.yaml` 必须与快照时一致，否则 Secret 无法解密；
  恢复不触碰 `/etc/kubernetes/pki`，节点不需要重新 join——这也是拒绝外集群快照的原因；
- 与 `reset` 的 PKI 备份是两回事：`<data-dir>/backup/<ts>/pki` 只保住「身份」（CA/私钥），
  etcd 快照保住「数据」；在新机器上完整重建集群需要两者同时具备（见 `etcd-backup.md` §6）；
- 失败回滚：etcd 健康之前的任何失败都会自动回滚到旧数据目录，旧目录只改名
  （`<dataDir>.pre-restore-<ts>`）不删除；单成员会重新启动 apiserver，多成员模式则保持
  apiserver 停止，避免重新形成 quorum 后接收写入；etcd 已恢复而 apiserver 未就绪时不回滚，排障即可。

```bash
kphase etcd snapshot create /mnt/usb/etcd-$(date +%Y%m%d).db     # 日常备份
kphase etcd snapshot verify /mnt/usb/etcd-20261204.db             # 恢复前先校验
kphase etcd snapshot restore /mnt/usb/etcd-20261204.db --dry-run  # 先看会做什么
sudo kphase etcd snapshot restore /mnt/usb/etcd-20261204.db -y    # 单成员集群恢复
```

---

## 7. `kphase cert pki`

`cert pki` 子组包含 `issue`（离线签发）与 `show`（只读查看）两个子命令。

### 7.1 使用场景

- 给外部 etcd、监控、测试环境签发客户端/服务端证书；
- 用企业 CA 或集群 CA 手工补一张证书；
- 需要可复现的离线签发，不经过 apiserver。

它**不**创建 CA、**不**写 `/etc/kubernetes`、**不**管理集群 PKI；集群证书仍由
`certs` phase 与 `cert renew` 管理。

### 7.2 参数

```bash
kphase cert pki issue --ca <ca.crt> --ca-key <ca.key> --cn <name> [flags]
```

| flag | 必填 | 默认值 | 作用 | 说明 |
|---|---|---|---|---|
| `--ca` | **是** | 无 | CA 证书路径 | 与 `--ca-key` 必须成对 |
| `--ca-key` | **是** | 无 | CA 私钥路径 | |
| `--cn` | **是** | 无 | 证书 CN | 同时作为输出文件基名 `<cn>.crt` / `<cn>.key`；不能含 `/`、`\` |
| `--profile` | 否 | `server` | 用途 `server\|client\|peer` | `server`=ServerAuth，`client`=ClientAuth，`peer`=两者兼有 |
| `--san` | 条件 | 空 | SAN，DNS 或 IP | `server`/`peer` 至少一个；`client` 可省略；不支持 URI/Email（`uri:`/`email:` 会报错） |
| `--organization` | 否 | 空 | 证书 O | 可重复 |
| `--days` | 否 | `365` | 有效期天数 | 自动钳制到 CA 到期时间；CA 已过期直接报错 |
| `--out-dir` | 否 | `.` | 输出目录 | 以 0700 创建 |
| `--output` | 否 | `table` | `table\|json\|yaml` | JSON 含 `certPath`/`keyPath`/`notAfter`/`fingerprint` |

约束：

- **拒绝覆盖**已有证书/私钥（存在即报错，需先移走或改 `--cn`/`--out-dir`）；
- 私钥文件权限 0600，证书 0644。

```bash
# 外部 etcd 客户端证书
kphase cert pki issue \
  --ca /etc/kubernetes/pki/etcd/ca.crt \
  --ca-key /etc/kubernetes/pki/etcd/ca.key \
  --cn kphase-etcd-client --profile client --days 365

# Ingress/API 服务端证书
kphase cert pki issue \
  --ca ca.crt --ca-key ca.key \
  --cn api.example.com --profile server \
  --san api.example.com --san 10.0.0.10 --days 825 \
  --out-dir ./certs
```

### 7.3 `kphase cert pki show`

```bash
kphase cert pki show <cert.pem> [cert.pem ...] [--output table|json|yaml]
```

- 至少一个参数；同一文件里的证书链会全部展开；
- 只读，不读私钥、不改文件；
- 输出 Subject、Issuer、自签标记、序列号、有效期、CA/路径长度、KeyUsage/EKU、
  DNS/IP/URI/Email SAN、签名算法、公钥算法、SHA256 指纹。

```bash
kphase cert pki show /etc/kubernetes/pki/ca.crt
kphase cert pki show /etc/kubernetes/pki/apiserver.crt --output json | jq '.[0].dnsNames'
```


---

## 8. `kphase bundle`

物料生命周期：

```text
bundle pack（构建机，造包 + .sha256）
   → 拷贝到目标机
   → bundle load <archive> --check（可选但推荐，只校验不导入）
   → bundle load <archive>（导入 /usr/local/kphase/artifacts/<release>）
   → init / join / node repair 使用物料
```

`bundle pack` 在构建机上生成归档，`load`/`init`/`join` 消费它。

物料里的组件版本、下载地址与镜像引用由 BOM 决定；如何在版本/URL 上做定制见 [`offline-artifact.md`](offline-artifact.md) §5。

### 8.1 `bundle pack`

按 BOM 获取组件物料并写出可直接 `load` 的归档（唯一造包入口）。

| flag | 必填 | 默认值 | 作用 | 说明 |
|---|---|---|---|---|
| `--arch` | 否 | `linux/amd64` | 目标架构 | 一次一个；接受 `amd64` 或 `linux/amd64`；必须在 BOM 的 arch 列表内 |
| `--images` | 否 | false | 生成含 OCI 镜像的完整包 | 默认是轻量包（只有组件二进制） |
| `--fetch-images` | 否 | true | 缺镜像时联网拉取 | 只能配合 `--images`；`--fetch-images=false` 只用本地镜像缓存 |
| `--offline` | 否 | false | 只用本地缓存，缺失即报错 | 与 `--refresh` 冲突；离线模式下不会拉取镜像 |
| `--refresh` | 否 | false | 忽略已有组件缓存重新下载 | 镜像仍按 OCI layout 判断 |
| `--created` | 否 | 空 | 覆盖归档创建时间（RFC3339） | 用于可复现构建；未设置时读 `SOURCE_DATE_EPOCH`（Unix 秒），否则用当前时间 |
| `--cache-dir` | 否 | 用户缓存目录下的 `kphase/pack` | 下载缓存根目录 | 实际按 `<cache-dir>/<release>/` 隔离 |
| `--out-dir` | 否 | `dist` | 归档输出目录 | 只放最终归档与 `.sha256`；不能与缓存目录互相包含 |
| `--bom` | 否 | 内置 BOM | 替换组件列表与获取 URL | 自定义发行版/测试 |
| `--allow-insecure-download` | 否 | false | 允许组件 source 使用明文 `http` | 默认只允许 `https`（回环地址的 `http` 例外，供本机镜像站/测试）；会打印告警：链路上任何一跳都能替换二进制 |
| `-f, --config` | 否 | 默认路径 | 版本/镜像覆盖 | 没有配置时警告并按内嵌 BOM 打包；显式给 `-f` 读不到会失败 |
| `--dry-run` | 否 | false | 打印将使用的组件/镜像与输出路径 | 不联网、不写盘（本命令的 `--dry-run` 是本地 flag，语义相同） |
| `--output` | 否 | `table` | `table\|json\|yaml` | JSON 含 `archive`/`sha256`/`size` |
| `--data-dir` | 否 | `/usr/local/kphase` | 数据目录 | |

产物命名：

```text
kphase-<release>-linux-<arch>.tar.zst          # 完整包（含镜像）
kphase-<release>-linux-<arch>-lite.tar.zst     # 轻量包（--images 未开）
```

下载与缓存的安全规则：

- **来源协议**：BOM 里组件 `source` 只允许 `https`；`http` 仅对回环地址（`127.0.0.1`/`localhost`/`::1`）放行。
  内网明文镜像站必须显式 `--allow-insecure-download`；
- **重定向**：最多 5 跳，拒绝 `https → http` 降级，非 200 一律报错；
- **大小**：单个组件最大 4 GiB；
- **下载进度**：交互终端中约每秒在**同一行**原地刷新进度条（百分比、已下载/总量、平均速度、
  预计剩余）；非终端不刷进度条，完成后只落一条摘要。`--output json|yaml` 时进度走 stderr，
  不污染机器可读输出；
- **来源形态**：只支持单个可执行文件、`.tar`、`.tar.gz`/`.tgz`；`.tar.xz`/`.txz`/`.tar.zst`/`.tar.bz2`/`.zip`
  会被明确拒绝（以前会被当成单文件整包塞进物料）——请改 BOM 用支持的格式，或解开后以单文件提供；
- **共享来源**：多个组件指向同一个归档（内置 BOM 的 k8s 组件共用
  `kubernetes-server-linux-<arch>.tar.gz`）时只下载、只解压一次；缓存位于
  `<cache-dir>/<release>/_sources/<arch>/...`，而不是每个组件一份；
- **缓存命中也校验**：缓存文件必须是普通文件、非空；单文件必须是对目标架构的可执行文件（ELF/Mach-O 头），
  归档必须能读出 tar 头。不合格（半截文件、镜像站返回的 HTML 错误页、错架构）视为未命中重新下载；
  `--offline` 下缓存损坏直接报错，不会继续打包；
- **打出的二进制做架构检查**：每个放进物料的二进制都要过 `CheckExecutable`，错的架构在造包时就拦住，
  不会等到安装阶段才发现；
- **镜像裁剪**：`--images` 下按 BOM 裁剪镜像清单，缺失的 OCI layout 要么联网拉取（`--fetch-images`），
  要么 `--offline`/`--fetch-images=false` 时直接报错，不会打出缺镜像的归档。

```bash
kphase bundle pack                                   # 轻量包
kphase bundle pack --images                          # 完整包
kphase bundle pack --images --fetch-images=false     # 只用本地镜像缓存
kphase bundle pack --arch linux/arm64
kphase bundle pack -f cluster.yaml --images --out-dir /mnt/usb
kphase bundle pack -f cluster.yaml --bom ./bom.yaml --offline
kphase bundle pack --bom ./bom-internal.yaml --allow-insecure-download   # 内网 http 镜像站
```

### 8.2 `bundle list`

```bash
kphase bundle list [<archive>] [flags]
```

- **无参数（计划模式）**：按 BOM/`cluster.yaml` 列出组件二进制与镜像，并标记本地物料库是否已具备；
- **带归档参数（归档模式）**：只读归档的 `meta.json`，不解包、不写文件；此模式**不接受**
  `-f/--config`、`--arch`、`--bom`。

二进制行与镜像行共用一张表，列顺序是：`COMPONENT`、`CATEGORY`、`VERSION`、`TARGET`、
`KIND`、`LOCAL`。`TARGET` 对二进制是物料内路径，对镜像是完整引用（tag）；`KIND` 为
`binary`/`image`。一个归档/物料库只有一个目标架构，平台只在顶部 `平台` 字段显示，不再逐行重复；
计划模式用该架构判断本地 OCI layout 里镜像是否齐备（只有其它平台时状态为 `缺失`）。

| flag | 必填 | 默认值 | 作用 | 说明 |
|---|---|---|---|---|
| `--category` | 否 | 空 | 只列某个类别 | 有效值：`k8s`、`etcd`、`runtime`、`cni`、`network`、`addon`、`lb`、`image`；镜像跟随其组件类别 |
| `--arch` | 否 | `linux/amd64` | 计划模式的目标架构 | 一次一个；归档模式禁用 |
| `--bom` | 否 | 内置 | 覆盖 BOM | 归档模式禁用 |
| `-f, --config` | 否 | 默认路径 | 版本覆盖 | 归档模式禁用 |
| `--output` | 否 | `table` | 机器可读输出（`items` 数组同时含二进制与镜像） | |
| `--data-dir` | 否 | `/usr/local/kphase` | 数据目录 | 决定物料库位置 |

状态列：`✓`（已具备）、`缺失`、`不在 meta`（文件存在但未登记）、`-`（不适用）。

```bash
kphase bundle list
kphase bundle list --category runtime
kphase bundle list dist/kphase-v<release>-linux-amd64.tar.zst
```


### 8.3 `bundle load`

```bash
kphase bundle load <archive> [flags]
```

| flag | 必填 | 默认值 | 作用 | 说明 |
|---|---|---|---|---|
| `<archive>` | **是** | 无 | `.tar.zst` 归档 | 必须包含 `meta.json` |
| `--sha256` | 否 | 读同目录 `.sha256` | 期望摘要 | 与 sidecar 都没有时**默认拒绝导入**（见下表） |
| `--allow-unverified` | 否 | false | 没有摘要时也允许导入 | 显式承担风险；会打印告警。sidecar 存在但读不了/格式不对时同样放行且不校验摘要 |
| `--no-arch` | 否 | false | 跳过目标架构检查 | 跨架构导入/排障用 |
| `--overwrite` | 否 | false | 强制重新解包 | 默认是幂等的：同摘要已安装会跳过；不同摘要会替换目标目录（旧目录备份为 `<release>.old` 后在成功时删除） |
| `--check` | 否 | false | 只校验归档，不导入 | 只读、不加锁、不要求 root；校验项与 `bundle verify` 相同（存在/大小/权限/sha256/架构）。不能与 `--overwrite` 同用 |
| `--dry-run` | 否 | false | 只报告写入位置 | 仍会校验摘要，也遵守默认拒绝 |
| `--output` | 否 | `table` | 机器可读输出 | |
| `--data-dir` | 否 | `/usr/local/kphase` | 数据目录 | 导入到 `<data-dir>/artifacts/<release>` |

归档摘要的判定（物料里的二进制会直接进 `/usr/local/bin`，所以默认要求可校验）：

| 情况 | `bundle load` |
|---|---|
| 传了 `--sha256 <hex>` | 按该摘要校验，不符即失败 |
| 归档旁有 `bundle pack` 生成的 `<archive>.sha256` | 读取并校验（`sha256sum` 格式：`<hex>  <文件名>`） |
| `.sha256` 存在但格式不对/读不了 | **报错**：修好 sidecar 或显式 `--sha256`；`--allow-unverified` 时放行、不校验并告警 |
| 既没有 `--sha256` 也没有 `.sha256` | **默认拒绝**，错误里给出两条出路：`--sha256 <摘要>` 或确认归档可信后 `--allow-unverified` |

其他要点：

- 受 root 守卫（写 `/usr/local/kphase`）；**整个导入过程持有数据目录的写锁**，不会与
  `init`/`join`/`node repair`/`reset` 并发写物料库；
- 只做导入：release/arch/images 以归档 `meta.json` 为准，不联网、不构建、不选镜像；
- 本机存在 `cluster.yaml`（默认位置）时只读对比 release 并提示差异，**不会**拒绝导入，
  也不会改写它；配置由 `init`/`join` 的 `-f` 或集群引导参数在安装时写入。
  多个 release 可以在同一物料库并存。

```bash
kphase bundle load dist/kphase-v<release>-linux-amd64.tar.zst                    # 旁边有 .sha256
kphase bundle load /mnt/usb/pkg.tar.zst --sha256 <sha256>                           # 没带 .sha256 时显式给摘要
kphase bundle load pkg.tar.zst --no-arch --overwrite
kphase bundle load pkg.tar.zst --allow-unverified                                   # 确认来源可信、确实没有摘要
kphase bundle load pkg.tar.zst --check                                              # 传输后只校验归档，不写物料库
```

### 8.4 `bundle verify`

```bash
kphase bundle verify [flags]
```

| flag | 必填 | 默认值 | 作用 | 说明 |
|---|---|---|---|---|
| `--release` | 否 | 自动解析 | 库模式要检查的 release | 解析顺序：`--release` → `cluster.yaml` 生效 release → 物料库中唯一的目录（多个则报错） |
| `--no-hash` | 否 | false | 跳过逐文件 sha256 | 只查存在、大小、权限、架构 |
| `--no-arch` | 否 | false | 跳过可执行文件架构检查 | |
| `-f, --config` | 否 | 默认路径 | 定位 release | |
| `--output` | 否 | `table` | 机器可读报告 | |
| `--data-dir` | 否 | `/usr/local/kphase` | 数据目录 | |

只校验**已导入的物料库**；校验归档请用 `bundle load <archive> --check`。
校验内容：文件是否存在、大小、权限、逐文件 sha256（meta 里没有 sha256 的文件只校验大小与权限）、
可执行文件架构。任何一项不通过 → 退出码 1。

```bash
kphase bundle verify                      # 检查本机物料库（release 自动解析；多个时用 -f/--release）
kphase bundle verify --release <release> --no-hash
```

---

## 9. `kphase config`

### 9.1 `config default`

```bash
kphase config default [--output yaml|json]
```

| flag | 必填 | 默认值 | 作用 | 说明 |
|---|---|---|---|---|
| `--output` | 否 | `yaml` | 配置文档格式 | 只接受 `yaml\|json`；这里的 `--output` **不是**表格格式，也不接受 `table` |

- 输出一份补齐全部非空默认值的完整配置 + 单 master 占位拓扑；
- `cluster.hosts` 是占位值，安装前必须替换；
- `node.kernelModules` / `node.sysctls` 是**追加**语义，默认集合不展开，模板只保留追加/覆盖项（为空时省略）；用户项会与默认集合去重合并，`sysctls` 同名键以用户配置为准（见 [`cluster-config.md`](cluster-config.md) §3.1）；
- YAML 带中文分段注释；JSON 是纯文档内容。

```bash
kphase config default > cluster.yaml
kphase config default --output json > cluster.json
```

### 9.2 `config validate`

```bash
kphase config validate -f cluster.yaml
```

| flag | 必填 | 默认值 | 作用 |
|---|---|---|---|
| `-f, --config` | 否 | `/usr/local/kphase/cluster.yaml` | 要校验的文件 |
| `--output` | 否 | `table` | `table` 打印摘要；`json/yaml` 输出规范化后的完整配置 |
| `--data-dir` | 否 | `/usr/local/kphase` | 数据目录 |

校验内容：

- 严格 YAML：**未知字段直接拒绝**；
- 字段默认值、取值范围、相互约束（CIDR、端口、路径、证书 SAN、运行时、网络、etcd 等）；
- 版本/镜像覆盖：未知组件名报错；k8s 版本任意但非默认只告警；
- 错误**一次给全**，不是遇到第一个就退出。

校验是严格的，常见的拒绝项：duration 只接受带单位的字符串（`h`/`d`/`w`），裸数字报错；`caValidity`/`certValidity`
不小于 1h 且 `certValidity` 不超过 `caValidity`；
`kubeProxy.scheduler` 只接受枚举值；registry mirror 只允许 `https?://host[:port]`（不能带路径）；taint/label 走
Kubernetes 格式校验；address 拒绝 `0.0.0.0`/回环/组播地址；`kernelModules` 拒绝 `-` 开头；`extraArgs` 空值报错；
`extraArgs`/`configPatch` 不能覆盖保留 flag（含 `disable-admission-plugins`、`requestheader-*`、
`kubelet-certificate-authority`）与 kubelet/containerd 的保留键；数据目录（etcd/kubelet/containerd）必须是可删除的
规范路径。完整规则与示例见 `cluster-config.md` 对应字段与 §10。

`table` 输出摘要字段：`masters`、`workers`、`etcd`、`kube-router`、`service proxy`、
`podCIDR`、`serviceCIDR`、`clusterDNS`，最后一行 `[ok] <path> validation passed`。

```bash
kphase config validate -f cluster.yaml
kphase config validate -f cluster.yaml --output json | jq '.cluster.hosts'
```

---

## 10. `kphase reset`

### 10.1 使用场景

- **节点退出集群**：`reset --leave`（cordon → 停 kubelet → 删 Node → 移除 etcd 成员 → 本机重置）；
- **重装节点前清理**：`reset`（保留物料/备份/状态）或 `reset --purge`（全部清掉）；
- **演练**：`reset --dry-run` 只打印将要删除/还原的内容。

### 10.2 参数

| flag | 必填 | 默认值 | 作用 | 说明 |
|---|---|---|---|---|
| `--leave` | 否 | false | 先退群再重置本机 | 需要本机 `node.yaml` 与 admin 凭据；worker 没有 admin.conf 时按报错里的手工步骤处理 |
| `--force-leave` | 否 | false | 跳过 cordon 失败与 etcd 法定人数校验 | **只在 `--leave` 时可用**；单成员 etcd 会跳过成员移除并继续清理 |
| `--kubeconfig` | 否 | `/etc/kubernetes/admin.conf` | 退群使用的凭据 | **只在 `--leave` 时可用**；非 `--leave` 使用会直接报错 |
| `--purge` | 否 | false | 彻底清理：运行二进制、CNI 插件、containerd 配置/数据、`/usr/local/kphase`、运行时 unit | 与 `--keep-data`/`--keep-hostinit` 互斥 |
| `--keep-data` | 否 | false | 保留 etcd 与 kubelet 数据目录 | 与 `--purge` 互斥 |
| `--keep-hostinit` | 否 | false | 不还原主机初始化改动（内核模块/sysctl） | 与 `--purge` 互斥 |
| `-y, --assume-yes` | 否 | false | 跳过确认 | 非交互环境必须加；确认提示与 `[y/N]` 写 stderr，不污染 `--output json` |
| `--dry-run` | 否 | false | 只打印清单 | 跳过确认，不备份、不删除 |
| `-f, --config` | 否 | 默认路径 | 集群配置 | 决定 containerd/etcd 数据目录与退群角色；**显式给出但读不到时直接报错**；省略时默认文件不存在才按默认值继续，默认文件**存在但解析失败同样报错**（`默认配置 ... 存在但无法解析，拒绝按默认值清理`），不会按默认目录去删——自定义数据目录的集群改错了配置时，这一点避免删错目录 |
| `--data-dir` | 否 | `/usr/local/kphase` | 数据目录 | 备份与清理根目录；`--purge` 会整体删除它，因此经过 §1.3 的路径校验 |

### 10.3 它做了什么

五个步骤（顺序固定）：

| 步骤 | 内容 |
|---|---|
| `control-plane` | 停止并禁用控制面 unit |
| `kubelet` | 停止 kubelet、通过 `ctr` 停止 `k8s.io` namespace 下的容器、卸载 kubelet 数据目录下的挂载点。kubelet 根目录本身是独立挂载点（数据盘）时**不卸载、不删除目录本身**，只清空其中的内容并给出告警 |
| `network` | 清理 kphase 创建的 iptables/ipvs 规则、网络接口与 kube-router 自管的 CNI conflist/host-local 状态（细节见下） |
| `data` | 先把 PKI 与 `/etc/kubernetes/encryption`（若存在）备份到 `<data-dir>/backup/<timestamp>/`，再删除 `/etc/kubernetes` 与数据目录 |
| `runtime` | 还原主机初始化（`--purge` 时最后删除 `/usr/local/kphase`） |

`network` 步骤的边界：

- 接口按精确名字删除（`kube-ipvs0`、`kube-bridge`、`kube-dummy-if`，以及旧版本曾用的 `kphase0`），**不按前缀删**：
  `tun-*`、`veth-*` 这类前缀会命中用户自己的接口；
- CNI 配置只删 `cluster.network.kubeRouter.enabled: true` 时 kphase 自管的
  `/etc/cni/net.d/10-kuberouter.conflist`（及旧 `10-kuberouter.conf`）与
  `/var/lib/cni/networks/kphase`，不会整目录删除 `/etc/cni/net.d`、`/var/lib/cni`；
  `cluster.network.kubeRouter.enabled: false` 或读不到集群配置时跳过 CNI 配置清理（后者会告警）；
- **IPVS 是整体清空**：IPVS 没有按名字空间隔离的概念，kube-proxy/ipvs 与 kube-router 创建的服务也没有稳定
  前缀可区分，所以本机上由其他人维护的 IPVS 服务与规则会一并被删除（`--dry-run` 清单里会写明「全部 ipvs 服务与规则（含非 kphase 创建的）」）；
- `iptables`/`ip6tables`/`nft`/`ipset` 任一未安装时按**跳过**处理并记录，不会让 reset 失败（最小化系统、纯 nftables 主机）；
- 普通 `reset` 清理网络前先停 `containerd.service`，清理后把空的 CNI 目录**重建**回来：
  containerd 会监视该目录，目录消失会让 cni monitor 崩溃；`--purge` 要删运行时本身，停完不重建。

普通 `reset` 的删除/保留边界：

| 删除 | 保留 |
|---|---|
| `/etc/kubernetes` | `/usr/local/bin` 下的运行二进制 |
| `node.yaml`、`cluster.yaml`、`desired/` | `/usr/local/kphase/artifacts`、`backup/`、`state/`、`hostinit.json` |
| `/var/lib/kubelet`、`/var/lib/etcd`（除非 `--keep-data`） | `/opt/cni/bin` 的 CNI 插件 |
| 运行时/控制面 unit 文件；`~/.kube/config` 中指向 admin.conf 的软链 | 用户自己的 kubeconfig |

`--purge` 额外删除：`/usr/local/bin` 中 BOM 声明的二进制、`/opt/cni/bin` 中 kphase 安装的插件、
当前 kube-router 启用时 kphase 自管的 CNI conflist 与 host-local 状态（不是整个 CNI 目录）、`/etc/containerd`、containerd 数据目录、`/var/log/kubernetes`
（审计日志）、整个 `/usr/local/kphase`、运行时 unit。
备份先写到 `<data-dir>/backup/<timestamp>/`；**purge 成功后备份随根目录一起删除**，失败时保留用于恢复。
确认提示会把将整体删除的两个目录列出来：`将删除 <data-dir> 与 <containerd 数据目录>`。

`--leave` 的顺序：cordon → 停 kubelet（避免重新注册）→ 删除 Node → 提示从 `cluster.yaml`
删除条目 → 移除 etcd 成员（先校验法定人数）→ 本机 reset。**驱逐**需要你在执行前自行
`kubectl drain`；`--leave` 只做 cordon。

### 10.4 示例

```bash
# 1) 先预览
kphase reset --dry-run
kphase reset --leave --dry-run

# 2) 节点退出集群（master）
kphase reset --leave -y

# 3) 节点退出集群（worker，无 admin.conf）
#    先在 master 上：kubectl drain <node> --ignore-daemonsets --delete-emptydir-data
#    再在 master 上：kubectl delete node <node>（etcd 成员从 master 手动移除）
#    最后在 worker 上：
kphase reset -y

# 4) 重装前彻底清理（--purge 与 keep 开关互斥）
kphase reset --purge -y

#    只清配置、保留 etcd/kubelet 数据目录
kphase reset --keep-data -y

# 5) 本机 apiserver 已坏，用远端 master 的凭据退群
kphase reset --leave --kubeconfig /root/remote-admin.conf -y
```

### 10.5 常见错误

| 报错 | 原因与处理 |
|---|---|
| `--purge removes binaries, data directories, and host changes; it cannot be combined with --keep-data/--keep-hostinit` | 去掉 keep 开关或去掉 `--purge` |
| `--kubeconfig is only used with --leave` | 不退群的本机重置不需要凭据，去掉该 flag |
| `--force-leave is only used with --leave` | 同上 |
| `admin kubeconfig from a master is required: ...` | 在 master 上执行，或用 `--kubeconfig`；worker 按手工步骤退群 |
| `无法确定本机节点名：.../node.yaml 不存在或不含 nodeName` | `--leave` 需要已安装节点；先确认 `node.yaml` |
| `cordon 节点 ... 失败（--force-leave 可跳过）` | 节点已损坏时加 `--force-leave` |
| `canceled` | 非交互环境没加 `-y` |
| `default configuration ... exists but cannot be parsed; refusing to clean up with defaults (fix the configuration or pass the correct file with -f)` | 默认 `cluster.yaml` 坏了；修正它，或用 `-f` 指向正确文件后再执行（`reset --leave` 同样严格） |
| `... 是独立挂载点，已保留挂载与目录本身` | kubelet 根目录在独立数据盘上；属告警，其中的内容已被清空，挂载与目录保留 |
| `未找到 iptables/ip6tables/nft/ipset，跳过 ... 清理` | 主机没装该工具；属正常跳过，不是失败 |

---

### 10.6 `kphase status`

只读汇总本机状态，不修改任何文件；`--output json|yaml` 可接监控/工单系统。

```bash
kphase status
kphase status --output json | jq '.problems, .pendingRestarts, .desiredDrift, .configDigestDrift, .certs'
kphase status --check          # 有问题返回非 0，可接监控/巡检
```

包含：身份（configName/nodeName/installedNodeName/address/roles）及身份解析警告、installed/release、clusterID、
desired 快照漂移、`sharedConfigDigest` 与本机共享摘要的对比（`configDigestDrift`）、phase 最近结果（来自 `state/install.json`）、待重启标记、
证书到期汇总、systemd unit 的 active/enabled/required/result/nextRun，以及（有 kubeconfig 且本机不是纯控制面 master 时）Node Ready。
纯控制面 master 不运行 kubelet、不注册 Node，因此跳过 Node Ready 检查。
原 `kphase whoami` 已并入本命令：`--node` 覆盖、NAT 地址不匹配、`node.yaml` 与配置漂移都看这里。
desired 漂移里，已初始化 etcd 的 `etcd.service` 会忽略 `--initial-cluster*` 差异（口径同 §5.6）。

`--check` 的阻塞项：未安装、desired 漂移、共享配置摘要漂移、待重启、证书过期、Node 未 Ready、
本机角色要求但未运行/未启用（开机）的 unit、`kphase-cert-renew.service` 上次 `Result=failed`。
输出里的 `checkErrors` 同样是阻塞项：集群配置读取失败、desired 快照缺失/损坏、证书扫描失败、
Node 查询失败等“该检查但无法可靠完成”的情况都不能按健康处理。
`expiring` 只作为警告，不阻塞（timer/人工续期会处理）。

flag：`-f/--config`、`--node`、`--allow-address-mismatch`、`--output`、`--kubeconfig`、`--data-dir`、`--check`。
它不做 `node repair --diff` 的“当前配置 vs 磁盘”比较；两者互补。

## 11. `kphase version`

```bash
kphase version [--short] [--output table|json|yaml]
```

| flag | 必填 | 默认值 | 作用 |
|---|---|---|---|
| `--short` | 否 | false | 只输出 release 号（适合脚本）；与显式 `--output` 互斥 |
| `--output` | 否 | `table` | `table\|json\|yaml` |

输出：kphase release、Kubernetes 版本、Go 版本、Commit、构建时间、OS/Arch，以及
「Pinned component versions」清单。

注意：`version` 读取的是**二进制内嵌 BOM**，不读取 `cluster.yaml` 的
`kubernetesVersion` 与各组件 `version`/`image` 覆盖。集群配置里声明的版本看
`kphase config validate -f cluster.yaml --output json` 的 `kubernetesVersion`；
节点上的实际版本看组件本身（例如 `kubectl version`、`kubelet --version`）。

---

## 12. 命令 × 共享 flag 矩阵

`✓` 表示该命令注册了此 flag；`—` 表示不支持（传入会报 `unknown flag`）。

| 命令 | `-f` | `--data-dir` | `--node` | `--allow-address-mismatch` | `-y` | `--dry-run` | `--wait` | `--kubeconfig` | `--output` |
|---|---|---|---|---|---|---|---|---|---|
| `init` | ✓ | ✓ | ✓ | ✓ | — | ✓ | — | — | — |
| `join` | ✓ | ✓ | ✓ | ✓ | — | ✓ | ✓ | — | — |
| `token create` | ✓ | ✓ | — | — | — | ✓ | — | ✓ | — |
| `token revoke` | — | ✓ | — | — | — | ✓ | — | ✓ | — |
| `token prune` | — | ✓ | — | — | — | ✓ | — | ✓ | — |
| `node repair` | ✓ | ✓ | ✓ | — | — | ✓ | — | ✓ | — |
| `status` | ✓ | ✓ | ✓ | ✓ | — | — | — | ✓ | ✓ |
| `config default` | — | — | — | — | — | — | — | — | ✓（yaml\|json） |
| `config validate` | ✓ | ✓ | — | — | — | — | — | — | ✓ |
| `cert check-expiration` | — | ✓ | — | — | — | — | — | — | ✓ |
| `cert renew` | ✓ | ✓ | — | — | ✓ | ✓ | — | — | ✓ |
| `cert timer install` | ✓ | ✓ | — | — | — | ✓ | — | — | — |
| `cert timer remove` | — | ✓ | — | — | — | ✓ | — | — | — |
| `cert pki issue` | — | — | — | — | — | — | — | — | ✓ |
| `cert pki show` | — | — | — | — | — | — | — | — | ✓ |
| `bundle pack` | ✓ | ✓ | — | — | — | ✓ | — | — | ✓ |
| `bundle list` | ✓ | ✓ | — | — | — | — | — | — | ✓ |
| `bundle load` | — | ✓ | — | — | — | ✓ | — | — | ✓ |
| `bundle verify` | ✓ | ✓ | — | — | — | — | — | — | ✓ |
| `etcd snapshot create` | ✓ | ✓ | — | — | — | ✓ | — | — | ✓ |
| `etcd snapshot verify` | — | ✓ | — | — | — | — | — | — | ✓ |
| `etcd snapshot restore` | ✓ | ✓ | — | — | ✓ | ✓ | — | — | ✓ |
| `reset` | ✓ | ✓ | — | — | ✓ | ✓ | — | ✓（仅 `--leave`） | — |
| `version` | — | — | — | — | — | — | — | — | ✓ |

命令特有 flag：`status --check`、`node repair --only/--masters/--diff/--exit-code/--rebind-identity/--allow-release-mismatch/--timeout/--api-server-endpoint`、
`etcd snapshot restore --force`、
`bundle load --check/--sha256/--allow-unverified/--no-arch/--overwrite`、`etcd snapshot restore --cluster-quiesced`、`bundle pack --images/--offline/--refresh/--allow-insecure-download` 等
见对应章节。

补充：

- `-v/--verbose` 是全局 flag，上表不重复；
- `bundle pack` 的 `--dry-run` 是命令本地 flag，但与共享 `--dry-run` 语义一致；
- `bundle list` 在**归档模式**下额外禁用 `-f`、`--arch`、`--bom`；`bundle verify` 只校验本机物料库。

---

## 13. 端到端流程

### 13.1 全新集群

完整步骤（造包 → 每台节点 load → 首台 init → token create → 其余 join）见
[`getting-started.md`](getting-started.md) 与 [`offline-artifact.md`](offline-artifact.md)；
这里不重复抄命令。

### 13.2 日常变更（改 `cluster.yaml`）

```bash
# 1) 校验配置
kphase config validate -f cluster.yaml

# 2) 拷到目标节点，先看差异
kphase node repair -f cluster.yaml --diff

# 3) 应用
kphase node repair -f cluster.yaml

# 4) 只改了一个面时，收敛到单个 phase
kphase node repair -f cluster.yaml --only runtime      # 运行时/镜像仓库
kphase node repair -f cluster.yaml --only kubelet      # kubelet 参数
kphase node repair -f cluster.yaml --only network      # 网络对象/kube-proxy
```

顺序建议：先 master 后 worker；集群级对象（network/addon）由 master 收敛。

### 13.3 证书运维

```bash
kphase cert check-expiration                    # 巡检
kphase cert renew -f cluster.yaml --dry-run     # 预演
kphase cert renew -f cluster.yaml               # 续期 + 滚动重启
kphase cert renew -f cluster.yaml --cert apiserver,etcd-server -y   # 指定证书
```

改 `certSANs`/`controlPlane.endpoint`/`kubeVip` 不走 `cert renew`，走：

```bash
# 只改 certSANs：master 上重签 SAN
kphase node repair -f cluster.yaml --only certs
# 改 controlPlane.endpoint / kubeVip：master 上需要 certs + kubeconfig + control-plane-vip + cluster-init
kphase node repair -f cluster.yaml
```

### 13.4 扩容 / 替换节点

```bash
# 扩容：改 cluster.yaml 加 host 条目 → validate → 新节点 join
kphase config validate -f cluster.yaml
kphase join <endpoint> --token <token> --discovery-token-ca-cert-hash <hash> -f cluster.yaml

# 替换：旧节点先 drain 再退群
kubectl drain <old-node> --ignore-daemonsets --delete-emptydir-data
kphase reset --leave -y            # 在旧节点上（worker 无凭据则按 §10.4 手工步骤）
# 从 cluster.yaml 删除旧条目 → validate → 新节点用新 join 命令加入
```

### 13.5 离线环境

`bundle pack --images`、`bundle load --check`、`bundle load` 的完整流程见 [`offline-artifact.md`](offline-artifact.md)；命令 flag 见本文件 §8。

### 13.6 故障恢复速查

| 症状 | 命令 |
|---|---|
| join 命令过期或丢失 | `kphase token create`（worker）或 `kphase token create --role master`（master） |
| 节点装到一半失败 | `kphase node repair -f cluster.yaml` |
| 只改错了一个面 | `kphase node repair -f cluster.yaml --only <phase>` |
| 不确定会改什么 | `kphase node repair -f cluster.yaml --diff` |
| 本机有残留 etcd 数据但要重建 | `kphase init -f cluster.yaml --force-init --allow-existing-cluster` |
| 节点改名 | `kphase node repair -f cluster.yaml --node <新名> --rebind-identity` |
| 本机 PKI 与集群不一致（重装 master） | `kphase join ... --replace-pki` |
| etcd 节点已损坏、无法正常退群 | `kphase reset --leave --force-leave -y` |
| 证书快过期 | `kphase cert check-expiration` → `cert renew` |
| 物料不完整/被改 | 归档：`kphase bundle load <archive> --check`；已导入的物料库：`kphase bundle verify` |
| 误删对象 / etcd 数据目录损坏（堆叠 etcd） | `kphase etcd snapshot verify <file>` → `kphase etcd snapshot restore <file>`（先 `--dry-run`；多成员见 §6.6） |
| worker 刚加入，`kubectl logs/exec` 报 x509 | kubelet serving CSR 尚未签发：在任一 master 上 `kphase node repair`（混合 master 由 kubelet phase、纯 master 由 serving-csr phase 审批），或人工 `kubectl certificate approve <csr>` |
| `join --replace-pki` 后组件证书报错 | 被替换 CA 签发的本机叶子证书已失效；继续完成 join，或执行 `kphase node repair` 让 `certs`/`kubeconfig` phase 按新 CA 重签 |
| master join 失败后重试报「成员已存在」 | etcd join 失败即回滚（停 etcd、删数据目录、移除 learner），直接重跑同一条 join；仍报同名投票成员时按提示 `etcdctl member remove <id>` |

---

## 14. 配置变更 → 该跑什么

| 改动 | 命令 | 是否可原地 |
|---|---|---|
| `cluster.hosts[].labels` / `taints` | `node repair`（该节点） | 是 |
| `worker.kubelet.*`（配置/`extraArgs`/`rootDir`） | `node repair`（该节点） | 是（`rootDir` 需迁移数据） |
| `node.*`（内核模块/sysctl/hooks） | `node repair` | 是 |
| `worker.runtime` 的 `version`/`image` 覆盖 | 准备对应物料 → 重新出包/同步 → `node repair` | 是 |
| `worker.runtime.containerd.registries` / `configPatch` | `node repair --only runtime` | 是（certs.d 变化热加载，config.toml 变化重启 containerd） |
| `worker.runtime.containerd.root` | 先迁移数据，再 `node repair` | 需人工迁移 |
| `controlPlane.apiServer/controllerManager/scheduler.extraArgs` | `node repair`（master） | 是（控制面组件重启） |
| `controlPlane.apiServer.port` | `node repair`（master + 所有 worker） | 是，但有短暂控制面中断；建议新建集群时确定 |
| `controlPlane.pki.certValidity` | `node repair`（master，certs phase） | 是（只影响后续签发） |
| `controlPlane.certSANs` / `controlPlane.endpoint` / `kubeVip` | `node repair`（master + 所有 worker） | 是（master 重签/重启并更新或清理 kube-vip；worker 更新 kubelet 入口；换 VIP 有短暂中断） |
| `cluster.network.kubeRouter.*` / `kubeProxy.*` | `node repair`（master） | 是 |
| `cluster.network.podCIDR` / `serviceCIDR` | —— | **否**，只能新建集群 |
| `addons.coredns.*` | `node repair`（master） | 是 |
| 各组件的 `version` / `image`（`cluster.network.*`、`worker.runtime.*`、`addons.coredns`、`controlPlane.etcd.local`、`controlPlane.kubeVip`） | 重新准备物料 → `bundle load` → `node repair` | 是 |
| `kubernetesVersion` | —— | **否**，只能新建集群 + 迁移 |
| kphase release（同一 Kubernetes minor） | —— | **否**，kphase 不提供原地升级；应急替换见 §5.10，生产按新建集群 + 迁移 |
| kphase release（跨 minor/major） | —— | **否**，只能新建集群 + 迁移 |
| `controlPlane.etcd` local ↔ external | —— | **否**，需要迁移/重建 |
| 新增节点 | 改配置 → `validate` → 新节点 `join` | 是 |
| 删除节点 | `kubectl drain` → `reset --leave` → 从配置删除条目 | 是 |

更细的字段约束与变更边界见 [`cluster-config.md`](cluster-config.md)。

---

## 15. 常见错误信息速查

| 信息 | 出现位置 | 处理 |
|---|---|---|
| `<command> must run as root (it writes /etc/kubernetes and /usr/local/kphase and manages system services): use sudo kphase with the same arguments` | `init`/`join`/`node repair`/`reset`/`cert renew`/`cert timer`/`bundle load`/`etcd snapshot create\|restore` | 写命令的 root 守卫，在动手前拒绝；用 `sudo` 重跑 |
| `--data-dir ... is too shallow: use a directory named kphase or at least 3 levels deep` / `refusing to operate on system directory ...` / `refusing to operate on non-canonical path ...` | 所有支持 `--data-dir` 的命令 | 它是 `reset --purge` 整体删除的目录：用规范绝对路径、非系统目录、以 `kphase` 命名或 ≥3 层（如 `/var/lib/kphase`） |
| `another kphase operation is already running on this data directory` / `failed to acquire write lock ...` | 持写锁的命令（§1.5.1） | 等前一个命令结束；后者通常是没用 root |
| `artifact: archive ... no digest to verify (no --sha256 and no .sha256 alongside)` | `bundle load` | 默认拒绝无摘要归档：把 `bundle pack` 生成的 `.sha256` 放到归档旁，或 `--sha256 <摘要>`，或确认可信后 `--allow-unverified` |
| `artifact: ....sha256 is not usable: ...` | `bundle load` | sidecar 存在但格式不对/读不了：修好它或显式 `--sha256` |
| `unknown flag: --sha256` | `bundle verify` | `verify` 只校验物料库；校验归档用 `bundle load <archive> --check --sha256 <摘要>` |
| `download URL ... uses plaintext http; only https is allowed (http is limited to loopback addresses)` / `refusing https→http redirect downgrade` | `bundle pack` | 给镜像站配 TLS；确认风险后 `--allow-insecure-download` |
| `source ... is an unsupported archive format ...: only .tar.gz/.tgz/.tar or a single executable is supported` | `bundle pack` | 改 BOM 的 source 为支持的格式，或解开后以单文件提供 |
| `invalid duration ...: must be a string with a unit (e.g. 87600h, 30d)` | `config validate` 及所有读 `cluster.yaml` 的命令 | duration 不能写裸数字；带 `h`/`d`/`w` 单位。其它校验报错（`unix://`、完整 unit 名、registry mirror 格式、保留 flag 等）见 `cluster-config.md` §10 |
| `--diff is already read-only and writes nothing; do not combine it with --dry-run` | `node repair` | `--diff` 本身就是只读预览，去掉 `--dry-run` |
| `cluster configuration ... not found: pass -f cluster.yaml` | 需要配置的命令 | 用 `-f` 指定，或把配置放到默认路径 |
| `admin kubeconfig from a master is required: ...` | `token create`、`reset --leave`、集群级 phase | 在 master 上执行，或用 `--kubeconfig` |
| `this machine is not installed yet (missing .../node.yaml): run kphase init or kphase join first` | `node repair` | 未安装节点不能用 repair |
| `this machine is installed as node "x", but --node specifies "y": ...` | `node repair` | 改名迁移加 `--rebind-identity` |
| `phase "..." is not in this machine's repair plan (available here: ...)` | `node repair --only` | 用报错列出的 phase 名 |
| `--diff and --only cannot be used together: ...` | `node repair` | 分开执行 |
| `--purge removes binaries, data directories, and host changes; it cannot be combined with --keep-data/--keep-hostinit` | `reset` | 二选一 |
| `--kubeconfig is only used with --leave` / `--force-leave is only used with --leave` | `reset` | 去掉 flag 或加 `--leave` |
| `canceled` | `reset`、`cert renew` | 加 `-y` 或交互确认 |
| `no CA private key on this host (... does not exist); cannot renew` | `cert renew` | 到 master 上执行 |
| `unknown certificate "..."; use --cert with a catalogue ID or certificate file name` | `cert renew --cert` | 用 §6.3 的 ID 列表 |
| `<path> already exists; ... this command never overwrites existing files` | `cert pki issue` | 移走文件或改 `--cn`/`--out-dir` |
| `architecture "..." is not in the BOM's arch list (...)` | `bundle pack` / `bundle list` | 用 BOM 支持的架构；一次一个 |
| `--offline and --refresh cannot be used together` | `bundle pack` | 二选一 |
| `artifact: archive ... has sha256 ..., want ...` | `bundle load` / `bundle load --check` | 重新拷贝归档或更新 `.sha256` |
| `multiple releases in the artifact store (...); specify one with --release or -f` | `bundle verify` | 显式指定 release |
| `this machine was installed with release ..., but the current kphase is ...: repairing across releases may leave the node half-updated; kphase does not support in-place upgrades; add --allow-release-mismatch ...` | `node repair` | kphase 没有原地升级命令；确认要做一次性替换时加 `--allow-release-mismatch`（§5.10） |
| `join-token: bootstrap token not found` | `token revoke` | 核对 token id（`token create` 输出里 `--token` 的前 6 位）；残留签名已顺手清理 |
| `refusing to join via plaintext http:// endpoint ...` | `join` | 只接受 `https://` 或 `host:port` |
| `local etcd data directory ... does not exist, but a voting member with the same name ... is still in the cluster` | `join`（master） | 在任一 master 上 `etcdctl member remove <id>` 后重新 join |
| `refusing to restore: the snapshot is from cluster ...` / `refusing to restore: the cluster has N stacked etcd members` / `etcdutl not found` | `etcd snapshot restore` / `verify` | 见 `etcd-backup.md` §7 |
| `unsupported --output "..."` | 所有支持 `--output` 的命令 | 只接受 `table\|json\|yaml`（`config default` 只接受 `yaml\|json`） |

---

## 16. 与其它文档的分工

| 想知道 | 看哪里 |
|---|---|
| 某个字段能不能写、默认值、格式、相互约束 | [`cluster-config.md`](cluster-config.md) |
| 某条命令做什么、什么时候用、参数怎么填 | 本文 |
| 改了配置后跑哪条命令、能不能原地改 | 本文 §14 + `cluster-config.md` §8（可自定义项）/ §10（常见坑） |
| 安装/加入/退群/重置的完整流程 | [`getting-started.md`](getting-started.md) + 本文 §13 |
| etcd 快照的创建、校验、多成员恢复与风险 | 本文 §6.6 + [`etcd-backup.md`](etcd-backup.md) |
| 证书怎么续、怎么查、怎么签 | 本文 §6、§7 |
| 物料怎么造、怎么导入、怎么校验 | 本文 §8 + [`offline-artifact.md`](offline-artifact.md) |

配合使用的典型路径：

```text
config default → 编辑 cluster.yaml（对照 cluster-config.md）
→ config validate → bundle load → init / join
→ 日常只改 cluster.yaml（对照 §14 决定命令）→ node repair
→ 证书到期看 §6，节点下线看 §10
```
