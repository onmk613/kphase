package network_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/onmk613/kphase/internal/bom"
	clusterconfig "github.com/onmk613/kphase/internal/config"
	"github.com/onmk613/kphase/internal/constants"
	"github.com/onmk613/kphase/internal/network"
	"github.com/onmk613/kphase/internal/phase"
	networkphase "github.com/onmk613/kphase/internal/phase/network"
	"github.com/onmk613/kphase/internal/render"
	"github.com/onmk613/kphase/internal/util/output"
)

// testPhaseContext 构建一个以临时目录为根的 phase 上下文。
func testPhaseContext(t *testing.T, doc, nodeName string) *phase.Context {
	t.Helper()
	cluster, err := clusterconfig.LoadCluster([]byte(doc))
	if err != nil {
		t.Fatalf("LoadCluster: %v", err)
	}
	host, ok := cluster.Cluster.Hosts.FindHost(nodeName)
	if !ok {
		t.Fatalf("host %s 不在配置里", nodeName)
	}
	root := t.TempDir()
	return &phase.Context{
		Cluster:   cluster,
		ClusterID: "test-cluster",
		Host:      host,
		BOM:       bom.MustLoad(),
		Paths:     constants.Paths{Root: root},
		Release:   "v1.31.4-kp.1",
		Report:    output.Discard(),
		Now:       func() time.Time { return time.Date(2024, 11, 1, 0, 0, 0, 0, time.UTC) },
	}
}

// clusterDoc 是 phase 测试使用的完整且通过校验的集群配置。
func clusterDoc(plugin string) string {
	return `cluster:
  hosts:
    - { name: m1, address: 10.0.0.1, roles: [master, worker] }
    - { name: m2, address: 10.0.0.2, roles: [master, worker] }
    - { name: w1, address: 10.0.0.11, roles: [worker] }
network:
  plugin: ` + plugin + `
  podCIDR: 10.244.0.0/16
  serviceCIDR: 10.96.0.0/12
`
}

// fakeChecker 是 phase 测试使用的可注入探针。
type fakeChecker struct {
	healthOK bool
	healths  []network.Health
}

func (f *fakeChecker) CheckHealth(_ context.Context, healths []network.Health) error {
	f.healths = append(f.healths, healths...)
	if f.healthOK {
		return nil
	}
	return errUnhealthy
}

var errUnhealthy = &healthError{}

type healthError struct{}

func (*healthError) Error() string { return "probe failed" }

// cniPath 返回 kube-router 的 CNI 配置路径。该文件由 kube-router 自己写，
// 不应该由 kphase 的 network phase 生成。
func cniPath(c *phase.Context) string {
	return filepath.Join(c.Paths.CNIConfig(), "10-kuberouter.conflist")
}

// assertNoCNIFile 断言 kphase 没有在 /etc/cni/net.d 下写 kube-router 配置。
func assertNoCNIFile(t *testing.T, c *phase.Context) {
	t.Helper()
	if _, err := os.Stat(cniPath(c)); !os.IsNotExist(err) {
		t.Fatalf("kphase 不应写 CNI 配置，stat err=%v", err)
	}
}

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

