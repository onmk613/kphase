package install

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"github.com/onmk613/kphase/internal/bootstrap"
	clusterconfig "github.com/onmk613/kphase/internal/config"
	"github.com/onmk613/kphase/internal/constants"
	"github.com/onmk613/kphase/internal/discovery"
	"github.com/onmk613/kphase/internal/join/certs"
	"github.com/onmk613/kphase/internal/util/fsutil"
)

// prepareJoin 让本机先拿到"别人的东西"：集群 CA（worker）或整个密钥包（master）。
// 这是 判定与 第 6 步之间的桥；只有 join 动作需要取密钥材料——
// sync 是"已安装节点"的本机幂等修复，CA/证书已经在 /etc/kubernetes/pki 上。
// 真机实测：分步安装（只跑前几个 phase）等前置阶段跑完后再跑完整 install
// 会被判成 sync，那时要求 join 凭证是错的（密钥根本不需要重新取）。
// 调用方（Run）只在 plan.Action == ActionJoin 时进入，因此这里不重复判断动作。
func (o *Options) prepareJoin(ctx context.Context) error {
	if o.JoinSecret == nil {
		return fmt.Errorf("joining a cluster requires --token: a master also needs --control-plane and --certificate-key; " +
			"if this is the first master, run kphase init first")
	}
	token, err := bootstrap.ParseToken(o.JoinSecret.Token)
	if err != nil {
		return fmt.Errorf("invalid bootstrap token: %w", err)
	}

	if err := o.validateJoinRole(); err != nil {
		return err
	}
	if o.isWorkerOnly() {
		return o.retryJoin(ctx, func() error { return o.fetchClusterCA(ctx, token) })
	}
	return o.retryJoin(ctx, func() error { return o.fetchCertificateBundle(ctx, token) })
}

// validateJoinRole 校验 join 凭证与本机角色严格匹配：
// worker 必须是 role=worker 且不带 certificateKey；master 必须是 role=master
// 且带 certificateKey。role 由 --control-plane 决定。
func (o *Options) validateJoinRole() error {
	if o.isWorkerOnly() {
		if o.JoinSecret.Role != clusterconfig.RoleWorker {
			return fmt.Errorf("a worker-only node cannot join as a master: do not use --control-plane")
		}
		if o.JoinSecret.CertificateKey != "" {
			return fmt.Errorf("a worker-only node cannot carry a certificateKey: do not pass --certificate-key")
		}
		return nil
	}
	if o.JoinSecret.Role != clusterconfig.RoleMaster || o.JoinSecret.CertificateKey == "" {
		return fmt.Errorf("master/etcd join requires --control-plane and --certificate-key")
	}
	return nil
}

// retryJoin 等待集群变为可达。只重试传输层失败和已过期的一次性请求；
// JWS/身份错误是确定性的，必须立即失败。
// 在这个循环出现之前，即使 master 已初始化但 apiserver 尚未就绪，
// `install --wait` 也会在第一次 "connection refused" 时失败。
func (o *Options) retryJoin(ctx context.Context, fn func() error) error {
	wait := o.Wait
	if wait <= 0 {
		wait = constants.DefaultInstallWait
	}
	deadline := time.Now().Add(wait)
	var lastErr error
	for attempt := 0; ; attempt++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		lastErr = fn()
		if lastErr == nil {
			return nil
		}
		if !isTransientJoinError(lastErr) {
			return lastErr
		}
		if !time.Now().Before(deadline) {
			return fmt.Errorf("timed out waiting for a join response from the cluster (%s): %w", wait, lastErr)
		}
		if attempt == 0 {
			o.Report.Infof("cluster is not available yet; waiting (up to %s): %v", wait, lastErr)
		}
		interval := 5 * time.Second
		if remaining := time.Until(deadline); remaining < interval {
			interval = remaining
		}
		o.Report.Infof("waiting for the cluster to become available: %v (retrying in %s)", lastErr, interval.Round(time.Second))
		o.Sleep(interval)
	}
}

// isTransientJoinError 报告等待是否可能修复该错误。
func isTransientJoinError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, discovery.ErrUnreachable) {
		return true
	}
	if apierrors.IsServiceUnavailable(err) || apierrors.IsTimeout(err) ||
		apierrors.IsServerTimeout(err) || apierrors.IsTooManyRequests(err) {
		return true
	}
	return discovery.IsUnreachable(err)
}

