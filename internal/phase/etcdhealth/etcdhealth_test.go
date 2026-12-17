package etcdhealth

import (
	"context"
	"fmt"
	"strings"
	"testing"

	clusterconfig "github.com/onmk613/kphase/internal/config"
	"github.com/onmk613/kphase/internal/constants"
	"github.com/onmk613/kphase/internal/etcd"
	"github.com/onmk613/kphase/internal/phase"
)

func testContext(t *testing.T, external bool) *phase.Context {
	cluster := &clusterconfig.Cluster{}
	cluster.Cluster.Hosts = []clusterconfig.Host{
		{Name: "m1", Address: "10.0.0.1", Roles: []clusterconfig.Role{clusterconfig.RoleMaster}},
	}
	if external {
		cluster.ControlPlane.Etcd.External = clusterconfig.ExternalEtcdSpec{
			Endpoints: []string{"https://10.0.0.31:2379"},
			CAFile:    "/missing/ca.crt",
			CertFile:  "/missing/client.crt",
			KeyFile:   "/missing/client.key",
		}
	}
	clusterconfig.SetDefaults(cluster)
	host := &cluster.Cluster.Hosts[0]
	return &phase.Context{
		Cluster: cluster,
		Host:    host,
		Paths:   constants.Paths{Root: t.TempDir()},
	}
}

func TestAppliesOnlyToExternalMasters(t *testing.T) {
	p := &Phase{}
	if !p.Applies(testContext(t, true)) {
		t.Fatal("external 的 master 必须检查 etcd")
	}
	if p.Applies(testContext(t, false)) {
		t.Fatal("stacked etcd 由本机 etcd phase 检查，etcd-health 不适用")
	}
}

func TestRunFailsFastWhenCredentialsMissing(t *testing.T) {
	p := &Phase{}
	err := p.Run(context.Background(), testContext(t, true))
	if err == nil || !strings.Contains(err.Error(), "无法建立客户端") {
		t.Fatalf("缺少外部 etcd 凭据时必须直接失败，got %v", err)
	}
}

// healthAPI 是只实现 Health/Close 的 etcd.API fake。
type healthAPI struct {
	etcd.API
	healths []etcd.MemberHealth
	closed  bool
}

func (f *healthAPI) Health(context.Context) ([]etcd.MemberHealth, error) {
	return append([]etcd.MemberHealth(nil), f.healths...), nil
}

func (f *healthAPI) Close() error { f.closed = true; return nil }

func endpoints(n int, down ...string) []etcd.MemberHealth {
	out := make([]etcd.MemberHealth, n)
	for i := range out {
		ep := fmt.Sprintf("https://10.0.0.%d:2379", i+1)
		out[i] = etcd.MemberHealth{Endpoint: ep, Healthy: true}
		for _, d := range down {
			if ep == d {
				out[i].Healthy = false
				out[i].Error = "connection refused"
			}
		}
	}
	return out
}

// TestRunRequiresQuorumNotAllEndpoints：external etcd 只要求法定数量可达。
func TestRunRequiresQuorumNotAllEndpoints(t *testing.T) {
	cases := []struct {
		name    string
		healths []etcd.MemberHealth
		wantErr string
	}{
		{"三节点挂一个仍可用", endpoints(3, "https://10.0.0.2:2379"), ""},
		{"三节点挂两个失去法定数量", endpoints(3, "https://10.0.0.2:2379", "https://10.0.0.3:2379"), "不足法定数量 2"},
		{"单节点不可达", endpoints(1, "https://10.0.0.1:2379"), "不足法定数量 1"},
		{"两节点挂一个（偶数需要全部）", endpoints(2, "https://10.0.0.1:2379"), "不足法定数量 2"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			api := &healthAPI{healths: tc.healths}
			err := checkHealth(context.Background(), testContext(t, true), api)
			if !api.closed {
				t.Fatal("健康检查用的客户端必须 Close")
			}
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("应通过：%v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("err = %v，应包含 %q", err, tc.wantErr)
			}
		})
	}
}
