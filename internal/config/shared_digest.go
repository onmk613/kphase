package config

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/onmk613/kphase/internal/jsonx"
)

// sharedConfigView 是所有节点必须一致的那部分配置。节点本地基线（node.*）、
// 每节点自己的 worker 配置（worker.kubelet、runtime 的本地设置）与 worker host
// 条目有意不包含在这里：每台节点可以有自己的一份 cluster.yaml。
type sharedConfigView struct {
	MasterHosts       []Host      `json:"masterHosts"`
	Endpoint          string      `json:"endpoint"`
	APIServerPort     int         `json:"apiServerPort"`
	KubernetesVersion string      `json:"kubernetesVersion"`
	Network           NetworkSpec `json:"network"`
	// WorkerArtifacts 是 worker.runtime 下的版本/镜像覆盖。它们原先属于
	// images.*（全节点共享），现在仍必须全节点一致，因此单独进入共享摘要。
	WorkerArtifacts runtimeArtifactView `json:"workerArtifacts"`
}

// runtimeArtifactView 只包含 worker.runtime 中影响离线物料版本的覆盖字段；
// root、registry、systemdCgroup 等本机设置不参与共享摘要。
type runtimeArtifactView struct {
	ContainerdVersion string `json:"containerdVersion"`
	RuncVersion       string `json:"runcVersion"`
	CNIPluginsVersion string `json:"cniPluginsVersion"`
	PauseVersion      string `json:"pauseVersion"`
	PauseImage        string `json:"pauseImage"`
}

// masterConfigView 是各 master 上必须一致的配置（控制面与集群附加组件）。
type masterConfigView struct {
	ControlPlane ControlPlaneSpec `json:"controlPlane"`
	Addons       AddonsSpec       `json:"addons"`
}

// SharedConfigDigest 返回所有节点必须一致的共享配置摘要。摘要覆盖完整
// master host 条目、controlPlane.endpoint、apiServer.port、kubernetesVersion、
// cluster.network.*、worker.runtime 的物料版本覆盖；node.*、worker 的本地
// 设置、worker host 和 clusterID 不参与。
func SharedConfigDigest(c *Cluster) (string, error) {
	if c == nil {
		return "", fmt.Errorf("shared configuration is empty")
	}
	SetDefaults(c)
	masters := make([]Host, 0, len(c.Cluster.Hosts.Masters()))
	for _, host := range c.Cluster.Hosts.Masters() {
		host.Roles = append([]Role(nil), host.Roles...)
		slices.Sort(host.Roles)
		host.MatchAddresses = append([]string(nil), host.MatchAddresses...)
		sort.Strings(host.MatchAddresses)
		host.Taints = append([]string(nil), host.Taints...)
		sort.Strings(host.Taints)
		host.NodeName = host.NodeNameSource()
		masters = append(masters, host)
	}
	sort.Slice(masters, func(i, j int) bool { return masters[i].Name < masters[j].Name })
	view := sharedConfigView{
		MasterHosts:       masters,
		Endpoint:          strings.TrimSpace(c.ControlPlane.Endpoint),
		APIServerPort:     c.APIServerPort(),
		KubernetesVersion: versionInputBody(c.KubernetesVersion),
		Network:           canonicalDigestNetwork(c.Cluster.Network),
		WorkerArtifacts: runtimeArtifactView{
			ContainerdVersion: versionInputBody(c.Worker.Runtime.Containerd.Version),
			RuncVersion:       versionInputBody(c.Worker.Runtime.Runc.Version),
			CNIPluginsVersion: versionInputBody(c.Worker.Runtime.CNIPlugins.Version),
			PauseVersion:      versionInputBody(c.Worker.Runtime.Pause.Version),
			PauseImage:        c.Worker.Runtime.Pause.Image,
		},
	}
	return digestJSON(view)
}

// MasterConfigDigest 返回仅 master 之间必须一致的控制面/etcd/审计/addons
// 配置摘要。worker 不需要计算它；master join 与 master repair 用它发现漂移。
func MasterConfigDigest(c *Cluster) (string, error) {
	if c == nil {
		return "", fmt.Errorf("shared configuration is empty")
	}
	SetDefaults(c)
	cp, err := canonicalDigestControlPlane(c.ControlPlane)
	if err != nil {
		return "", err
	}
	addons := c.Addons
	addons.CoreDNS.Version = versionInputBody(addons.CoreDNS.Version)
	return digestJSON(masterConfigView{ControlPlane: cp, Addons: addons})
}

// canonicalDigestNetwork 把“语义相同但原始字段不同”的网络配置收敛成一种
// 摘要形态：enabled 缺省(true)与显式 true 相同；禁用后的其他字段按文档不
// 生效，不参与摘要；版本只比较去掉前导 v 的主体。
func canonicalDigestNetwork(network NetworkSpec) NetworkSpec {
	if network.KubeRouter.Enabled == nil || *network.KubeRouter.Enabled {
		network.KubeRouter.Enabled = nil
		network.KubeRouter.Version = versionInputBody(network.KubeRouter.Version)
	} else {
		network.KubeRouter = KubeRouterSpec{Enabled: new(false)}
	}
	if network.KubeProxy.Enabled == nil || *network.KubeProxy.Enabled {
		network.KubeProxy.Enabled = nil
	} else {
		network.KubeProxy = KubeProxySpec{Enabled: new(false)}
	}
	return network
}

// canonicalDigestControlPlane 返回仅由生效语义决定的控制面摘要视图。
// 尤其注意：
//   - external etcd 下 local.* 被忽略，不能制造假漂移；
//   - 未启用 kubeVip 时 nil 与 {enabled:false}（以及禁用的残留字段）等价；
//   - 审计策略文件按实际内容参与摘要，不按路径。
func canonicalDigestControlPlane(cp ControlPlaneSpec) (ControlPlaneSpec, error) {
	if cp.Etcd.IsExternal() {
		cp.Etcd.Local = LocalEtcdSpec{}
	} else {
		cp.Etcd.Local.Version = versionInputBody(cp.Etcd.Local.Version)
	}
	if cp.KubeVIP == nil || !cp.KubeVIP.Enabled {
		cp.KubeVIP = nil
	} else {
		vip := *cp.KubeVIP
		vip.Version = versionInputBody(vip.Version)
		cp.KubeVIP = &vip
	}
	if cp.Audit.PolicyFile != "" {
		// 摘要按实际生效的策略内容计算：文件改内容会改摘要，仅换一个内容相同
		// 的文件路径不会。普通 Validate 不读取这个 master 本机文件，这里必须
		// 自己解析并校验，读不到就报错，不能把空内容当成"使用内置默认策略"。
		policy, err := cp.Audit.EffectivePolicy()
		if err != nil {
			return ControlPlaneSpec{}, fmt.Errorf("read controlPlane.audit.policyFile %q: %w", cp.Audit.PolicyFile, err)
		}
		cp.Audit.Policy = policy
		cp.Audit.PolicyFile = ""
	}
	return cp, nil
}

func digestJSON(v any) (string, error) {
	data, err := jsonx.MarshalFrozenV1(v)
	if err != nil {
		return "", fmt.Errorf("marshal shared configuration digest: %w", err)
	}
	sum := sha256.Sum256(data)
	return "sha256:" + hex.EncodeToString(sum[:]), nil
}
