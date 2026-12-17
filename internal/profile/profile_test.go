package profile_test

import (
	"strings"
	"testing"

	kubeletv1beta1 "k8s.io/kubelet/config/v1beta1"
	"sigs.k8s.io/yaml"

	"github.com/onmk613/kphase/internal/constants"
	"github.com/onmk613/kphase/internal/profile"
)

func load(t *testing.T) *profile.Profile {
	t.Helper()
	p, err := profile.Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	return p
}

// TestLoadBase 检查唯一基线的组件集合与关键模板。
func TestLoadBase(t *testing.T) {
	p := load(t)
	for _, name := range []string{
		constants.ComponentAPIServer, constants.ComponentControllerManager,
		constants.ComponentScheduler, constants.ComponentEtcd, constants.ComponentKubelet,
		constants.ComponentKubeRouter, constants.ComponentLocalProxy,
	} {
		if _, err := p.Component(name); err != nil {
			t.Errorf("缺少组件 %s: %v", name, err)
		}
	}
	if _, err := p.Component("not-a-component"); err == nil {
		t.Error("未知组件不应出现在 profile 中")
	}
	for _, name := range []string{
		"apiserver.flags", "kubelet.config",
		profile.TmplKubeRouterPodspec, profile.TmplLocalProxyConfig,
	} {
		if _, err := p.Template(name); err != nil {
			t.Errorf("缺少模板 %s: %v", name, err)
		}
	}
}

// TestRenderFlagsRejectsWhitespaceInTemplateValues 模板派生的值与 extraArgs 走
// 同一条校验：etcd dataDir 含空白时渲染必须报错并指明 flag，而不是静默拆成两个参数。
func TestRenderFlagsRejectsWhitespaceInTemplateValues(t *testing.T) {
	p := load(t)
	data := &profile.EtcdFlags{
		CommonFlags:             profile.CommonFlags{Binary: "/usr/local/bin/etcd"},
		EtcdDataDir:             "/var/lib/etcd data",
		EtcdServerTrustedCAFile: "/etc/kubernetes/pki/etcd/ca.crt",
		EtcdServerCertFile:      "/etc/kubernetes/pki/etcd/server.crt",
		EtcdServerKeyFile:       "/etc/kubernetes/pki/etcd/server.key",
		EtcdPeerTrustedCAFile:   "/etc/kubernetes/pki/etcd/ca.crt",
		EtcdPeerCertFile:        "/etc/kubernetes/pki/etcd/peer.crt",
		EtcdPeerKeyFile:         "/etc/kubernetes/pki/etcd/peer.key",
	}
	_, err := p.RenderFlags(constants.ComponentEtcd, data)
	if err == nil {
		t.Fatal("dataDir 含空白必须被拒绝")
	}
	if !strings.Contains(err.Error(), "--data-dir") {
		t.Fatalf("错误必须指明 flag 名，got %v", err)
	}
}

// TestRenderFlagsRejectsUnicodeWhitespaceExtraArgs 是配置层校验之外的第二道
// 防线：即使直接构造 profile 数据，也不能把 NBSP 当成 argv 分隔符拆出保留 flag。
func TestRenderFlagsRejectsUnicodeWhitespaceExtraArgs(t *testing.T) {
	p := load(t)
	data := &profile.APIServerFlags{
		CommonFlags: profile.CommonFlags{
			Binary:    "/usr/local/bin/kube-apiserver",
			ExtraArgs: map[string]string{"kubelet-preferred-address-types": "InternalIP\u00a0--authorization-mode=AlwaysAllow"},
		},
		APIServerPort:     6443,
		ServiceCIDR:       "10.96.0.0/12",
		AdvertiseAddress:  "10.0.0.1",
		ClientCAFile:      "/etc/kubernetes/pki/ca.crt",
		APIServerCertFile: "/etc/kubernetes/pki/apiserver.crt",
		APIServerKeyFile:  "/etc/kubernetes/pki/apiserver.key",
	}
	if _, err := p.RenderFlags(constants.ComponentAPIServer, data); err == nil ||
		!strings.Contains(err.Error(), "kubelet-preferred-address-types") {
		t.Fatalf("Unicode 空白必须被渲染阶段拒绝并指明 flag，got %v", err)
	}
}

