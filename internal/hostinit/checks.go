package hostinit

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"
)

func (o *PreflightOptions) checkPorts(ctx context.Context) Result {
	var busy, unknown []string
	ports := uniqueSocketPorts(o.Ports)
	for _, p := range ports {
		free, err := o.PortChecker.Free(ctx, p.Protocol, p.Port)
		switch {
		case err != nil:
			unknown = append(unknown, fmt.Sprintf("%s（%v）", describePort(p), err))
		case !free:
			busy = append(busy, describePort(p))
		}
	}
	switch {
	case len(busy) > 0:
		return result(CheckPorts, Fail, "端口已被占用："+strings.Join(busy, "、"))
	case len(unknown) > 0:
		return result(CheckPorts, Warn, "无法确认以下端口是否空闲："+strings.Join(unknown, "、"))
	default:
		return result(CheckPorts, Pass, fmt.Sprintf("%d 个端口全部空闲", len(ports)))
	}
}

// checkKernel 检查内核版本（RHEL/Rocky 8 系列使用回移植内核，只 Warn）。
func (o *PreflightOptions) checkKernel() Result {
	major, minor, ok := parseKernelVersion(o.Facts.KernelMajorMinor)
	if !ok {
		major, minor, ok = parseKernelVersion(o.Facts.KernelVersion)
	}
	if !ok {
		return result(CheckKernel, Warn, "无法确定内核版本")
	}
	version := fmt.Sprintf("%d.%d", major, minor)
	// nftables 模式在上游有硬性内核要求（>= 5.13），不能像 RHEL 8 那样只告警。
	if o.KubeProxyMode == "nftables" && !kernelAtLeast(major, minor, MinNFTablesKernelMajor, MinNFTablesKernelMinor) {
		return result(CheckKernel, Fail,
			fmt.Sprintf("内核 %s 不支持 kube-proxy nftables 模式（需要 %d.%d+）",
				version, MinNFTablesKernelMajor, MinNFTablesKernelMinor))
	}
	if o.Facts.OSFamily == OSFamilyRHEL && o.Facts.OSMajorVersion() == 8 {
		if !kernelAtLeast(major, minor, DefaultStreamKernelMajor, DefaultStreamKernelMinor) {
			return result(CheckKernel, Warn,
				fmt.Sprintf("RHEL/Rocky 8 系列内核 %s 低于建议的 %d.%d，请确认 ipvs/nft 特性已经回移植",
					version, DefaultStreamKernelMajor, DefaultStreamKernelMinor))
		}
		return result(CheckKernel, Pass, "内核 "+version)
	}
	if !kernelAtLeast(major, minor, DefaultMinKernelMajor, DefaultMinKernelMinor) {
		return result(CheckKernel, Fail,
			fmt.Sprintf("内核 %s 低于最低要求 %d.%d", version, DefaultMinKernelMajor, DefaultMinKernelMinor))
	}
	return result(CheckKernel, Pass, "内核 "+version)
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
		return result(CheckCgroup, Pass, "使用 cgroup v2")
	case CgroupV1:
		if !o.AllowCgroupV1 {
			return result(CheckCgroup, Fail,
				"使用 cgroup v1：Kubernetes v1.35 起 kubelet 默认 failCgroupV1=true，不会在 cgroup v1 节点上启动；请切换到 cgroup v2（内核启动参数 systemd.unified_cgroup_hierarchy=1）")
		}
		return result(CheckCgroup, Warn, "使用 cgroup v1（当前 Kubernetes 版本仍允许），建议切换到 v2")
	default:
		return result(CheckCgroup, Fail, "/sys/fs/cgroup 缺失或无法识别 cgroup 版本")
	}
}

// checkContainer 检查是否运行在容器里。
func (o *PreflightOptions) checkContainer() Result {
	if o.Facts.Containerized {
		return result(CheckContainer, Warn, "检测到容器环境，主机初始化可能不适用")
	}
	return result(CheckContainer, Pass, "未检测到容器环境")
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
		return result(CheckCommands, Fail, "缺少必需命令："+strings.Join(missing, "、"))
	}
	return result(CheckCommands, Pass, fmt.Sprintf("%d 个必需命令均存在", len(o.RequiredCommands)))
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
