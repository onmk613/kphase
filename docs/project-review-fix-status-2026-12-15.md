# kphase 评审问题修复进度

基线评审：[project-review-2026-12-15.md](project-review-2026-12-15.md)  
第一轮处理：P0-1 ～ P0-3、P1-1 ～ P1-12。第二轮处理：P2 中下列已标注项。  
验证：**`go test ./... -count=1` 全绿；`go test -race ./... -count=1` 无 data race；`GOOS=linux go vet ./...` 通过；linux/amd64、linux/arm64 交叉编译通过。**

## P0

| 编号 | 状态 | 修复摘要 | 回归测试 |
|---|---|---|---|
| P0-1 | **已缓解（残余见下）** | serving CSR 所有情况都先查 Node 是否存在；DNS SAN 只允许 `localhost`、节点名或 Node 上报的 Hostname/InternalDNS/ExternalDNS；拒绝 wildcard、任意子域、`kubernetes`/`*.svc` Service 名；禁止 IP SAN 落入 serviceCIDR；服务 CIDR 由 phase 传入。 | `TestApproveServingCSRsRejectsServiceDNSAndUnregisteredNodes`；原 Node 对象校验测试继续通过 |
| P0-2 | **已修复** | discovery 首跳不再带 bootstrap token：cluster-info 改为匿名读取，读到后用 token 验证 JWS/CA pin；cluster-info RoleBinding 对 `system:unauthenticated` 放行（仍保留 bootstrap 组兼容旧 join）；旧集群匿名读被拒时给出 node repair 指引。 | `TestClientReaderDoesNotSendBootstrapToken`；`TestClusterInfoIsPubliclyReadable` |
| P0-3 | **已修复** | SemVer 的 prerelease/build 按合法标识符字符集严格校验；不再接受首尾空白；meta 的 Kubernetes 必须与 release 对应；bundle 的 release 入口统一校验并验证目标在 artifacts 根目录内。 | `internal/bom/release_test.go` 新路径穿越用例；CLI/bundle 既有拒绝用例继续通过 |

P0-1 的残余：上游 `nodeclient` 自动审批仍会给 bootstrap token 持有者签发任意 CN 的节点客户端证书，`--for-node/--for-address` 也依然只是客户端约束。本轮阻止的是它进一步变成**集群 CA 签发的 Service/API Server 服务证书**；真正的服务端 join 身份绑定仍需后续 Admission/审批控制器能力（见评审报告 §6）。

## P1

