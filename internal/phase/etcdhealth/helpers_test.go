package etcdhealth

import (
	"context"
	"fmt"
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
