package status

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/onmk613/kphase/internal/cli/options"
	clusterconfig "github.com/onmk613/kphase/internal/config"
	"github.com/onmk613/kphase/internal/constants"
	"github.com/onmk613/kphase/internal/identity"
	"github.com/onmk613/kphase/internal/jsonx"
	"github.com/onmk613/kphase/internal/util/output"
)

func readyNode(name string) *corev1.Node {
	return &corev1.Node{
		TypeMeta:   metav1.TypeMeta{APIVersion: "v1", Kind: "Node"},
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Status: corev1.NodeStatus{Conditions: []corev1.NodeCondition{{
			Type: corev1.NodeReady, Status: corev1.ConditionTrue,
		}}},
	}
}

// TestCheckNodeReadyQueriesInstalledWorker 固定 status 的 Node Ready 检查会
// 对已安装 worker 调用客户端构造器并读取 Node（生产路径传入 utils.InstallClient）。
func TestCheckNodeReadyQueriesInstalledWorker(t *testing.T) {
	client := fake.NewSimpleClientset(readyNode("w1"))
	rep := &Report{Installed: true, NodeName: "w1", Roles: []string{"worker"}}
	calls := 0
	checkNodeReady(context.Background(), options.Default(), rep, func(*options.GlobalOptions) (kubernetes.Interface, error) {
		calls++
		return client, nil
	})
	if calls != 1 {
		t.Fatalf("worker 必须构造一次集群客户端，实际 %d 次", calls)
	}
	if rep.NodeReady == nil || !*rep.NodeReady {
		t.Fatalf("worker NodeReady = %v, message=%q, errors=%v", rep.NodeReady, rep.NodeMessage, rep.CheckErrors)
	}
	if len(rep.CheckErrors) != 0 {
		t.Fatalf("Node 可读且 Ready 时不应有检查错误：%v", rep.CheckErrors)
	}
}

// TestCheckNodeReadyClientErrorIsNotSwallowed 固定：安装后的 worker 无法
// 构造客户端（例如 kubelet.conf 缺失/损坏）时，不能静默跳过 Node 检查。
func TestCheckNodeReadyClientErrorIsNotSwallowed(t *testing.T) {
	sentinel := errors.New("no usable kubeconfig for worker")
	rep := &Report{Installed: true, NodeName: "w1", Roles: []string{"worker"}}
	checkNodeReady(context.Background(), options.Default(), rep, func(*options.GlobalOptions) (kubernetes.Interface, error) {
		return nil, sentinel
	})
	if rep.NodeReady != nil {
		t.Fatalf("客户端构造失败时不应给出 NodeReady：%v", *rep.NodeReady)
	}
	joined := strings.Join(rep.CheckErrors, "\n")
	if !strings.Contains(joined, "failed to query the Kubernetes Node") || !strings.Contains(joined, sentinel.Error()) {
		t.Fatalf("客户端构造错误必须进入 CheckErrors：%v", rep.CheckErrors)
	}
}

// TestCheckNodeReadyQueryErrorIsNotSwallowed 固定查询 Node 本身失败也进入
// CheckErrors（不是只对 NotFound 有处理）。
func TestCheckNodeReadyQueryErrorIsNotSwallowed(t *testing.T) {
	client := fake.NewSimpleClientset()
	client.PrependReactor("get", "nodes", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("nodes is forbidden")
	})
	rep := &Report{Installed: true, NodeName: "w1", Roles: []string{"worker"}}
	checkNodeReady(context.Background(), options.Default(), rep, func(*options.GlobalOptions) (kubernetes.Interface, error) {
		return client, nil
	})
	if rep.NodeReady != nil {
		t.Fatalf("查询失败时不应给出 NodeReady：%v", *rep.NodeReady)
	}
	joined := strings.Join(rep.CheckErrors, "\n")
	if !strings.Contains(joined, "nodes is forbidden") {
		t.Fatalf("Node 查询错误必须进入 CheckErrors：%v", rep.CheckErrors)
	}
}

// TestCheckNodeReadySkipsPureMasterAndUninstalled 固定不误报：纯控制面 master
// 不运行 kubelet，未安装节点也还没有注册 Node，两者都不应要求客户端或报错。
func TestCheckNodeReadySkipsPureMasterAndUninstalled(t *testing.T) {
	for _, tc := range []struct {
		name      string
		installed bool
		nodeName  string
		roles     []string
	}{
		{"pure control-plane master", true, "m1", []string{"master"}},
		{"uninstalled worker", false, "w1", []string{"worker"}},
		{"uninstalled master", false, "m1", []string{"master"}},
		{"installed without node name", true, "", []string{"worker"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rep := &Report{Installed: tc.installed, NodeName: tc.nodeName, Roles: tc.roles}
			called := false
			checkNodeReady(context.Background(), options.Default(), rep, func(*options.GlobalOptions) (kubernetes.Interface, error) {
				called = true
				return nil, errors.New("must not be called")
			})
			if called {
				t.Fatal("该角色/状态不应查询 Node")
			}
			if rep.NodeReady != nil || len(rep.CheckErrors) != 0 || rep.NodeMessage != "" {
				t.Fatalf("不应改变结果：%+v", rep)
			}
		})
	}
}

