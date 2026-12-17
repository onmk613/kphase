package markcontrolplane

import (
	"testing"

	clusterconfig "github.com/onmk613/kphase/internal/config"
	"github.com/onmk613/kphase/internal/phase"
)

// 纯 worker 也会注册 Node，必须执行标签 phase；纯 master 不注册 Node，跳过。
func TestAppliesOnWorkerButNotPureMaster(t *testing.T) {
	cluster := &clusterconfig.Cluster{}
	cluster.Cluster.Hosts = []clusterconfig.Host{
		{Name: "m1", Address: "10.0.0.1", Roles: []clusterconfig.Role{clusterconfig.RoleMaster}},
		{Name: "w1", Address: "10.0.0.2", Roles: []clusterconfig.Role{clusterconfig.RoleWorker}, Labels: map[string]string{"zone": "a"}},
	}
	clusterconfig.SetDefaults(cluster)
	for _, tc := range []struct {
		name string
		want bool
	}{
		{"m1", false},
		{"w1", true},
	} {
		host, ok := cluster.Cluster.Hosts.FindHost(tc.name)
		if !ok {
			t.Fatal(tc.name)
		}
		pc := &phase.Context{Cluster: cluster, Host: host}
		if got := (&Phase{}).Applies(pc); got != tc.want {
			t.Fatalf("%s Applies = %v, want %v", tc.name, got, tc.want)
		}
	}
}
