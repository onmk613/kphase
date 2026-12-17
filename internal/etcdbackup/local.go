package etcdbackup

import (
	"errors"
	"fmt"
	"strings"

	"github.com/onmk613/kphase/internal/bom"
	clusterconfig "github.com/onmk613/kphase/internal/config"
	"github.com/onmk613/kphase/internal/constants"
	"github.com/onmk613/kphase/internal/etcd"
	"github.com/onmk613/kphase/internal/execx"
	"github.com/onmk613/kphase/internal/identity"
	"github.com/onmk613/kphase/internal/util/fsutil"
)

// ErrExternalEtcd 表示集群配置用的是外部 etcd。
var ErrExternalEtcd = errors.New("external etcd 不由 kphase 托管")

// defaultRunner 返回生产命令执行器（Runner 为 nil 时的兜底）。
func defaultRunner() Runner { return execx.Default() }

// Local 描述本机在堆叠 etcd 中的身份，由 cluster.yaml 与 node.yaml 解析。
// create/restore 共用它做前置判断：本机必须是堆叠 etcd 的 master。
type Local struct {
	// Provider 是 internal/etcd 的形态提供者（端点、TLS、数据目录、unit 名）。
	Provider etcd.Provider
	// NodeName 是 etcd 成员名（unit 的 --name），与安装时写入的一致。
	NodeName string
	// ClusterID / Release 来自 node.yaml（安装时写入）。
	ClusterID string
	Release   string
	// DataDir 是本机 etcd 数据目录（已按 --data-dir/路径前缀解析）。
	DataDir string
	// ServiceName 是本机 etcd 的 systemd unit。
	ServiceName string
	// MemberCount 是 cluster.yaml 声明的 master 数（= 堆叠 etcd 成员数）。
	MemberCount int
	// PeerURL 是本机 peer URL。
	PeerURL string
	// InitialCluster 列出全部 master 的 name=peerURL（etcdutl restore 用）。
	InitialCluster []string
}

// ResolveLocal 解析本机在堆叠 etcd 中的身份。
//
// 刻意不依赖集群可达：恢复场景下 apiserver/etcd 可能都已宕机，闸门只能读本机
// 文件（node.yaml）与 cluster.yaml。成员数也从配置取而不是 MemberList：快照
// 恢复往往在 etcd 不可用时执行，那时查不到成员列表。
func ResolveLocal(cluster *clusterconfig.Cluster, paths constants.Paths) (*Local, error) {
	if cluster == nil {
		return nil, errors.New("需要集群配置（cluster.yaml）：请用 -f 指定或确认本机缓存存在")
	}
	if cluster.ControlPlane.Etcd.IsExternal() {
		return nil, fmt.Errorf("%w：external etcd 请用它自己的备份机制（etcdctl snapshot save --endpoints ... 指向 controlPlane.etcd.external.endpoints）；kphase etcd snapshot 只支持堆叠 etcd", ErrExternalEtcd)
	}
	// 身份文件严格读取：破坏性命令不能带着一份损坏的 node.yaml 继续。
	node, err := (&identity.Store{Dir: paths.Kphase()}).Load()
	if err != nil {
		return nil, err
	}
	if node == nil {
		return nil, fmt.Errorf("本机没有 %s：只有已安装的堆叠 etcd master 才能执行该命令（worker 没有 etcd 成员）", paths.NodeConfig())
	}
	resolver := &identity.Resolver{NodeConfigPath: paths.NodeConfig()}
	res, err := resolver.Resolve(cluster, "", false)
	if err != nil {
		return nil, err
	}
	if res.Host == nil || !res.Host.IsMaster() {
		return nil, fmt.Errorf("本机（%s）不是 master：堆叠 etcd 只运行在 master 上，快照与恢复必须在 master 执行", node.NodeName)
	}
	// 成员名与 unit 的 --name 同源：安装时 plan.NodeName = NodeNameOf(…)，优先
	// node.yaml 记录的名字，这样主机名在安装后变过也不会恢复出对不上的成员名。
	nodeName := clusterconfig.NodeNameOf("", res.NodeConfig, res.Host)
	prov, err := etcd.NewProvider(cluster, res.Host, paths, nodeName)
	if err != nil {
		return nil, err
	}
	local := prov.Local()
	if !local.Member {
		return nil, fmt.Errorf("本机 %q 不运行 etcd 成员：无法创建或恢复快照", nodeName)
	}
	dataDir := cluster.WithDataDirs(paths).EtcdData()

	l := &Local{
		Provider:       prov,
		NodeName:       nodeName,
		ClusterID:      node.ClusterID,
		Release:        node.Release,
		DataDir:        dataDir,
		ServiceName:    local.ServiceName,
		MemberCount:    len(cluster.Cluster.Hosts.Masters()),
		InitialCluster: make([]string, 0, len(cluster.Cluster.Hosts.Masters())),
	}
	if len(local.PeerURLs) > 0 {
		l.PeerURL = local.PeerURLs[0]
	}
	if l.ServiceName == "" {
		l.ServiceName = etcd.ServiceName
	}
	// --initial-cluster：本机用真实成员名，其余 master 用不依赖对端主机名的
	// NodeNameOrName（它只是 WAL 里的标签，对端起来后会通过 raft 发布自己的名字；
	// 真正决定互连的是 peer URL）。
	for i := range cluster.Cluster.Hosts {
		h := &cluster.Cluster.Hosts[i]
		if !h.IsMaster() {
			continue
		}
		name := h.NodeNameOrName()
		peer := etcd.PeerURLs([]string{h.Address})
		if len(peer) == 0 {
			return nil, fmt.Errorf("master %s 没有地址：无法生成 --initial-cluster；请检查 cluster.yaml 的 hosts[].address", h.Name)
		}
		if h.Name == res.Host.Name {
			name = nodeName
			l.InitialCluster = append(l.InitialCluster, name+"="+l.PeerURL)
			continue
		}
		l.InitialCluster = append(l.InitialCluster, name+"="+peer[0])
	}
	if l.PeerURL == "" {
		return nil, fmt.Errorf("本机 %s 没有 peer URL：无法生成 --initial-advertise-peer-urls；请检查 cluster.yaml 的 hosts[].address", nodeName)
	}
	return l, nil
}

