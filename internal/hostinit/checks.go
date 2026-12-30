package hostinit

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"
)

func (o *PreflightOptions) checkPorts(ctx context.Context) Result {
	var busy, owned, unknown []string
	ports := uniqueSocketPorts(o.Ports)
	for _, p := range ports {
		free, err := o.PortChecker.Free(ctx, p.Protocol, p.Port)
		switch {
		case err != nil:
			unknown = append(unknown, fmt.Sprintf("%s (%v)", describePort(p), err))
		case !free:
			// 中断的 init/join 重跑时，kphase 自己上一轮启动的服务仍在监听
			// 对应端口。只有代表该端口的托管 unit 确实 active、且端口由
			// unit 自身进程直接绑定时才放行；Pod 托管的端口无法从 unit 状态
			// 证明占用者身份，其他进程占用仍然是硬失败。
			if !p.PodHosted {
				if active, activeErr := o.activeManagedUnit(ctx, p); activeErr == nil && active {
					owned = append(owned, describePort(p))
					continue
				}
			}
			busy = append(busy, describePort(p))
		}
	}
	switch {
	case len(busy) > 0:
		return result(CheckPorts, Fail, "ports already in use: "+strings.Join(busy, ", "))
	case len(unknown) > 0:
		return result(CheckPorts, Warn, "cannot confirm the following ports are free: "+strings.Join(unknown, ", "))
	case len(owned) > 0:
		return result(CheckPorts, Warn, "ports in use by active kphase-managed services (expected when resuming or retrying an install): "+strings.Join(owned, ", "))
	default:
		return result(CheckPorts, Pass, fmt.Sprintf("all %d ports are free", len(ports)))
	}
}

// activeManagedUnit 询问端口对应的托管 unit 是否仍 active。
// 没有配置查询函数、端口没有托管 unit、或查询失败时都返回 false（按冲突处理）。
func (o *PreflightOptions) activeManagedUnit(ctx context.Context, p PortSpec) (bool, error) {
	if o.ActiveUnit == nil || p.Unit == "" {
		return false, nil
	}
	return o.ActiveUnit(ctx, p.Unit)
}

// checkKernel 检查内核版本（RHEL/Rocky 8 系列使用回移植内核，只 Warn）。
func (o *PreflightOptions) checkKernel() Result {
	major, minor, ok := parseKernelVersion(o.Facts.KernelMajorMinor)
	if !ok {
		major, minor, ok = parseKernelVersion(o.Facts.KernelVersion)
	}
	if !ok {
		return result(CheckKernel, Warn, "cannot determine the kernel version")
	}
	version := fmt.Sprintf("%d.%d", major, minor)
	// nftables 模式在上游有硬性内核要求（>= 5.13），不能像 RHEL 8 那样只告警。
	if o.KubeProxyMode == "nftables" && !kernelAtLeast(major, minor, MinNFTablesKernelMajor, MinNFTablesKernelMinor) {
		return result(CheckKernel, Fail,
			fmt.Sprintf("kernel %s does not support kube-proxy nftables mode (requires %d.%d+)",
				version, MinNFTablesKernelMajor, MinNFTablesKernelMinor))
	}
	if o.Facts.OSFamily == OSFamilyRHEL && o.Facts.OSMajorVersion() == 8 {
		if !kernelAtLeast(major, minor, DefaultStreamKernelMajor, DefaultStreamKernelMinor) {
			return result(CheckKernel, Warn,
				fmt.Sprintf("RHEL/Rocky 8 kernel %s is below the recommended %d.%d; verify that the ipvs/nft features are backported",
					version, DefaultStreamKernelMajor, DefaultStreamKernelMinor))
		}
		return result(CheckKernel, Pass, "kernel "+version)
	}
	if !kernelAtLeast(major, minor, DefaultMinKernelMajor, DefaultMinKernelMinor) {
		return result(CheckKernel, Fail,
			fmt.Sprintf("kernel %s is below the minimum required %d.%d", version, DefaultMinKernelMajor, DefaultMinKernelMinor))
	}
	return result(CheckKernel, Pass, "kernel "+version)
}

// kernelAtLeast 报告 major.minor 是否不低于 minMajor.minMin。
// 版本比较统一在这里处理 major/minor 双条件，避免多处手写漏掉等号边界。
func kernelAtLeast(major, minor, minMajor, minMin int) bool {
	if major != minMajor {
		return major > minMajor
	}
	return minor >= minMin
}

// checkCgroup 检查 cgroup 版本，优先 v2。
func (o *PreflightOptions) checkCgroup() Result {
	switch o.Facts.CgroupVersion {
	case CgroupV2:
		return result(CheckCgroup, Pass, "using cgroup v2")
	case CgroupV1:
		if !o.AllowCgroupV1 {
			return result(CheckCgroup, Fail,
				"using cgroup v1: since Kubernetes v1.35 kubelet defaults to failCgroupV1=true and will not start on cgroup v1 nodes; switch to cgroup v2 (kernel boot parameter systemd.unified_cgroup_hierarchy=1)")
		}
		return result(CheckCgroup, Warn, "using cgroup v1 (still allowed by the current Kubernetes version); switching to v2 is recommended")
	default:
		return result(CheckCgroup, Fail, "/sys/fs/cgroup is missing or the cgroup version cannot be identified")
	}
}

// checkContainer 检查是否运行在容器里。
func (o *PreflightOptions) checkContainer() Result {
	if o.Facts.Containerized {
		return result(CheckContainer, Warn, "container environment detected; host init may not apply")
	}
	return result(CheckContainer, Pass, "no container environment detected")
}

// checkCommands 检查依赖命令是否存在。
func (o *PreflightOptions) checkCommands() Result {
	var missing []string
	for _, name := range o.RequiredCommands {
		if _, err := o.CommandLookup.LookPath(name); err != nil {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		return result(CheckCommands, Fail, "missing required commands: "+strings.Join(missing, ", "))
	}
	return result(CheckCommands, Pass, fmt.Sprintf("all %d required commands are present", len(o.RequiredCommands)))
}

// describePort 渲染 "6443/tcp (kube-apiserver)"。
func describePort(p PortSpec) string {
	spec := p.Protocol
	if p.Port > 0 {
		spec = strconv.Itoa(p.Port) + "/" + p.Protocol
	}
	if p.Component == "" {
		return spec
	}
	return spec + " (" + p.Component + ")"
}

// uniqueSocketPorts 返回去重后的 tcp/udp 端口。
func uniqueSocketPorts(ports []PortSpec) []PortSpec {
	seen := map[string]bool{}
	out := make([]PortSpec, 0, len(ports))
	for _, p := range ports {
		if p.Protocol != "tcp" && p.Protocol != "udp" {
			continue
		}
		key := p.Protocol + "/" + strconv.Itoa(p.Port)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Port != out[j].Port {
			return out[i].Port < out[j].Port
		}
		return out[i].Protocol < out[j].Protocol
	})
	return out
}

// FormatBytes 把字节数格式化为人类可读的十进制单位。
func FormatBytes(bytes uint64) string {
	const unit = 1000
	if bytes < unit {
		return fmt.Sprintf("%d B", bytes)
	}
	value := float64(bytes)
	units := []string{"kB", "MB", "GB", "TB", "PB"}
	for _, name := range units {
		value /= unit
		if value < unit {
			return fmt.Sprintf("%.1f %s", value, name)
		}
	}
	return fmt.Sprintf("%.1f EB", value/unit)
}