// TestRenderFlagsRejectsEmptyExtraArgValue 空值不会被静默丢弃：布尔 flag 请写 true。
func TestRenderFlagsRejectsEmptyExtraArgValue(t *testing.T) {
	p := load(t)
	data := &profile.SchedulerFlags{
		CommonFlags: profile.CommonFlags{ExtraArgs: map[string]string{"leader-elect": ""}},
	}
	_, err := p.RenderFlags(constants.ComponentScheduler, data)
	if err == nil || !strings.Contains(err.Error(), "leader-elect") {
		t.Fatalf("空值 extraArgs 必须报错并指明 flag，got %v", err)
	}
}

// TestRenderFlagsExtraArgsOverride 检查 extraArgs 覆盖同名默认 flag 并追加新 flag。
func TestRenderFlagsExtraArgsOverride(t *testing.T) {
	p := load(t)
	data := &profile.APIServerFlags{
		CommonFlags: profile.CommonFlags{
			Binary: "/usr/local/bin/kube-apiserver",
			ExtraArgs: map[string]string{
				"secure-port":      "7443",
				"audit-log-format": "json",
			},
		},
		APIServerPort:     6443,
		ServiceCIDR:       "10.96.0.0/12",
		AdvertiseAddress:  "10.0.0.1",
		ClientCAFile:      "/etc/kubernetes/pki/ca.crt",
		APIServerCertFile: "/etc/kubernetes/pki/apiserver.crt",
		APIServerKeyFile:  "/etc/kubernetes/pki/apiserver.key",
	}
	first, err := p.RenderFlags(constants.ComponentAPIServer, data)
	if err != nil {
		t.Fatalf("RenderFlags: %v", err)
	}
	second, err := p.RenderFlags(constants.ComponentAPIServer, data)
	if err != nil {
		t.Fatalf("RenderFlags second: %v", err)
	}
	if strings.Join(first, "\n") != strings.Join(second, "\n") {
		t.Fatal("RenderFlags 结果不稳定")
	}
	joined := strings.Join(first, "\n")
	if strings.Contains(joined, "--secure-port=6443") {
		t.Error("默认 secure-port 应被 extraArgs 覆盖")
	}
	if !strings.Contains(joined, "--secure-port=7443") {
		t.Error("extraArgs 的 secure-port 应生效")
	}
	if !strings.Contains(joined, "--audit-log-format=json") {
		t.Error("extraArgs 的新 flag 应被追加")
	}
}

// TestKubeletConfigParses 检查 kubelet 配置模板仍是合法的 v1beta1 结构。
func TestKubeletConfigParses(t *testing.T) {
	p := load(t)
	data := &profile.KubeletFlags{
		ClientCAFile:             "/etc/kubernetes/pki/ca.crt",
		KubeletCgroupDriver:      "systemd",
		ClusterDomain:            "cluster.local",
		KubeletClusterDNS:        []string{"10.96.0.10"},
		ContainerRuntimeEndpoint: "unix:///run/containerd/containerd.sock",
		KubeletResolvConf:        "/etc/resolv.conf",
	}
	rendered, err := p.RenderConfig(constants.ComponentKubelet, data)
	if err != nil {
		t.Fatalf("RenderConfig: %v", err)
	}
	var cfg kubeletv1beta1.KubeletConfiguration
	if err := yaml.Unmarshal([]byte(rendered), &cfg); err != nil {
		t.Fatalf("kubelet 配置不是合法 YAML: %v", err)
	}
	if cfg.StaticPodPath != "/etc/kubernetes/manifests" {
		t.Errorf("staticPodPath = %q", cfg.StaticPodPath)
	}
	// kubelet serving 证书走 CSR（配合 apiserver 的 --kubelet-certificate-authority）。
	if !cfg.ServerTLSBootstrap {
		t.Errorf("serverTLSBootstrap 必须为 true，got %v", cfg.ServerTLSBootstrap)
	}
}