// isWorkerOnly 报告节点是否只运行工作负载（没有控制面）。
func (o *Options) isWorkerOnly() bool {
	host, ok := o.self()
	if !ok {
		return false
	}
	return !host.IsMaster()
}

// self 返回本节点在配置中的条目。
// 节点名由 Decide 解析后写入 Options.Node，因此这里不需要再猜。
func (o *Options) self() (*clusterconfig.Host, bool) {
	if o.Cluster == nil || o.Node == "" {
		return nil, false
	}
	return o.Cluster.Cluster.Hosts.FindHost(o.Node)
}

// fetchClusterCA 写入目标集群中经 JWS 校验过的 CA。
func (o *Options) fetchClusterCA(ctx context.Context, token bootstrap.Token) error {
	endpoints := o.joinEndpoints()
	if err := validateJoinEndpoints(endpoints); err != nil {
		return err
	}
	info, err := discovery.Probe(ctx, o.discoveryOptions(token, endpoints, 10*time.Second))
	if err != nil {
		return fmt.Errorf("failed to discover the cluster: %w", err)
	}
	if info == nil {
		return fmt.Errorf("no joinable cluster was discovered: make sure a master is ready and the bootstrap token has not expired")
	}
	if err := o.verifyConfigDigest(info); err != nil {
		return err
	}
	if err := o.adoptClusterID(info.ClusterID); err != nil {
		return err
	}
	target := o.Paths.CertPath(constants.CACertName)
	if existing, err := os.ReadFile(target); err == nil && string(existing) == string(info.CA) {
		o.Report.Debugf("cluster CA is already up to date: %s", target)
		return nil
	}
	if err := fsutil.WriteFileAtomic(target, info.CA, 0o644); err != nil {
		return fmt.Errorf("failed to write cluster CA %s: %w", target, err)
	}
	o.Report.Infof("fetched and verified the cluster CA from %s", info.Endpoint)
	return nil
}

// fetchCertificateBundle 取得集群证书包并写入本机（master 与 etcd 节点）。
// 签发 master 凭证时，kphase token create --role master 已经把 CA/SA 物料用
// certificateKey 加密写入 kube-system/kphase-certs；加入者用 bootstrap token
// 读取、用 --certificate-key 解密，再按规范路径落盘。CA 私钥冲突时要求 --replace-pki。
func (o *Options) fetchCertificateBundle(ctx context.Context, token bootstrap.Token) error {
	certKey, err := certs.DecodeKey(o.JoinSecret.CertificateKey)
	if err != nil {
		return fmt.Errorf("invalid certificateKey (required for master): %w", err)
	}
	client, info, err := o.bootstrapClient(ctx, token)
	if err != nil {
		return err
	}
	if info != nil {
		if err := o.verifyConfigDigest(info); err != nil {
			return err
		}
		if err := o.adoptClusterID(info.ClusterID); err != nil {
			return err
		}
	}
	ciphertext, err := certs.Download(ctx, client)
	if err != nil {
		return err
	}
	bundle, err := certs.Decrypt(ciphertext, certKey)
	if err != nil {
		return err
	}
	if err := o.adoptClusterID(bundle.ClusterID); err != nil {
		return fmt.Errorf("certificate bundle clusterID verification failed: %w", err)
	}
	// 证书包里的 ca.crt 必须与 join 命令的 CA pin 一致：cluster-info 的 CA
	// 已经过 JWS 校验，证书包是另一条通道，两条通道必须指向同一个信任根。
	if err := bootstrap.VerifyCACertHashes(bundle.Files[certs.FileCACert], o.joinCACertHashes()); err != nil {
		return fmt.Errorf("the CA in the certificate bundle does not match --discovery-token-ca-cert-hash: %w", err)
	}
	if err := bundle.WriteTo(o.Paths, o.ReplacePKI, o.Report.Infof); err != nil {
		return err
	}
	o.Report.Infof("fetched and decrypted the cluster certificate bundle (%d files)", len(bundle.Files))
	return nil
}

