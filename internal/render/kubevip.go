package render

import (
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"unicode"

	clusterconfig "github.com/onmk613/kphase/internal/config"
	"github.com/onmk613/kphase/internal/constants"
	"github.com/onmk613/kphase/internal/profile"
	"github.com/onmk613/kphase/internal/util/fsutil"
)

// renderKubeVIP 渲染启用了 kube-vip 的 master 上的运行时配置与 systemd unit。
// VIP 地址来自 controlPlane.kubeVip.address；apiserver 端口是 VIP 的监听端口，
// kube-vip 自身读取本机 kubeconfig 访问 apiserver，不依赖 VIP 可用。
func renderKubeVIP(c *Context, spec *Spec) error {
	if c == nil || c.Cluster == nil || !c.Cluster.ControlPlane.KubeVIPEnabled() {
		return fmt.Errorf("kube-vip configuration is missing")
	}
	address, ok := c.Cluster.KubeVIPAddress()
	if !ok {
		return fmt.Errorf("kube-vip requires controlPlane.kubeVip.address to be an IPv4 VIP address")
	}
	port := c.Cluster.APIServerPort()
	vip := c.Cluster.ControlPlane.KubeVIP
	p, err := LoadProfile(c)
	if err != nil {
		return err
	}
	data := profile.KubeVIPConfigData{
		Address:                     address,
		Port:                        port,
		Interface:                   vip.EffectiveInterface(),
		NodeName:                    c.NodeName(),
		KubeconfigFile:              c.Paths.KubeconfigPath(constants.KubeVIPKubeconfigName),
		CAPath:                      c.Paths.CertPath(constants.CACertName),
		HealthCheckEnabled:          vip.HealthCheckEnabled(),
		HealthCheckURL:              "https://127.0.0.1:" + strconv.Itoa(port) + "/readyz",
		HealthCheckPeriodSeconds:    vip.HealthCheckPeriodSeconds(),
		HealthCheckTimeoutSeconds:   vip.HealthCheckTimeoutSeconds(),
		HealthCheckFailureThreshold: vip.HealthCheckFailureThreshold(),
	}
	config, err := p.RenderConfig(constants.ComponentKubeVIP, data)
	if err != nil {
		return fmt.Errorf("failed to render kube-vip configuration: %w", err)
	}
	configPath := c.Paths.Resolve(constants.KubeVIPConfigPath)
	spec.Add(File{
		Path:      configPath,
		Content:   fsutil.EnsureTrailingNewline([]byte(config)),
		Mode:      0o600,
		Kind:      KindConfig,
		Component: constants.ComponentKubeVIP,
		OnChange:  ActionRestart,
	})

	unit := SystemdUnit{
		Name:        constants.ComponentKubeVIP + ".service",
		Description: "kphase managed kube-vip (control plane VIP)",
		ExecStart:   "/usr/local/bin/" + constants.ComponentKubeVIP + " manager --config-file " + configPath,
		Wants:       []string{"network-online.target"},
		After:       []string{"network-online.target", constants.ComponentAPIServer + ".service"},
		Restart:     "always",
		RestartSec:  "5",
	}
	extra, err := kubeVIPExtraArgs(ComponentExtraArgs(c, constants.ComponentKubeVIP))
	if err != nil {
		return err
	}
	if len(extra) > 0 {
		unit.ExecStart += " " + strings.Join(extra, " ")
	}
	spec.AddFile(
		c.Paths.Resolve("/etc/systemd/system/"+unit.Name),
		[]byte(unit.Render()),
		0o644,
		constants.ComponentKubeVIP,
		KindUnit,
		ActionRestart,
	)
	return nil
}

// kubeVIPExtraArgs 按字典序渲染 kube-vip manager 的透传 flag（--flag=value）。
// 校验与通用 extraArgs 保持同口径：拒绝非法 flag 名、保留项、空值与空白。
func kubeVIPExtraArgs(args map[string]string) ([]string, error) {
	out := make([]string, 0, len(args))
	for _, name := range slices.Sorted(maps.Keys(args)) {
		value := args[name]
		if err := clusterconfig.ValidateExtraArgName(name); err != nil {
			return nil, fmt.Errorf("kube-vip extraArgs: %w", err)
		}
		if reason := clusterconfig.ReservedExtraArgReason(constants.ComponentKubeVIP, name); reason != "" {
			return nil, fmt.Errorf("kube-vip extraArgs: flag --%s is managed by kphase: %s", name, reason)
		}
		if value == "" {
			return nil, fmt.Errorf("kube-vip extraArgs: flag --%s has an empty value; write true for boolean flags", name)
		}
		if strings.ContainsFunc(value, unicode.IsSpace) {
			return nil, fmt.Errorf("kube-vip extraArgs: flag --%s has a value containing whitespace", name)
		}
		out = append(out, "--"+name+"="+value)
	}
	return out, nil
}
