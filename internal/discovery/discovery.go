package discovery

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"

	"github.com/onmk613/kphase/internal/bootstrap"
	clusterconfig "github.com/onmk613/kphase/internal/config"
	"github.com/onmk613/kphase/internal/constants"
)

// kphase 在 upstream kubeconfig 键之外使用的 ConfigMap data 键。
const (
	// ClusterIDKey 承载 cluster-info 中不可变的集群身份。
	ClusterIDKey = "kphase-cluster-id"
	// ClusterIDJWSPrefix 是集群身份按令牌区分的 JWS 键。
	ClusterIDJWSPrefix = "jws-cluster-id-"
	// SharedConfigDigestKey 是所有节点必须一致的 cluster.yaml 字段摘要。
	SharedConfigDigestKey = "kphase-shared-config-digest"
	// MasterConfigDigestKey 是所有 master 必须一致的控制面/addons 摘要。
	MasterConfigDigestKey = "kphase-master-config-digest"
)

// ConfigMapReader 从单个端点读取 cluster-info ConfigMap。
type ConfigMapReader interface {
	// ClusterInfo 从给定的 server URL 读取 kube-public/cluster-info。
	// 这是尚未验证 CA 的首跳：实现绝不能附带任何凭据，并且只能信任其中
	// 经 JWS 校验过的字段（CA 与 clusterID）。
	ClusterInfo(ctx context.Context, server string) (*corev1.ConfigMap, error)
}

// AuthenticatedConfigMapReader 在已经通过 CA 验证的 TLS 通道上，以 bootstrap
// token 认证读取 cluster-info。discovery 只会在首跳的 kubeconfig JWS 验明 CA
// （以及可选的 caCertHashes 通过）之后调用它。
//
// 配置摘要不在 kubeconfig/clusterID 的 JWS 覆盖范围内，因此只能采信这个
// 通道返回的内容；首跳 ConfigMap 中的 SharedConfigDigest / MasterConfigDigest
// 可能被中间人改写，必须忽略。
type AuthenticatedConfigMapReader interface {
	ClusterInfoAuthenticated(ctx context.Context, server string, caPEM []byte, token bootstrap.Token) (*corev1.ConfigMap, error)
}

// ErrUnreachable 表示所有端点都在传输层失败（连接被拒绝、DNS、超时）。
// 它刻意区别于认证失败或 JWS 失败：前者是"集群还没起来"，可以等待；后者绝
// 不能被重试，也不能当作"没有集群"。
var ErrUnreachable = errors.New("discovery: all discovery endpoints are unreachable")

// Info 是已发现集群经过校验的描述。
type Info struct {
	// CA 是令牌 JWS 作保的集群 CA（PEM 编码）。
	CA []byte
	// ClusterID 是集群身份；每个新集群都必须公布并签名。
	ClusterID string
	// Endpoint 是做出应答的 master 地址。
	Endpoint string
	// SharedConfigDigest / MasterConfigDigest 是集群发布的当前配置摘要。
	SharedConfigDigest string
	MasterConfigDigest string
}

// Options 配置一次探测。
type Options struct {
	// Endpoints 是要依次尝试的 master 地址：裸主机名/IP 会补上 https:// 与 Port，
	// 带scheme 的地址原样使用（http:// 会被拒绝）。
	Endpoints []string
	// Port 默认为 constants.APIServerPort。
	Port int
	// Token 认证 cluster-info 的读取。
	Token bootstrap.Token
	// CACertHashes 可选地锁定 CA 公钥。
	CACertHashes []string
	// Reader 执行匿名首跳读取；还必须实现 AuthenticatedConfigMapReader 以完成
	// CA 验证后的认证复读。为 nil 时使用 client-go 实现。
	Reader ConfigMapReader
	// Timeout 限制单次端点尝试的时长。
	Timeout time.Duration
	// ClusterID 可选地断言期望的集群身份。
	ExpectedClusterID string
}

