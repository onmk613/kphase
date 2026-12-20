package config

import (
	"bytes"
	"fmt"
	"strings"

	"github.com/onmk613/kphase/internal/jsonx"
)

// Topology 是集群拓扑的非敏感视图：节点清单、外部入口与 apiserver 端口。
// 它保存在 kube-system/kphase-cluster，只被 master 读取；worker 不直接读它。
type Topology struct {
	Hosts             Hosts    `json:"hosts"`
	ExternalEndpoints []string `json:"externalEndpoints,omitempty"`
	APIServerPort     int      `json:"apiServerPort"`
}

// Topology 返回当前配置的拓扑视图。
func (c *Cluster) Topology() Topology {
	if c == nil {
		return Topology{}
	}
	return Topology{
		Hosts:             append(Hosts(nil), c.Cluster.Hosts...),
		ExternalEndpoints: append([]string(nil), c.ControlPlane.ExternalEndpoints...),
		APIServerPort:     c.APIServerPort(),
	}
}

// MarshalTopology 把拓扑序列化为 JSON（用于 ConfigMap data）。
func (t Topology) Marshal() (string, error) {
	data, err := jsonx.Marshal(t)
	if err != nil {
		return "", fmt.Errorf("marshal topology: %w", err)
	}
	return string(data), nil
}

// ParseTopology 解析 kube-system/kphase-cluster 里的 topology。
func ParseTopology(data []byte) (*Topology, error) {
	if len(bytes.TrimSpace(data)) == 0 {
		return nil, nil
	}
	t := &Topology{}
	if err := jsonx.Unmarshal(data, t); err != nil {
		return nil, fmt.Errorf("parse topology: %w", err)
	}
	return t, nil
}

// MergeTopology 把集群内 topology 合并进本地配置：只补齐本地缺失的 host，
// 保留本地已有条目（本地配置可能是更新的 -f 提交），并补齐空的外部入口。
// apiserver 端口不可变，不一致直接报错。
func MergeTopology(c *Cluster, t *Topology) error {
	if c == nil {
		return fmt.Errorf("merge topology: cluster configuration is empty")
	}
	if t == nil {
		return nil
	}
	if t.APIServerPort > 0 && t.APIServerPort != c.APIServerPort() {
		return fmt.Errorf("topology apiserver port %d does not match local configuration (%d): the port is immutable; verify the configuration source",
			t.APIServerPort, c.APIServerPort())
	}
	if len(c.ControlPlane.ExternalEndpoints) == 0 && len(t.ExternalEndpoints) > 0 {
		c.ControlPlane.ExternalEndpoints = append([]string(nil), t.ExternalEndpoints...)
	}
	for _, remote := range t.Hosts {
		if _, exists := c.Cluster.Hosts.FindHost(remote.Name); exists {
			continue
		}
		c.Cluster.Hosts = append(c.Cluster.Hosts, remote)
	}
	SetDefaults(c)
	res := Validate(c)
	if err := res.Err(); err != nil {
		return fmt.Errorf("invalid configuration after merging topology: %w", err)
	}
	c.Warnings = append([]string(nil), res.Warnings...)
	return nil
}

// Clone 通过序列化/反序列化复制一份配置，避免对调用方对象做原地修改。
func Clone(c *Cluster) (*Cluster, error) {
	if c == nil {
		return nil, fmt.Errorf("clone cluster configuration: configuration is empty")
	}
	data, err := MarshalCluster(c)
	if err != nil {
		return nil, err
	}
	return LoadCluster(data)
}

// ApplyMasters 用显式 name=address 列表更新/追加 master 条目。
// 只更新已有 master 的地址，或追加新的纯 master；不会删除未列出的 master
// （删除节点仍走 -f 显式配置）。这是 worker 无 topology 读权限时的显式
// 拓扑更新入口。
func ApplyMasters(c *Cluster, specs []string) error {
	if c == nil {
		return fmt.Errorf("update master list: cluster configuration is empty")
	}
	seen := map[string]bool{}
	for i, spec := range specs {
		raw := strings.TrimSpace(spec)
		if raw == "" {
			continue
		}
		name, address, ok := strings.Cut(raw, "=")
		name = strings.TrimSpace(name)
		address = strings.TrimSpace(address)
		if !ok || name == "" || address == "" {
			return fmt.Errorf("--masters[%d]=%q must be name=address", i+1, spec)
		}
		if seen[name] {
			return fmt.Errorf("duplicate node %q in --masters", name)
		}
		seen[name] = true
		if host, ok := c.Cluster.Hosts.FindHost(name); ok {
			if !host.IsMaster() {
				return fmt.Errorf("node %q is not a master; --masters cannot modify worker entries", name)
			}
			host.Address = address
			continue
		}
		c.Cluster.Hosts = append(c.Cluster.Hosts, Host{
			Name:    name,
			Address: address,
			Roles:   []Role{RoleMaster},
		})
	}
	SetDefaults(c)
	res := Validate(c)
	if err := res.Err(); err != nil {
		return fmt.Errorf("invalid configuration after updating via --masters: %w", err)
	}
	c.Warnings = append([]string(nil), res.Warnings...)
	return nil
}