// verifyConfigDigest 在写入任何证书材料之前验证本机 cluster.yaml 的共享字段
// 与集群当前发布的摘要一致。所有节点比较 shared digest；master join 另外比较
// controlPlane/addons 的 master digest。缺失摘要说明集群尚未发布 v2 配置，
// 直接拒绝，避免按未经验证的配置继续安装。
func (o *Options) verifyConfigDigest(info *discovery.Info) error {
	if o.Cluster == nil {
		return nil
	}
	shared, err := clusterconfig.SharedConfigDigest(o.Cluster)
	if err != nil {
		return fmt.Errorf("failed to compute the local shared config digest: %w", err)
	}
	if info.SharedConfigDigest == "" {
		return fmt.Errorf("cluster-info has not published %s: run node repair on a master first so cluster-init publishes the config digest",
			discovery.SharedConfigDigestKey)
	}
	if info.SharedConfigDigest != shared {
		return fmt.Errorf("cluster.yaml shared fields do not match the values published by the cluster: local %s, cluster %s. "+
			"First make the shared fields consistent on all nodes: master hosts, controlPlane.endpoint, controlPlane.apiServer.port, kubernetesVersion, cluster.network.* and worker.runtime version/image overrides (see config validate for the shared fields)",
			shared, info.SharedConfigDigest)
	}
	if o.JoinSecret != nil && o.JoinSecret.Role == clusterconfig.RoleMaster {
		master, err := clusterconfig.MasterConfigDigest(o.Cluster)
		if err != nil {
			return fmt.Errorf("failed to compute the local master shared config digest: %w", err)
		}
		if info.MasterConfigDigest == "" {
			return fmt.Errorf("cluster-info has not published %s: run node repair on a master first so cluster-init publishes the config digest",
				discovery.MasterConfigDigestKey)
		}
		if info.MasterConfigDigest != master {
			return fmt.Errorf("cluster.yaml controlPlane/addons do not match the values published by the cluster: local %s, cluster %s. "+
				"First make controlPlane.* and addons.* consistent on all masters", master, info.MasterConfigDigest)
		}
	}
	return nil
}

// bootstrapClient 用引导令牌构造客户端。
// token 只能在“确认对端是目标集群”之后发出去：先用 discovery.Probe 依次尝试
// controlPlane.endpoint、join 凭证里的 discoveryEndpoints 和所有 master；Probe 同时
// 校验 cluster-info 的 JWS 与 caCertHashes。成功后用实际应答的 endpoint 做密封
// 交换，而不是盲选第一台 master。
func (o *Options) bootstrapClient(ctx context.Context, token bootstrap.Token) (kubernetes.Interface, *discovery.Info, error) {
	if o.ClientFactory != nil {
		client, err := o.ClientFactory(token)
		return client, nil, err
	}
	info, err := o.joinServer(ctx, token)
	if err != nil {
		return nil, nil, err
	}
	if len(o.joinCACertHashes()) == 0 {
		o.Report.Warnf("no --discovery-token-ca-cert-hash: the server certificate cannot be verified on the first hop, " +
			"so the bootstrap token relies solely on the subsequent JWS; consider issuing a new join command")
	}
	cfg, err := joinRESTConfig(info, token)
	if err != nil {
		return nil, nil, err
	}
	client, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return nil, nil, err
	}
	return client, info, nil
}

// adoptClusterID 把发现到的集群身份写入本次 join。fresh join 的 Options.ClusterID
// 为空，之前的 bundle 校验因此永远不生效；现在由 discovery/cluster-info 或证书
// 包提供，并在 node.yaml 里持久化。
func (o *Options) adoptClusterID(id string) error {
	id = strings.TrimSpace(id)
	if id == "" {
		return nil
	}
	if o.ClusterID != "" && o.ClusterID != id {
		return fmt.Errorf("this machine is configured to join cluster %s, but the discovered cluster is %s: refusing to mix artifacts", o.ClusterID, id)
	}
	o.ClusterID = id
	return nil
}

// joinRESTConfig 用 cluster-info 里经 JWS 校验的 CA 构造 TLS 客户端。
// 首跳只能先信任 JWS（此时还没有可信 CA）；拿到 cluster-info 后，后续请求
// 改用这里经 JWS 校验的 CA。apiserver 只发送叶子证书、CA 不在证书链里，
// 所以 caCertHashes 不能直接当服务端证书 pin 使用。
func joinRESTConfig(info *discovery.Info, token bootstrap.Token) (*rest.Config, error) {
	if info == nil || strings.TrimSpace(info.Endpoint) == "" {
		return nil, fmt.Errorf("no master returned a usable cluster-info")
	}
	if len(info.CA) == 0 {
		return nil, fmt.Errorf("cluster-info does not contain the cluster CA; refusing to join")
	}
	return &rest.Config{
		Host:        info.Endpoint,
		BearerToken: token.String(),
		Timeout:     30 * time.Second,
		TLSClientConfig: rest.TLSClientConfig{
			CAData: info.CA,
		},
	}, nil
}

