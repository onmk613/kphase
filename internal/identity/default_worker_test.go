package identity

import (
	"net/netip"
	"strings"
	"testing"

	clusterconfig "github.com/onmk613/kphase/internal/config"
)

func workerTestCluster() *clusterconfig.Cluster {
	c := clusterconfig.DefaultCluster()
	c.Cluster.Hosts = clusterconfig.Hosts{{
		Name: "m1", Address: "10.0.0.11", Roles: []clusterconfig.Role{clusterconfig.RoleMaster},
	}}
	clusterconfig.SetDefaults(c)
	return c
}

func upInterface(name, cidr string) Interface {
	return Interface{Name: name, Flags: []string{FlagUp}, Addresses: []netip.Prefix{netip.MustParsePrefix(cidr)}}
}

func TestDefaultWorkerHostUsesHostnameAndCandidateAddress(t *testing.T) {
	c := workerTestCluster()
	host, err := defaultWorkerHost(c, []Interface{upInterface("eth0", "10.0.0.21/24")}, "worker-1")
	if err != nil {
		t.Fatal(err)
	}
	if host == nil || host.Name != "worker-1" || host.Address != "10.0.0.21" ||
		len(host.Roles) != 1 || host.Roles[0] != clusterconfig.RoleWorker {
		t.Fatalf("默认 worker 身份不正确: %+v", host)
	}
}

func TestDefaultWorkerHostDoesNotOverrideConfiguredMatch(t *testing.T) {
	c := workerTestCluster()
	host, err := defaultWorkerHost(c, []Interface{upInterface("eth0", "10.0.0.11/24")}, "worker-1")
	if err != nil || host != nil {
		t.Fatalf("地址已匹配配置 host 时必须交回常规解析: host=%+v err=%v", host, err)
	}
}

func TestDefaultWorkerHostRejectsHostnameCollision(t *testing.T) {
	c := workerTestCluster()
	_, err := defaultWorkerHost(c, []Interface{upInterface("eth0", "10.0.0.21/24")}, "m1")
	if err == nil || !strings.Contains(err.Error(), "--name/--address") {
		t.Fatalf("默认名冲突必须提示显式身份: %v", err)
	}
}
