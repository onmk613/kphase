package localproxy_test

import (
	"strings"
	"testing"
	"time"

	"github.com/onmk613/kphase/internal/bom"
	clusterconfig "github.com/onmk613/kphase/internal/config"
	"github.com/onmk613/kphase/internal/constants"
	"github.com/onmk613/kphase/internal/phase"
	"github.com/onmk613/kphase/internal/render"
	"github.com/onmk613/kphase/internal/util/output"
)

// clusterDoc 为 phase 测试构建一份通过校验的集群配置。
func clusterDoc(masters [][2]string) string {
	var b strings.Builder
	b.WriteString("cluster:\n  hosts:\n")
	for _, m := range masters {
		b.WriteString("    - { name: " + m[0] + ", address: " + m[1] + ", roles: [master] }\n")
	}
	b.WriteString("    - { name: w1, address: 10.0.0.11, roles: [worker] }\n")
	b.WriteString(`network:
  plugin: kube-router
controlPlane: {}
`)
	return b.String()
}

// testContext 以临时目录为根构建一个 phase 上下文。
func testContext(t *testing.T, doc, nodeName string) *phase.Context {
	t.Helper()
	cluster, err := clusterconfig.LoadCluster([]byte(doc))
	if err != nil {
		t.Fatalf("LoadCluster: %v", err)
	}
	host, ok := cluster.Cluster.Hosts.FindHost(nodeName)
	if !ok {
		t.Fatalf("host %s 不在配置里", nodeName)
	}
	return &phase.Context{
		Cluster:   cluster,
		ClusterID: "test-cluster",
		Host:      host,
		BOM:       bom.MustLoad(),
		Paths:     constants.Paths{Root: t.TempDir()},
		Release:   "v1.31.4-kp.1",
		Report:    output.Discard(),
		Now:       func() time.Time { return time.Date(2024, 11, 1, 0, 0, 0, 0, time.UTC) },
	}
}

// fakeHTTP 总是返回配置好的状态码。
type fakeHTTP struct {
	status int
	err    error
	urls   []string
}

// Get 实现 loadbalancer.HTTPGetter。
func (f *fakeHTTP) Get(url string) (int, error) {
	f.urls = append(f.urls, url)
	if f.err != nil {
		return 0, f.err
	}
	return f.status, nil
}

// renderCtx 把 phase 上下文转换成 render 上下文。
func renderCtx(c *phase.Context) *render.Context {
	return &render.Context{
		Cluster: c.Cluster, Host: c.Host, Node: c.Node, BOM: c.BOM, Paths: c.Paths,
		Release: c.Release, ClusterID: c.ClusterID,
	}
}

// containsAny 断言至少有一个元素包含该子串。
func containsAny(t *testing.T, list []string, sub string) {
	t.Helper()
	for _, v := range list {
		if strings.Contains(v, sub) {
			return
		}
	}
	t.Errorf("%v 里应当有一个元素包含 %q", list, sub)
}
