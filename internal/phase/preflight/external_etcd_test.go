package preflight

import (
	"context"
	"testing"

	clusterconfig "github.com/onmk613/kphase/internal/config"
	"github.com/onmk613/kphase/internal/constants"
)

func TestExternalEtcdSkipsManagedEtcdPorts(t *testing.T) {
	pc := testContext(t)
	pc.Cluster.ControlPlane.Etcd.External = clusterconfig.ExternalEtcdSpec{Endpoints: []string{"https://127.0.0.1:2379"}}
	pc.Cluster.ControlPlane.Etcd.External = clusterconfig.ExternalEtcdSpec{
		Endpoints: []string{"https://10.0.0.31:2379"},
		CAFile:    "/tmp/ca.crt",
		CertFile:  "/tmp/client.crt",
		KeyFile:   "/tmp/client.key",
	}
	opts := healthyPhase(healthyFacts()).options(pc, healthyFacts())
	for _, p := range opts.Ports {
		switch p.Port {
		case constants.EtcdClientPort, constants.EtcdPeerPort, constants.EtcdMetricsPort:
			t.Fatalf("外部 etcd 不应检查受管 etcd 端口 %d", p.Port)
		}
	}
	// 同机外部 etcd 占用 2379 也必须能通过预检。
	p := healthyPhase(healthyFacts())
	p.PortChecker = etcdBusyPorts{}
	if err := p.Run(context.Background(), pc); err != nil {
		t.Fatalf("外部 etcd 占用 2379 不应导致预检失败: %v", err)
	}
}
