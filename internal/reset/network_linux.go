//go:build linux

package reset

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"

	"github.com/coreos/go-iptables/iptables"
	"github.com/moby/ipvs"
	"github.com/vishvananda/netlink"

	"github.com/onmk613/kphase/internal/execx"
	"github.com/onmk613/kphase/internal/util/output"
)

// ipsetBinary 是 ipset 内核工具。
// 依赖集里没有纯 Go 的 ipset 库（只有 netlink/iptables/ipvs），因此
// kube-router-* ipset 通过 ipset(8) 清理。它不是任何 K8s 组件二进制，
// 走的仍是内核 ipset 接口，符合 "不依赖组件二进制"的要求。
const ipsetBinary = "ipset"

// nativeNetworkCleaner 用 Go 库原生实现 reset 的网络清理步骤。
//
// 工具缺失不是失败：iptables/ip6tables、nft、ipset(8) 任何一个不存在，都说明
// 本机不可能有由它维护的 kphase 状态（kube-proxy ipvs 模式依赖 iptables，
// nftables 模式依赖 nft，kube-router 依赖 ipset），对应清理项跳过并记录 Info，
// reset 不会因为"网络清理未完全成功"退出。
type nativeNetworkCleaner struct {
	// Runner 执行 ipset(8)；nil 时跳过 ipset 清理并报告。
	Runner execx.Runner
	// Report 接收进度消息。
	Report output.Reporter
}

// NewNetworkCleaner 返回当前平台的原生网络清理实现。
func NewNetworkCleaner(report output.Reporter) NetworkCleaner {
	return &nativeNetworkCleaner{Runner: execx.Default(), Report: report}
}

func (c *nativeNetworkCleaner) report(format string, args ...any) {
	if c.Report != nil {
		c.Report.Infof(format, args...)
	}
}

// CleanNetwork 实现 NetworkCleaner。
// 每一项独立失败：收集全部错误后在最后返回，保证"能清的都清掉"。
func (c *nativeNetworkCleaner) CleanNetwork(ctx context.Context, targets NetworkTargets) error {
	var errs []error

	// 1. KUBE-* iptables / ip6tables 链。
	for _, target := range targets.IPTables {
		if err := c.cleanIPTables(target); err != nil {
			errs = append(errs, err)
		}
	}

	// 2. kube-proxy 的 nftables 表。
	if err := c.cleanNFTables(ctx, targets.NFTables); err != nil {
		errs = append(errs, err)
	}

	// 3. 清理 kube-router-* ipset。
	if err := c.cleanIPSets(ctx, targets.IPSetPrefixes); err != nil {
		errs = append(errs, err)
	}

	// 4. ipvs 服务与规则。
	if targets.IPVS {
		if err := cleanIPVS(); err != nil {
			errs = append(errs, err)
		}
	}

	// 5. 网络接口与经由它们路由（kube-ipvs0、kube-bridge、kube-dummy-if、kphase0；
	// 按精确名字删，不碰 tun-* 等用户接口）。
	if err := c.cleanLinks(ctx, targets); err != nil {
		errs = append(errs, err)
	}

	// 6. CNI 配置与状态目录。
	for _, path := range targets.Paths {
		if err := os.RemoveAll(path); err != nil {
			errs = append(errs, fmt.Errorf("failed to remove %s: %w", path, err))
			continue
		}
		c.report("deleted %s", path)
	}
	if err := errors.Join(errs...); err != nil {
		return fmt.Errorf("native network cleanup was incomplete: %w", err)
	}
	return nil
}

