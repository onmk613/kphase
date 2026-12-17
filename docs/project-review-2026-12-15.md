# kphase 全仓代码评审报告

> **状态更新（2026-12-15）：** 本文件保留修复前的评审快照。P0-1～P0-3、P1-1～P1-12 已在本轮修复并通过全量测试，
> 当前状态、行为变化与回归测试见 [project-review-fix-status-2026-12-15.md](project-review-fix-status-2026-12-15.md)。
> 下文第 1 节的“测试失败”是修复前基线；第二轮已处理 P2 中一部分（见状态文档），
> 未处理项与 §6 的后续能力仍待排期。

评审日期：2026-12-15  
范围：除 `.idea/` 外的全部源码、模板、文档、构建入口与测试（464 个 Go 文件，其中 261 个生产文件、201 个测试文件；43,891 行生产代码、37,728 行测试代码）。  
方法：全量阅读 + 调用链追踪 + 测试基线 + 竞态检测 + 交叉编译/静态检查 + 针对关键安全/路径问题的临时复现（未改生产源码、未在真实主机执行破坏性动作）。

## 结论摘要

这是一个**设计水平和工程纪律明显高于平均水平的离线 Kubernetes 安装器**：phase 依赖表、dry-run/diff、重启标记、目录级原子写、备份回滚、JWS/HKDF/AES-GCM、离线物料链和大量负向测试都说明作者对问题域有相当深的理解。数据结构与文档中的很多注释解释了“为什么这样做”，不是只堆功能。

但**当前不建议直接用于生产，也不能把当前测试状态当成可发布**：

- 测试基线是红的：`go test ./... -count=1` 有 2 个确定性失败，都来自 kube-router CNI 模板。`-race` 没有发现数据竞争，但仍因同一组测试失败而退出 1。
- 安全上有三个必须先处理的 P0：worker bootstrap token 可经 CSR 审批放大为伪造集群服务证书；join 的首次 TLS 连接在校验 CA 前发送 bootstrap token；`bundle load` 的 release 字符串可目录穿越到任意 root 路径。
- 可靠性上存在多条可丢数据/破坏节点的路径：`reset --purge` 留下含 CA 私钥和 encryption key 的备份；`reset` 会删第三方 CNI 的配置；多成员 etcd 恢复没有真正停住集群写入；恢复失败时的回滚使用已取消的 context；`--allow-release-mismatch --only` 会提前把 release 记账成新版本。
- 能力边界也很清楚：**没有原地升级、没有 CA 轮换/吊销、没有服务端 join 绑定强制、没有供应链签名**。这些不是小优化，而是长期生产使用的关键缺口。

主观评价（10 分制）：架构/可维护性 8.5，功能广度 8，安全 5.5，测试/工程化 7（测试数量和深度好，但真实主机链路缺位且基线不绿），当前生产就绪度 4，长期潜力 8.5。

## 1. 基线结果

| 检查 | 结果 |
|---|---|
| `GOCACHE=$PWD/.gocache go test ./... -count=1` | **失败**：`internal/network` 的 `TestCombinationsRenderExpectedObjects/kube-router`、`internal/phase/network` 的 `TestKubeRouterDelegatesCNIConfigToPlugin`，均断言 CNI 模板应包含 `kphase0`，实际为 `"bridge": "bridge"` |
| `go test -race ./... -count=1` | 无 `WARNING: DATA RACE`；仍因上述两项测试退出 1 |
| `GOOS=linux go vet ./...` / `gofmt -l .` | 通过 / 无差异 |
| Linux `amd64`、`arm64` 交叉编译 | 通过 |
| 测试规模 | 72 个 Go 包（含 `cmd/kphase`）；1,060 个 `Test*`；0 个 `Fuzz*`；无 `.github` CI 配置 |
| 包覆盖率 | 71 个报告覆盖率的包，按包百分比简单平均 65.7%。核心包多在 70–90%；`internal/cli/*` 门面层多为 26–47%，`internal/ocilayout` 26.8% |
| 版本状态 | 当前目录不是 Git 仓库，无法做提交级 diff/bisect；`Makefile` 的 `COMMIT` 会退化为 `unknown`。这应是交付/打包问题，但会让构建可追溯性打折 |

说明：覆盖率是包级简单平均，不是按语句加权的全仓覆盖率，只用于判断“哪里测得多、哪里测得少”。

## 2. 做得好的地方

- **架构清楚**：单二进制、无守护进程；phase 的“集合”和“顺序”分离，`CanonicalOrder` 是唯一真值；`init`/`join`/`node repair` 共用一条执行路径，缺少 phase 显式失败而不是静默跳过。
- **收敛与恢复意识强**：不少 phase 的 `Check` 同时比较内容、权限、systemd enable 与健康；有 restart marker、备份、回滚、跨进程锁、desired 快照与 digest；`--diff`、`--dry-run`、`--exit-code` 对运维很实用。
- **安全基础实现正确**：JWS 签名及上游 golden test、AES-GCM + HKDF、CA 私钥缺失/过期 fail-closed、加密证书包、token 轮换回滚、文件权限/符号链接防护、desired 快照不落 Secret、`--token-file`/`--certificate-key-file` 等都有认真处理。
- **离线物料链设计完整**：BOM、组件/镜像缓存、OCI layout、可复现构建（`--created`/`SOURCE_DATE_EPOCH`）、归档路径严格校验、大小/条目限额、原子导入与锁、sha256、架构检查。测试中有大量“拒绝坏输入”的负向案例。
- **文档质量高**：`docs/` 对前置条件、风险、失败路径、配置变更矩阵和常见错误给出了细粒度说明。虽然其中若干承诺高于实现（见下文），但整体远高于一般安装工具。
- **代码注释有历史与原因**：很多地方记录了真机踩坑与取舍，后续维护者能理解为什么不这么做；这很难得。

## 3. 必须先修的问题（P0/P1）

### P0-1 · 安全 · worker bootstrap token 可经 CSR 审批放大为伪造集群服务证书

**证据链**

