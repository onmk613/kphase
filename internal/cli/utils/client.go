package utils

import (
	"fmt"
	"strings"
	"time"

	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/clientcmd"

	"github.com/onmk613/kphase/internal/cli/options"
	clusterconfig "github.com/onmk613/kphase/internal/config"
	"github.com/onmk613/kphase/internal/constants"
	"github.com/onmk613/kphase/internal/util/fsutil"
)

// DefaultClientTimeout 是集群级命令单次请求的上限。
// 以前不设超时：`status` 作为"排障眼睛"恰在 apiserver 黑洞时最需要快速返回，
// 却会阻塞到 TCP 连接超时（分钟级）。没有流式调用（exec/watch/port-forward），
// 因此全局超时不会截断任何长连接。
const DefaultClientTimeout = 30 * time.Second

// KubernetesClientAt 从 kubeconfig 文件构造 clientset，并可覆盖 server 地址。
// endpoint 为空时与 KubernetesClient 完全一致；非空时只改 Host，客户端认证
// （kubelet.conf 的 system:node 证书）保持不变。worker 的 local-proxy 故障时，
// `node repair --api-server-endpoint <master>:<port>` 用它直连 apiserver。
func KubernetesClientAt(path, endpoint string) (kubernetes.Interface, error) {
	cfg, err := clientcmd.BuildConfigFromFlags("", path)
	if err != nil {
		return nil, fmt.Errorf("failed to read kubeconfig %s: %w", path, err)
	}
	cfg.Timeout = DefaultClientTimeout
	if raw := strings.TrimSpace(endpoint); raw != "" {
		if strings.HasPrefix(strings.ToLower(raw), "http://") {
			return nil, fmt.Errorf("--api-server-endpoint refuses plaintext http:// %q: client credentials would be sent in plaintext", raw)
		}
		host, ok := clusterconfig.NormalizeEndpoint(raw, constants.APIServerPort)
		if !ok {
			return nil, fmt.Errorf("--api-server-endpoint %q is not a valid host:port", raw)
		}
		cfg.Host = host
	}
	client, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return nil, fmt.Errorf("failed to build Kubernetes client: %w", err)
	}
	return client, nil
}

// NewClusterClient 构造集群级命令使用的 Kubernetes 客户端。
// 顺序：--kubeconfig → 本机 /etc/kubernetes/admin.conf。--kubeconfig 让
// reset --leave 在本机 apiserver 已损坏时仍能通过远端 master 退群；
// 堡垒机场景（把 kphase 放在集群外、用导出的 operator kubeconfig 执行只读
// 命令）也依赖它。
func NewClusterClient(opts *options.GlobalOptions) (kubernetes.Interface, error) {
	path := strings.TrimSpace(opts.KubeconfigPath)
	if path == "" {
		path = opts.Paths().KubeconfigPath(constants.AdminKubeconfigName)
	}
	if !fsutil.FileExists(path) {
		return nil, fmt.Errorf("admin kubeconfig from a master is required: %s does not exist; cluster-level commands must run as root on a master, or specify --kubeconfig", path)
	}
	client, err := KubernetesClientAt(path, opts.APIEndpoint)
	if err != nil {
		return nil, fmt.Errorf("admin kubeconfig from a master is required: %w", err)
	}
	return client, nil
}

// InstallClient 返回本节点上可用于 `kphase init` / `kphase join` 集群级阶段的最佳凭据。
// 顺序：--kubeconfig → admin.conf（master，kubeconfig phase 写出）→ kubelet.conf
// （worker，TLS Bootstrap 的产物，身份是 system:node:<name>）。
func InstallClient(opts *options.GlobalOptions) (kubernetes.Interface, error) {
	client, err := NewClusterClient(opts)
	if err == nil {
		return client, nil
	}
	if opts.KubeconfigPath == "" {
		kubelet := opts.Paths().KubeconfigPath(constants.KubeletKubeconfigName)
		if fsutil.FileExists(kubelet) {
			return KubernetesClientAt(kubelet, opts.APIEndpoint)
		}
	}
	return nil, err
}
