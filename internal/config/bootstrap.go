package config

import (
	"fmt"
	"strings"
)

// ApplyMasters 用显式 name=address 列表更新/追加 master 条目。
// 只更新已有 master 的地址，或追加新的纯 master；不会删除未列出的 master
// （删除节点仍走 -f 显式配置）。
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
