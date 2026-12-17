package certs

import (
	"context"
	"testing"

	clusterconfig "github.com/onmk613/kphase/internal/config"
	"github.com/onmk613/kphase/internal/pki"
)

func TestStackedVsExternalEtcdTargets(t *testing.T) {
	cluster, host := testCluster()
	c := testContext(t, cluster, host)
	if !runsEtcd(c) {
		t.Fatal("stacked 模式下 master 运行 etcd")
	}
	// external + unmanaged：master 上不需要 etcd 证书。
	cluster.ControlPlane.Etcd.External = clusterconfig.ExternalEtcdSpec{Endpoints: []string{"https://127.0.0.1:2379"}}
	targets, err := desiredTargets(c)
	if err != nil {
		t.Fatal(err)
	}
	for _, tg := range targets {
		if tg.leaf.CA == pki.CAEtcd {
			t.Fatalf("外部 etcd 时 master 不应生成 %s", tg.leaf.CertFile)
		}
	}
}

func TestEtcdCertCNUsesNodeName(t *testing.T) {
	cluster, host := testCluster()
	host.NodeName = "m1.example.com"
	c := testContext(t, cluster, host)
	c.NodeNameValue = host.NodeName
	if err := (&Phase{}).Run(context.Background(), c); err != nil {
		t.Fatalf("Run: %v", err)
	}
	for _, name := range []string{"server.crt", "peer.crt"} {
		cert := parseCert(t, c.Paths.EtcdCertPath(name))
		if cert.Subject.CommonName != "m1.example.com" {
			t.Errorf("%s CN = %q, want m1.example.com", name, cert.Subject.CommonName)
		}
		if !contains(cert.DNSNames, "m1.example.com") {
			t.Errorf("%s SAN 缺少 nodeName: %v", name, cert.DNSNames)
		}
	}
}
