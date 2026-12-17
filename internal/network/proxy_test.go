package network_test

import (
	"strings"
	"testing"

	clusterconfig "github.com/onmk613/kphase/internal/config"
	"github.com/onmk613/kphase/internal/constants"
	"github.com/onmk613/kphase/internal/network"
	"github.com/onmk613/kphase/internal/render"
)

// TestCombinationsRenderExpectedObjects 覆盖网络层的组合：
// - plugin=kube-router 时 kphase 只部署 kube-router/kube-proxy，CNI 配置由 kube-router 自管；
// - plugin=none 时不创建 kube-router，但仍默认部署 kube-proxy。
func TestCombinationsRenderExpectedObjects(t *testing.T) {
	cases := []struct {
		name       string
		plugin     string
		wantRouter bool
	}{
		{"kube-router", clusterconfig.PluginKubeRouter, true},
		{"none", clusterconfig.PluginNone, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cluster := testCluster(t, clusterYAML(tc.plugin))
			c := testContext(t, cluster, "w1", t.TempDir())
			plan, err := network.Build(c)
			if err != nil {
				t.Fatalf("network.Build: %v", err)
			}
			objects := objectSet(plan)
			refs := refsOf(objects)

			if got := containsSuffix(refs, "DaemonSet/kube-system/kube-router"); got != tc.wantRouter {
				t.Errorf("kube-router DaemonSet 存在=%v，期望 %v；对象：%v", got, tc.wantRouter, refs)
			}
			if !containsSuffix(refs, "DaemonSet/kube-system/kube-proxy") {
				t.Errorf("kube-proxy DaemonSet 必须存在：%v", refs)
			}
			if !containsSuffix(refs, "ServiceAccount/kube-system/kube-proxy") ||
				!containsSuffix(refs, "ClusterRoleBinding/kube-proxy") ||
				!containsSuffix(refs, "ConfigMap/kube-system/kube-proxy") {
				t.Errorf("kube-proxy 的 SA/RBAC/ConfigMap 必须存在：%v", refs)
			}
			if tc.wantRouter {
				ds := objectOf(t, objects, "DaemonSet", constants.ComponentKubeRouter)
				containsAll(t, "kube-router DaemonSet", ds, "--run-service-proxy=false", "--run-router=true", "--run-firewall=true",
					"--enable-cni=true", "--auto-mtu=true", "hostNetwork: true", "system-node-critical",
					"KUBE_ROUTER_CNI_CONF_FILE", "/etc/cni/net.d/10-kuberouter.conflist",
					"KUBE_ROUTER_CNI_CONF_TEMPLATE_FILE", "/var/lib/kube-router-config/cni-conf.json")
				for _, sub := range []string{"--run-service-proxy=true", "--service-cluster-ip-range"} {
					if strings.Contains(ds, sub) {
						t.Errorf("kube-router 不应再接管 Service 代理（含 %q）：\n%s", sub, ds)
					}
				}

				// 基础模板交给 kube-router；kphase 不再按节点填 subnet。
				cm := objectOf(t, objects, "ConfigMap", constants.ComponentKubeRouter)
				containsAll(t, "kube-router CNI 模板", cm, "cni-conf.json", "kube-bridge", `"host-local"`,
					`"portmap"`, `"portMappings"`, `"isDefaultGateway": true`)
				if strings.Contains(cm, `"subnet"`) || strings.Contains(cm, "10.244.1.0/24") {
					t.Errorf("CNI 模板不应包含 kphase 渲染的节点子网：\n%s", cm)
				}
			}

			config := objectOf(t, objects, "ConfigMap", constants.ComponentKubeProxy)
			containsAll(t, "kube-proxy ConfigMap", config, "mode: ipvs", "scheduler: rr", "clusterCIDRs:", "10.244.0.0/16")
			proxy := objectOf(t, objects, "DaemonSet", constants.ComponentKubeProxy)
			containsAll(t, "kube-proxy DaemonSet", proxy, "hostNetwork: true", "system-node-critical",
				"/var/lib/kube-proxy/config.conf", "--hostname-override=$(NODE_NAME)")
		})
	}
}

// TestKubeProxyModes 断言 mode 直接进入 KubeProxyConfiguration。
func TestKubeProxyModes(t *testing.T) {
	for _, mode := range []string{clusterconfig.KubeProxyModeIPVS, clusterconfig.KubeProxyModeIPTables, clusterconfig.KubeProxyModeNFTables} {
		t.Run(mode, func(t *testing.T) {
			cluster := testCluster(t, clusterYAML(clusterconfig.PluginKubeRouter))
			cluster.Network.KubeProxy.Mode = mode
			c := testContext(t, cluster, "w1", t.TempDir())
			plan, err := network.Build(c)
			if err != nil {
				t.Fatalf("network.Build: %v", err)
			}
			config := objectOf(t, objectSet(plan), "ConfigMap", constants.ComponentKubeProxy)
			containsAll(t, "kube-proxy ConfigMap", config, "mode: "+mode)
			if mode != clusterconfig.KubeProxyModeIPVS && strings.Contains(config, "scheduler:") {
				t.Errorf("非 ipvs 模式不应写 scheduler：\n%s", config)
			}
		})
	}
}

