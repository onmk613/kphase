package network_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/onmk613/kphase/internal/bom"
	clusterconfig "github.com/onmk613/kphase/internal/config"
	"github.com/onmk613/kphase/internal/constants"
	"github.com/onmk613/kphase/internal/network"
	"github.com/onmk613/kphase/internal/phase"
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
func clusterDoc(kubeRouterEnabled bool) string {
	enabled := "false"
	if kubeRouterEnabled {
		enabled = "true"
	}
	return `cluster:
  hosts:
    - { name: m1, address: 10.0.0.1, roles: [master, worker] }
    - { name: m2, address: 10.0.0.2, roles: [master, worker] }
    - { name: w1, address: 10.0.0.11, roles: [worker] }
  network:
    kubeRouter:
      enabled: ` + enabled + `
    podCIDR: 10.244.0.0/16
    serviceCIDR: 10.96.0.0/12
controlPlane:
  endpoint: "https://10.0.0.100:6443"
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

// metaGet 是测试共用的 GetOptions。
var metaGet = metav1.GetOptions{}