| 编号 | 状态 | 修复摘要 | 回归测试 |
|---|---|---|---|
| P1-1 | **已修复** | CNI 模板改为上游硬编码的 `kube-bridge`（原为 `bridge`，测试错误期望 `kphase0`）；reset 保留 kube-bridge、旧 kphase0 两个清理名；文档同步。 | `internal/network`、`internal/phase/network` 原失败测试通过；`internal/phase/runtime` 等全仓测试 |
| P1-2 | **已修复** | 把 `DaemonReload` 移到 Install 后、`ApplyConfig` 之前，保证 ApplyConfig 的 restart 看到新 unit；marker 在先，失败仍可重试。 | `TestRuntimeDaemonReloadBeforeApplyConfig` |
| P1-3 | **已修复** | externalEndpoints 为 DNS 名时，kube-proxy/kube-router 的 hostNetwork DNSPolicy 使用宿主 DNS (`Default`)；IP/local-proxy 端点仍用 `ClusterFirstWithHostNet`，避免首装依赖未部署的 CoreDNS。 | `TestDaemonSetDNSPolicyForHostnameExternalEndpoint` |
| P1-4 | **已修复** | hostinit 用 `ResetIncompleteError` 区分“真正还原失败”与“按设计不可自动还原项”；后者继续告警，但不再让 purge 每次保留含 CA 私钥/encryption key 的 backup。 | `TestPurgeDeletesBackupAfterOnlyNonRevertibleItems`；原还原失败保留备份测试仍通过 |
| P1-5 | **已修复** | reset 不再删除整个 `/etc/cni/net.d`、`/var/lib/cni`；只删 kube-router 的 conflist（含旧名）和 host-local 的 `networks/kphase` 状态。`plugin: none`/未知 plugin 跳过并告警，purge 的 CNI 路径同样按 plugin 计算。 | `TestNetworkTargetsContent`、`TestDefaultNetworkTargetsCoverReinstallTraps` |
| P1-6 | **已修复（通过运维确认门禁）** | 多成员 restore 额外要求 `--cluster-quiesced`；不满足直接拒绝。多成员恢复全程不自动启动 kube-apiserver（正常返回、失败/回滚、兜底路径均不启动），所有成员恢复后再由运维启动。文档给出全集群停写步骤。 | `TestRestoreRejectsMultiMemberUnlessForced` 新拒绝路径；`etcd snapshot restore` CLI 测试 |
| P1-7 | **已修复** | 回滚、兜底启动用 `context.WithoutCancel(ctx)` + 独立超时，不再复用已取消的续期 context。 | `TestRestoreCancellationStillRollsBack`（ctx-aware fake services） |
| P1-8 | **已修复** | `--only` 不再写 node.yaml 的 release/身份、desired、cluster.yaml；`--rebind-identity` 与 `--only` 互斥。 | `TestRunOnlyDoesNotCommitNodeIdentityOrRelease`、`TestDecideOnlyRejectsRebindIdentity` |
| P1-9 | **已修复** | 已安装节点 join 直接拒绝（指向 node repair）；已安装节点 init 必须显式 `--force-init`（灾难恢复出口），否则在改任何东西前拒绝。 | `TestDecideJoinRefusesInstalledNode`、`TestDecideInitOnInstalledNodeRequiresForce` |
| P1-10 | **已修复** | extraArgs、镜像/路径/SAN/flag 值校验改用 Unicode `IsSpace`（与渲染层 `strings.Fields` 同口径）；保留 flag 注入路径关闭。 | `TestValidateExtraArgsRejectsUnicodeWhitespace`、`TestRenderFlagsRejectsUnicodeWhitespaceExtraArgs` |
| P1-11 | **已修复** | status 增加 `checkErrors`；配置读取失败、身份读取失败、desired 快照缺失/损坏、证书扫描失败、Node 查询错误都会进入 `--check` 的阻塞项。 | `TestCheckFailsClosedWhenConfigUnreadable` |
| P1-12 | **已修复** | token 复用条件增加“剩余有效期不得超过本次 TTL”；缩短 TTL 不再复用更长旧 token，而是新签。 | `TestIssueDoesNotReuseTokenLongerThanRequestedTTL` |

## 第二轮：P2（部分完成）

