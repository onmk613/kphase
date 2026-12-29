package identity

import (
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"sort"
	"strings"

	clusterconfig "github.com/onmk613/kphase/internal/config"
	"github.com/onmk613/kphase/internal/constants"
	"github.com/onmk613/kphase/internal/util/stringsx"
)

// Resolver 按 package 注释里的三级优先级解析本机节点身份：
// --node 指定 → node.yaml → 网卡地址匹配。
// 所有外部输入（网卡、主机名、身份文件路径、集群探测）都可注入：调用方必须
// 注入假实现，不依赖运行环境的主机网卡。
type Resolver struct {
	// Lister 枚举本机网卡。为 nil 时使用 DefaultInterfaceLister。
	Lister InterfaceLister
	// Hostname 返回本机主机名。为 nil 时使用 Hostname。
	Hostname func() (string, error)
	// NodeConfigPath 覆盖节点身份文件的位置。
	// 为空表示 constants.NodeConfigFile。
	NodeConfigPath string
}

// Result 是身份识别的结果。
type Result struct {
	// Host 是集群配置中匹配到的节点条目。
	Host *clusterconfig.Host
	// Address 是标识本机的地址。
	Address string
	// KubeletNodeName 是本机实际的 NodeName（kubelet/etcd/证书 CN），由
	// Host.NodeName 策略与本机 hostname 计算得到。
	KubeletNodeName string
	// NodeConfig 是已安装的节点身份（存在且可用时）。
	NodeConfig *clusterconfig.NodeConfig
	// Warnings 列出非致命发现（地址不在本机、主机名不一致等）。
	Warnings []string
}

// NodeName 返回解析出的节点名。
func (r *Result) NodeName() string {
	if r == nil {
		return ""
	}
	if r.KubeletNodeName != "" {
		return r.KubeletNodeName
	}
	if r.Host != nil {
		return r.Host.NodeNameOrName()
	}
	if r.NodeConfig != nil {
		return r.NodeConfig.NodeName
	}
	return ""
}

// NodeConfigFile 返回生效的节点身份文件路径。
func (r *Resolver) nodeConfigFile() string {
	if r != nil && r.NodeConfigPath != "" {
		return r.NodeConfigPath
	}
	return constants.NodeConfigFile
}

func (r *Resolver) lister() InterfaceLister {
	if r != nil && r.Lister != nil {
		return r.Lister
	}
	return DefaultInterfaceLister
}

func (r *Resolver) hostname() (string, error) {
	if r != nil && r.Hostname != nil {
		return r.Hostname()
	}
	return Hostname()
}

// fillNodeName 用 Host.NodeName 策略和本机 hostname 填充实际 NodeName。
func (r *Resolver) fillNodeName(host *clusterconfig.Host, res *Result) {
	if host == nil || res == nil {
		return
	}
	hostname, err := r.hostname()
	if err != nil {
		hostname = ""
	}
	res.KubeletNodeName = host.EffectiveNodeName(hostname)
}

// Resolve 确定本机节点身份。
// override 是 --node 的取值；force 是 --allow-address-mismatch，只影响 override 的地址校验。
func (r *Resolver) Resolve(cfg *clusterconfig.Cluster, override string, force bool) (*Result, error) {
	installed, warnings := r.loadInstalledNodeConfig()
	return r.ResolveWithInstalled(cfg, override, force, installed, warnings)
}

// ResolveWithInstalled 使用调用方已经读到的 node.yaml 解析身份。
// 需要“先读一次、再判断是否安装”的调用方（如 node repair --allow-release-mismatch）用它避免重复读盘；
// warnings 是读取 node.yaml 时产生的非致命提示。
func (r *Resolver) ResolveWithInstalled(cfg *clusterconfig.Cluster, override string, force bool, installed *clusterconfig.NodeConfig, warnings []string) (*Result, error) {
	if cfg == nil {
		return nil, fmt.Errorf("cluster configuration is empty; cannot determine this machine's identity")
	}
	interfaces, err := r.interfaces()
	if err != nil {
		return nil, err
	}

	// 第 1 优先：--node 手动指定；第 2 优先：/usr/local/kphase/node.yaml。
	if override != "" {
		return r.resolveOverride(cfg, override, force, interfaces, installed, warnings)
	}

	// 第 2 优先：/usr/local/kphase/node.yaml 已安装节点。
	if installed != nil {
		return r.resolveInstalled(cfg, installed, warnings)
	}

	// 第 3 优先：网卡 IP 匹配。
	return r.resolveByInterface(cfg, warnings, interfaces)
}

