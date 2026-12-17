package network_test

import (
	"context"
	"os"
	"strings"
	"testing"

	"k8s.io/client-go/kubernetes/fake"

	clusterconfig "github.com/onmk613/kphase/internal/config"
	"github.com/onmk613/kphase/internal/network"
	networkphase "github.com/onmk613/kphase/internal/phase/network"
)

// TestRunCreatesClusterObjectsAndIsIdempotent 断言 Run 创建集群对象且重复执行幂等。
func TestRunCreatesClusterObjectsAndIsIdempotent(t *testing.T) {
	c := testPhaseContext(t, clusterDoc(clusterconfig.PluginKubeRouter), "w1")
	client := fake.NewSimpleClientset()
	p := &networkphase.Phase{Client: client}

	if err := p.Run(context.Background(), c); err != nil {
		t.Fatalf("Run: %v", err)
	}

	ctx := context.Background()
	if _, err := client.AppsV1().DaemonSets("kube-system").Get(ctx, "kube-router", metaGet); err != nil {
		t.Errorf("kube-router DaemonSet 未创建：%v", err)
	}
	if _, err := client.RbacV1().ClusterRoles().Get(ctx, "kube-router", metaGet); err != nil {
		t.Errorf("kube-router ClusterRole 未创建：%v", err)
	}
	if _, err := client.AppsV1().DaemonSets("kube-system").Get(ctx, "kube-proxy", metaGet); err != nil {
		t.Errorf("kube-proxy DaemonSet 未创建：%v", err)
	}
	if _, err := client.CoreV1().ConfigMaps("kube-system").Get(ctx, "kube-proxy", metaGet); err != nil {
		t.Errorf("kube-proxy ConfigMap 未创建：%v", err)
	}

	// kphase 不写 CNI 文件；模板通过 ConfigMap 交给 kube-router 自己生成。
	assertNoCNIFile(t, c)
	cm, err := client.CoreV1().ConfigMaps("kube-system").Get(ctx, "kube-router", metaGet)
	if err != nil {
		t.Fatalf("kube-router ConfigMap: %v", err)
	}
	if _, ok := cm.Data[network.DaemonSetCNIConfKey]; !ok {
		t.Error("kube-router ConfigMap 缺少 CNI 基础模板")
	}
	kc := cm.Data[network.DaemonSetKubeconfigKey]
	for _, want := range []string{"tokenFile: " + network.ServiceAccountTokenPath, network.ServiceAccountCAPath, "https://127.0.0.1:6443"} {
		if !strings.Contains(kc, want) {
			t.Errorf("kube-router 的 SA kubeconfig 缺少 %q：\n%s", want, kc)
		}
	}
	if _, err := os.Stat(c.Paths.KubeconfigPath("kube-router.conf")); err == nil {
		t.Error("kube-router 不应再有宿主机 kubeconfig（它引用的客户端证书从未被签发）")
	}

	// 第二次执行：配置内容不变，DaemonSet 的 config-hash 不应变化。
	before, err := client.AppsV1().DaemonSets("kube-system").Get(ctx, "kube-router", metaGet)
	if err != nil {
		t.Fatal(err)
	}
	p2 := &networkphase.Phase{Client: client}
	if err := p2.Run(context.Background(), c); err != nil {
		t.Fatalf("第二次 Run: %v", err)
	}
	after, err := client.AppsV1().DaemonSets("kube-system").Get(ctx, "kube-router", metaGet)
	if err != nil {
		t.Fatal(err)
	}
	if before.Spec.Template.Annotations["kphase.io/config-hash"] != after.Spec.Template.Annotations["kphase.io/config-hash"] {
		t.Error("重复执行改变了 kube-router 的 config-hash")
	}
}

// TestRunWithoutClientFailsClearly 断言没有 apiserver 凭据时给出明确错误。
func TestRunWithoutClientFailsClearly(t *testing.T) {
	c := testPhaseContext(t, clusterDoc(clusterconfig.PluginKubeRouter), "m1")
	p := &networkphase.Phase{}
	err := p.Run(context.Background(), c)
	if err == nil {
		t.Fatal("没有 client 时 Run 应当报错")
	}
	msg := err.Error()
	for _, want := range []string{"apiserver", "kubeconfig"} {
		if !strings.Contains(msg, want) {
			t.Errorf("错误里应当提到 %q：%v", want, err)
		}
	}
}

// TestPluginNoneDeploysNoKubeRouter 断言 plugin=none 时不创建 kube-router、
// 不写 CNI 配置，但 kube-proxy 仍默认部署。
func TestPluginNoneDeploysNoKubeRouter(t *testing.T) {
	c := testPhaseContext(t, clusterDoc(clusterconfig.PluginNone), "w1")
	client := fake.NewSimpleClientset()
	p := &networkphase.Phase{Client: client}
	if err := p.Run(context.Background(), c); err != nil {
		t.Fatalf("Run: %v", err)
	}
	assertNoCNIFile(t, c)
	for _, a := range client.Actions() {
		if (a.GetVerb() == "create" || a.GetVerb() == "update") && strings.Contains(a.GetResource().Resource, "kube-router") {
			t.Errorf("plugin=none 不应创建 kube-router 对象：%s %s", a.GetVerb(), a.GetResource().Resource)
		}
	}
	if _, err := client.AppsV1().DaemonSets("kube-system").Get(context.Background(), "kube-proxy", metaGet); err != nil {
		t.Errorf("plugin=none 也应默认创建 kube-proxy：%v", err)
	}
}
