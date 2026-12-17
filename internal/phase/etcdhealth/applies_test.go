package etcdhealth

import (
	"testing"
)

func TestAppliesOnlyToExternalMasters(t *testing.T) {
	p := &Phase{}
	if !p.Applies(testContext(t, true)) {
		t.Fatal("external 的 master 必须检查 etcd")
	}
	if p.Applies(testContext(t, false)) {
		t.Fatal("stacked etcd 由本机 etcd phase 检查，etcd-health 不适用")
	}
}