// resolveOverride 实现优先级规则 1。
func (r *Resolver) resolveOverride(cfg *clusterconfig.Cluster, override string, force bool, interfaces []Interface, installed *clusterconfig.NodeConfig, warnings []string) (*Result, error) {
	host, ok := cfg.Cluster.Hosts.FindHost(override)
	if !ok {
		return nil, fmt.Errorf("no node named %q in configuration; available nodes: %s",
			override, strings.Join(cfg.Cluster.Hosts.SortedNames(), ", "))
	}
	res := &Result{Host: host, Address: normalizeAddress(host.Address)}

	local := allInterfaceAddresses(interfaces)
	if !containsAddress(local, host.AllAddresses()) {
		if !force {
			return nil, fmt.Errorf(
				"node %q has address (%s) that is not on any local network interface; local addresses: %s.\n"+
					"If this is a NAT setup (the node's declared address differs from its interface address), add --allow-address-mismatch to continue; "+
					"if the node name is wrong, check the node list in the configuration",
				override, strings.Join(hostAddressStrings(host), ", "),
				joinOrNone(stringsx.DedupSorted(local)))
		}
		res.Warnings = append(res.Warnings, fmt.Sprintf(
			"node %q has address (%s) that is not on any local network interface; continuing because of --allow-address-mismatch (NAT setup)",
			override, strings.Join(hostAddressStrings(host), ", ")))
	}

	res.NodeConfig = installed
	res.Warnings = append(res.Warnings, warnings...)
	if installed != nil {
		installedConfig := installed.HostName
		if installedConfig == "" {
			installedConfig = installed.NodeName
		}
		if installedConfig != host.Name {
			res.Warnings = append(res.Warnings, fmt.Sprintf(
				"this machine is already installed as node %q, but --node specifies %q; installation will overwrite the local identity file",
				installedConfig, host.Name))
		}
	}
	r.fillNodeName(host, res)
	return res, nil
}

// resolveInstalled 实现优先级规则 2。
// node.yaml 的优先级高于网卡匹配，所以当它声明的节点不在配置中时直接报错：
// 这只有两种可能——用了别的集群的 cluster.yaml，或该节点已被移出集群。
func (r *Resolver) resolveInstalled(cfg *clusterconfig.Cluster, installed *clusterconfig.NodeConfig, warnings []string) (*Result, error) {
	path := r.nodeConfigFile()
	configName := installed.HostName
	host, ok := cfg.Cluster.Hosts.FindHost(configName)
	if !ok {
		return nil, fmt.Errorf(
			"local identity file %s declares node %q, which is not in the current configuration; this machine is not a member of this cluster, "+
				"or the wrong cluster.yaml is in use (after confirming, run kphase reset to clear the local identity, or specify the node with --node <node-name>)",
			path, configName)
	}

	res := &Result{
		Host:       host,
		Address:    normalizeAddress(host.Address),
		NodeConfig: installed,
		Warnings:   append([]string(nil), warnings...),
	}
	if installed.Address != "" && normalizeAddress(installed.Address) != normalizeAddress(host.Address) {
		res.Warnings = append(res.Warnings, fmt.Sprintf(
			"address of node %q changed from %s to %s; installation will update the local identity to match the configuration",
			host.Name, installed.Address, host.Address))
	}
	r.fillNodeName(host, res)
	return res, nil
}

// loadInstalledNodeConfig 读取 /usr/local/kphase/node.yaml。
// 读取走 Store.Load：它拒绝最终路径上的符号链接、非普通文件（FIFO 会永久阻塞）
// 与超过 1MiB 的文件，与写入侧使用同一套约定。
// 文件不存在时返回 (nil, nil)：没有安装过的节点靠这一点继续做网卡匹配。
// 其他失败（权限、符号链接、内容损坏）只记录带完整原因的警告并继续，
// 绝不因为一个坏文件中断身份解析。
func (r *Resolver) loadInstalledNodeConfig() (*clusterconfig.NodeConfig, []string) {
	path := r.nodeConfigFile()
	n, err := (&Store{Dir: filepath.Dir(path)}).Load()
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, []string{fmt.Sprintf("failed to read local identity file %s; ignoring it: %v", path, err)}
	}
	return n, nil
}

