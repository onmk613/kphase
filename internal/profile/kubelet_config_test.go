package profile_test

import (
	"testing"

	kubeletv1beta1 "k8s.io/kubelet/config/v1beta1"
	"sigs.k8s.io/yaml"

	"github.com/onmk613/kphase/internal/constants"
	"github.com/onmk613/kphase/internal/profile"
)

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
