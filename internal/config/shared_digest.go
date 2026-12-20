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

// sharedConfigView 是所有节点必须一致的那部分配置。node.*、hooks 与 worker
// 自身条目有意不包含在这里：每台节点可以有自己的一份 cluster.yaml。
type sharedConfigView struct {
	MasterHosts       []Host      `json:"masterHosts"`
	ExternalEndpoints []string    `json:"externalEndpoints"`
	APIServerPort     int         `json:"apiServerPort"`
	KubernetesVersion string      `json:"kubernetesVersion"`
	Network           NetworkSpec `json:"network"`
	Images            ImagesSpec  `json:"images"`
}

// masterConfigView 是各 master 上必须一致的配置（控制面与集群附加组件）。
type masterConfigView struct {
	ControlPlane ControlPlaneSpec `json:"controlPlane"`
	Addons       AddonsSpec       `json:"addons"`
}

// SharedConfigDigest 返回所有节点必须一致的共享配置摘要。摘要覆盖完整
// master host 条目、externalEndpoints、apiServer.port、kubernetesVersion、
// network.* 与 images.*；node.*、顶层 hooks、worker host 和 clusterID 不参与。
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
		ExternalEndpoints: append([]string(nil), c.ControlPlane.ExternalEndpoints...),
		APIServerPort:     c.APIServerPort(),
		KubernetesVersion: strings.TrimSpace(c.KubernetesVersion),
		Network:           c.Network,
		Images:            c.Images,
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
	return digestJSON(masterConfigView{ControlPlane: c.ControlPlane, Addons: c.Addons})
}

func digestJSON(v any) (string, error) {
	data, err := jsonx.MarshalFrozenV1(v)
	if err != nil {
		return "", fmt.Errorf("marshal shared configuration digest: %w", err)
	}
	sum := sha256.Sum256(data)
	return "sha256:" + hex.EncodeToString(sum[:]), nil
}