// resolveByInterface 实现优先级规则 3。
func (r *Resolver) resolveByInterface(cfg *clusterconfig.Cluster, warnings []string, interfaces []Interface) (*Result, error) {
	hosts := cfg.Cluster.Hosts
	excluded := excludedAddressSets(cfg)
	owners := addressOwners(hosts)

	type match struct {
		host    *clusterconfig.Host
		address string
	}
	// pickMatch 在同一个 host 的多个匹配地址中优先选择声明的 Address，
	// 否则选第一个（候选地址已排序，结果稳定）。
	pickMatch := func(ms []match) match {
		for _, m := range ms {
			if normalizeAddress(m.host.Address) == m.address {
				return m
			}
		}
		return ms[0]
	}
	var (
		matches   []match
		conflicts []string
	)
	for _, addr := range candidateAddresses(interfaces, excluded) {
		names, declared := owners[addr]
		if !declared {
			continue
		}
		if len(names) > 1 {
			conflicts = append(conflicts, fmt.Sprintf("%s is declared by multiple nodes: %s", addr, strings.Join(names, ", ")))
			continue
		}
		host, _ := hosts.FindHost(names[0])
		matches = append(matches, match{host: host, address: addr})
	}

	// 一个 host 的 Address 与 MatchAddresses 可能同时在本机网卡上（多网卡/
	// NAT 是受支持的场景）。按地址粒度的 matches 不能直接当成“多个节点”；
	// 先按 host 去重，再在同一个 host 内选 Address 优先。
	byHost := make(map[string][]match, len(matches))
	for _, m := range matches {
		if m.host == nil {
			continue
		}
		byHost[m.host.Name] = append(byHost[m.host.Name], m)
	}

	switch {
	case len(byHost) == 1:
		var chosen []match
		for _, ms := range byHost {
			chosen = ms
		}
		m := pickMatch(chosen)
		res := &Result{
			Host:     m.host,
			Address:  m.address,
			Warnings: append([]string(nil), warnings...),
		}
		if len(chosen) > 1 {
			addrs := make([]string, 0, len(chosen))
			for _, c := range chosen {
				addrs = append(addrs, c.address)
			}
			res.Warnings = append(res.Warnings,
				fmt.Sprintf("%s has multiple declared addresses (%s) matching this machine; choosing %s (address takes precedence)",
					m.host.Name, strings.Join(addrs, ", "), m.address))
		}
		r.fillNodeName(m.host, res)
		return res, nil
	case len(byHost) > 1:
		names := make([]string, 0, len(byHost))
		for name, ms := range byHost {
			addrs := make([]string, 0, len(ms))
			for _, m := range ms {
				addrs = append(addrs, m.address)
			}
			names = append(names, fmt.Sprintf("%s(%s)", name, strings.Join(addrs, ", ")))
		}
		sort.Strings(names)
		return nil, fmt.Errorf(
			"local addresses match multiple nodes in the configuration: %s.\n"+
				"The configuration has a conflict (the same address is declared by multiple nodes), or there are extra cluster addresses on the local interfaces; "+
				"fix the hosts addresses in cluster.yaml, or specify this machine's identity explicitly with --node <node-name>",
			strings.Join(names, ", "))
	case len(conflicts) > 0:
		return nil, fmt.Errorf(
			"cannot determine local identity: local addresses conflict with the configuration (%s).\n"+
				"fix the hosts address conflict in cluster.yaml, or specify this machine's identity explicitly with --node <node-name>",
			strings.Join(conflicts, "; "))
	default:
		return nil, fmt.Errorf(
			"cannot determine local identity from interfaces: local candidate addresses: %s; configured addresses: %s.\n"+
				"Make sure the local addresses are listed in cluster.yaml hosts (use matchAddresses for NAT), "+
				"or specify this machine's identity explicitly with --node <node-name>",
			joinOrNone(candidateAddresses(interfaces, excluded)),
			joinOrNone(stringsx.DedupSorted(configuredAddresses(cfg))))
	}
}

func (r *Resolver) interfaces() ([]Interface, error) {
	ifaces, err := r.lister()()
	if err != nil {
		return nil, fmt.Errorf("failed to enumerate local network interfaces: %w", err)
	}
	return ifaces, nil
}

