# kubelet 调优：configPatch 与 extraArgs

`worker.kubelet` 控制集群中所有运行 kubelet 的节点行为，直接影响 Pod 如何被创建、
调度到节点后的资源隔离、DNS、镜像回收、驱逐、日志与优雅关闭。本文专门说明
`worker.kubelet.configPatch` 与 `worker.kubelet.extraArgs` 的区别、优先级、保留项、
完整字段参考和常见写法。

相关文档：

- 配置字段与生效方式总览：[`cluster-config.md`](cluster-config.md) 的 §5.2、§9；
- 执行命令与参数：[`cli-reference.md`](cli-reference.md)；
- 上游字段定义：[KubeletConfiguration v1beta1](https://kubernetes.io/docs/reference/config-api/kubelet-config.v1beta1/)；
- 上游配置方式说明：[Set Kubelet Parameters Via A Configuration File](https://kubernetes.io/docs/tasks/administer-cluster/kubelet-config-file/)。

> 本文的字段清单基于 kphase BOM 默认的 Kubernetes v1.37.4（依赖
> `k8s.io/kubelet v0.37.4` 的 `config/v1beta1`）。如果通过顶层
> `kubernetesVersion` 使用了其他 Kubernetes 版本，字段、默认值与可用 feature gate
> 以目标版本上游 schema 为准。

## 1. 先选对入口

| 想修改的内容 | 应该写在哪里 |
|---|---|
| Pod 数、驱逐、资源预留、CPU/内存管理器、拓扑策略、镜像 GC、日志轮转等 kubelet 配置字段 | `worker.kubelet.configPatch` |
| 只有 kubelet CLI flag、配置文件中没有对应字段的项目 | `worker.kubelet.extraArgs`，但先确认它不是 kphase 保留项 |
| kubelet 数据目录 | `worker.kubelet.rootDir`，不要写 `extraArgs.root-dir` |
| cgroup 驱动 | `worker.runtime.containerd.systemdCgroup`（kubelet 与 containerd 必须一致），不要写 kubelet 参数 |
| 容器运行时 socket | 由 `worker.runtime` 管理，不要写 kubelet 参数 |
| 集群域名、ClusterDNS | 分别使用 `cluster.network.dnsDomain`、`cluster.network.clusterDNS` |
| 节点标签、污点 | `cluster.hosts[].labels`、`cluster.hosts[].taints` |
| kubelet 服务端口、健康检查端口、认证/授权、serving TLS bootstrap、静态 Pod 目录 | kphase 固定管理，不能通过 `configPatch` 覆盖 |

`worker.kubelet.*` 对所有安装 kubelet 的节点生效（纯 master 没有 kubelet），
不是 per-host 配置；纯 master 也不会创建 kubelet 使用的
`/etc/kubernetes/manifests` 目录。`cluster.hosts[]` 只描述节点身份、角色、标签和污点，没有
kubelet 调优字段。改 `rootDir` 或 containerd 数据目录前必须先迁移已有数据，
见 [`cluster-config.md`](cluster-config.md) §5.2。

注意 `rootDir` 不是 kubelet 所有路径的总根：上游设备插件注册 socket 固定为
`/var/lib/kubelet/device-plugins/kubelet.sock`，不随 `rootDir`、`configPatch` 或 `extraArgs` 改变。

kubelet 相关的三个插件目录容易混淆（下表按 `rootDir: /data/kubelet` 举例）：

| 路径 | 谁创建/使用 | 是否跟随 `rootDir` | 作用 |
|---|---|---|---|
| `/data/kubelet/plugins_registry` | kubelet 创建；CSI 的 node-driver-registrar、DRA 节点插件等在其中创建 `<plugin>-reg.sock` | 是 | 通用节点插件**注册**目录；kubelet 的 plugin watcher 监视它并完成注册 |
| `/data/kubelet/plugins` | kubelet 创建；插件在此放持久化数据和服务 socket（例如 CSI 驱动的 `plugins/<driver>/csi.sock`） | 是 | 插件数据/服务 socket 目录，不是注册发现入口 |
| `/var/lib/kubelet/device-plugins` | kubelet 创建监听用的 `kubelet.sock`；GPU/NPU 等 Device Manager 设备插件在同一目录创建自己的 socket 并向 `kubelet.sock` 注册 | 否，固定路径 | 传统 device plugin v1beta1 API 的专用目录 |

因此把 `rootDir` 改为 `/data/kubelet` 后，CSI/DRA 插件 DaemonSet 中通常挂载的
`/var/lib/kubelet/plugins_registry`、`/var/lib/kubelet/plugins` hostPath 也要改成
`/data/kubelet/plugins_registry`、`/data/kubelet/plugins`，否则插件看不到 kubelet 的目录；
传统设备插件继续使用固定的 `/var/lib/kubelet/device-plugins`。

## 2. 两个入口的区别

| | `worker.kubelet.configPatch` | `worker.kubelet.extraArgs` |
|---|---|---|
| 写入位置 | kubelet 的 `--config` 配置文件（KubeletConfiguration YAML） | systemd unit 中 kubelet 的命令行参数 |
| 数据结构 | 嵌套 YAML：对象、数组、布尔、整数、字符串都可以 | 只能是 `map[string]string`，所有值都是字符串 |
| 取值约束 | kphase 不做字段级 schema 校验；类型/层级错误由 kubelet 启动时拒绝 | key 不带 `--`；value 非空、不能含空白；未知 flag 由 kubelet 启动时拒绝 |
| 与 kphase 默认值的关系 | 在 kphase 渲染 kubelet 配置后深度合并 | 覆盖 kphase 模板中的同名 flag，其余追加 |
| kphase 校验 | 只检查保留顶层键，不校验其余字段是否存在、类型是否正确 | 校验 flag 名称格式、空值、空白和保留 flag |
| 适合写什么 | 绝大部分 kubelet 配置项，尤其嵌套 map/数组、布尔/数值 | 仅上游 CLI 才能表达、且 kphase 未接管的参数 |

kphase 渲染 kubelet 配置时先生成基础 YAML，再合并 `configPatch`，最后写入
`--config` 指定的文件（[kubelet 配置模板](../internal/profile/base/kubelet-config.yaml.tmpl)、
[`internal/render/configpatch.go`](../internal/render/configpatch.go)）；`extraArgs` 则进入
systemd unit 的 `ExecStart`（[kubelet flag 模板](../internal/profile/base/kubelet.flags.tmpl)）。

### 优先级：CLI flag 覆盖配置文件

上游 kubelet 明确保证：**命令行 flag 会覆盖配置文件中对应字段的值**（见
[Kubernetes 文档](https://kubernetes.io/docs/tasks/administer-cluster/kubelet-config-file/)、
[v1.37.4 kubelet options](https://github.com/kubernetes/kubernetes/blob/v1.37.4/cmd/kubelet/app/options/options.go)）。
因此同一个语义如果两边都写，最终生效的是 `extraArgs`：

```yaml
worker:
  kubelet:
    configPatch:
      maxPods: 250
    extraArgs:
      max-pods: "120"   # 实际生效 120；configPatch 的 250 被 CLI 覆盖
```

kphase 不会检测这种“跨入口冲突”，也不会给出警告。**同一个设置只写一处**。
另外，kubelet v1.37.4 中大量指向 KubeletConfiguration 字段的 flag 已被上游标记为
deprecated，推荐写配置文件；所以能用 `configPatch` 的优先用 `configPatch`。

### 合并语义

- 嵌套 map 递归合并，标量覆盖；数组整体替换，不是追加；
- `configPatch` 只合并进 kphase 生成的 YAML，**不等于保留 kubelet 内置默认值**。
  kubelet 读取配置后再按自己的 schema 做 defaulting，某些字段有“部分指定会丢失
  其他默认值”的语义（见下面的 `evictionHard`）；
- 没有删除已生成键的语法；空 map 不会清掉已有嵌套 map，列表要整体重写；
- 写错层级、类型或 key 时，`kphase config validate` 不会发现，kubelet 启动时才报错；
- 修改 `configPatch` 或 `extraArgs` 后，应用时需要重启 kubelet。

## 3. `configPatch` 的保留项与危险覆盖

以下 12 个顶层键会被 kphase 校验直接拒绝（[`internal/config/validate_node.go`](../internal/config/validate_node.go)）：

| 保留键 | 原因 |
|---|---|
| `authentication`、`authorization` | 固定为 x509 + webhook 认证、Webhook 授权，安全基线 |
| `serverTLSBootstrap` | 固定 `true`，kubelet serving 证书通过 CSR 签发并由 apiserver 校验 |
| `cgroupDriver` | 由 `worker.runtime`（containerd 的 `systemdCgroup`）决定，必须与运行时一致 |
| `containerRuntimeEndpoint` | 由 `worker.runtime` 决定 |
| `clusterDomain` | 由 `cluster.network.dnsDomain` 决定 |
| `port`、`readOnlyPort` | 固定 10250/0；apiserver 通过 10250 做 exec/logs/port-forward |
| `healthzPort`、`healthzBindAddress` | 固定 10248/127.0.0.1；kphase 通过本机健康检查 |
| `staticPodPath`、`staticPodURL` | 固定为 `/etc/kubernetes/manifests`，不使用远程静态 Pod |

以下键虽然不在拒绝列表中，但 kphase 模板已按集群配置写入。除非明确知道后果，否则不要覆盖：

| 键 | kphase 的默认/来源 | 建议 |
|---|---|---|
| `address` | `0.0.0.0` | 修改可能影响控制面到 kubelet 的连通性 |
| `clusterDNS` | 由 `cluster.network.clusterDNS` 生成 | 使用 `cluster.network.clusterDNS` |
| `resolvConf` | `/etc/resolv.conf` | 修改会影响 Pod DNS 解析 |
| `failSwapOn` | `false` | kphase 允许节点保留 swap，改成 `true` 会让带 swap 的节点无法启动 kubelet |
| `registerWithTaints` | 由 `cluster.hosts[].taints` 生成 | 使用 `cluster.hosts[].taints` |
| `rotateCertificates` | `true` | 改成 `false` 会停止 kubelet 客户端证书轮换 |

另外：

- `tlsCertFile`、`tlsPrivateKeyFile` 不在保留列表里，但会与 kphase 的 serving 证书
  CSR 流程冲突，不建议写；
- 不要轻易设置 `enableServer: false`、`runOnce: true` 这类会拆掉 kubelet 服务或让
  kubelet 处理完静态 Pod 就退出的开关；
- 不要在 `configPatch` 中写 `apiVersion`、`kind`（生成的文件已有），也不要再套一层
  `kubelet:`；`configPatch` 的直接内容就是 KubeletConfiguration 的字段。

## 4. `extraArgs` 的规则与保留 flag

### 规则

- key 是 flag 名，不带前导 `--`，只允许字母、数字、`-` 和 `.`；
- value 必须是字符串，不能为空、不能包含 Unicode 空白（渲染只支持 `--k=v` 形式）；
  布尔值写成 `"true"`/`"false"`，不要写空串；
- 同名 flag 覆盖 kphase 模板里的默认 flag，其余 `extraArgs` 排序后追加；
- kphase 只校验名字格式与保留项，不校验该 flag 是否存在于目标 kubelet 版本；
  未知 flag 会在 kubelet 启动时报错。

### kphase 明确保留的 flag

[`internal/config/reserved.go`](../internal/config/reserved.go) 中 kubelet 的保留 flag：

`bootstrap-kubeconfig`、`cert-dir`、`cgroup-driver`、`client-ca-file`、`cluster-domain`、`config`、
`container-runtime-endpoint`、`healthz-bind-address`、`healthz-port`、`hostname-override`、`kubeconfig`、
`manifest-url`、`node-ip`、`pod-manifest-path`、`port`、`read-only-port`、`rotate-server-certificates`、
`root-dir`、`tls-cert-file`、`tls-private-key-file`、`anonymous-auth`、`authentication-token-webhook`、
`authentication-token-webhook-cache-ttl`、`authorization-mode`、
`authorization-webhook-cache-authorized-ttl`、`authorization-webhook-cache-unauthorized-ttl`。

对应的替代方式：数据目录用 `worker.kubelet.rootDir`，证书目录随 `rootDir`，运行时 socket
由 `worker.runtime` 决定，kubeconfig 由 kubeconfig phase 生成。

### 与 `configPatch` 固定项对应的 CLI flag

`configPatch` 中被固定的字段在上游也有同名 CLI flag，且 kubelet 的 CLI 优先于配置文件。
这些 flag 同样已列入 kubelet 的 `extraArgs` 保留清单，`config validate` 会直接拒绝：

| `configPatch` 保留字段 | 对应的 kubelet CLI flag（保留，不可写进 `extraArgs`） |
|---|---|
| `authentication` | `anonymous-auth`、`authentication-token-webhook`、`authentication-token-webhook-cache-ttl`、`client-ca-file` |
| `authorization` | `authorization-mode`、`authorization-webhook-cache-authorized-ttl`、`authorization-webhook-cache-unauthorized-ttl` |
| `serverTLSBootstrap` | `rotate-server-certificates` |
| `cgroupDriver` | `cgroup-driver` |
| `port`、`readOnlyPort` | `port`、`read-only-port` |
| `healthzPort`、`healthzBindAddress` | `healthz-port`、`healthz-bind-address` |
| `clusterDomain` | `cluster-domain` |
| `staticPodPath`、`staticPodURL` | `pod-manifest-path`、`manifest-url` |
| `containerRuntimeEndpoint` | `container-runtime-endpoint`（已在保留清单中） |

其中多数 flag 在上游已 deprecated，但在 v1.37.4 仍可解析并覆盖配置文件。kphase 把它们
当成安全基线的一部分统一拦截，不需要依赖人工记住“不要写”。

日志级别是另一个容易重复配置的地方：`configPatch.logging.verbosity`（或
`logging.vmodule`）与 `extraArgs.v` 都能影响日志，二者只写一个；如果都写，CLI 的 `v`
会覆盖配置。

## 5. 推荐配置示例

下面的例子把常用调优集中在 `configPatch`，不需要 `extraArgs`：

```yaml
worker:
  kubelet:
    rootDir: /var/lib/kubelet
    configPatch:
      maxPods: 250
      # 写全 evictionHard 的默认信号；若只改其中一个信号，请加 mergeDefaultEvictionSettings: true
      evictionHard:
        memory.available: "500Mi"
        nodefs.available: "10%"
        nodefs.inodesFree: "5%"
        imagefs.available: "15%"
      evictionSoft:
        nodefs.available: "15%"
      evictionSoftGracePeriod:
        nodefs.available: 1m30s
      evictionMinimumReclaim:
        imagefs.available: "2Gi"
      kubeReserved:
        cpu: "500m"
        memory: "1Gi"
      shutdownGracePeriod: 30s
      shutdownGracePeriodCriticalPods: 10s
      logging:
        verbosity: 2
```

常用场景对应位置：

| 场景 | 写法 |
|---|---|
| 提高节点最大 Pod 数 | `configPatch.maxPods: 250` |
| 修改驱逐阈值 | `configPatch.evictionHard.<signal>` / `evictionSoft.<signal>` / `evictionSoftGracePeriod.<signal>` |
| 给系统组件/Kubernetes 组件预留资源 | `configPatch.kubeReserved` / `systemReserved` |
| CPU 管理、NUMA 拓扑 | `configPatch.cpuManagerPolicy` / `topologyManagerPolicy` 等 |
| 镜像回收阈值 | `configPatch.imageGCHighThresholdPercent` / `imageGCLowThresholdPercent` / `imageMinimumGCAge` |
| 容器日志轮转 | `configPatch.containerLogMaxSize` / `containerLogMaxFiles` |
| kubelet 日志级别 | `configPatch.logging.verbosity` 或 `extraArgs.v`，二选一 |
| 数据目录 | `worker.kubelet.rootDir`（不在 `configPatch` 中） |
| 节点标签/污点 | `cluster.hosts[].labels` / `cluster.hosts[].taints` |

## 6. 字段参考：KubeletConfiguration v1beta1（v1.37.4）

以下为 `KubeletConfiguration` 的 126 个顶层字段（不含 `apiVersion`、`kind`），
按用途分组。key 就是字段名（camelCase）。

标记说明：

- 🔒：kphase 的 `configPatch` 校验直接拒绝
- ⚠️：kphase 模板已按集群配置写入默认值，可以覆盖但需谨慎
- 其他：kphase 不预置的普通 kubelet 配置字段

### 6.1 静态 Pod、服务端点与 TLS/认证

`enableServer`、`syncFrequency`、`fileCheckFrequency`、`httpCheckFrequency`、
`podLogsDir`、`staticPodPath` 🔒、`staticPodURL` 🔒、`staticPodURLHeader`、`address` ⚠️、
`port` 🔒、`readOnlyPort` 🔒、`healthzBindAddress` 🔒、`healthzPort` 🔒、`tlsCertFile`、
`tlsPrivateKeyFile`、`tlsCipherSuites`、`tlsCurvePreferences`、`tlsMinVersion`、
`rotateCertificates` ⚠️、`serverTLSBootstrap` 🔒、`authentication` 🔒、`authorization` 🔒、
`enableDebuggingHandlers`、`enableProfilingHandler`、`enableDebugFlagsHandler`、
`enableSystemLogHandler`、`enableSystemLogQuery`、`enableContentionProfiling`、
`streamingConnectionIdleTimeout`

### 6.2 API、镜像、事件、容器日志与运行时

`kubeAPIQPS`、`kubeAPIBurst`、`contentType`、`runtimeRequestTimeout`、
`nodeStatusUpdateFrequency`、`nodeStatusReportFrequency`、`nodeLeaseDurationSeconds`、
`nodeStatusMaxImages`、`configMapAndSecretChangeDetectionStrategy`、`registryPullQPS`、
`registryBurst`、`eventRecordQPS`、`eventBurst`、`serializeImagePulls`、`maxParallelImagePulls`、
`imageMinimumGCAge`、`imageMaximumGCAge`、`imageGCHighThresholdPercent`、
`imageGCLowThresholdPercent`、`imagePullCredentialsVerificationPolicy`、
`preloadedImagesVerificationAllowlist`、`containerLogMaxSize`、`containerLogMaxFiles`、
`containerLogMaxWorkers`、`containerLogMonitorInterval`、`containerRuntimeEndpoint` 🔒、
`imageServiceEndpoint`、`failCgroupV1`、`clusterDomain` 🔒、`clusterDNS` ⚠️、`resolvConf` ⚠️、
`hairpinMode`、`makeIPTablesUtilChains`、`iptablesMasqueradeBit`、`iptablesDropBit`、
`enableControllerAttachDetach`、`localStorageCapacityIsolation`、`volumeStatsAggPeriod`、
`volumePluginDir`

### 6.3 cgroup、CPU、内存、NUMA、拓扑与资源预留

`cgroupDriver` 🔒、`cgroupsPerQOS`、`cgroupRoot`、`kubeletCgroups`、`systemCgroups`、
`cpuManagerPolicy`、`cpuManagerPolicyOptions`、`cpuManagerReconcilePeriod`、
`singleProcessOOMKill`、`cpuCFSQuota`、`cpuCFSQuotaPeriod`、`memoryManagerPolicy`、
`memoryReservationPolicy`、`memoryThrottlingFactor`、`topologyManagerPolicy`、
`topologyManagerScope`、`topologyManagerPolicyOptions`、`reservedSystemCPUs`、
`qosReserved`、`systemReserved`、`kubeReserved`、`enforceNodeAllocatable`、
`kubeReservedCgroup`、`systemReservedCgroup`、`reservedMemory`、`userNamespaces`

### 6.4 Pod、节点注册与主机策略

`maxPods`、`podsPerCore`、`podPidsLimit`、`podCIDR`、`failSwapOn` ⚠️、`memorySwap`、
`maxOpenFiles`、`oomScoreAdj`、`runOnce`、`protectKernelDefaults`、`kernelMemcgNotification`、
`seccompDefault`、`allowedUnsafeSysctls`、`defaultPodSysctls`、`registerNode`、
`registerWithTaints` ⚠️、`providerID`、`featureGates`

### 6.5 驱逐、优雅关闭、日志/追踪与指标

`evictionHard`、`evictionSoft`、`evictionSoftGracePeriod`、`evictionPressureTransitionPeriod`、
`evictionMaxPodGracePeriod`、`evictionMinimumReclaim`、`mergeDefaultEvictionSettings`、
`shutdownGracePeriod`、`shutdownGracePeriodCriticalPods`、`shutdownGracePeriodByPodPriority`、
`crashLoopBackOff`、`logging`、`tracing`、`showHiddenMetricsForVersion`

> 字段存在不代表所有版本都无条件生效：部分字段需要目标版本的 feature gate、Linux
> 内核/运行时能力或特定硬件条件；不满足时由 kubelet 启动校验或运行时报错。

## 7. 嵌套字段写法速查

常见字段的层级如下。数量/资源类值按上游 schema 写成字符串，duration 写成 kubelet
能解析的时间字符串（如 `30s`、`1m30s`）。

| 字段 | 结构 | 示例 |
|---|---|---|
| `maxPods`、`podPidsLimit` | 顶层标量 | `maxPods: 250`、`podPidsLimit: 4096` |
| `evictionHard`、`evictionSoft` | 顶层 map，信号名在下一层 | `evictionHard: {memory.available: "500Mi", nodefs.available: "10%"}` |
| `evictionSoftGracePeriod` | 顶层 map，信号名在下一层 | `evictionSoftGracePeriod: {nodefs.available: 1m30s}` |
| `evictionMinimumReclaim` | 顶层 map | `evictionMinimumReclaim: {imagefs.available: "2Gi"}` |
| `kubeReserved`、`systemReserved` | 顶层 map，资源名在下一层 | `kubeReserved: {cpu: "500m", memory: "1Gi"}` |
| `qosReserved` | 顶层 map | `qosReserved: {memory: "50%"}`（受 feature gate/内核条件限制） |
| `cpuManagerPolicyOptions`、`topologyManagerPolicyOptions` | 顶层 map，选项在下一层 | `cpuManagerPolicyOptions: {full-pcpus-only: "true"}` |
| `featureGates` | 顶层 map[string]bool | `featureGates: {<该版本存在的特性名>: true}` |
| `defaultPodSysctls` | 顶层 map[string]string | `defaultPodSysctls: {net.ipv4.ip_unprivileged_port_start: "0"}` |
| `memorySwap` | 顶层对象 | `memorySwap: {swapBehavior: LimitedSwap}`（可选 `NoSwap`/`LimitedSwap`） |
| `userNamespaces` | 顶层对象 | `userNamespaces: {idsPerPod: 65536}` |
| `crashLoopBackOff` | 顶层对象 | `crashLoopBackOff: {maxContainerRestartPeriod: 300s}`（需对应 feature gate） |
| `shutdownGracePeriodByPodPriority` | 顶层数组，每项是对象 | `shutdownGracePeriodByPodPriority: [{priority: 1000000000, shutdownGracePeriodSeconds: 60}]` |
| `reservedMemory` | 顶层数组，对象内嵌 `limits` | `reservedMemory: [{numaNode: 0, limits: {memory: "1Gi"}}]` |
| `registerWithTaints` | 顶层数组，每项是污点对象 | `registerWithTaints: [{key: dedicated, value: ingress, effect: NoSchedule}]` |
| `staticPodURLHeader` | map[string][]string | `staticPodURLHeader: {X-Foo: [bar]}`（配合被保留的 `staticPodURL`，一般不用写） |
| `logging` | 顶层对象，`vmodule` 再嵌数组 | `logging: {verbosity: 2, format: text}`、`logging: {vmodule: [{filePattern: kubelet, verbosity: 4}]}` |
| `tracing` | 顶层对象 | `tracing: {endpoint: "localhost:4317", samplingRatePerMillion: 1000}` |
| `clusterDNS`、`allowedUnsafeSysctls`、`enforceNodeAllocatable`、`tlsCipherSuites`、`preloadedImagesVerificationAllowlist` | 顶层字符串数组 | `clusterDNS: ["10.96.0.10"]`、`allowedUnsafeSysctls: ["kernel.msg*"]` |

补充：

- `evictionHard` 只支持固定信号集合（如 `memory.available`、`nodefs.available`、
  `nodefs.inodesFree`、`imagefs.available`，具体以目标版本为准）。`evictionHard`
  在 kubelet v1.37.4 中有默认阈值，`mergeDefaultEvictionSettings` 默认 `false`：
  **只写了 `evictionHard` 的某一个信号时，未写的默认信号会被置为 0**。要只调一个阈值
  并保留其余默认值，显式写：

  ```yaml
  configPatch:
    evictionHard:
      memory.available: "500Mi"
    mergeDefaultEvictionSettings: true
  ```

  或者把默认的四个信号全部写上；
- 数组是整组替换；map 递归合并。`configPatch` 中不能靠省略来删除 kphase 模板里
  已有的键；
- `imagePullCredentialsVerificationPolicy`、`configMapAndSecretChangeDetectionStrategy`、
  `memoryReservationPolicy` 等枚举字段直接写字符串，不要写成对象；
- 数值型 `maxPods`、`podsPerCore` 等写数字；布尔字段写 `true`/`false`；
  资源数量（`"500m"`、`"1Gi"`、`"10%"`）和 duration（`30s`）写字符串；
- `logging` 的 `options` 等部分子字段是 Alpha，需要对应 feature gate；
- 修改后由 kubelet 启动时执行 schema/范围校验，kphase 不会替你验证字段名和层级。

## 8. 变更、校验与回退

1. 编辑 `cluster.yaml` 中的 `worker.kubelet`；
2. 先运行 `kphase config validate -f cluster.yaml`：它只检查 kphase 自身的保留键/格式，
   不代表 kubelet schema 校验通过；
3. 在节点上先看变更：`kphase node repair -f cluster.yaml --diff`；
4. 在目标节点应用：`kphase node repair -f cluster.yaml --only kubelet`（或完整
   `kphase node repair -f cluster.yaml`）。变更会触发 kubelet 重启；
5. 检查 kubelet 是否正常启动、节点是否 Ready；确认无误后再对其余节点执行。

回退时把对应字段改回原值，再对节点重跑 `node repair` 即可；涉及 `rootDir`、
containerd 数据目录或 CA 等有状态变更时，先按对应章节完成数据迁移/恢复，不能只改配置。

`worker.kubelet` 是节点本地配置，不进入 shared digest：不同节点的 `cluster.yaml` 可以不同；
如果希望多节点保持一致，需要各节点文件写同一份值。纯 master 不安装 kubelet，不受这些字段影响。

`rootDir`、`worker.runtime.containerd.root` 这类数据目录变更还需要先迁移数据；
详见 [`cluster-config.md`](cluster-config.md) §5.2。