// InitialClusterString 返回 etcdutl --initial-cluster 的取值。
func (l *Local) InitialClusterString() string { return strings.Join(l.InitialCluster, ",") }

// KubernetesVersion 返回集群生效的 Kubernetes 版本（配置覆盖优先，否则 BOM 默认）。
func KubernetesVersion(cluster *clusterconfig.Cluster) string {
	if cluster != nil {
		if v := strings.TrimSpace(cluster.KubernetesVersion); v != "" {
			return v
		}
	}
	return bom.MustLoad().Kubernetes
}

// ClientConfig 返回访问本机 etcd 的参数：只用 127.0.0.1，避免快照流量绕到
// 其他成员；TLS 仍来自 Provider（kphase-client 证书）。
func (l *Local) ClientConfig() (etcd.Config, error) {
	cfg, err := l.Provider.ClientConfig()
	if err != nil {
		return cfg, err
	}
	return etcd.Config{
		Endpoints: []string{fmt.Sprintf("https://127.0.0.1:%d", constants.EtcdClientPort)},
		TLS:       cfg.TLS,
	}, nil
}

// CheckPKI 确认访问本机 etcd 的客户端三件套都在。
// 提前检查而不是等 TLS 握手失败：握手错误只会说 "broken pipe"/"tls: bad certificate"，
// 运维定位不到“certs phase 没完成”这一层。
func CheckPKI(files etcd.TLSFiles) error {
	if err := files.Validate(); err != nil {
		return err
	}
	if files.Empty() {
		return nil
	}
	missing := make([]string, 0, 3)
	for _, p := range []string{files.CAFile, files.CertFile, files.KeyFile} {
		if !fsutil.IsRegularFile(p) {
			missing = append(missing, p)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("本机缺少 etcd 客户端证书：%s；堆叠 etcd 的 master 应由 certs phase 写入 /etc/kubernetes/pki/etcd/{ca.crt,kphase-client.crt,kphase-client.key}，请先执行 kphase node repair", strings.Join(missing, "、"))
	}
	return nil
}