- bootstrap 分组被绑到内置 `nodeclient` CSR RBAC：[`internal/clusterops/bootstrap.go:95`](/Users/wangqiang/go/kphase/internal/clusterops/bootstrap.go#L95)。
- K8s 的 `nodeclient` 自动审批器只对请求者做 SubjectAccessReview，并检查 CSR 形状（O=`system:nodes`、CN 以 `system:node:` 开头），不把 CN 绑回请求者身份。因此 bootstrap token 可先取得 `CN=system:node:<任意名字>` 的 kubelet client cert。
- kphase 的 serving CSR 审批只要求：请求者前缀为 `system:node:`、CSR CN 与请求者一致、O 为 `system:nodes`、DNS SAN 等于节点名或该名字的子域、`localhost` 永远允许；**当没有 IP SAN 时直接返回 true，不查 Node 对象是否存在**：[`internal/kubelet/servingcsr.go:169`](/Users/wangqiang/go/kphase/internal/kubelet/servingcsr.go#L169)、具体放行在 [`internal/kubelet/servingcsr.go:191`](/Users/wangqiang/go/kphase/internal/kubelet/servingcsr.go#L191) 和 [`internal/kubelet/servingcsr.go:197`](/Users/wangqiang/go/kphase/internal/kubelet/servingcsr.go#L197)。
- master 的 kubelet phase 会审批全集群所有待处理 serving CSR：[`internal/phase/kubelet/kubelet.go:824`](/Users/wangqiang/go/kphase/internal/phase/kubelet/kubelet.go#L824)。

**攻击效果**：持任意 worker join token 的攻击者可把节点名取为 `kubernetes.default.svc`（或构造 wildcard 名称），申请同名 DNS SAN、无 IP SAN 的 serving CSR；master 下一次 `node repair` 会批准，Kubernetes CA 签发该证书。随后在网络路径/DNS 可劫持时，可冒充 API Server 或其它集群服务。即使不做网络劫持，token 也已被当成了任意 kubelet 节点客户端身份。这是对 `docs/cli-reference.md:690` 中“不能拿到冒充其它节点/服务的证书”承诺的直接反例。已有临时 overlay 测试在无任何 Node 的 fake client 下批准了 2 个此类 CSR。

**修复建议**

1. 所有 serving CSR 都必须查 Node 对象，不存在就拒绝；不能只在有 IP SAN 时才查。
2. DNS SAN 必须来自该 Node 的受控名称（不要仅做 `name + "."` 前缀匹配），拒绝 wildcard、含点伪造节点名、`kubernetes.default.svc` 及 service CIDR 内地址。
3. 对 `kubernetes.io/kubelet-serving` 的自动审批默认关闭，或接入真正的服务端身份绑定（Admission/审批控制器）。当前靠 approver 里的字符串规则，无法弥补上游 `nodeclient` 不绑定 CN 的事实。

### P0-2 · 安全 · discovery 在验证服务器之前就把 bootstrap token 发出去了

[`internal/discovery/reader.go:40-46`](/Users/wangqiang/go/kphase/internal/discovery/reader.go#L40-L46) 的 REST 配置同时带 `BearerToken` 和 `Insecure: true`；请求先发出，`verify()` 才在 [`internal/discovery/discovery.go:160-173`](/Users/wangqiang/go/kphase/internal/discovery/discovery.go#L160-L173) 做 JWS 和 CA hash 校验。`--discovery-token-ca-cert-hash` 只能证明“收到的 cluster-info 是真人签的”，**不能追回已经交给 MITM 的 token**；join 流程里的“先用 Probe 确认对端再发 token”注释与实际顺序相反。

**影响**：网络路径上的主动攻击者不需要猜任何东西，等合法节点执行 `kphase join` 即可拿到完整 bootstrap token（2 小时内有效），叠加 P0-1 后放大到任意节点身份/服务证书。现有 `internal/discovery/reader_test.go` 还把“token 发送给自签名 httptest TLS 服务”当作正常路径。

**修复建议**：像上游 kubeadm 一样允许匿名读取公开的 `kube-public/cluster-info`（它本来就设计为公开信息，靠 JWS 防伪）；或者用 CA SPKI hash 在首个 TLS 握手里 `VerifyPeerCertificate`，验证通过后才把 Authorization 头发给已认证连接。无 CA pin 时的“不安全跳过”应单独、显式地失败关闭；不应把“先发 token、后校验 JWS”作为任何模式的主路径。

### P0-3 · 安全/路径 · `bundle load` 的 release 可目录穿越，root 下替换任意目录

[`internal/bom/release.go:80-102`](/Users/wangqiang/go/kphase/internal/bom/release.go#L80-L102) 的 `validateSemver` 明确“prerelease 不限制字符集、build metadata 被整段忽略”。`meta.Validate` 只调用 `ParseRelease`，不检查 `meta.Kubernetes == release.Kubernetes`：[`internal/artifact/meta.go:190-198`](/Users/wangqiang/go/kphase/internal/artifact/meta.go#L190-L198)。目标目录则直接 `filepath.Join(artifacts, release)`：[`internal/constants/paths.go:126`](/Users/wangqiang/go/kphase/internal/constants/paths.go#L126)。随后 `artifact.Install` 对已有目录执行 `RemoveAll(dest+".old")` → `Rename(dest, .old)` → `Rename(tmp, dest)` → `RemoveAll(.old)`：[`internal/artifact/archive.go:359-391`](/Users/wangqiang/go/kphase/internal/artifact/archive.go#L359-L391)。

**已复现**：`artifact.Meta{Release:"v1.37.4+../../../../../../etc/systemd/system", Kubernetes:"v1.37.4", OS:"linux", Arch:"amd64"}.Validate()` 返回 `nil`，`Paths.ArtifactDir` 得到 `/etc/systemd/system`。`bundle load` 要求摘要，但包内的 meta、逐文件 sha256 和包外 `.sha256` 对攻击者来说都可自行生成，所以强制摘要挡不住。攻击者只需让管理员加载一个自洽的归档，或提供带该 release 的自定义 `--bom`；命令以 root 运行，后果是把任意已有目录重命名后换成归档内容。

**修复建议**：release 采用严格 SemVer 字符集（尤其禁止 `/`、`\`、`..` 和空白）；对 `ArtifactDir` 增加通用 containment 检查（`filepath.Rel` 后不得以 `..` 开头）；`Meta.Validate` 强制 `Kubernetes` 与 release 前缀一致；给 `ParseRelease`/`ValidateBundlePath`/meta 增加 fuzz 与回归测试。

### P1-1 · 发布阻断 · CNI 模板的网桥名与上游 kube-router 不一致，且测试基线已红

[`internal/profile/base/kube-router.cni.tmpl:7`](/Users/wangqiang/go/kphase/internal/profile/base/kube-router.cni.tmpl#L7) 写的是 `"bridge": "bridge"`。kube-router v2.12.0 的 `setupKubeBridge` 与转发规则**硬编码 `kube-bridge`**（[上游源码](https://github.com/cloudnativelabs/kube-router/blob/v2.12.0/pkg/controllers/routing/network_routes_controller.go)）；kphase 的 reset 又同时清理 `kube-bridge` 和 `kphase0`：[`internal/reset/network.go:113-118`](/Users/wangqiang/go/kphase/internal/reset/network.go#L113-L118)。两个失败的测试都期望 `kphase0`（[`internal/network/proxy_test.go:61`](/Users/wangqiang/go/kphase/internal/network/proxy_test.go#L61)、[`internal/phase/network/network_test.go:203`](/Users/wangqiang/go/kphase/internal/phase/network/network_test.go#L203)），**但它们期望的名字也与上游不一致**。

真实后果不只是测试红：bridge CNI 会建 `bridge` 网桥，上游却给 `kube-bridge` 配 FORWARD 规则并创建它，Pod 流量在 FORWARD 默认 DROP 的节点会不通，reset 也不会清掉实际的 `bridge`。正确修复应让模板用上游的 `kube-bridge`（或补丁上游适配所选名字），然后同步修改测试、reset 和文档；不要只把测试期望改成 `bridge`。

### P1-2 · 可靠性 · containerd 可能在 `daemon-reload` 之前就重启

[`internal/runtime/containerd.go:144-148`](/Users/wangqiang/go/kphase/internal/runtime/containerd.go#L144-L148) 的 `ApplyConfig` 在 `DecisionRestart` 时直接 `systemctl restart containerd`；而 unit 安装后要等到 [`internal/phase/runtime/phase.go:364-378`](/Users/wangqiang/go/kphase/internal/phase/runtime/phase.go#L364-L378) 才 `DaemonReload`。新系统上 systemd 有时能按需刷新新 unit，所以不要把“全新节点必报 Unit not found”当定论；**确定会错的是已加载过旧 unit 的同一次 Run 修改 unit 内容**：restart 用的是 systemd 内存里的旧 unit，之后 daemon-reload+`start` 对 active unit 是 no-op，新 unit 一直不生效。随后 Check 只比磁盘 unit 与健康，也看不出来。建议把 `DaemonReload` 提前到 Install 写入 unit 后、任何 `Action(restart)` 前，并给 fake 增加严格的调用顺序断言。

### P1-3 · 可用性 · `externalEndpoints` 用 DNS 名时，hostNetwork 的 CNI 组件会 DNS 死锁

没有 externalEndpoints 时，hostNetwork DaemonSet 走 127.0.0.1 local-proxy；一旦配置了 externalEndpoints，[`internal/network/endpoint.go:23-25`](/Users/wangqiang/go/kphase/internal/network/endpoint.go#L23-L25) 直接把 URL 渲染成 `https://<主机名>:port`，而 [`internal/network/daemonsetbundle.go:90-91`](/Users/wangqiang/go/kphase/internal/network/daemonsetbundle.go#L90-L91) 强制 `DNSPolicy: ClusterFirstWithHostNet`。`init` 的 phase 顺序是 network → addon，CoreDNS 此时还没部署，且集群 DNS 本身依赖 kube-proxy/kube-router 的规则，hostNetwork Pod 解析 API server 主机名要走集群 DNS，于是启动即死锁。文档却把外部 VIP/DNS 当作推荐入口（[`docs/cluster-config.md:690`](/Users/wangqiang/go/kphase/docs/cluster-config.md#L690)）。

**修复建议**：hostNetwork bootstrap 组件不要依赖集群 DNS：使用 IP 字面量、宿主 DNS（`Default`）或在节点上预解析/注入 hostAliases；为 hostname 的 externalEndpoints 加真实安装测试。`local-proxy` 若只部署在 worker，master 上仍需处理这条路径。

### P1-4 · 数据安全 · 正常首装后 `reset --purge` 会留下 PKI 备份（含 CA 私钥和 encryption key）

hostinit 把创建的目录记录为 **不可还原**：[`internal/hostinit/apply.go:205-213`](/Users/wangqiang/go/kphase/internal/hostinit/apply.go#L205-L213)；`hostinit.Reset` 只要看到任何一条不可还原项就返回错误：[`internal/hostinit/apply.go:103-127`](/Users/wangqiang/go/kphase/internal/hostinit/apply.go#L103-L127)。`reset` 的 stepRuntime 在 purge 下遇到这个错误只会删除 kphase 根目录下**除 backup 之外**的内容，并返回 nil：[`internal/reset/reset.go:540-560`](/Users/wangqiang/go/kphase/internal/reset/reset.go#L540-L560)。

**触发**：正常首装会新建 `/etc/kubernetes/pki`、`/etc/kubernetes`、`/usr/local/kphase` 等目录，journal 中必然有多条 `Revertible:false` 的目录记录。于是 `reset --purge` 报“主机初始化还原不完整”，命令最终成功却保留 `<data-dir>/backup/<timestamp>/pki`（CA 私钥）和 `encryption/config.yaml`（Secret 解密密钥），与 `docs/cli-reference.md:1269` “purge 成功后备份随根目录一起删除”相反。**节点退役/转用场景的主要目的（销毁秘密）恰好失败**。已有单测用 fake hostinit reverter 掩盖了这个组合。

**修复建议**：区分“不可自动还原的目录提示”与真正失败；在完整 hostinit 成功且数据删除成功后，purge 应删除整个根目录（含 backup）。若因主机初始化不完整必须保留备份，应把命令退出状态改为非零并在输出中突出“仍有密钥残留”，而不是仅 warning。

### P1-5 · 数据安全 · `reset` 无条件清空全局 CNI 配置/状态目录，会删掉第三方 CNI

`DefaultNetworkTargets` 不看 `network.plugin`，始终把 `paths.CNIConfig()` 和 `paths.CNIData()` 放进删除清单：[`internal/reset/network.go:99-122`](/Users/wangqiang/go/kphase/internal/reset/network.go#L99-L122)；native cleaner 直接 `os.RemoveAll`：[`internal/reset/network_linux.go:87-94`](/Users/wangqiang/go/kphase/internal/reset/network_linux.go#L87-L94)。文档明确承诺 `plugin:none` 时“`kphase reset` 只清理 kphase 自己的网络文件，不会删除第三方 CNI”（[`docs/cluster-config.md:897-898`](/Users/wangqiang/go/kphase/docs/cluster-config.md#L897-L898)）。

**影响**：Cilium/Calico 等把 config/state 放在 `/etc/cni/net.d`、`/var/lib/cni` 的节点，执行任意 reset 都会失去 CNI 配置和状态，Pod 网络中断且 kphase 不会恢复。建议改用所有权清单/精确文件名清理；至少按 plugin 分支；绝不能递归清空第三方管理的目录。

### P1-6 · 数据安全 · 多成员 `etcd snapshot restore --force` 没有真正停止集群写入

restore 只对本机的 `kube-apiserver.service` 和本机 etcd 做 stop/start：[`internal/etcdbackup/restore.go:202-225`](/Users/wangqiang/go/kphase/internal/etcdbackup/restore.go#L202-L225)。但 3 成员 etcd 中停掉一台 master 后，另外 2 台仍满足 quorum，其它 apiserver 仍可接收写入；等操作者依次恢复第二、三台时，会用旧快照覆盖恢复窗口内已经成功提交的写入。文档却说“全部成员恢复完成前集群不可用”（[`docs/cli-reference.md:889-890`](/Users/wangqiang/go/kphase/docs/cli-reference.md#L889-L890)），这是不成立的。

**修复建议**：把多成员恢复定义为真正的集群维护动作：先让所有 apiserver 暂停/下线并验证没有任何写入，再逐个恢复。没有 daemon 也要有显式 `kphase etcd snapshot restore --prepare` / 全集群步骤、外部负载均衡摘流说明或 operator 确认清单；在无法确认全局停写时拒绝 `--force` 恢复，而不是继续给出会误导的提示。

### P1-7 · 可靠性 · restore 的“自动回滚”在 Ctrl-C/超时后失效

`failWithRollback`/`rollback`/`ensureAPIServer` 全部复用主流程的同一个 `ctx`：[`internal/etcdbackup/restore.go:307-363`](/Users/wangqiang/go/kphase/internal/etcdbackup/restore.go#L307-L363)。一旦超时或 Ctrl-C 让 `ctx` 取消，回滚里的 `systemctl stop/start` 也会立刻被取消；最坏情况下旧数据没有放回、etcd 仍跑在未确认的新目录上、apiserver 也没被重新拉起。恢复状态只在内存中（无落盘恢复点），崩溃后同样无法自动续作。`hostinit` hook 的成功记录只在整批步骤结束后 Save，也是同类的崩溃窗口。

**修复建议**：回滚和兜底启动使用 `context.WithoutCancel(ctx)` + 独立超时（`token.go` 已经这样做了）；把恢复步骤/状态持久化，增加 `kphase recover` 或至少明确停机手册；测试取消发生在各个阶段。

### P1-8 · 状态一致 · `--allow-release-mismatch` 与 `--only` 组合会把旧 release 记账成新 release

[`internal/install/install.go:509-517`](/Users/wangqiang/go/kphase/internal/install/install.go#L509-L517) 靠 `PreviousRelease` 让 phase 知道二进制变了；但 `--only` 仍无条件调用 `saveNodeConfig`（[`internal/install/install.go:352-371`](/Users/wangqiang/go/kphase/internal/install/install.go#L352-L371)），而 `saveNodeConfig` 无条件把 `existing.Release = opts.Release`（[`internal/install/install.go:718-729`](/Users/wangqiang/go/kphase/internal/install/install.go#L718-L729)）。例如只跑 `--only certs` 后，node.yaml 已经声称是新 release；下一次普通 repair 不再设置 `PreviousRelease`，control-plane/etcd 的 Check 又只比 unit/健康、不比二进制摘要，于是新二进制既不安装也不重启，形成难以发现的混合 release 节点。

**修复建议**：`--only` 不得推进 node.yaml 的 release/身份字段（最好也禁止与 `--allow-release-mismatch`/`--rebind-identity` 同用）；引入 pendingRelease/pendingIdentity，只有完整 repair 成功才提交。

### P1-9 · 安全护栏 · `init`/`join` 没有“本机已安装”守卫，可覆盖既有 node.yaml / CA

`forcedPlan` 只对 `ActionSync` 检查 `installedID` 并调用 `guardInstalledIdentity`：[`internal/install/install.go:462-508`](/Users/wangqiang/go/kphase/internal/install/install.go#L462-L508)。`ActionInit` 只检查 etcd 残留，`ActionJoin` 连这个都不检查。尤其 worker 的 `fetchClusterCA` 在本地 CA 不同时直接覆盖，不需要 `--replace-pki`：[`internal/install/join.go:152-163`](/Users/wangqiang/go/kphase/internal/install/join.go#L152-L163)；随后 kubelet Check 只看 kubeconfig 的 authInfo 名，旧 kubelet.conf 会被当成已完成。误用另一集群的合法 join 命令即可让已装节点断连并留下混合状态。`init` 在 apiserver 探测失败且 etcd 目录为空时也不会因已有 node.yaml 拒绝，而是生成新 clusterID 后继续复用旧 CA。

**修复建议**：只要 node.yaml 存在，init/join 就应先拒绝并要求显式 reset 或明确的 `--rebootstrap/--replace-pki` 危险开关；把已安装身份 checks 做成所有写入口的公共前置条件。

### P1-10 · 安全 · Unicode 空白可绕过 `extraArgs` 的保留 flag 限制

[`internal/config/validate_controlplane.go:324`](/Users/wangqiang/go/kphase/internal/config/validate_controlplane.go#L324) 只用 `strings.ContainsAny(v, " \t\n\r")` 拒绝 ASCII 空白；渲染阶段 [`internal/render/builders.go:228`](/Users/wangqiang/go/kphase/internal/render/builders.go#L228) 用 `strings.Fields`，它按 Unicode 空白切分。比如给某个允许的 extraArg 值填入 `InternalIP\u00a0--authorization-mode=AlwaysAllow`：校验通过，渲染时被拆成两个 argv，绕开“不能覆盖保留 flag”的校验，把额外 flag 注入 apiserver/kubelet/etcd 的 systemd ExecStart。配置来源可信时风险低，但 `config validate` 的安全边界和文档承诺被破坏。

**修复建议**：用 `unicode.IsSpace`/`strings.FieldsFunc` 共用同一套空白判定，或者根本不要从字符串重新切 argv（已经结构化保存时直接传 `[]string`）；补 NBSP、U+2028、U+3000、\v、\f 的回归用例。

### P1-11 · 可用性 · `status --check` 会在配置缺失时返回 0（假绿）

`collect` 把加载配置的错误只存进 `rep.NodeMessage`，随后在 cluster 为 nil 时跳过身份解析：[`internal/cli/status/status.go:143-149`](/Users/wangqiang/go/kphase/internal/cli/status/status.go#L143-L149)；`problems()` 不把 `NodeMessage`、desired snapshot 读取失败、kubeconfig 不可读等“未能验证”列为问题。**已用二进制复现**：放入一个有效的 `node.yaml` 和显式不存在的 `-f` 文件，执行 `status --check -f <missing> --data-dir ... --output json`，输出包含 `"nodeMessage": ... not found`，但 `problems` 空，退出码 0。desired 快照损坏时同理静默跳过漂移检查。

**修复建议**：健康检查模式中，任何一个“无法验证”的理由都应成为 problem（配置读不到/无效、身份无法解析、Node 查询失败、快照损坏等）；只有 `status` 展示模式才允许降级。

### P1-12 · 安全语义 · `--ttl` 无法缩短会被复用的旧 token 的有效期

文档明确说 `--ttl` 可以缩短有效期（[`docs/cli-reference.md:303-310`](/Users/wangqiang/go/kphase/docs/cli-reference.md#L303-L310)）。但 `Issue` 在调用 `findReusableToken` 时不传 TTL：[`internal/join/token/token.go:110`](/Users/wangqiang/go/kphase/internal/join/token/token.go#L110)，复用判断只看“剩余不少于 5 分钟”（[`internal/join/token/reuse.go:69-72`](/Users/wangqiang/go/kphase/internal/join/token/reuse.go#L69-L72)）。首次以 2h 签发，随后 `--ttl 1m` 仍会复用原 token 并保留原到期时间，操作者以为收紧窗口却并没有。

**修复建议**：复用前要求 `expiry <= now + ttl`，否则新签 token（并处理旧 token 的清理）；测试“缩短 TTL 必须新建/撤销”。

## 4. 中优先级问题（P2，建议排期）

| 编号 | 问题与证据 | 后果 / 建议 |
|---|---|---|
| P2-1 | `etcd snapshot create` 只做本机 `Status`，不查 quorum/健康/线性一致读，也不看 `StatusResponse.Errors`/Leader：[`internal/etcdbackup/create.go:143-158`](/Users/wangqiang/go/kphase/internal/etcdbackup/create.go#L143-L158)、[`internal/etcdbackup/client.go:89-98`](/Users/wangqiang/go/kphase/internal/etcdbackup/client.go#L89-L98) | 少数派/落后成员上的快照仍会标 `verified`，可能是陈旧数据。创建前至少做线性一致读/leader 健康判定并把 RaftIndex/term 写入 meta。 |
| P2-2 | 仅改 `controlPlane.audit.policy` 内容（unit 不变）时 `applySideFiles` 写新策略，但 control-plane 的 `Restart` 只看 pending/release/binary，没有看 side file 的 `OnChange:ActionRestart`：[`internal/phase/controlplane/controlplane.go:205`](/Users/wangqiang/go/kphase/internal/phase/controlplane/controlplane.go#L205)、[`internal/phase/controlplane/controlplane.go:230-259`](/Users/wangqiang/go/kphase/internal/phase/controlplane/controlplane.go#L230-L259)、[`internal/render/controlplane.go:345-355`](/Users/wangqiang/go/kphase/internal/render/controlplane.go#L345-L355) | apiserver 只在启动时读审计策略，所以修改不生效但 repair 报完成。让 side-file changes 的 OnChange 统一驱动重启。 |
| P2-3 | desired 快照的“要删除的旧文件”只有 kubelet/local-proxy 消费；`control-plane` 的 Check/Run 用 `OverlayLive(nil, …)`，`--diff` 却用 previous 快照算 `ChangeRemoved`：[`internal/phase/controlplane/controlplane.go:90-100`](/Users/wangqiang/go/kphase/internal/phase/controlplane/controlplane.go#L90-L100)、[`internal/install/diff.go:24-35`](/Users/wangqiang/go/kphase/internal/install/diff.go#L24-L35) | 关闭审计、角色从 master,worker 改成 master 后，旧策略/旧 kubelet unit 等残留永不删；`--diff --exit-code` 反而永久报残留。应让统一 render 层负责删除并验证。 |
| P2-4 | `control-plane`、`etcd`、`runtime` 的 Check 不验证二进制摘要（只查存在/健康/unit），同 release `bundle load --overwrite` 或二进制被删/换后 `node repair` 可直接跳过；kubelet 却会校验并重装：[`internal/phase/controlplane/controlplane.go:86-129`](/Users/wangqiang/go/kphase/internal/phase/controlplane/controlplane.go#L86-L129)、[`internal/phase/etcd/phase.go:90-167`](/Users/wangqiang/go/kphase/internal/phase/etcd/phase.go#L90-L167) | 各 phase 收敛判据不一致，出现“盘上旧二进制、进程健康”的假完成。把物料摘要纳入 Check（P2-3 的同一根因）。 |
| P2-5 | 多文件凭据的“原子写”只是先 stage 再逐个 rename，无整体回滚：[`internal/util/fsutil/fsutil.go:228-268`](/Users/wangqiang/go/kphase/internal/util/fsutil/fsutil.go#L228-L268)；certrenew 先写证书/私钥再写 pending marker：[`internal/certrenew/local.go:229-239`](/Users/wangqiang/go/kphase/internal/certrenew/local.go#L229-L239) | 第二阶段失败/进程崩溃可留下新证书+旧私钥；renew 下次只看证书到期时间，会误判健康并跳过。先写 marker、校验 cert/key 配对与签发者，再清 marker，最好有凭据事务/journal。 |
| P2-6 | `--force-init` 只允许在 etcd 有数据时继续，但不清理 WAL/旧 CA，仍生成新 clusterID：[`internal/install/install.go:262-269`](/Users/wangqiang/go/kphase/internal/install/install.go#L262-L269)、[`internal/install/install.go:471-477`](/Users/wangqiang/go/kphase/internal/install/install.go#L471-L477) | 得到“旧数据 + 新身份”的混合集群，不是重建。要么在 force-init 时安全清数据，要么明确要求先 reset --purge 并拒绝复用旧 CA。 |
| P2-7 | 路径护栏是词法/精确匹配：`/etc/systemd/system` 为 3 层、不在 `systemDirs` 中，可通过 `--data-dir` 校验，之后会进入 purge 的整目录删除：[`internal/safepath/safepath.go:13-52`](/Users/wangqiang/go/kphase/internal/safepath/safepath.go#L13-L52)、[`internal/safepath/safepath.go:88-95`](/Users/wangqiang/go/kphase/internal/safepath/safepath.go#L88-L95)、[`internal/cli/root.go:49-59`](/Users/wangqiang/go/kphase/internal/cli/root.go#L49-L59)。同类还有 reset 卸载挂载点时只做字符串前缀匹配（`/var/lib/kubelet` 会命中 `/var/lib/kubelet2`）：[`internal/reset/host_linux.go:97-116`](/Users/wangqiang/go/kphase/internal/reset/host_linux.go#L97-L116) | 手误即可误删系统目录/误卸载无关卷。改用 realpath + allow-list/deny-all 默认，路径包含关系要带分隔符边界，并识别所有 systemd 目录。 |
| P2-8 | `reset --leave --force-leave` 的“最后一个投票成员”保护只在 `len(members)==1` 时触发；1 voter + 1 learner 时仍可用 Force 跳过 `CanRemove` 删除最后 voter：[`internal/reset/leave.go:161-174`](/Users/wangqiang/go/kphase/internal/reset/leave.go#L161-L174)、[`internal/reset/leave.go:197-206`](/Users/wangqiang/go/kphase/internal/reset/leave.go#L197-L206)、[`internal/etcd/client.go:421-463`](/Users/wangqiang/go/kphase/internal/etcd/client.go#L421-L463) | 集群失去 quorum。按 voter 数而不是成员总数判定，永远禁止删最后一个 voter。 |
| P2-9 | 关闭 kube-proxy / 切换 plugin 只删 K8s 对象，不清理节点上的 IPVS/iptables/conflist/路由：[`internal/phase/network/network.go:299-325`](/Users/wangqiang/go/kphase/internal/phase/network/network.go#L299-L325)。从 `registries` 删除 host 后旧 `hosts.toml` 不会被比较/删除（代码注释也承认）：[`internal/runtime/config.go:177-183`](/Users/wangqiang/go/kphase/internal/runtime/config.go#L177-L183)。 | 旧规则/旧 mirror/旧凭据继续生效或冲突。使用 ownership 清单/tombstone 做删除；对文档声明“仅新建集群可改”的 `network.plugin` 增加硬拒绝。 |
| P2-10 | 制品校验缺口：`VerifyArchive` 不调 `CheckExecutable`（`NoArch` 实际未用，[`internal/artifact/verify.go:203-278`](/Users/wangqiang/go/kphase/internal/artifact/verify.go#L203-L278)）；CNI 插件安装不做 meta hash 校验；`pack` 解组件 tar.gz 没有解压总量/条目上限（[`internal/pack/assemble.go:665-746`](/Users/wangqiang/go/kphase/internal/pack/assemble.go#L665-L746)）；`pack` 丢弃下载返回的 sha，只靠 TLS/ELF 头（[`internal/pack/assemble.go:407`](/Users/wangqiang/go/kphase/internal/pack/assemble.go#L407)） | `bundle load --check` 会给出假 OK；错架构二进制到启动才报错；恶意来源压缩包可写满磁盘；来源被替换时“摘要”只是自洽重算。统一成共享受限解包器，补齐 hash/arch/signature 校验。 |
| P2-11 | `.sha256` 是 integrity 不是 authenticity：没有签名/信任根，攻击者替换归档同时替换同目录 sha 即可；BOM 也不钉住每个来源 sha，download 后重算 meta | 对 root 执行的安装器，建议支持 minisign/cosign 签名 + BOM 来源摘要 + SBOM/provenance；至少把 `--allow-unverified` 的告警升级为强制文案。 |
| P2-12 | `EnsureConfig` 只要求文件里能找到任意 secretbox key，不校验 provider 顺序、resources 是否包含 secrets/configmaps、apiVersion/kind、0600 mode（[`internal/encryption/encryption.go:103-148`](/Users/wangqiang/go/kphase/internal/encryption/encryption.go#L103-L148)） | 现有手工/旧版本配置若 identity 在 secretbox 前，会明文写 Secret 且 kphase 认为正常。严格校验语义或拒绝未知配置。 |
| P2-13 | 并发 `token create --role master`：先前 `kphase-certs` 不存在时，rollback 不带 UID/resourceVersion 前置条件直接 Delete（[`internal/join/token/token.go:349-359`](/Users/wangqiang/go/kphase/internal/join/token/token.go#L349-L359)），可删掉另一个并发成功签发刚创建的证书包；CLI 不加集群级锁 | master join 凭据集体失效。用 CAS/乐观锁与带 UID 的删除，回滚只删自己创建的对象。 |
| P2-14 | kubeconfig Check 只看 `context.AuthInfo` 字符串名，不验证该条目的证书 CN/O/签发者/CA，也不检查 0600 mode（[`internal/phase/kubeconfig/kubeconfig.go:203-217`](/Users/wangqiang/go/kphase/internal/phase/kubeconfig/kubeconfig.go#L203-L217)）；bootstrap kubeconfig 删除失败只 Warn 且不重查（[`internal/phase/kubelet/kubelet.go:339-345`](/Users/wangqiang/go/kphase/internal/phase/kubelet/kubelet.go#L339-L345)） | 损坏身份被当完成；残留 bootstrap token 文件可能永不清理。解析实际证书、验证身份与权限，并让残留成为未收敛项。 |
| P2-15 | preflight 端口/命令表：pure master 仍检查 kube-proxy 10249；宿主 `nft` 并非容器内 kube-proxy 的依赖却被要求存在；漏了 10256 healthz。`apiServer.port=8404` 可通过校验但与 worker local-proxy stats 端口冲突：[`internal/config/validate_controlplane.go:158-184`](/Users/wangqiang/go/kphase/internal/config/validate_controlplane.go#L158-L184)、[`internal/hostinit/precheck.go:133-181`](/Users/wangqiang/go/kphase/internal/hostinit/precheck.go#L133-L181) | 合法安装被误报阻断，或 haproxy 因 bind 冲突起不来。按角色/模式生成端口表，并把 8404 加入保留端口。 |

## 5. 命令行是否把 `internal/` 的能力都“解放”出来了？

**包级覆盖是完整的。** `go list -deps ./cmd/kphase` 确认 72 个本项目包全部从 `main` 可达，没有“写了但完全没被二进制链接”的孤岛包。命令行有 24 个叶命令，覆盖生命周期：init/join、node repair、token create/revoke/prune、bundle pack/list/load/verify、config default/validate、cert check/renew/timer/pki、etcd snapshot create/verify/restore、reset、status、version。核心运维能力基本都有入口。

**但不是每个内部能力都有独立、结构化、可自动化的 CLI 表面。** 主要是“只能整包执行”，而不是“不能执行”：

| 内部能力 | 当前入口 | 缺口 |
|---|---|---|
| phase 注册表、逐 phase Check/Run/DryRunDescriber | `node repair --only` / `--dry-run` | 没有 `phase list`、`--plan --output json` 这类机器可读计划；没有列出/解释可用 phase 的命令（只能看文档或从错误提示得知），`--only` 之后到底会执行什么不可编排 |
| etcd 成员查询/健康/AddLearner/Promote/RemoveMember | 仅隐式用于 join / reset --leave | 没有 `kphase etcd member ...` 灾难恢复入口，文档最后让运维改用 etcdctl；而这恰恰是恢复时最需要防止误操作的地方 |
| hostinit Plan/Verify/Reset 与 journal | 仅 host-init phase；`node repair --diff` 附带文本校验 | 没有结构化 host baseline 报告 / 单独修复入口，自动化只能解析人读文本 |
| render preview / desired state | `node repair --diff`（要求已安装节点，且非 JSON） | 没有离线 `config render`/`plan` 可以把节点拓扑渲染成文件而不接触主机；`--diff` 与真实 repair 的覆盖面还不一致（见 P2-3/P2-4） |
| PKI catalogue / 证书清单 | `cert pki show` / `issue` / `check-expiration` | 没有按 catalogue 输出所有期望证书、缺失/不匹配报告；CA 轮换/吊销入口不存在 |
| config 生效值/差异 | `config validate` | 没有 `config explain`（默认值、覆盖来源、最终生效配置）、`config diff` |
| `network.plugin` 等不可原地变更项 | `config validate` 能过，repair 仍会执行半套 | 文档说仅新建，但 CLI 没有硬拒绝；这些“只读拒绝”也属于未解放的安全能力 |

因此更准确的评价是：**CLI 对内部能力的广度覆盖高，但暴露层次偏“面向人执行”而不是“面向自动化编排”；同时存在若干内部 API 已有能力、外部没有安全入口的缺口。** 不建议给每个内部函数配一个命令；推荐补三个统一面：

1. **结构化计划/解释面**：`kphase plan --output json` 或 `node repair --plan --output json`，把 phase 顺序、原因、将写的文件、将重启的 unit、预检结果都变成稳定 schema；`--diff` 与真实 repair 共用同一份计算。
2. **灾备操作面**：`kphase etcd member list/health/remove`、集群维护模式、以及可由 CLI 观察的持久化 `recover` 状态。
3. **只读诊断面**：`kphase doctor`/增强 `status`，跨节点汇总（通过 API，不需要 daemon）并明确“无法验证”=失败。当前 `status --check` 的假绿正是缺这类语义的结果。

## 6. 确实值得新增的能力（按必要性排序）

| 优先级 | 能力 | 为什么必要 |
|---|---|---|
| 现在就要 | **服务端 join 强制 + 安全 CSR 审批** | 目前的 `--for-node/--for-address` 只是客户端校验（[`internal/join/config/envelope.go:33-34`](/Users/wangqiang/go/kphase/internal/join/config/envelope.go#L33-L34)），使用 `-f` 或直接提交 CSR 就能绕开。没有服务端绑定，token 的“最小权限”只是文案；P0-1 正是该缺口的后果。 |
| 现在就要 | **供应链真实性（签名）** | `.sha256` 是自证完整性，不是来源认证。`bundle load` 会以 root 写二进制/改变目录；至少应有 minisign/cosign 等离线签名和最少的 key ring 管理。 |
| 现在就要 | **持久化操作事务 / `kphase recover`** | reset、restore、hostinit 的中断恢复现在靠进程内 state/约定，rollback 也会被 cancel；导致数据丢失或半初始化。操作 journal 应落盘并把“失败但可恢复”作为一等状态。 |
| 生产 adoption 前 | **可编排的升级能力（或明确只支持 appliance 边界）** | 项目明确没有原地升级（[`docs/cli-reference.md:700`](/Users/wangqiang/go/kphase/docs/cli-reference.md#L700)），且 `--allow-release-mismatch` 只是应急口。长期运行的集群不能每次 patch 都新建迁移；如果坚持 appliance，则应把“不支持升级”放入最醒目的定位与支持边界，并补一条经过验证的迁移路径。 |
| 生产 adoption 前 | **CA 轮换/吊销/恢复** | 文档明确不支持 CA 轮换；证书只能重签叶子。CA 寿命比集群寿命短时这是硬约束，也意味着泄露后无法吊销已有证书（P0-1 的证书也要等过期）。至少要提供 CA 备份校验、轮换手册/工具与旧证书过期策略。 |
| 下一步 | **真实主机 E2E 与故障注入** | 当前 fake 测得很认真，但仍漏掉 systemd 顺序、DNS 死锁、多成员恢复、第三方 CNI 清空、purge 备份等组合问题；没有真 VM 的 fresh install → repair → reset → reinstall → upgrade → Ctrl-C 测试，CI 也没有。真实 systemd/etcd/CNI 的端到端测试比再加几百个 mock 测试更有价值。 |
| 下一步 | **结构化 plan/diff/doctor + 跨节点状态** | 见 §5；这是把现有内部能力变成自动化产品的最高性价比增量，同时能修复 status 假绿和 --diff 与真实 repair 不一致的信任问题。 |
| 后续 | Fuzz 与归档资源安全 | `ParseRelease`、校验路径、meta/JSON、tar/tar.gz 解包、CSR 解析最适合 fuzz；同时把解压限额、签名/enum 校验统一进共享库。 |
| 后续 | IPv6/dual-stack、更多 CNI 形态、CoreDNS 之外的 addon 管理 | 是市场能力扩展，不是当前正确性前提；应排在 P0/P1 之后。IPv6 当前被显式拒绝，至少不会“半支持”。 |

## 7. 建议的修复顺序

1. **立刻（发布前）**：冻结新功能，修复 P0-1、P0-2、P0-3；把 P1-4/P1-5/P1-6/P1-7 这些可销毁数据的路径纳入阻断。撤销当前发布资格。
2. **随后一周内**：修复 P1-1/P1-2/P1-3 这三条会直接让安装主路径或典型外部入口失败的问题；恢复测试基线为绿，并给每条 bug 加一个回归测试。
3. **再后**：P1-8 到 P1-12 以及 P2 中所有与状态一致、路径安全、恢复一致的项；引入真实的 Linux VM e2e：fresh install → join → change config → repair → cert renew → snapshot/restore → reset → reinstall；为每个事故路径做故障注入（kill -9 在写文件、systemctl、etcdutl 之间）。
4. **产品路线**：在把安全边界从“客户端 + 字符串检查”升级到“服务端强制”之后，再讨论升级、CA 轮换、集群级运维等能力；否则功能越多，信任面越大。

## 8. 复现记录与局限

- 基线命令：`GOCACHE=$PWD/.gocache go test ./... -count=1`；两条失败均为 CNI 模板断言 `kphase0`，实际模板为 `"bridge": "bridge"`。
- 竞态：`GOCACHE=$PWD/.gocache go test -race ./... -count=1` 有 0 条 `WARNING: DATA RACE`，仍因同样的测试失败退出 1。
- 交叉编译与静态检查：`GOOS=linux GOARCH=amd64|arm64 go build ./cmd/kphase` 通过；`GOOS=linux go vet ./...` 通过；`gofmt -l .` 无输出。
- `status --check` 假绿：在临时 data-dir 写一份合法 `node.yaml`，用显式不存在 `-f` 运行 `status --check --output json`，输出 `"nodeMessage": "... not found..."`，无 `problems`，退出码 0。
- 路径穿越：临时 Go 程序调用 `bom.ParseRelease` / `artifact.Meta.Validate` / `constants.Paths.ArtifactDir` 复现 `v1.37.4+../../../../../../etc/systemd/system` 校验通过且目标为 `/etc/systemd/system`。
- P0-1 相关的无 Node 的 serving CSR、P2-5 的“第二个 rename 失败留下旧证书+新私钥”等由临时 `go test -overlay` 测试复现；这些临时文件没有写回仓库。
- **局限**：没有在真实 Linux 主机/真实多成员 etcd/真实 systemd 上执行破坏性场景；涉及操作系统语义的问题（systemd unit 刷新、etcd quorum、Kubernetes CSR 自动审批）由源码与上游文档/实现交叉验证，报告中已注明“需网络位置”“版本相关”等前提。这不是渗透测试，也未做真实集群的完整威胁建模。

## 9. 参考（与本次结论直接相关）

- Kubernetes TLS Bootstrapping / CSR 自动审批语义：[Kubernetes Docs — Certificates and Certificate Signing Requests](https://kubernetes.io/docs/reference/access-authn-authz/certificate-signing-requests/)
- 同类 CSR 身份绑定问题的公开案例：[GHSA-qjgc-wmg7-3jc3 — k0s issues kubelet serving certificates for arbitrary SANs](https://github.com/k0sproject/k0s/security/advisories/GHSA-qjgc-wmg7-3jc3)
- kube-router v2.12.0 的 `kube-bridge` 硬编码：[network_routes_controller.go](https://github.com/cloudnativelabs/kube-router/blob/v2.12.0/pkg/controllers/routing/network_routes_controller.go)