// Probe 依次尝试每个端点，直到某个端点给出可校验的 cluster-info。
// 返回 (nil, nil) 表示"没有任何 endpoint 给出可信的响应"（未找到集群），
// 而不是错误：调用方据此走 init 或等待逻辑。
func Probe(ctx context.Context, opts Options) (*Info, error) {
	if len(opts.Token.ID) == 0 || len(opts.Token.Secret) == 0 {
		return nil, fmt.Errorf("discovery: a bootstrap token is required to verify the cluster-info signature")
	}
	reader := opts.Reader
	if reader == nil {
		// cluster-info 是公开数据，匿名读取；token 只用于校验 JWS，绝不随首跳请求发出。
		reader = newClientReader(opts.Timeout)
	}
	authenticatedReader, ok := reader.(AuthenticatedConfigMapReader)
	if !ok {
		return nil, fmt.Errorf("discovery: the configured cluster-info reader does not support a CA-verified, token-authenticated read; refusing to trust unauthenticated config digests")
	}
	port := opts.Port
	if port == 0 {
		port = constants.APIServerPort
	}
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = 5 * time.Second
	}

	// 收集**每个**端点的失败原因：只报最后一个端点会把真正的根因埋掉。
	// 真机实测：HA 集群里 m2 加入时明明能连上 m1（校验失败），却只报
	// "从 https://10.8.2.103:6443 ... connection refused"（103 还没装），
	// 排障时被彻底误导。
	var failures []string
	hardFailures := 0
	for _, endpoint := range opts.Endpoints {
		server, err := endpointURL(endpoint, port)
		if err != nil {
			// 明文端点是配置错误，不是"集群还没起来"：不能被当成可重试的不可达。
			failures = append(failures, err.Error())
			hardFailures++
			continue
		}
		attemptCtx, cancel := context.WithTimeout(ctx, timeout)
		cm, err := reader.ClusterInfo(attemptCtx, server)
		if err != nil {
			cancel()
			failures = append(failures, fmt.Sprintf("%s: %v", server, err))
			if !IsUnreachable(err) {
				hardFailures++
			}
			continue
		}
		// 首跳没有可信 CA：只接受两份 JWS 作保的身份字段，摘要字段一律不读。
		first, err := verifyIdentity(cm, opts, server)
		if err != nil {
			cancel()
			failures = append(failures, fmt.Sprintf("%s: %v", server, err))
			// JWS/身份/CA 校验失败是确定性错误，绝不能当成“集群还没起来”。
			hardFailures++
			continue
		}
		// 现在 CA 已由 kubeconfig JWS（及可选 pin）担保：用这个 CA 验证 TLS，
		// 再以 bootstrap token 认证重新读取。token 只出现在这条已验证的通道上。
		verified, err := authenticatedReader.ClusterInfoAuthenticated(attemptCtx, server, first.CA, opts.Token)
		cancel()
		if err != nil {
			failures = append(failures, fmt.Sprintf("%s: verified cluster-info read: %v", server, err))
			if !IsUnreachable(err) {
				hardFailures++
			}
			continue
		}
		info, err := verifyTrusted(verified, opts, server)
		if err != nil {
			failures = append(failures, fmt.Sprintf("%s: verified cluster-info: %v", server, err))
			hardFailures++
			continue
		}
		// 已认证通道不能把首跳已经确认的信任根/身份换成另一个。
		if !bytes.Equal(first.CA, info.CA) || first.ClusterID != info.ClusterID {
			failures = append(failures, fmt.Sprintf("%s: CA or clusterID changed between the signed first hop and the authenticated read; refusing to join", server))
			hardFailures++
			continue
		}
		return info, nil
	}
	if len(failures) > 0 {
		if hardFailures == 0 {
			return nil, fmt.Errorf("%w:\n  %s", ErrUnreachable, strings.Join(failures, "\n  "))
		}
		// 至少一个端点是“可信失败”（签名/身份/配置错误）：返回硬错误，
		// 让调用方停止等待并暴露真正的根因。
		return nil, fmt.Errorf("all discovery endpoints failed:\n  %s", strings.Join(failures, "\n  "))
	}
	return nil, nil
}

// IsUnreachable 判断错误是否为传输层失败。只有这类失败可以在等待 init 节点
// 期间安全重试；校验类错误必须快速失败。
func IsUnreachable(err error) bool {
	if err == nil {
		return false
	}
	var netErr net.Error
	if errors.As(err, &netErr) {
		return true
	}
	msg := strings.ToLower(err.Error())
	for _, s := range []string{
		"connection refused", "no such host", "i/o timeout", "connection reset",
		"network is unreachable", "no route to host", "context deadline exceeded",
		"tls handshake timeout",
	} {
		if strings.Contains(msg, s) {
			return true
		}
	}
	return false
}