// excludedAddressSets 收集永远不能参与网卡匹配的地址：VIP 与
// controlPlane.endpoint 的主机地址。
func excludedAddressSets(cfg *clusterconfig.Cluster) map[string]struct{} {
	out := map[string]struct{}{}
	add := func(s string) {
		if a, ok := parseAddress(s); ok {
			out[a.String()] = struct{}{}
		}
	}
	if cfg == nil {
		return out
	}
	// 单 master 可以用自己的节点地址充当 controlPlane.endpoint（此时没有 API
	// 故障切换）。这种地址必须继续参与身份匹配，
	// 否则本机唯一的候选地址会被排除，init 只能靠 --node 才能完成。
	var singleMasterAddresses map[string]struct{}
	if masters := cfg.Cluster.Hosts.Masters(); len(masters) == 1 {
		singleMasterAddresses = map[string]struct{}{}
		for _, raw := range masters[0].AllAddresses() {
			if a, ok := parseAddress(raw); ok {
				singleMasterAddresses[a.String()] = struct{}{}
			}
		}
	}
	if h := clusterconfig.EndpointHost(cfg.ControlPlane.Endpoint); h != "" {
		skip := false
		if a, ok := parseAddress(h); ok {
			if _, isSingleMasterAddress := singleMasterAddresses[a.String()]; isSingleMasterAddress {
				skip = true
			}
		}
		if !skip {
			add(h)
		}
	}
	if cfg.ControlPlane.KubeVIPEnabled() {
		add(cfg.ControlPlane.KubeVIP.Address)
	}
	return out
}

// allInterfaceAddresses 返回所有已启用网卡的全部地址，
// 用于 --node 的地址校验（回环地址也算本机地址）。
func allInterfaceAddresses(ifaces []Interface) []string {
	out := make([]string, 0, len(ifaces))
	for _, iface := range ifaces {
		if !iface.IsUp() {
			continue
		}
		for _, p := range iface.Addresses {
			out = append(out, p.Addr().Unmap().String())
		}
	}
	return out
}

// candidateAddresses 返回可以参与网卡匹配的本机地址（已应用全部排除规则），
// 排序去重。
func candidateAddresses(ifaces []Interface, excluded map[string]struct{}) []string {
	out := make([]string, 0, len(ifaces))
	for _, addr := range candidateInterfaceAddresses(ifaces, excluded) {
		out = append(out, addr.String())
	}
	return stringsx.DedupSorted(out)
}

// candidateInterfaceAddresses 返回参与网卡匹配的本机地址。
// PointToPoint 接口默认排除（通常是 VPN/隧道），但若排除后一个候选都没有，
// 就回退把它们也纳入：云主机的主网卡（Azure 的 eth0、部分 Provider 的 ens5）
// 本身就带 POINTOPOINT 标志，一刀切会让这类机器永远识别不出自己。
// 名称排除表（docker*/tunN/…）、回环与链路本地地址在回退时依然生效。
func candidateInterfaceAddresses(ifaces []Interface, excluded map[string]struct{}) []netip.Addr {
	out := collectCandidateAddresses(ifaces, excluded, true)
	if len(out) > 0 {
		return out
	}
	return collectCandidateAddresses(ifaces, excluded, false)
}

// collectCandidateAddresses 收集候选地址；skipPointToPoint 为 false 时纳入 ptp 接口。
func collectCandidateAddresses(ifaces []Interface, excluded map[string]struct{}, skipPointToPoint bool) []netip.Addr {
	out := make([]netip.Addr, 0, len(ifaces))
	for _, iface := range ifaces {
		if !iface.IsUp() || iface.IsLoopback() {
			continue
		}
		if skipPointToPoint && iface.HasFlag(FlagPointToPoint) {
			continue
		}
		if isExcludedInterfaceName(iface.Name) {
			continue
		}
		for _, p := range iface.Addresses {
			if isExcludedAddress(p) {
				continue
			}
			addr := p.Addr().Unmap()
			if _, skip := excluded[addr.String()]; skip {
				continue
			}
			out = append(out, addr)
		}
	}
	return out
}

