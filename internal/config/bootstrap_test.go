package config

import (
	"testing"
)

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
