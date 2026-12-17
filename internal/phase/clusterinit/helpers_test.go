package clusterinit

import (
	"os"
	"testing"
	"time"

	"github.com/onmk613/kphase/internal/bom"
	clusterconfig "github.com/onmk613/kphase/internal/config"
	"github.com/onmk613/kphase/internal/constants"
	"github.com/onmk613/kphase/internal/phase"
	"github.com/onmk613/kphase/internal/util/output"
)

func testContext(t *testing.T, node string) (*clusterconfig.Cluster, *phase.Context) {
	t.Helper()
	cluster := &clusterconfig.Cluster{}
	cluster.Cluster.Hosts = []clusterconfig.Host{
		{Name: "m1", Address: "10.0.0.1", Roles: []clusterconfig.Role{clusterconfig.RoleMaster}},
		{Name: "m2", Address: "10.0.0.2", Roles: []clusterconfig.Role{clusterconfig.RoleMaster}},
	}
	clusterconfig.SetDefaults(cluster)
	host, _ := cluster.Cluster.Hosts.FindHost(node)
	pc := &phase.Context{
		Cluster:    cluster,
		Host:       host,
		ClusterID:  "cid-1234",
		IsInitNode: node == "m1",
		BOM:        bom.MustLoad(),
		Paths:      constants.Paths{Root: t.TempDir()},
		Release:    bom.MustLoad().Release,
		Report:     output.Discard(),
		Now:        func() time.Time { return time.Unix(1700000000, 0).UTC() },
	}
	// 真实路径要求集群 CA 在位（cluster-info 必须内嵌它）。
	caPath := pc.Paths.CertPath(constants.CACertName)
	if err := os.MkdirAll(pc.Paths.PKI(), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(caPath, []byte("-----BEGIN CERTIFICATE-----\nZm9v\n-----END CERTIFICATE-----\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return cluster, pc
}