// cleanNFTables 删除 kube-proxy 在 nftables 模式下创建的表。
// nft 是内核工具（不是 K8s 组件二进制）；缺失或表不存在时跳过，不影响 reset。
// "表不存在"用 `nft list table` 的退出码判断，不匹配 nft 的本地化输出文本。
func (c *nativeNetworkCleaner) cleanNFTables(ctx context.Context, targets []NFTablesTarget) error {
	if len(targets) == 0 {
		return nil
	}
	nft, err := exec.LookPath("nft")
	if err != nil {
		c.report("nft not found; skipping kube-proxy nftables table cleanup")
		return nil
	}
	// 先确认 nft 本身可用（权限、内核 nftables 支持）：之后的 list table 失败
	// 才能安全地解释为"表不存在"，而不是把真正的错误当成不存在吞掉。
	if out, err := exec.CommandContext(ctx, nft, "list", "ruleset").CombinedOutput(); err != nil {
		return fmt.Errorf("nft is unavailable; cannot clean up kube-proxy nftables tables: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	var errs []error
	for _, target := range targets {
		if err := ctx.Err(); err != nil {
			return err
		}
		// 先探测表是否存在：集群从未使用 nftables 模式时表根本不存在，这是正常情况。
		if out, err := exec.CommandContext(ctx, nft, "list", "table", target.Family, target.Name).CombinedOutput(); err != nil {
			c.report("nftables table %s %s does not exist; skipping (%s)", target.Family, target.Name, strings.TrimSpace(string(out)))
			continue
		}
		out, err := exec.CommandContext(ctx, nft, "delete", "table", target.Family, target.Name).CombinedOutput()
		if err != nil {
			errs = append(errs, fmt.Errorf("failed to delete nftables table %s %s: %w (%s)", target.Family, target.Name, err, strings.TrimSpace(string(out))))
			continue
		}
		c.report("deleted nftables table %s %s", target.Family, target.Name)
	}
	return errors.Join(errs...)
}

// deleteOneForwardingRule 删除一条跳转到目标前缀链的规则，返回是否删掉了东西。
// 每次都重新 List：iptables 的规则序号只在当次列举内有效。
func deleteOneForwardingRule(ipt *iptables.IPTables, target IPTablesTarget) (bool, error) {
	chains, err := ipt.ListChains(target.Table)
	if err != nil {
		return false, fmt.Errorf("failed to list chains in the %s %s table: %w", target.Family, target.Table, err)
	}
	for _, chain := range chains {
		rules, err := ipt.List(target.Table, chain)
		if err != nil {
			return false, fmt.Errorf("failed to list rules in %s %s/%s: %w", target.Family, target.Table, chain, err)
		}
		// `iptables -S <chain>` 的第一行是 `-N <chain>`（用户链）或
		// `-P <chain> <policy>`（内建链），它们不是规则，不计入 -D 的序号。
		if pos := firstForwardingRule(rules, target.Prefix); pos > 0 {
			if err := ipt.DeleteById(target.Table, chain, pos); err != nil {
				// 序号又失效了（有人并发改规则）：交给下一轮重新列举。
				continue
			}
			return true, nil
		}
	}
	return false, nil
}

// firstForwardingRule 返回“第一条跳转到 prefix 链的规则”的 1-based 规则号。
// 只统计 -A 行：-N/-P 是链定义，不是 iptables -D 的规则序号。
func firstForwardingRule(rules []string, prefix string) int {
	n := 0
	for _, rule := range rules {
		if !strings.HasPrefix(rule, "-A ") {
			continue
		}
		n++
		if referencesChain(rule, prefix) {
			return n
		}
	}
	return 0
}

// iptablesCommand 返回规则族对应的 iptables 命令名（仅用于日志）。
func iptablesCommand(family ChainFamily) string {
	if family == FamilyIPv6 {
		return "ip6tables"
	}
	return "iptables"
}

// cleanIPTables 删除一个 (族, 表) 中所有前缀匹配的链。
// iptables 不允许删除仍被引用的链，因此先把所有指向 KUBE-* 链的规则删掉，
// 再反复尝试删除链本身（链之间可能互相引用，顺序不确定）。
func (c *nativeNetworkCleaner) cleanIPTables(target IPTablesTarget) error {
	proto := iptables.ProtocolIPv4
	if target.Family == FamilyIPv6 {
		proto = iptables.ProtocolIPv6
	}
	ipt, err := iptables.NewWithProtocol(proto)
	if err != nil {
		// iptables/ip6tables 未安装（最小化系统、纯 nftables 主机）：没有这个工具
		// 就没有由它写入的 KUBE-* 链，跳过并记录，不让 reset 因此判为失败。
		if errors.Is(err, exec.ErrNotFound) {
			c.report("%s not found; skipping cleanup of %s* chains in the %s %s table", iptablesCommand(target.Family), target.Family, target.Table, target.Prefix)
			return nil
		}
		return fmt.Errorf("failed to initialize %s iptables: %w", target.Family, err)
	}
	chains, err := ipt.ListChains(target.Table)
	if err != nil {
		return fmt.Errorf("failed to list chains in the %s %s table: %w", target.Family, target.Table, err)
	}
	kube := map[string]bool{}
	for _, chain := range chains {
		if strings.HasPrefix(chain, target.Prefix) {
			kube[chain] = true
		}
	}
	if len(kube) == 0 {
		return nil
	}

	// 先删除所有"跳转到 KUBE-* 链"的规则。
	// 规则序号在两次调用之间可能失效：reset 时 kube-router 可能
	// 还在跑并自己增删规则，或者同一轮里前一条规则的删除让后面的序号整体前移。
	// 真机实测就会报 `iptables: Index of deletion too big.`。
	// 因此这里**每删一条都重新列举**，只按"当前快照里的第一条匹配"删，序号永远新鲜。
	const maxPasses = 4096 // 防御性上限：避免规则被反复重建时死循环 / Defensive cap: avoid an infinite loop when rules are repeatedly recreated
	for range maxPasses {
		deleted, err := deleteOneForwardingRule(ipt, target)
		if err != nil {
			return err
		}
		if !deleted {
			break
		}
	}

	// 再删链本身：反复扫描，直到没有进展（链之间可能存在引用关系）。
	remaining := make([]string, 0, len(kube))
	for _, chain := range chains {
		if kube[chain] {
			remaining = append(remaining, chain)
		}
	}
	var errs []error
	for pass := 0; pass <= len(remaining) && len(remaining) > 0; pass++ {
		var next []string
		for _, chain := range remaining {
			if err := ipt.ClearAndDeleteChain(target.Table, chain); err != nil {
				next = append(next, chain)
				continue
			}
			c.report("deleted iptables chain %s %s/%s", target.Family, target.Table, chain)
		}
		if len(next) == len(remaining) {
			break
		}
		remaining = next
	}
	for _, chain := range remaining {
		errs = append(errs, fmt.Errorf("failed to delete chain %s %s/%s: still referenced or insufficient permissions", target.Family, target.Table, chain))
	}
	return errors.Join(errs...)
}

// referencesChain 判断一条 iptables -S 规则是否跳转到前缀匹配的链。
func referencesChain(rule, prefix string) bool {
	for _, marker := range []string{"-j " + prefix, "--jump " + prefix, "-g " + prefix, "--goto " + prefix} {
		if strings.Contains(rule, marker) {
			return true
		}
	}
	return false
}

// cleanIPSets 删除命中前缀清单的 ipset（kube-router-*）。
func (c *nativeNetworkCleaner) cleanIPSets(ctx context.Context, prefixes []string) error {
	if len(prefixes) == 0 {
		return nil
	}
	if c.Runner == nil {
		return fmt.Errorf("no command runner configured; cannot clean up ipset %s", strings.Join(prefixes, ", "))
	}
	out, err := c.Runner.Run(ctx, ipsetBinary, "list", "-name")
	if err != nil {
		// 最小化安装的系统通常没有 ipset(8)。没有这个工具就说明本机没有
		// 可管理的 ipset（kube-router 的时代也已过去），不应让 reset 失败。
		// execx 用 %w 包装 os/exec 的错误，errors.Is 能穿透到 exec.ErrNotFound，
		// 不依赖英文错误文本。
		if errors.Is(err, exec.ErrNotFound) {
			c.report("ipset is unavailable (not installed); skipping ipset cleanup")
			return nil
		}
		return fmt.Errorf("failed to list ipsets: %w", err)
	}
	var errs []error
	for name := range strings.FieldsSeq(string(out)) {
		if !hasAnyPrefix(name, prefixes) {
			continue
		}
		if _, err := c.Runner.Run(ctx, ipsetBinary, "destroy", name); err != nil {
			errs = append(errs, fmt.Errorf("failed to delete ipset %s: %w", name, err))
			continue
		}
		c.report("deleted ipset %s", name)
	}
	return errors.Join(errs...)
}

// cleanIPVS 删除全部 ipvs 服务（连同其 destination）。
func cleanIPVS() error {
	handle, err := ipvs.New("")
	if err != nil {
		// 内核没有加载 ip_vs 时没有可清理的 ipvs 状态。
		return nil
	}
	defer handle.Close()
	services, err := handle.GetServices()
	if err != nil {
		return fmt.Errorf("failed to list ipvs services: %w", err)
	}
	var errs []error
	for _, service := range services {
		if err := handle.DelService(service); err != nil {
			errs = append(errs, fmt.Errorf("failed to delete ipvs service %s:%d: %w",
				service.Address, service.Port, err))
		}
	}
	return errors.Join(errs...)
}

// cleanLinks 删除 kphase 创建的网络接口，以及经由它们的路由。
// 只按 NetworkTargets.Links 里的精确名字匹配：前缀匹配会误删用户的 tun-*/veth-* 接口。
func (c *nativeNetworkCleaner) cleanLinks(ctx context.Context, targets NetworkTargets) error {
	links, err := netlink.LinkList()
	if err != nil {
		return fmt.Errorf("failed to list network interfaces: %w", err)
	}
	var errs []error
	for _, link := range links {
		if err := ctx.Err(); err != nil {
			return err
		}
		name := link.Attrs().Name
		if !slices.Contains(targets.Links, name) {
			continue
		}
		if targets.RoutesViaLinks {
			if err := deleteRoutesVia(link.Attrs().Index); err != nil {
				errs = append(errs, err)
			}
		}
		if err := netlink.LinkDel(link); err != nil {
			errs = append(errs, fmt.Errorf("failed to delete network interface %s: %w", name, err))
			continue
		}
		c.report("deleted network interface %s", name)
	}
	return errors.Join(errs...)
}

// deleteRoutesVia 删除经由指定接口的全部 IPv4/IPv6 路由。
func deleteRoutesVia(index int) error {
	var errs []error
	for _, family := range []int{netlink.FAMILY_V4, netlink.FAMILY_V6} {
		routes, err := netlink.RouteListFiltered(family, &netlink.Route{LinkIndex: index}, netlink.RT_FILTER_OIF)
		if err != nil {
			// 该族没有路由表时忽略。
			continue
		}
		for i := range routes {
			if err := netlink.RouteDel(&routes[i]); err != nil {
				errs = append(errs, fmt.Errorf("failed to delete route %s: %w", routes[i].Dst, err))
			}
		}
	}
	return errors.Join(errs...)
}

// hasAnyPrefix 判断名字是否命中任一前缀。
func hasAnyPrefix(name string, prefixes []string) bool {
	for _, prefix := range prefixes {
		if strings.HasPrefix(name, prefix) {
			return true
		}
	}
	return false
}
