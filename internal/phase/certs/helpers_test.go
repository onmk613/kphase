package certs

import (
	"context"
	"crypto/x509"
	"encoding/pem"
	"net"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	clusterconfig "github.com/onmk613/kphase/internal/config"
	"github.com/onmk613/kphase/internal/constants"
	"github.com/onmk613/kphase/internal/phase"
	"github.com/onmk613/kphase/internal/util/output"
)

func testCluster() (*clusterconfig.Cluster, *clusterconfig.Host) {
	c := &clusterconfig.Cluster{}
	c.Cluster.Hosts = []clusterconfig.Host{
		{Name: "m1", Address: "10.0.0.1", Roles: []clusterconfig.Role{clusterconfig.RoleMaster}},
		{Name: "m2", Address: "10.0.0.2", Roles: []clusterconfig.Role{clusterconfig.RoleMaster}},
		{Name: "w1", Address: "10.0.0.11", Roles: []clusterconfig.Role{clusterconfig.RoleWorker}},
	}
	c.ControlPlane.CertSANs = []string{"api.internal.example.com"}
	c.ControlPlane.ExternalEndpoints = []string{"k8s.example.com:6443"}
	clusterconfig.SetDefaults(c)
	host, _ := c.Cluster.Hosts.FindHost("m1")
	return c, host
}

func testContext(t *testing.T, cluster *clusterconfig.Cluster, host *clusterconfig.Host) *phase.Context {
	t.Helper()
	return &phase.Context{
		Cluster:    cluster,
		ClusterID:  "cid-1",
		Host:       host,
		IsInitNode: true,
		Paths:      constants.Paths{Root: t.TempDir()},
		Release:    "v1.31.4-kp.1",
		Report:     output.Discard(),
		Now:        func() time.Time { return time.Unix(1700000000, 0).UTC() },
	}
}

// --- 辅助函数 ---
func assertFile(t *testing.T, path string, mode os.FileMode) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("文件不存在 %s: %v", path, err)
	}
	if info.Mode().Perm() != mode {
		t.Errorf("%s 权限为 %04o，期望 %04o", filepath.Base(path), info.Mode().Perm(), mode)
	}
}

func parseCert(t *testing.T, path string) *x509.Certificate {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读取 %s: %v", path, err)
	}
	block, _ := pem.Decode(data)
	if block == nil {
		t.Fatalf("%s 不是 PEM", path)
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatalf("解析 %s: %v", path, err)
	}
	return cert
}

func contains(list []string, want string) bool {
	return slices.Contains(list, want)
}

func containsIP(list []net.IP, want string) bool {
	for _, v := range list {
		if v.String() == want {
			return true
		}
	}
	return false
}

// recordingRestarter 记录 certs phase 要求重启的组件。
type recordingRestarter struct {
	components []string
	err        error
	calls      int
}

func (r *recordingRestarter) Restart(_ context.Context, components []string) error {
	r.calls++
	r.components = append([]string(nil), components...)
	return r.err
}

// pendingComponents 断言 certs 待重启标记的状态。
func pendingComponents(t *testing.T, c *phase.Context, want bool) {
	t.Helper()
	components, pending, err := phase.PendingRestart(c, restartMarker)
	if err != nil {
		t.Fatalf("PendingRestart: %v", err)
	}
	if pending != want {
		t.Fatalf("pending = %v（组件 %v），期望 %v", pending, components, want)
	}
}

// testPhase 把 Run 接到测试给定的重启实现上。
type testPhase struct {
	*Phase
	restart restartFunc
}

func newTestPhase(restart restartFunc) *testPhase {
	return &testPhase{Phase: &Phase{}, restart: restart}
}

func (p *testPhase) Run(ctx context.Context, c *phase.Context) error {
	return p.Phase.run(ctx, c, p.restart)
}