// TestCollectWorkerNodeReadyUsesKubeletKubeconfig 是端到端回归：已安装 worker
// 没有 admin.conf、只有 kubelet.conf 时，status 必须通过 InstallClient 的
// kubelet.conf 回退路径真正读到 Node，而不是跳过 NodeReady。
func TestCollectWorkerNodeReadyUsesKubeletKubeconfig(t *testing.T) {
	body, err := jsonx.Marshal(readyNode("w1"))
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/nodes/w1" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(body)
	}))
	defer server.Close()

	opts := workerStatusOptions(t)
	writeTestKubeconfig(t, opts.Paths().KubeconfigPath(constants.KubeletKubeconfigName), server.URL)

	rep, err := collect(context.Background(), opts)
	if err != nil {
		t.Fatalf("collect: %v", err)
	}
	if rep.NodeReady == nil || !*rep.NodeReady {
		t.Fatalf("worker 应通过 kubelet.conf 读到 Node Ready：nodeReady=%v message=%q errors=%v",
			rep.NodeReady, rep.NodeMessage, rep.CheckErrors)
	}
	if strings.Contains(strings.Join(rep.CheckErrors, "\n"), "failed to query the Kubernetes Node") {
		t.Fatalf("Node 检查不应报客户端/查询错误：%v", rep.CheckErrors)
	}
}

// TestCollectInstalledWorkerReportsMissingKubeconfig 固定 collect 的静默跳过
// 回归：没有 admin.conf 也没有 kubelet.conf 的已安装 worker，CheckErrors 必须
// 含有无法查询 Node 的错误。
func TestCollectInstalledWorkerReportsMissingKubeconfig(t *testing.T) {
	opts := workerStatusOptions(t)
	rep, err := collect(context.Background(), opts)
	if err != nil {
		t.Fatalf("collect: %v", err)
	}
	if rep.NodeReady != nil {
		t.Fatalf("没有凭据时不应有 NodeReady：%v", *rep.NodeReady)
	}
	joined := strings.Join(rep.CheckErrors, "\n")
	if !strings.Contains(joined, "failed to query the Kubernetes Node") {
		t.Fatalf("已安装 worker 无法构造客户端时必须记录错误：%v", rep.CheckErrors)
	}
}

// workerStatusOptions 在临时根下写入一个 master+worker 配置，并把本机
// 身份设为 worker w1（已安装、没有 admin.conf）。调用方可自行写 kubelet.conf。
func workerStatusOptions(t *testing.T) *options.GlobalOptions {
	t.Helper()
	opts := options.Default()
	opts.BasePaths = constants.Paths{Root: t.TempDir()}
	opts.Reporter = &output.Console{Out: io.Discard, Err: io.Discard}

	cfg := clusterconfig.DefaultCluster()
	cfg.ControlPlane.Endpoint = "https://192.0.2.1:6443"
	cfg.Cluster.Hosts = clusterconfig.Hosts{
		{Name: "m1", NodeName: "m1", Address: "192.0.2.1", Roles: []clusterconfig.Role{clusterconfig.RoleMaster}},
		{Name: "w1", NodeName: "w1", Address: "192.0.2.11", Roles: []clusterconfig.Role{clusterconfig.RoleWorker}},
	}
	data, err := clusterconfig.MarshalCluster(cfg)
	if err != nil {
		t.Fatalf("MarshalCluster: %v", err)
	}
	configPath := opts.Paths().ClusterConfig()
	if err := os.MkdirAll(filepath.Dir(configPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(configPath, data, 0o600); err != nil {
		t.Fatal(err)
	}
	store := identity.NewStore(opts.Paths().Kphase())
	if err := store.Save(&clusterconfig.NodeConfig{
		ClusterID: "cid-1",
		HostName:  "w1",
		NodeName:  "w1",
		Address:   "192.0.2.11",
		Roles:     []clusterconfig.Role{clusterconfig.RoleWorker},
		Release:   "test",
	}); err != nil {
		t.Fatalf("save local identity: %v", err)
	}
	return opts
}

func writeTestKubeconfig(t *testing.T, path, server string) {
	t.Helper()
	content := `apiVersion: v1
kind: Config
clusters:
- name: test
  cluster:
    server: ` + server + `
contexts:
- name: test
  context:
    cluster: test
    user: test
current-context: test
users:
- name: test
  user: {}
`
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}