// TestKubeProxyCanBeDisabled 断言自带 kube-proxy replacement 的 CNI 可以关掉它。
func TestKubeProxyCanBeDisabled(t *testing.T) {
	cluster := testCluster(t, clusterYAML(clusterconfig.PluginNone))
	cluster.Network.KubeProxy.Enabled = new(false)
	c := testContext(t, cluster, "w1", t.TempDir())
	plan, err := network.Build(c)
	if err != nil {
		t.Fatalf("network.Build: %v", err)
	}
	for _, ref := range refsOf(objectSet(plan)) {
		if strings.Contains(ref, "kube-proxy") {
			t.Errorf("kubeProxy.enabled=false 不应创建 %s", ref)
		}
	}
	for _, h := range plan.Healths {
		if h.Component == constants.ComponentKubeProxy {
			t.Errorf("kubeProxy.enabled=false 不应探活 kube-proxy：%+v", h)
		}
	}
}

// TestRenderDeterministic 断言同一输入两次渲染哈希一致（渲染确定性的硬要求）。
func TestRenderDeterministic(t *testing.T) {
	for _, plugin := range []string{clusterconfig.PluginKubeRouter, clusterconfig.PluginNone} {
		cluster := testCluster(t, clusterYAML(plugin))
		c := testContext(t, cluster, "w1", t.TempDir())
		first, err := network.Build(c)
		if err != nil {
			t.Fatalf("Build: %v", err)
		}
		second, err := network.Build(c)
		if err != nil {
			t.Fatalf("Build: %v", err)
		}
		firstObjects := objectYAMLs(t, objectSet(first))
		secondObjects := objectYAMLs(t, objectSet(second))
		if strings.Join(firstObjects, "\n---\n") != strings.Join(secondObjects, "\n---\n") {
			t.Errorf("plugin=%s：两次渲染的集群对象不同", plugin)
		}
	}
}

// objectYAMLs 返回集合中每个对象的 YAML。
func objectYAMLs(t *testing.T, set *render.ObjectSet) []string {
	t.Helper()
	out := make([]string, 0, set.Len())
	for _, o := range set.Objects() {
		out = append(out, objectYAML(t, o))
	}
	return out
}

// TestExtraArgsFlowToKubeRouter 断言 extraArgs 进入 kube-router 的 argv。
func TestExtraArgsFlowToKubeRouter(t *testing.T) {
	cluster := testCluster(t, clusterYAML(clusterconfig.PluginKubeRouter))
	cluster.Network.KubeRouter.ExtraArgs = map[string]string{"v": "3"}
	c := testContext(t, cluster, "w1", t.TempDir())
	plan, err := network.Build(c)
	if err != nil {
		t.Fatalf("network.Build: %v", err)
	}
	router := objectOf(t, objectSet(plan), "DaemonSet", constants.ComponentKubeRouter)
	containsAll(t, "kube-router DaemonSet", router, "--v=3")
}

// TestKubeRouterSelfManagesCNIWithExplicitMTU 断言显式 MTU 会写入基础模板，
// 并关闭 kube-router 的自动 MTU；kphase 不再把 MTU 写进最终 CNI 文件。
func TestKubeRouterSelfManagesCNIWithExplicitMTU(t *testing.T) {
	cluster := testCluster(t, clusterYAML(clusterconfig.PluginKubeRouter))
	cluster.Network.KubeRouter.MTU = 1400
	c := testContext(t, cluster, "w1", t.TempDir())
	plan, err := network.Build(c)
	if err != nil {
		t.Fatalf("network.Build: %v", err)
	}
	objects := objectSet(plan)
	cm := objectOf(t, objects, "ConfigMap", constants.ComponentKubeRouter)
	containsAll(t, "kube-router CNI 模板", cm, `"mtu": 1400`)
	ds := objectOf(t, objects, "DaemonSet", constants.ComponentKubeRouter)
	containsAll(t, "kube-router DaemonSet", ds, "--auto-mtu=false")
	if strings.Contains(ds, " --mtu=") {
		t.Errorf("kube-router 不应收到不支持的 --mtu 参数：\n%s", ds)
	}
}

// containsSuffix 报告 list 中是否有以 suffix 结尾的元素。
func containsSuffix(list []string, suffix string) bool {
	for _, item := range list {
		if strings.HasSuffix(item, suffix) {
			return true
		}
	}
	return false
}

// objectSet 把 Plan.Objects 包成 render.ObjectSet（Plan 不为测试保留访问器）。
func objectSet(p *network.Plan) *render.ObjectSet {
	set := &render.ObjectSet{}
	set.Add(p.Objects...)
	return set
}