| 编号 | 状态 | 修复摘要 | 回归测试 |
|---|---|---|---|
| P2-1 | **已修复** | `snapshot create` 在拉流前做一次线性一致读（`SnapshotClient.Healthy`），失败即拒绝，避免少数派/失联成员产出“verified 但陈旧”的快照。 | `TestCreateRefusesSnapshotWithoutQuorum` |
| P2-2 | **已修复** | 审计策略 side file 的 `ActionRestart` 现在传给 kube-apiserver 的 `RenderedSpec.Restart`；只改审计策略也会重启 apiserver，其他控制面组件不重启。 | `TestRunRestartsAPIServerWhenOnlyAuditPolicyChanges` |
| P2-7 | **已修复** | safepath 补充拒绝 systemd unit 目录；reset 卸载挂载点改为路径边界匹配，`/var/lib/kubelet` 不再命中 `/var/lib/kubelet2`。 | `safepath` 新拒绝用例；`TestMountPrefixRespectsPathBoundary` |
| P2-8 | **已修复** | leave 的最后一个 voter 保护按投票成员数计算；1 voter + N learner 时 `--force-leave` 不再 Remove 最后 voter。 | `TestLeaveSingleVoterWithLearnerForceSkipsEtcdRemoval` |
| P2-10（部分） | **部分修复** | `VerifyArchive` 现在真的检查可执行文件架构（原先忽略 `NoArch`）；`VerifyDir` 对所有 `bin/` 文件查架构（不能靠 meta 写 0644 绕过）；CNI 插件安装按 meta 摘要校验来源，不再只查存在。已修复 CNI 摘要与架构两处；`pack` 来源 sha 钉住、解压总量/条目上限、`VerifyArchive` 资源限额与签名仍待处理。 | 新 `TestVerifyChecksArchitectureForNonExecutableBinEntries`、`TestInstallCNIPluginsVerifiesMetaHash`；既有 pack VerifyDir 使用真实 fake ELF 继续通过 |
| P2-12 | **已修复** | encryption config 必须 apiVersion/kind 正确、覆盖 secrets 与 configmaps、两者首个 provider 都是带密钥的 secretbox；现有文件必须普通文件且 0600。 | 新 `TestEnsureConfigRejectsPlaintextOrIncompleteSemantics`、`TestEnsureConfigRejectsInsecureMode` |
| P2-15（部分） | **部分修复** | 将 worker local-proxy stats 端口 8404 加入 `apiServer.port` 保留端口；preflight 只对 worker 要求 kube-proxy 10249/10256（pure master 不再误报），并补上 10256 healthz 检查。宿主 nft 命令误报仍待核实/处理。 | `TestValidateAPIServerPortRange` 新增 8404；`TestPortsForCoversKubeProxyMetricsAndHaproxyStats` |

## 第三轮：P2 续作

| 编号 | 状态 | 修复摘要 | 回归测试 |
|---|---|---|---|
| P2-4（部分） | **部分修复** | 控制面 phase 在导入物料带 meta 时用 `BinaryInstaller.Verify` 校验实际安装的 kube-apiserver/kube-controller-manager/kube-scheduler 摘要；etcd phase 同样校验 etcd 二进制。无 meta 的手工物料布局保持旧行为。runtime 的 containerd/runc 摘要 Check、CNI 的 Check 摘要仍待处理。 | 既有 control-plane/etcd 测试继续通过；摘要校验实际依赖 `BinaryInstaller.Verify` 已有 `TestVerifyDetectsDrift` |
| P2-5 | **已修复（marker 顺序 + 失配自愈）** | certrenew 在“证书还在 30 天窗口外”的快速路径上也校验证书/私钥是否匹配，失配会重签而不是永久 skip；先写待重启 marker 再写证书，避免崩溃窗口内证书已新而 marker 丢失。 | 新 `TestLocalRepairsMismatchedKeyEvenWhenCertStillValid`；`TestPendingMarkerWrittenAfterRenewal` 继续通过 |
| P2-14（部分） | **部分修复** | kubeconfig Check 现在校验文件 0600、读取实际客户端证书的 CN（不再只信 context.AuthInfo 的条目名）、拒绝缺 authInfo/无凭据。`cleanupBootstrapKubeconfig` 仍只看 AuthInfo 名，待处理。 | 新 `TestCheckRejectsInsecureModeAndFakeIdentityName`；kubeconfig phase 全量测试通过 |

## 第四轮：P2 收尾

