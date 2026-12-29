package network_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/onmk613/kphase/internal/bom"
	clusterconfig "github.com/onmk613/kphase/internal/config"
	"github.com/onmk613/kphase/internal/constants"
	"github.com/onmk613/kphase/internal/render"
)

// testCluster 从 YAML 构造集群配置，补默认值并校验。
func testCluster(t *testing.T, yamlDoc string) *clusterconfig.Cluster {
	t.Helper()
	c, err := clusterconfig.LoadCluster([]byte(yamlDoc))
	if err != nil {
		t.Fatalf("LoadCluster: %v", err)
	}
	return c
}

// clusterYAML 渲染一份最小但完整的集群配置，按参数覆盖 network。
// 它刻意把 network 块完整写出，让每个测试明确声明自己覆盖的是哪种组合。
func clusterYAML(kubeRouterEnabled bool) string {
	return fmt.Sprintf(`cluster:
  hosts:
    - { name: m1, address: 10.0.0.1, roles: [master] }
    - { name: m2, address: 10.0.0.2, roles: [master] }
    - { name: m3, address: 10.0.0.3, roles: [master] }
    - { name: w1, address: 10.0.0.11, roles: [worker] }
  network:
    kubeRouter:
      enabled: %t
    podCIDR: 10.244.0.0/16
    serviceCIDR: 10.96.0.0/12
    nodeCIDRMaskSize: 24
controlPlane:
  endpoint: "https://10.0.0.100:6443"
`, kubeRouterEnabled)
}

// testContext 为指定主机构造渲染上下文。
func testContext(t *testing.T, cluster *clusterconfig.Cluster, nodeName string, root string) *render.Context {
	t.Helper()
	host, ok := cluster.Cluster.Hosts.FindHost(nodeName)
	if !ok {
		t.Fatalf("host %s 不在配置里", nodeName)
	}
	return &render.Context{
		Cluster:   cluster,
		Host:      host,
		BOM:       bom.MustLoad(),
		Paths:     constants.Paths{Root: root},
		Release:   "v1.31.4-kp.1",
		ClusterID: "test-cluster",
	}
}

// containsAll 断言 s 包含每一个子串。
func containsAll(t *testing.T, what, s string, subs ...string) {
	t.Helper()
	for _, sub := range subs {
		if !strings.Contains(s, sub) {
			t.Errorf("%s 里应当包含 %q：\n%s", what, sub, s)
		}
	}
}

// containsNone 断言 s 不包含任何给定子串。
func objectYAML(t *testing.T, o render.Object) string {
	t.Helper()
	data, err := o.Data()
	if err != nil {
		t.Fatalf("Data(%s): %v", o.Ref(), err)
	}
	return string(data)
}

// objectOf 返回对象集合中某个对象的 YAML。
func objectOf(t *testing.T, set *render.ObjectSet, kind, name string) string {
	t.Helper()
	o, ok := findObject(set, kind, name)
	if !ok {
		t.Fatalf("对象集合里没有 %s/%s；实际：%v", kind, name, refsOf(set))
	}
	return objectYAML(t, o)
}

// findObject 在对象集合里按 kind/name 查找。
func findObject(set *render.ObjectSet, kind, name string) (render.Object, bool) {
	for _, o := range set.Objects() {
		if o.Kind() == kind && o.Name() == name {
			return o, true
		}
	}
	return nil, false
}

// refsOf 按顺序返回对象引用，用于错误信息。
func refsOf(set *render.ObjectSet) []string {
	refs := make([]string, 0, set.Len())
	for _, o := range set.Objects() {
		refs = append(refs, o.Ref())
	}
	return refs
}
