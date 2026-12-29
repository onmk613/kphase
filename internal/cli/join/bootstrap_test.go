package join

import (
	"strings"
	"testing"

	"github.com/onmk613/kphase/internal/cli/options"
	clusterconfig "github.com/onmk613/kphase/internal/config"
	"github.com/onmk613/kphase/internal/constants"
)

func joinTestCluster() *clusterconfig.Cluster {
	c := clusterconfig.DefaultCluster()
	c.Cluster.Hosts = clusterconfig.Hosts{
		{Name: "m1", Address: "10.0.0.11", Roles: []clusterconfig.Role{clusterconfig.RoleMaster}},
		{Name: "w1", Address: "10.0.0.21", Roles: []clusterconfig.Role{clusterconfig.RoleWorker}},
	}
	c.ControlPlane.Endpoint = "https://10.0.0.100:6443"
	clusterconfig.SetDefaults(c)
	return c
}

func TestApplyJoinIdentityPreservesExistingRoles(t *testing.T) {
	c := joinTestCluster()
	got, err := applyJoinIdentity(c, clusterconfig.RoleWorker, identityFlags{name: "w1"})
	if err != nil {
		t.Fatalf("applyJoinIdentity: %v", err)
	}
	host, _ := got.Cluster.Hosts.FindHost("w1")
	if len(host.Roles) != 1 || host.Roles[0] != clusterconfig.RoleWorker {
		t.Fatalf("已有角色被意外改写: %+v", host.Roles)
	}
}

func TestApplyJoinIdentityRejectsAddressMismatch(t *testing.T) {
	c := joinTestCluster()
	if _, err := applyJoinIdentity(c, clusterconfig.RoleWorker,
		identityFlags{name: "w1", address: "10.0.0.99"}); err == nil || !strings.Contains(err.Error(), "does not match") {
		t.Fatalf("已有节点地址不一致必须拒绝: %v", err)
	}
}

func TestApplyJoinIdentityAppendsOnlyWorkerIdentity(t *testing.T) {
	c := joinTestCluster()
	got, err := applyJoinIdentity(c, clusterconfig.RoleWorker, identityFlags{name: "w2", address: "10.0.0.22"})
	if err != nil {
		t.Fatalf("applyJoinIdentity: %v", err)
	}
	host, ok := got.Cluster.Hosts.FindHost("w2")
	if !ok || host.Address != "10.0.0.22" || len(host.Roles) != 1 || host.Roles[0] != clusterconfig.RoleWorker {
		t.Fatalf("新 worker host 不正确: %+v", host)
	}
}

func TestApplyJoinIdentityRejectsNewMaster(t *testing.T) {
	c := joinTestCluster()
	if _, err := applyJoinIdentity(c, clusterconfig.RoleMaster,
		identityFlags{name: "m2", address: "10.0.0.12"}); err == nil || !strings.Contains(err.Error(), "cluster.yaml") {
		t.Fatalf("master 必须先在 cluster.yaml 中定义: %v", err)
	}
}

func TestLoadClusterForJoinRequiresConfigFile(t *testing.T) {
	opts := options.Default()
	opts.BasePaths = constants.Paths{Root: t.TempDir()}
	secret := &clusterconfig.JoinSecret{
		Role:  clusterconfig.RoleWorker,
		Token: "abcdef.0123456789abcdef",
	}
	if _, err := loadClusterForJoin(opts, secret, identityFlags{}); err == nil || !strings.Contains(err.Error(), "cluster.yaml") {
		t.Fatalf("无 cluster.yaml 的 join 必须拒绝: %v", err)
	}
}
