package reset

import (
	"testing"

	"github.com/onmk613/kphase/internal/cli/options"
	clusterconfig "github.com/onmk613/kphase/internal/config"
	"github.com/onmk613/kphase/internal/constants"
	"github.com/onmk613/kphase/internal/identity"
)

func TestDataDirSkipsForFollowsInstalledRolesAndEtcdMode(t *testing.T) {
	opts := options.Default()
	opts.BasePaths = constants.Paths{Root: t.TempDir()}
	store := identity.NewStore(opts.Paths().Kphase())
	cfg := clusterconfig.DefaultCluster()

	saveNode := func(t *testing.T, roles ...clusterconfig.Role) {
		t.Helper()
		if err := store.Save(&clusterconfig.NodeConfig{
			ClusterID: "cid-1", HostName: "m1", NodeName: "m1",
			Address: "10.0.0.1", Roles: roles, Release: "v1",
		}); err != nil {
			t.Fatalf("save node: %v", err)
		}
	}

	saveNode(t, clusterconfig.RoleMaster)
	skips := dataDirSkipsFor(cfg, opts)
	if !skips.Kubelet || !skips.Containerd || skips.Etcd {
		t.Fatalf("纯 master（本地 etcd）应跳过 worker 数据目录、保留 etcd: %+v", skips)
	}

	external := clusterconfig.DefaultCluster()
	external.ControlPlane.Etcd.External = clusterconfig.ExternalEtcdSpec{
		Endpoints: []string{"https://10.0.0.31:2379"},
		CAFile:    "/etc/etcd/ca.crt", CertFile: "/etc/etcd/client.crt", KeyFile: "/etc/etcd/client.key",
	}
	skips = dataDirSkipsFor(external, opts)
	if !skips.Etcd {
		t.Fatalf("external etcd 下 local.dataDir 不生效，必须跳过: %+v", skips)
	}

	saveNode(t, clusterconfig.RoleWorker)
	skips = dataDirSkipsFor(cfg, opts)
	if skips.Kubelet || skips.Containerd || !skips.Etcd {
		t.Fatalf("纯 worker 应使用 kubelet/containerd、跳过 etcd: %+v", skips)
	}
}
