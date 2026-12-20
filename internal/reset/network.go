package reset

import (
	"context"
	"fmt"
	"path/filepath"

	clusterconfig "github.com/onmk613/kphase/internal/config"
	"github.com/onmk613/kphase/internal/constants"
	netpkg "github.com/onmk613/kphase/internal/network"
)

// ChainFamily 是 iptables 规则族。
type ChainFamily string

// 规则族取值。
const (
	FamilyIPv4 ChainFamily = "ipv4"
	FamilyIPv6 ChainFamily = "ipv6"
)

// NFTablesTarget 描述"要删掉哪个 nftables 表"。
type NFTablesTarget struct {
	// Family 是 ip / ip6 / inet 等 nftables family。
	Family string `json:"family"`
	// Name 是表名。
	Name string `json:"name"`
}

// IPTablesTarget 描述"要删掉哪些 iptables 链"。
// 用前缀而不是固定清单：Service 代理会按 Service 生成任意多的
// KUBE-SVC-xxx / KUBE-SEP-xxx 链，只有前缀是稳定的。
type IPTablesTarget struct {
	// Family 是 ipv4 或 ipv6。
	Family ChainFamily `json:"family"`
	// Table 是 nat / filter / mangle。
	Table string `json:"table"`
	// Prefix 是链名前缀（kphase 只管 KUBE-*）。
	Prefix string `json:"prefix"`
}

// NetworkTargets 是本机网络清理的完整清单。
// 它是"要删什么"的唯一来源：真实实现按它执行，替换实现记录它，
// DryRun 直接打印它——三者看到的是同一份数据。
//
// 清单只列 kphase 自己创建的对象：接口按精确名字删（kube-ipvs0、
// kphase0 等），不按前缀删——tun-*、veth-* 这类前缀会命中用户自己的
// VPN/容器接口，绝不能出现在这里。
type NetworkTargets struct {
	// IPTables 是要清理的 iptables/ip6tables 链前缀。
	IPTables []IPTablesTarget `json:"iptables,omitempty"`
	// NFTables 是要删除的 nftables 表（kube-proxy nftables 模式）。
	NFTables []NFTablesTarget `json:"nftables,omitempty"`
	// IPSetPrefixes 是要删除的 ipset 名字前缀（kube-router-*）。
	IPSetPrefixes []string `json:"ipsetPrefixes,omitempty"`
	// Links 是要删除的网络接口名（精确匹配）。
	Links []string `json:"links,omitempty"`
	// RoutesViaLinks 表示同时删除经由上述接口的路由。
	RoutesViaLinks bool `json:"routesViaLinks,omitzero"`
	// IPVS 表示清空**全部** IPVS 服务与规则。IPVS 没有按名字空间隔离的
	// 概念，kube-proxy/ipvs 与 kube-router 创建的服务也没有稳定前缀可区分，
	// 所以只能整体清空；本机上由其他人维护的 IPVS 服务会一并被删除。
	IPVS bool `json:"ipvs,omitzero"`
	// Paths 是 kphase 自己拥有的 CNI 配置/状态文件或目录。不能用整个
	// /etc/cni/net.d、/var/lib/cni 目录：plugin:none 时里面属于第三方 CNI。
	Paths []string `json:"paths,omitempty"`
}

// Describe 渲染成可读的清单（dry-run 与日志共用，输出顺序稳定）。
func (t NetworkTargets) Describe() []string {
	var out []string
	for _, target := range t.IPTables {
		out = append(out, fmt.Sprintf("%s %s table: all %s* chains", target.Family, target.Table, target.Prefix))
	}
	for _, target := range t.NFTables {
		out = append(out, fmt.Sprintf("nftables %s %s table", target.Family, target.Name))
	}
	for _, prefix := range t.IPSetPrefixes {
		out = append(out, "ipset "+prefix+"*")
	}
	for _, name := range t.Links {
		out = append(out, "network interface "+name)
	}
	if t.RoutesViaLinks {
		out = append(out, "routes via the interfaces above")
	}
	if t.IPVS {
		out = append(out, "all ipvs services and rules (including those not created by kphase)")
	}
	out = append(out, t.Paths...)
	return out
}

// NetworkCleaner 以原生方式清理网络状态。
// 实现不得调用 kube-router 等组件二进制：
// iptables、ipvs、netlink 全部用 Go 库，ipset 用内核工具 ipset(8)。
type NetworkCleaner interface {
	// CleanNetwork 清理清单中的全部网络状态，返回未清理成功的项。
	CleanNetwork(ctx context.Context, targets NetworkTargets) error
}

// managedCNIPaths 返回 kphase 在当前 CNI plugin 下确实拥有的文件/状态目录。
// plugin:none 一个都不能删；未知/空配置（例如读不到 cluster.yaml）也按
// 保守原则不删，让用户核对配置，而不是误伤第三方 CNI。
func managedCNIPaths(paths constants.Paths, plugin string) []string {
	if plugin != clusterconfig.PluginKubeRouter {
		return nil
	}
	return []string{
		filepath.Join(paths.CNIConfig(), netpkg.KubeRouterCNIConfigFileName),
		// 旧 release 使用过的单插件文件名；只有清理旧 kphase 部署时才会存在。
		filepath.Join(paths.CNIConfig(), "10-kuberouter.conf"),
		// kube-router 的 CNI 网络名固定为 kphase，host-local 的 IPAM 分配记录
		// 位于 <dataDir>/networks/<network>。只删这一个网络的状态。
		filepath.Join(paths.CNIData(), "networks", "kphase"),
	}
}

// DefaultNetworkTargets 返回 kphase 会在本机创建的网络状态清单。
func DefaultNetworkTargets(paths constants.Paths, cniPlugin string) NetworkTargets {
	return NetworkTargets{
		IPTables: []IPTablesTarget{
			{Family: FamilyIPv4, Table: "nat", Prefix: "KUBE-"},
			{Family: FamilyIPv4, Table: "filter", Prefix: "KUBE-"},
			{Family: FamilyIPv4, Table: "mangle", Prefix: "KUBE-"},
			{Family: FamilyIPv6, Table: "nat", Prefix: "KUBE-"},
			{Family: FamilyIPv6, Table: "filter", Prefix: "KUBE-"},
			{Family: FamilyIPv6, Table: "mangle", Prefix: "KUBE-"},
		},
		// kube-proxy 的 nftables 模式只使用自己的 ip/ip6 kube-proxy 表。
		NFTables: []NFTablesTarget{
			{Family: "ip", Name: "kube-proxy"},
			{Family: "ip6", Name: "kube-proxy"},
		},
		IPSetPrefixes: []string{"kube-router-"},
		// kube-bridge 是 kube-router v2.12 的 bridge CNI 使用的网桥，上游
		// setupKubeBridge/enableForwarding 也硬编码这个名字。保留 kphase0
		// 是为了清理曾用该名字旧模板创建的网桥。
		// 不删它，重装到新集群时 bridge 插件会拒绝 "already has an IP address
		// different from …"，Pod 永远起不来（真机实测，四轮验收都要手工删）。
		Links:          []string{"kube-ipvs0", "kube-bridge", "kube-dummy-if", "kphase0"},
		RoutesViaLinks: true,
		// 清空全部 IPVS 服务：见 NetworkTargets.IPVS 的说明。
		IPVS:  true,
		Paths: managedCNIPaths(paths, cniPlugin),
	}
}
