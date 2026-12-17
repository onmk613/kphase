package network_test

import (
	"context"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/client-go/kubernetes/fake"

	clusterconfig "github.com/onmk613/kphase/internal/config"
	networkphase "github.com/onmk613/kphase/internal/phase/network"
)

// TestNetworkSwitchPluginRemovesStaleObjects：plugin kube-router -> none
// 时必须删除旧 DaemonSet 等集群对象。
func TestNetworkSwitchPluginRemovesStaleObjects(t *testing.T) {
	ctx := context.Background()
	client := fake.NewSimpleClientset()
	c := testPhaseContext(t, clusterDoc(clusterconfig.PluginKubeRouter), "m1")
	p := &networkphase.Phase{Client: client}
	if err := p.Run(ctx, c); err != nil {
		t.Fatalf("Run kube-router: %v", err)
	}
	if _, err := client.AppsV1().DaemonSets("kube-system").Get(ctx, "kube-router", metaGet); err != nil {
		t.Fatalf("kube-router DaemonSet 未创建：%v", err)
	}

	c2 := testPhaseContext(t, clusterDoc(clusterconfig.PluginNone), "m1")
	c2.Paths = c.Paths // 同一个测试根：模拟同一台节点切换 plugin
	p2 := &networkphase.Phase{Client: client}
	if err := p2.Run(ctx, c2); err != nil {
		t.Fatalf("Run plugin=none: %v", err)
	}
	if _, err := client.AppsV1().DaemonSets("kube-system").Get(ctx, "kube-router", metaGet); !apierrors.IsNotFound(err) {
		t.Fatalf("旧 kube-router DaemonSet 应被删除，err=%v", err)
	}
}

// TestStaleObjectsDeletedWorkloadsBeforeRBAC：遗留对象的删除顺序必须是
// 工作负载 → 配置/服务账号 → RBAC，不能依赖 listManaged 的列出顺序。
func TestStaleObjectsDeletedWorkloadsBeforeRBAC(t *testing.T) {
	ctx := context.Background()
	client := fake.NewSimpleClientset()
	c := testPhaseContext(t, clusterDoc(clusterconfig.PluginKubeRouter), "m1")
	p := &networkphase.Phase{Client: client}
	if err := p.Run(ctx, c); err != nil {
		t.Fatalf("Run kube-router: %v", err)
	}
	// 切到 plugin=none 且关闭 kube-proxy：所有网络对象都变成遗留。
	c.Cluster.Network.Plugin = clusterconfig.PluginNone
	c.Cluster.Network.KubeProxy.Enabled = func() *bool { b := false; return &b }()
	if err := p.Run(ctx, c); err != nil {
		t.Fatalf("Run plugin=none: %v", err)
	}
	var order []string
	for _, a := range client.Actions() {
		if a.GetVerb() == "delete" {
			order = append(order, a.GetResource().Resource)
		}
	}
	if len(order) == 0 {
		t.Fatal("没有任何删除动作")
	}
	seenOther := false
	for _, resource := range order {
		if resource == "daemonsets" {
			if seenOther {
				t.Fatalf("DaemonSet 必须在 ConfigMap/RBAC 之前删除：%v", order)
			}
			continue
		}
		seenOther = true
	}
}
