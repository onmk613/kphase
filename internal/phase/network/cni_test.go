package network_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/client-go/kubernetes/fake"

	clusterconfig "github.com/onmk613/kphase/internal/config"
	"github.com/onmk613/kphase/internal/network"
	networkphase "github.com/onmk613/kphase/internal/phase/network"
)

// TestRunLeavesPluginOwnedCNIConfigAlone 固定网络层的新边界：
// /etc/cni/net.d 下的 conflist 由插件自己写，kphase 即使看到也不能覆盖或删除。
func TestRunLeavesPluginOwnedCNIConfigAlone(t *testing.T) {
	c := testPhaseContext(t, clusterDoc(true), "w1")
	if err := os.MkdirAll(filepath.Dir(cniPath(c)), 0o755); err != nil {
		t.Fatal(err)
	}
	const content = `{"name":"written-by-plugin"}`
	if err := os.WriteFile(cniPath(c), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}

	p := &networkphase.Phase{Client: fake.NewSimpleClientset()}
	if err := p.Run(context.Background(), c); err != nil {
		t.Fatalf("Run: %v", err)
	}
	got, err := os.ReadFile(cniPath(c))
	if err != nil {
		t.Fatalf("插件自己写的 CNI 配置被删除了：%v", err)
	}
	if string(got) != content {
		t.Fatalf("插件自己写的 CNI 配置被改写了：\n%s", got)
	}
}

// TestKubeRouterDelegatesCNIConfigToPlugin 断言 kube-router 自己生成 CNI 配置：
// kphase 只提供模板和 env，不再写 per-node conflist。
func TestKubeRouterDelegatesCNIConfigToPlugin(t *testing.T) {
	c := testPhaseContext(t, clusterDoc(true), "m1")
	c.Cluster.Cluster.Network.KubeRouter.MTU = 1400
	client := fake.NewSimpleClientset()
	p := &networkphase.Phase{Client: client}
	if err := p.Run(context.Background(), c); err != nil {
		t.Fatalf("Run: %v", err)
	}
	assertNoCNIFile(t, c)

	ctx := context.Background()
	cm, err := client.CoreV1().ConfigMaps("kube-system").Get(ctx, "kube-router", metaGet)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := cm.Data[network.DaemonSetCNIConfKey]
	for _, want := range []string{`"mtu": 1400`, `"host-local"`, `"portmap"`, "kube-bridge"} {
		if !strings.Contains(tmpl, want) {
			t.Errorf("CNI 模板缺少 %q：\n%s", want, tmpl)
		}
	}
	if strings.Contains(tmpl, `"subnet"`) {
		t.Fatalf("CNI 模板不应包含节点子网：\n%s", tmpl)
	}

	ds, err := client.AppsV1().DaemonSets("kube-system").Get(ctx, "kube-router", metaGet)
	if err != nil {
		t.Fatal(err)
	}
	args := append([]string{}, ds.Spec.Template.Spec.Containers[0].Command...)
	args = append(args, ds.Spec.Template.Spec.Containers[0].Args...)
	joined := strings.Join(args, " ")
	for _, want := range []string{"--enable-cni=true", "--auto-mtu=false"} {
		if !strings.Contains(joined, want) {
			t.Errorf("kube-router 参数缺少 %q：%v", want, args)
		}
	}
	if strings.Contains(joined, " --mtu=") {
		t.Fatalf("kube-router 不应收到不支持的 --mtu 参数: %v", args)
	}
	env := map[string]string{}
	for _, e := range ds.Spec.Template.Spec.Containers[0].Env {
		env[e.Name] = e.Value
	}
	if env["KUBE_ROUTER_CNI_CONF_FILE"] != "/etc/cni/net.d/10-kuberouter.conflist" {
		t.Errorf("KUBE_ROUTER_CNI_CONF_FILE = %q", env["KUBE_ROUTER_CNI_CONF_FILE"])
	}
	if env["KUBE_ROUTER_CNI_CONF_TEMPLATE_FILE"] != "/var/lib/kube-router-config/cni-conf.json" {
		t.Errorf("KUBE_ROUTER_CNI_CONF_TEMPLATE_FILE = %q", env["KUBE_ROUTER_CNI_CONF_TEMPLATE_FILE"])
	}
}

// TestDedicatedMasterAppliesClusterObjectsOnly 断言纯控制面 master 仍应用
// kube-router/kube-proxy 对象，但不写任何 CNI 文件。
func TestDedicatedMasterAppliesClusterObjectsOnly(t *testing.T) {
	c := testPhaseContext(t, clusterDoc(true), "m1")
	c.Host.Roles = []clusterconfig.Role{clusterconfig.RoleMaster}
	c.Cluster.Cluster.Hosts = []clusterconfig.Host{*c.Host}
	client := fake.NewSimpleClientset()
	p := &networkphase.Phase{Client: client}
	if err := p.Run(context.Background(), c); err != nil {
		t.Fatalf("Run: %v", err)
	}
	assertNoCNIFile(t, c)
	if _, err := client.AppsV1().DaemonSets("kube-system").Get(context.Background(), "kube-router", metaGet); err != nil {
		t.Fatalf("集群级 kube-router DaemonSet 仍应由 master 应用: %v", err)
	}
}

// TestJoiningMasterDoesNotApplyNetworkObjects：join 只用本机 cluster.yaml
// 做本机健康检查，绝不能用加入者的旧配置重写集群级 network 对象。
func TestJoiningMasterDoesNotApplyNetworkObjects(t *testing.T) {
	c := testPhaseContext(t, clusterDoc(true), "m1")
	c.IsJoinNode = true
	client := fake.NewSimpleClientset()
	p := &networkphase.Phase{Client: client, Checker: &fakeChecker{healthOK: true}}

	if err := p.Run(context.Background(), c); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if _, err := client.CoreV1().ConfigMaps("kube-system").Get(context.Background(), "kube-router", metaGet); !apierrors.IsNotFound(err) {
		t.Fatalf("join 不应创建 kube-router ConfigMap: %v", err)
	}
	if _, err := client.AppsV1().DaemonSets("kube-system").Get(context.Background(), "kube-router", metaGet); !apierrors.IsNotFound(err) {
		t.Fatalf("join 不应创建 kube-router DaemonSet: %v", err)
	}
	done, err := p.Check(context.Background(), c)
	if err != nil || !done {
		t.Fatalf("join 只做健康检查，不应因集群级对象缺失而判定未收敛: done=%v err=%v", done, err)
	}
}