// addressOwners 把每个配置地址映射到声明它的节点。
// 一个地址被多个节点声明就是配置冲突。
func addressOwners(hosts []clusterconfig.Host) map[string][]string {
	out := map[string][]string{}
	for i := range hosts {
		seen := map[string]struct{}{}
		for _, raw := range hosts[i].AllAddresses() {
			a, ok := parseAddress(raw)
			if !ok {
				continue
			}
			key := a.String()
			if _, dup := seen[key]; dup {
				continue
			}
			seen[key] = struct{}{}
			out[key] = append(out[key], hosts[i].Name)
		}
	}
	return out
}

// configuredAddresses 列出所有声明过的节点地址，用于诊断。
// 无法解析的字面量原样保留：错误信息必须完整呈现配置，否则运维无法定位问题。
func configuredAddresses(cfg *clusterconfig.Cluster) []string {
	if cfg == nil {
		return nil
	}
	out := make([]string, 0, len(cfg.Cluster.Hosts))
	for i := range cfg.Cluster.Hosts {
		for _, raw := range cfg.Cluster.Hosts[i].AllAddresses() {
			if v, ok := parseAddress(raw); ok {
				out = append(out, v.String())
				continue
			}
			out = append(out, strings.TrimSpace(raw))
		}
	}
	return out
}

// containsAddress 报告 want 中是否有地址出现在 local 中。
func containsAddress(local, want []string) bool {
	set := map[string]struct{}{}
	for _, a := range local {
		if v, ok := parseAddress(a); ok {
			set[v.String()] = struct{}{}
		}
	}
	for _, a := range want {
		if v, ok := parseAddress(a); ok {
			if _, ok := set[v.String()]; ok {
				return true
			}
		}
	}
	return false
}

// hostAddressStrings 以规范形式渲染节点的全部声明地址。
func hostAddressStrings(h *clusterconfig.Host) []string {
	if h == nil {
		return nil
	}
	out := make([]string, 0, len(h.AllAddresses()))
	for _, a := range h.AllAddresses() {
		out = append(out, normalizeAddress(a))
	}
	return stringsx.DedupSorted(out)
}

func joinOrNone(items []string) string {
	if len(items) == 0 {
		return "(none)"
	}
	return strings.Join(items, ", ")
}

// DefaultWorkerHost 为没有在 cluster.hosts 中登记、也没有给 --name/--address
// 的 worker join 生成默认身份：Host.Name/NodeName 取本机 hostname，地址取
// kubelet 可用的首个候选本机地址（沿用 resolver 对回环、链路本地、容器网桥
// 与集群 VIP 的排除规则）。若本机地址已经匹配到某个已配置 host（包括冲突），
// 返回 (nil, nil)，让正常的三级身份解析继续处理，避免用默认身份掩盖冲突。
func DefaultWorkerHost(cfg *clusterconfig.Cluster) (*clusterconfig.Host, error) {
	ifaces, err := DefaultInterfaceLister()
	if err != nil {
		return nil, err
	}
	hostname, err := Hostname()
	if err != nil {
		return nil, fmt.Errorf("cannot determine default worker NodeName: %w; specify it with --name/--address", err)
	}
	return defaultWorkerHost(cfg, ifaces, hostname)
}

func defaultWorkerHost(cfg *clusterconfig.Cluster, ifaces []Interface, hostname string) (*clusterconfig.Host, error) {
	if cfg == nil {
		return nil, fmt.Errorf("cluster configuration is empty; cannot generate default worker identity")
	}
	candidates := candidateAddresses(ifaces, excludedAddressSets(cfg))
	owners := addressOwners(cfg.Cluster.Hosts)
	for _, addr := range candidates {
		if len(owners[addr]) > 0 {
			return nil, nil
		}
	}
	if len(candidates) == 0 {
		return nil, fmt.Errorf("cannot determine default worker address: no usable local addresses; specify them with --name and --address")
	}
	name := strings.TrimSpace(hostname)
	if name == "" {
		return nil, fmt.Errorf("local hostname is empty; cannot generate default worker identity; specify one with --name/--address")
	}
	if _, exists := cfg.Cluster.Hosts.FindHost(name); exists {
		return nil, fmt.Errorf("default worker name %q is already in cluster.hosts but no local address matches it; specify it explicitly with --name/--address", name)
	}
	return &clusterconfig.Host{Name: name, Address: candidates[0], Roles: []clusterconfig.Role{clusterconfig.RoleWorker}}, nil
}
