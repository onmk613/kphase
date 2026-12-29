package config

import (
	"testing"
)

func TestTopologyRoundTripAndMerge(t *testing.T) {
	c := DefaultCluster()
	c.Cluster.Hosts = append(c.Cluster.Hosts, Host{Name: "m2", Address: "10.0.0.12", Roles: []Role{RoleMaster}})
	c.ControlPlane.Endpoint = "https://k8s.example.com:6443"
	topo, err := c.Topology().Marshal()
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := ParseTopology([]byte(topo))
	if err != nil || parsed == nil {
		t.Fatalf("ParseTopology = %v, %v", parsed, err)
	}
	local := DefaultCluster()
	if err := MergeTopology(local, parsed); err != nil {
		t.Fatalf("MergeTopology: %v", err)
	}
	if _, ok := local.Cluster.Hosts.FindHost("m2"); !ok {
		t.Fatal("缺失的 master 未被补齐")
	}
	if local.ControlPlane.Endpoint == "" {
		t.Fatal("controlPlane.endpoint 未被补齐")
	}
}

func TestMergeTopologyRejectsPortMismatch(t *testing.T) {
	c := DefaultCluster()
	if err := MergeTopology(c, &Topology{APIServerPort: 16443}); err == nil {
		t.Fatal("端口不一致必须报错")
	}
}

func TestApplyMasters(t *testing.T) {
	c := DefaultCluster()
	c.ControlPlane.Endpoint = "https://k8s.example.com:6443"
	if err := ApplyMasters(c, []string{"m1=10.0.0.11", "m2=10.0.0.12"}); err != nil {
		t.Fatalf("ApplyMasters: %v", err)
	}
	m1, _ := c.Cluster.Hosts.FindHost("m1")
	if m1.Address != "10.0.0.11" {
		t.Fatalf("m1 address = %s", m1.Address)
	}
	if _, ok := c.Cluster.Hosts.FindHost("m2"); !ok {
		t.Fatal("m2 未追加")
	}
	if err := ApplyMasters(c, []string{"bogus"}); err == nil {
		t.Fatal("非法 name=address 必须报错")
	}
}