| 编号 | 状态 | 修复摘要 | 回归测试 |
|---|---|---|---|
| P2-4 | **已修复（带 meta 时）** | 继续补齐 runtime Check：有物料 meta 时比较已安装 containerd/runc/CNI 插件与来源内容/权限；有漂移就进入重装。control-plane/etcd 的上轮校验保持。无 meta 的手工物料布局仍不做摘要校验。 | 新 `TestInstalledBinaryDriftDetectsTampering`；phase/runtime 既有 fresh→Run→Check 路径通过 |
| P2-10（继续） | **部分修复** | `extractArchiveMembers` 增加条目数与解压总字节上限（默认 200k/64GiB），超限按归档炸弹拒绝。仍缺：`pack` 来源 sha 钉住、`VerifyArchive` 的流式资源限额、签名。 | 新 `TestExtractArchiveMembersEnforcesLimits` |
| P2-13 | **已修复（CAS 回滚）** | previous 为 nil 时，master 证书包回滚删除带 UID+resourceVersion 前置条件；写后重新读取并核对 key 指纹，无法确认本次创建则跳过删除，避免误删并发签发者刚写入的证书包。仍无集群级锁，但不会无条件 Delete。 | 新 `TestRestoreBundleDeleteUsesOwnershipPreconditions`；master/worker 回滚既有测试通过 |
| P2-14（继续） | **已修复（核心路径）** | `cleanupBootstrapKubeconfig` 改用实际客户端证书 CN（共享 `kubeconfig.ClientIdentity`）判断；kubelet.conf 正确但 bootstrap-kubelet.conf 仍在时 Check 返回 false，清理残留成为未收敛项。证书 O、签发者/CA 链尚未逐项比对。 | 新 `TestWorkerCheckFailsWhileBootstrapFileRemains`、`TestClientIdentityUsesCertificateCN` |
| P2-15 | **已修复** | 去掉宿主 `nft` 必需命令要求（kube-proxy 的 nft 在镜像内）；其余 8404/10256/pure-master 10249 修正见前两轮，文档同步。 | 新 nft 非必需断言；`TestPortsForCoversKubeProxyMetricsAndHaproxyStats`、`TestValidateAPIServerPortRange` |

## 兼容性/行为变化

- `kphase etcd snapshot restore` 新增 `--cluster-quiesced`；多成员恢复缺少它会被拒绝，且多成员模式不再自动启动本机 kube-apiserver。
- 已安装节点再次执行 `join` 会被拒绝；`init` 需要 `--force-init`。
- `node repair --only` 不再提交 node.yaml 的 release/身份；`--only` 与 `--rebind-identity` 互斥。
- 已初始化集群升级 kphase 后，如旧 cluster-info RBAC 只允许 bootstrap 组匿名读取，需要先在 master 上 `node repair` 更新 RoleBinding，discovery 会给出提示。
- reset 只清理当前 plugin 自管的 CNI 文件；读不到 cluster.yaml 时跳过 CNI 清理并告警，而不是整目录删除。

## 仍未处理

- P2 中尚未完全修复：desired 删除项只在 kubelet/local-proxy 消费、凭据多文件半提交、`--force-init` 复用旧 WAL/CA、网络切换/registry 删除后遗留数据、kubeconfig 证书 O/签发者/CA 的完整验证、`VerifyArchive` 资源限额、`pack` 来源 sha 钉住、归档签名。
- 评审报告 §6 的后续能力：服务端 join 绑定、归档签名、持久化 recover、升级、CA 轮换、真实主机 e2e、结构化 plan/doctor。

## v2 配置与 CLI 收敛（后续设计）

- `token create` 只保留 `--role`、`--ttl`、`-f` 与通用全局选项；删除 `--for-*`、token 绑定类型和加密 join-config 快照，保留 master certificateKey 轮换、cluster-info JWS 与 CA pin。
- bootstrap token 默认 2h、硬上限 24h。
- `cluster.hooks` 搬到顶层 `hooks`；`init`/`join` 只从每个节点自己的 `cluster.yaml` 读取配置，删除 flag 构造 init 配置和 join 的身份覆盖参数。
- worker 可省略自身 host 条目：`join --name/--address` 可追加，或按 hostname + 首个候选本机地址生成默认 worker 身份并在安装后落盘；master 必须预先声明。
- 新增 `sharedConfigDigest` / `masterConfigDigest`（发布在 cluster-info）：`join` 写入证书前校验，worker `node repair` 漂移即拒绝，`status` 展示 `configDigestDrift` 并进入 `--check`；master repair 会告警并让 cluster-init 发布新摘要。