// TestRunLeavesPluginOwnedCNIConfigAlone 固定网络层的新边界：
// /etc/cni/net.d 下的 conflist 由插件自己写，kphase 即使看到也不能覆盖或删除。
func TestRunLeavesPluginOwnedCNIConfigAlone(t *testing.T) {
	c := testPhaseContext(t, clusterDoc(clusterconfig.PluginKubeRouter), "w1")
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
	c := testPhaseContext(t, clusterDoc(clusterconfig.PluginKubeRouter), "m1")
	c.Cluster.Network.KubeRouter.MTU = 1400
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
	c := testPhaseContext(t, clusterDoc(clusterconfig.PluginKubeRouter), "m1")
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

// TestDescribeDryRunDoesNotTouchHost 断言 dry-run 预览不落盘、也不写集群对象。
func TestDescribeDryRunDoesNotTouchHost(t *testing.T) {
	c := testPhaseContext(t, clusterDoc(clusterconfig.PluginKubeRouter), "m1")
	client := fake.NewSimpleClientset()
	p := &networkphase.Phase{Client: client}
	lines, err := p.DescribeDryRun(context.Background(), c)
	if err != nil {
		t.Fatalf("DescribeDryRun: %v", err)
	}
	joined := strings.Join(lines, "\n")
	if !strings.Contains(joined, "将应用集群对象") {
		t.Fatalf("预览应列出集群对象：%v", lines)
	}
	if !strings.Contains(joined, "网络插件自己维护") {
		t.Fatalf("预览应说明 CNI 由插件维护：%v", lines)
	}
	assertNoCNIFile(t, c)
	for _, a := range client.Actions() {
		if a.GetVerb() == "create" || a.GetVerb() == "update" || a.GetVerb() == "delete" {
			t.Errorf("dry-run 预览不应写集群对象：%s %s", a.GetVerb(), a.GetResource().Resource)
		}
	}
}

// TestCheckUsesInjectedChecker 断言 Check 通过注入的探针判定。
func TestCheckUsesInjectedChecker(t *testing.T) {
	c := testPhaseContext(t, clusterDoc(clusterconfig.PluginKubeRouter), "w1")
	checker := &fakeChecker{healthOK: true}
	p := &networkphase.Phase{Client: fake.NewSimpleClientset(), Checker: checker}
	done, err := p.Check(context.Background(), c)
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if !done {
		t.Error("健康检查通过时 Check 应当返回 true")
	}
	if len(checker.healths) == 0 {
		t.Error("Check 应当探测网络组件的健康端点")
	}
	// network phase 只探测 kube-router。
	ports := map[string]bool{}
	for _, h := range checker.healths {
		ports[h.Address] = true
	}
	if !ports["127.0.0.1:20244"] {
		t.Errorf("健康端点应包含 kube-router 的 20244：%v", ports)
	}

	checker.healthOK = false
	if done, err := p.Check(context.Background(), c); err != nil || done {
		t.Errorf("健康检查失败时 Check 应当返回 false，实际 done=%v err=%v", done, err)
	}
}

// metaGet 是测试共用的 GetOptions。
var metaGet = metav1.GetOptions{}

// TestRunKeepsFilesOfOtherComponents 覆盖真机踩到的严重缺陷。
// 本机 desired 快照是**整机共享**的（install / node repair 共同维护）。
// network phase 不能碰别的组件的文件（控制面清单、kubelet 配置等）。
func TestRunKeepsFilesOfOtherComponents(t *testing.T) {
	c := testPhaseContext(t, clusterDoc(clusterconfig.PluginKubeRouter), "w1")
	client := fake.NewSimpleClientset()

	foreign := []render.File{
		{Path: c.Paths.ManifestPath(constants.ComponentEtcd), Content: []byte("etcd-pod"), Mode: 0o644,
			Component: constants.ComponentEtcd, Kind: render.KindManifest},
		{Path: c.Paths.KubeletConfig(), Content: []byte("kubelet-config"), Mode: 0o644,
			Component: constants.ComponentKubelet, Kind: render.KindConfig},
	}
	snap := &render.Spec{Node: c.NodeName(), Files: append([]render.File(nil), foreign...)}
	if err := render.NewStore(c.Paths).Write(snap); err != nil {
		t.Fatalf("写入快照失败：%v", err)
	}
	for _, f := range foreign {
		if err := os.MkdirAll(filepath.Dir(f.Path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(f.Path, f.Content, os.FileMode(f.Mode)); err != nil {
			t.Fatal(err)
		}
	}

	p := &networkphase.Phase{Client: client}
	if err := p.Run(context.Background(), c); err != nil {
		t.Fatalf("Run: %v", err)
	}
	for _, f := range foreign {
		if _, err := os.Stat(f.Path); err != nil {
			t.Errorf("network phase 删掉了别的组件的文件 %s：%v", f.Path, err)
		}
	}
}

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

// TestRunWaitsForReadyWhenEnabled 断言 WaitForReady 只在开启时探测健康。
func TestRunWaitsForReadyWhenEnabled(t *testing.T) {
	c := testPhaseContext(t, clusterDoc(clusterconfig.PluginKubeRouter), "m1")
	checker := &fakeChecker{}
	p := &networkphase.Phase{
		Client:       fake.NewSimpleClientset(),
		Checker:      checker,
		WaitForReady: true,
		WaitKnobs:    phase.WaitKnobs{Timeout: 5 * time.Millisecond, Interval: time.Millisecond},
	}
	if err := p.Run(context.Background(), c); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(checker.healths) == 0 {
		t.Fatal("开启 WaitForReady 时应等待本机网络组件健康")
	}
	if !p.PendingAcknowledged() {
		t.Fatal("等待超时后应标记已解释未收敛原因")
	}

	skipCtx := testPhaseContext(t, clusterDoc(clusterconfig.PluginKubeRouter), "m1")
	skipChecker := &fakeChecker{}
	p2 := &networkphase.Phase{
		Client:    fake.NewSimpleClientset(),
		Checker:   skipChecker,
		WaitKnobs: phase.WaitKnobs{Timeout: 5 * time.Millisecond, Interval: time.Millisecond},
	}
	if err := p2.Run(context.Background(), skipCtx); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(skipChecker.healths) != 0 {
		t.Fatal("未开启 WaitForReady 时不应探测")
	}
	if p2.PendingAcknowledged() {
		t.Fatal("未开启 WaitForReady 时不应标记未收敛原因")
	}
}
