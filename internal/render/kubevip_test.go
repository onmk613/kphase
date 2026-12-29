package render

import (
	"fmt"
	"strings"
	"testing"

	clusterconfig "github.com/onmk613/kphase/internal/config"
	"github.com/onmk613/kphase/internal/constants"
)

func kubeVIPRenderCluster() *clusterconfig.Cluster {
	c := clusterFor()
	c.ControlPlane.Endpoint = "https://10.0.0.100:6443"
	c.ControlPlane.KubeVIP = &clusterconfig.KubeVIPSpec{Enabled: true, Address: "10.0.0.100"}
	clusterconfig.SetDefaults(c)
	return c
}

func TestKubeVIPRendersConfigAndUnit(t *testing.T) {
	cluster := kubeVIPRenderCluster()
	c := builderContext(t, cluster, "m1")
	spec := renderAll(t, c)
	cfg := string(mustFind(t, spec, c.Paths.Resolve(constants.KubeVIPConfigPath)).Content)
	for _, want := range []string{
		"enableARP: true",
		"enableControlPlane: true",
		"enableLeaderElection: true",
		"enableBGP: false",
		"enableServices: false",
		"address: \"10.0.0.100\"",
		"port: 6443",
		"leaseNodeName: \"m1\"",
		"namespace: kube-system",
		"leaseName: plndr-cp-lock",
		"k8sConfigFile: " + fmt.Sprintf("%q", c.Paths.KubeconfigPath(constants.KubeVIPKubeconfigName)),
		"controlPlaneHealthCheck:",
		"address: \"https://127.0.0.1:6443/readyz\"",
		"periodSeconds: 5",
		"timeoutSeconds: 3",
		"failureThreshold: 3",
		"caPath: " + fmt.Sprintf("%q", c.Paths.CertPath(constants.CACertName)),
		"prometheusHTTPServer: \"\"",
	} {
		if !strings.Contains(cfg, want) {
			t.Errorf("kube-vip config 缺少 %q:\n%s", want, cfg)
		}
	}
	if strings.Contains(cfg, "interface:") {
		t.Errorf("interface=auto 时不应写 interface:\n%s", cfg)
	}
	if strings.Contains(cfg, "detectControlPlane") || strings.Contains(cfg, "kubernetesAddr") {
		t.Errorf("专用 kubeconfig 模式不应再覆盖 API 地址:\n%s", cfg)
	}
	unit := string(mustFind(t, spec, c.Paths.Resolve("/etc/systemd/system/kube-vip.service")).Content)
	for _, want := range []string{
		"ExecStart=/usr/local/bin/kube-vip \\",
		"manager \\",
		"--config-file \\",
		c.Paths.Resolve(constants.KubeVIPConfigPath),
		"After=network-online.target",
		"After=kube-apiserver.service",
		"Restart=always",
		"RestartSec=5",
		"WantedBy=multi-user.target",
	} {
		if !strings.Contains(unit, want) {
			t.Errorf("kube-vip.service 缺少 %q:\n%s", want, unit)
		}
	}
	if f := mustFind(t, spec, c.Paths.Resolve(constants.KubeVIPConfigPath)); f.Mode != 0o600 || f.Component != constants.ComponentKubeVIP {
		t.Errorf("config file metadata = %+v", f)
	}
}

func TestKubeVIPOptions(t *testing.T) {
	cluster := kubeVIPRenderCluster()
	cluster.ControlPlane.KubeVIP.Interface = "eth0"
	cluster.ControlPlane.KubeVIP.HealthCheck.Enabled = new(false)
	cluster.ControlPlane.APIServer.Port = 16443
	cluster.ControlPlane.Endpoint = "https://10.0.0.100:16443"
	c := builderContext(t, cluster, "m1")
	spec := renderAll(t, c)
	cfg := string(mustFind(t, spec, c.Paths.Resolve(constants.KubeVIPConfigPath)).Content)
	for _, want := range []string{"interface: \"eth0\"", "port: 16443", "address: \"10.0.0.100\""} {
		if !strings.Contains(cfg, want) {
			t.Errorf("kube-vip config 缺少 %q:\n%s", want, cfg)
		}
	}
	if strings.Contains(cfg, "controlPlaneHealthCheck") {
		t.Errorf("healthCheck.enabled=false 时不应渲染健康检查:\n%s", cfg)
	}
}

func TestKubeVIPOnlyOnEnabledMasters(t *testing.T) {
	cluster := kubeVIPRenderCluster()
	configPath := constants.KubeVIPConfigPath
	for _, tc := range []struct {
		name string
		node string
		want bool
	}{
		{"enabled master", "m1", true},
		{"worker", "w1", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := builderContext(t, cluster, tc.node)
			spec := renderAll(t, c)
			_, ok := spec.Find(c.Paths.Resolve(configPath))
			if ok != tc.want {
				t.Fatalf("kube-vip config exists = %v, want %v", ok, tc.want)
			}
		})
	}
	off := builderContext(t, clusterFor(), "m1")
	spec := renderAll(t, off)
	if _, ok := spec.Find(off.Paths.Resolve(configPath)); ok {
		t.Fatal("未配置 vip 时不应渲染 kube-vip")
	}
}

func TestKubeVIPDeterministic(t *testing.T) {
	cluster := kubeVIPRenderCluster()
	root := t.TempDir()
	c1 := builderContext(t, cluster, "m1")
	c1.Paths = constants.Paths{Root: root}
	c2 := builderContext(t, cluster, "m1")
	c2.Paths = constants.Paths{Root: root}
	first := renderAll(t, c1)
	second := renderAll(t, c2)
	cfg1, _ := first.Find(c1.Paths.Resolve(constants.KubeVIPConfigPath))
	cfg2, _ := second.Find(c2.Paths.Resolve(constants.KubeVIPConfigPath))
	if string(cfg1.Content) != string(cfg2.Content) {
		t.Fatal("kube-vip 配置渲染不确定")
	}
}

func TestKubeVIPExtraArgs(t *testing.T) {
	cluster := kubeVIPRenderCluster()
	cluster.ControlPlane.KubeVIP.ExtraArgs = map[string]string{
		"log":                  "5",
		"prometheusHTTPServer": "127.0.0.1:2112",
	}
	c := builderContext(t, cluster, "m1")
	spec := renderAll(t, c)
	unit := string(mustFind(t, spec, c.Paths.Resolve("/etc/systemd/system/kube-vip.service")).Content)
	for _, want := range []string{
		"--log=5",
		"--prometheusHTTPServer=127.0.0.1:2112",
	} {
		if !strings.Contains(unit, want) {
			t.Errorf("kube-vip unit 缺少透传参数 %q:\n%s", want, unit)
		}
	}
	// 参数顺序必须确定。
	if strings.Index(unit, "--log=5") > strings.Index(unit, "--prometheusHTTPServer=127.0.0.1:2112") {
		t.Errorf("kube-vip extraArgs 应按 flag 名排序:\n%s", unit)
	}
}

func TestKubeVIPExtraArgsRejectManagedFlags(t *testing.T) {
	cluster := kubeVIPRenderCluster()
	cluster.ControlPlane.KubeVIP.ExtraArgs = map[string]string{"address": "10.0.0.101"}
	c := builderContext(t, cluster, "m1")
	spec, err := Render(c, DefaultBuilders()...)
	if err == nil || !strings.Contains(err.Error(), "managed by kphase") {
		t.Fatalf("渲染期也必须拒绝保留 flag，got spec=%v err=%v", spec != nil, err)
	}
}
