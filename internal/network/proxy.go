package network

import (
	"fmt"

	clusterconfig "github.com/onmk613/kphase/internal/config"
	"github.com/onmk613/kphase/internal/render"
	"github.com/onmk613/kphase/internal/util/fsutil"
)

// Health 描述网络层某个组件的健康端点。
type Health struct {
	// Component 是所属组件名。
	Component string
	// Scheme 是 http 或 https。
	Scheme string
	// Address 是 host:port。
	Address string
	// Path 是端点路径。
	Path string
}

// kubelet 挂载的 ServiceAccount 凭据在 Pod 内的路径。
const (
	// ServiceAccountTokenPath 是 Pod 的 ServiceAccount 投射令牌路径。
	ServiceAccountTokenPath = "/var/run/secrets/kubernetes.io/serviceaccount/token"
	// ServiceAccountCAPath 是与令牌一同挂载的集群 CA 包。
	ServiceAccountCAPath = "/var/run/secrets/kubernetes.io/serviceaccount/ca.crt"
	// DaemonSetKubeconfigKey 是存放 kubeconfig 的 ConfigMap 键。
	DaemonSetKubeconfigKey = "kubeconfig.conf"
	// DaemonSetCNIConfKey 是存放 kube-router CNI 基础模板的 ConfigMap 键。
	DaemonSetCNIConfKey = "cni-conf.json"
)

// serviceAccountKubeconfig 返回 hostNetwork Pod 用 SA token 访问本机 apiserver 的 kubeconfig。
// 使用 127.0.0.1 避免依赖 ClusterIP；文件不含密钥，可放入 ConfigMap。
func serviceAccountKubeconfig(user, server string) []byte {
	return []byte(fmt.Sprintf(`# %s runs with hostNetwork: server is fixed to %s; identity is the Pod's own ServiceAccount token.
apiVersion: v1
kind: Config
clusters:
  - name: kphase-local
    cluster:
      server: %s
      certificate-authority: %s
users:
  - name: %s
    user:
      tokenFile: %s
contexts:
  - name: kphase-local
    context:
      cluster: kphase-local
      user: %s
current-context: kphase-local
`, user, server, server, ServiceAccountCAPath, user, ServiceAccountTokenPath, user))
}

// String 渲染探针 URL。
func (h Health) String() string { return fmt.Sprintf("%s://%s%s", h.Scheme, h.Address, h.Path) }

// Plan 是网络层在单个节点上的完整期望状态。
type Plan struct {
	// Objects 是集群级对象，按创建顺序排列。
	Objects []render.Object
	// Healths 是网络组件的健康端点。
	Healths []Health
}

// Build 返回本节点的网络期望状态（集群对象 + 健康端点）。
// CNI 配置由网络插件自己生成和维护，kphase 不再写 /etc/cni/net.d。
// 网络对象的统一归属标签：prune 按标签列对象，不依赖本地状态文件。
const (
	// managedByLabel 标记对象由 kphase 管理。
	managedByLabel = "app.kubernetes.io/managed-by"
	// managedByValue 是 managedByLabel 的固定值。
	managedByValue = "kphase"
	// networkComponentLabel 标记对象属于网络层。
	networkComponentLabel = "kphase.io/component"
	// networkComponentValue 是 networkComponentLabel 的固定值。
	networkComponentValue = "network"
)

// managedLabels 返回带归属标签的副本。
func managedLabels(base map[string]string) map[string]string {
	out := make(map[string]string, len(base)+2)
	for k, v := range base {
		out[k] = v
	}
	out[managedByLabel] = managedByValue
	out[networkComponentLabel] = networkComponentValue
	return out
}

// ManagedSelector 是列出网络层全部对象的 label selector。
func ManagedSelector() string {
	return managedByLabel + "=" + managedByValue + "," + networkComponentLabel + "=" + networkComponentValue
}

func Build(c *render.Context) (*Plan, error) {
	if c == nil || c.Cluster == nil {
		return nil, fmt.Errorf("network: missing cluster configuration")
	}
	cfg := c.Cluster.Network

	var objects []render.Object
	var healths []Health
	// 纯控制面 master 不跑 CNI；只把集群级对象（kube-router/kube-proxy 的
	// DS/RBAC/ConfigMap）交给 apiserver。
	worker := c.Host != nil && c.Host.IsWorker()

	// ---- CNI 插件 ----
	switch cfg.Plugin {
	case clusterconfig.PluginKubeRouter:
		kr := &kubeRouter{}
		objSet, err := kr.Objects(c)
		if err != nil {
			return nil, err
		}
		objects = append(objects, objSet.Objects()...)
		if worker {
			// kube-router 负责 CNI，必须探活（附录 A：20244）。
			healths = append(healths, kr.Health(c)...)
		}
	case clusterconfig.PluginNone:
		// CNI 完全由用户部署的插件管理，kphase 不创建 kube-router。
	default:
		return nil, fmt.Errorf("unknown network.plugin %q: expected %s or %s", cfg.Plugin, clusterconfig.PluginKubeRouter, clusterconfig.PluginNone)
	}

	// ---- Service 代理 ----
	// 与 CNI 插件解耦：plugin=none 时仍默认部署 kube-proxy；使用自带
	// kube-proxy replacement 的 CNI 时用 network.kubeProxy.enabled=false 关闭。
	proxyPlan, err := kubeProxyPlan(c)
	if err != nil {
		return nil, err
	}
	objects = append(objects, proxyPlan.Objects...)
	// 纯控制面 master 不运行 kubelet，也就不会跑 kube-proxy DaemonSet；
	// 把它的健康端点加进来会让 network.Check 永远失败、每次 repair 都重跑。
	if worker {
		healths = append(healths, proxyPlan.Healths...)
	}

	objects, err = dedupObjects(objects)
	if err != nil {
		return nil, err
	}
	return &Plan{
		Objects: objects,
		Healths: dedupHealths(healths),
	}, nil
}

// dedupObjects 去重并校验对象内容一致。
func dedupObjects(in []render.Object) ([]render.Object, error) {
	seen := map[string]string{}
	out := make([]render.Object, 0, len(in))
	for _, o := range in {
		data, err := o.Data()
		if err != nil {
			return nil, err
		}
		sum := fsutil.SHA256Bytes(data)
		if prev, ok := seen[o.Ref()]; ok {
			if prev != sum {
				return nil, fmt.Errorf("network: cluster object %s was rendered twice with different content", o.Ref())
			}
			continue
		}
		seen[o.Ref()] = sum
		out = append(out, o)
	}
	return out, nil
}

// dedupHealths 移除重复的健康端点。
func dedupHealths(in []Health) []Health {
	seen := map[string]bool{}
	out := make([]Health, 0, len(in))
	for _, h := range in {
		key := h.String()
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, h)
	}
	return out
}