// validateJoinEndpoints 拒绝明文 http:// 端点：join 流量携带引导令牌。
func validateJoinEndpoints(endpoints []string) error {
	for _, ep := range endpoints {
		if strings.HasPrefix(strings.ToLower(strings.TrimSpace(ep)), "http://") {
			return fmt.Errorf("refusing to join via plaintext http:// endpoint %q: the bootstrap token would be sent in plaintext; use https:// instead", ep)
		}
	}
	return nil
}

// joinServer 依次探测所有候选端点，返回实际应答且通过校验的那个。
func (o *Options) joinServer(ctx context.Context, token bootstrap.Token) (*discovery.Info, error) {
	endpoints := o.joinEndpoints()
	if len(endpoints) == 0 {
		return nil, fmt.Errorf("cluster configuration has no usable master or controlPlane.endpoint; cannot start the join request")
	}
	if err := validateJoinEndpoints(endpoints); err != nil {
		return nil, err
	}
	info, err := discovery.Probe(ctx, o.discoveryOptions(token, endpoints, 5*time.Second))
	if err != nil {
		return nil, err
	}
	if info == nil || strings.TrimSpace(info.Endpoint) == "" {
		return nil, fmt.Errorf("no master returned a usable cluster-info")
	}
	return info, nil
}

// joinEndpoints 汇总 join 时的候选 apiserver 端点：位置参数
// （PreferredEndpoint）最优先，其次是 controlPlane.endpoint、join 凭证里的
// discoveryEndpoints、以及所有 master 地址；去重并保留顺序。
func (o *Options) joinEndpoints() []string {
	var raw []string
	if ep := strings.TrimSpace(o.PreferredEndpoint); ep != "" {
		raw = append(raw, ep)
	}
	if ep := strings.TrimSpace(o.Cluster.ControlPlane.Endpoint); ep != "" {
		// 保留原始写法（包括 http://）：join 必须拒绝明文端点，而不是在这里静默改成 https。
		raw = append(raw, ep)
	}
	if o.JoinSecret != nil {
		raw = append(raw, o.JoinSecret.DiscoveryEndpoints...)
	}
	raw = append(raw, discovery.MasterEndpoints(o.Cluster)...)
	port := o.Cluster.APIServerPort()
	seen := map[string]bool{}
	out := make([]string, 0, len(raw))
	for _, ep := range raw {
		ep = strings.TrimSpace(ep)
		if ep == "" {
			continue
		}
		key := joinEndpointKey(ep, port)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, ep)
	}
	return out
}

// joinEndpointKey 把端点规范成 host:port，用于去重（不改变最终探测地址）。
// defaultPort 是 controlPlane.apiServer.port，用于补齐没写端口的 master 地址。
func joinEndpointKey(endpoint string, defaultPort int) string {
	e := strings.TrimSuffix(strings.TrimSpace(endpoint), "/")
	e = strings.TrimPrefix(e, "https://")
	e = strings.TrimPrefix(e, "http://")
	if host, port, err := net.SplitHostPort(e); err == nil && host != "" && port != "" {
		return strings.ToLower(host) + ":" + port
	}
	if defaultPort <= 0 {
		defaultPort = constants.APIServerPort
	}
	return strings.ToLower(e) + ":" + strconv.Itoa(defaultPort)
}

// joinCACertHashes 返回 join 凭证里的 CA pin（--discovery-token-ca-cert-hash）。
// discoveryOptions 统一三处 discovery 构造，避免字段漂移：
// 端点、token、CA pin 与期望 clusterID 必须来自同一份 join/集群配置。
func (o *Options) discoveryOptions(token bootstrap.Token, endpoints []string, timeout time.Duration) discovery.Options {
	return discovery.Options{
		Endpoints:         endpoints,
		Port:              o.Cluster.APIServerPort(),
		Token:             token,
		CACertHashes:      o.joinCACertHashes(),
		ExpectedClusterID: o.ClusterID,
		Timeout:           timeout,
	}
}

func (o *Options) joinCACertHashes() []string {
	if o.JoinSecret == nil {
		return nil
	}
	return o.JoinSecret.CACertHashes
}