// verifyIdentity 校验首跳 ConfigMap 中由 JWS 担保的身份字段（CA、clusterID）
// 并返回不含摘要的 Info。首跳的 TLS 未经认证，所以摘要字段不能在这里采信。
func verifyIdentity(cm *corev1.ConfigMap, opts Options, endpoint string) (*Info, error) {
	if cm == nil {
		return nil, fmt.Errorf("discovery: %s returned an empty cluster-info", endpoint)
	}
	// ① kubeconfig blob 的 JWS（上游约定）：签名通过才信任其中的 CA。
	ci, err := bootstrap.ParseClusterInfoConfigMap(cm, opts.Token)
	if err != nil {
		return nil, err
	}
	// ② CA 二次锁定（join 凭证里的 caCertHashes）。
	if err := bootstrap.VerifyCACertHashes(ci.CA, opts.CACertHashes); err != nil {
		return nil, err
	}
	info := &Info{CA: ci.CA, Endpoint: endpoint}

	// ③ 集群身份：必须公布且带 JWS，否则无法防伪造。
	rawID := strings.TrimSpace(cm.Data[ClusterIDKey])
	if rawID == "" {
		return nil, fmt.Errorf("discovery: cluster-info does not publish a clusterID; refusing to join")
	}
	sig, ok := cm.Data[ClusterIDJWSPrefix+opts.Token.ID]
	if !ok || sig == "" {
		return nil, fmt.Errorf("discovery: cluster identity in cluster-info has no signature; refusing to trust it")
	}
	if !bootstrap.VerifyDetachedSignature(sig, rawID, opts.Token) {
		return nil, fmt.Errorf("discovery: cluster identity signature verification failed (the cluster-info may have been tampered with)")
	}
	info.ClusterID = rawID
	if opts.ExpectedClusterID != "" && info.ClusterID != opts.ExpectedClusterID {
		return nil, fmt.Errorf("discovery: discovered clusterID=%s does not match expected %s; refusing to join",
			info.ClusterID, opts.ExpectedClusterID)
	}
	return info, nil
}

// verifyTrusted 校验经 CA 验证、token 认证读取的完整 cluster-info。
// 只在这里读取配置摘要字段：该响应的传输层可信，且 kubeconfig/clusterID
// 的 JWS 仍会再次核对。
func verifyTrusted(cm *corev1.ConfigMap, opts Options, endpoint string) (*Info, error) {
	info, err := verifyIdentity(cm, opts, endpoint)
	if err != nil {
		return nil, err
	}
	info.SharedConfigDigest = cm.Data[SharedConfigDigestKey]
	info.MasterConfigDigest = cm.Data[MasterConfigDigestKey]
	return info, nil
}

// endpointURL 把配置里的地址转成 https URL。
// 拒绝 http://：引导令牌以 Bearer 头随请求发送，明文传输会把它暴露给链路上的
// 任何一跳——cluster-info 的 JWS 只保证内容真实，不保护令牌本身。调用方
// （config 校验、join 命令）已经拒绝过明文端点，这里是防御纵深。
func endpointURL(endpoint string, port int) (string, error) {
	e := strings.TrimSpace(strings.TrimSuffix(endpoint, "/"))
	switch lower := strings.ToLower(e); {
	case strings.HasPrefix(lower, "https://"):
		return e, nil
	case strings.HasPrefix(lower, "http://"):
		return "", fmt.Errorf("discovery: refusing plaintext http:// endpoint %s: the bootstrap token would be sent in cleartext; use https:// instead", e)
	}
	if _, _, err := splitHostPort(e); err == nil {
		return "https://" + e, nil
	}
	return fmt.Sprintf("https://%s:%d", e, port), nil
}

// splitHostPort 是一个独立的小工具，让 endpointURL 保持可读。
func splitHostPort(s string) (string, string, error) {
	i := strings.LastIndex(s, ":")
	if i < 0 {
		return s, "", fmt.Errorf("no port")
	}
	return s[:i], s[i+1:], nil
}

// MasterEndpoints 按配置顺序返回要探测的地址。
// 使用 AllAddresses：matchAddresses 是 NAT 场景下的备用可达地址。
func MasterEndpoints(c *clusterconfig.Cluster) []string {
	if c == nil {
		return nil
	}
	var out []string
	for _, m := range c.Cluster.Hosts.Masters() {
		out = append(out, m.AllAddresses()...)
	}
	return out
}
