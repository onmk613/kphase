package constants

import (
	"path/filepath"
	"testing"
)

// TestWithKphaseDirOnlyMovesKphaseRoot 固定 --data-dir 的边界：
// 只改 kphase 自己的状态/配置目录，不动 /etc/kubernetes、/usr/local/bin 等系统路径。
func TestWithKphaseDirOnlyMovesKphaseRoot(t *testing.T) {
	p := (Paths{Root: ""}).WithKphaseDir("/srv/kphase")
	if got, want := p.Kphase(), "/srv/kphase"; got != want {
		t.Fatalf("Kphase() = %q, want %q", got, want)
	}
	for _, tc := range []struct {
		name, got, want string
	}{
		{"NodeConfig", p.NodeConfig(), "/srv/kphase/node.yaml"},
		{"ClusterConfig", p.ClusterConfig(), "/srv/kphase/cluster.yaml"},
		{"Desired", p.Desired(), "/srv/kphase/desired"},
		{"Artifacts", p.Artifacts(), "/srv/kphase/artifacts"},
		{"State", p.State(), "/srv/kphase/state"},
		{"Backup", p.Backup(), "/srv/kphase/backup"},
		{"HostInitRecord", p.HostInitRecord(), "/srv/kphase/hostinit.json"},
		{"Kubernetes", p.Kubernetes(), "/etc/kubernetes"},
		{"LocalBin", p.LocalBin(), "/usr/local/bin"},
		{"CNIBin", p.CNIBin(), "/opt/cni/bin"},
	} {
		if tc.got != filepath.Clean(tc.want) {
			t.Errorf("%s = %q, want %q", tc.name, tc.got, tc.want)
		}
	}
}

func TestDefaultKphaseRoot(t *testing.T) {
	if got, want := (Paths{Root: ""}).Kphase(), "/usr/local/kphase"; got != want {
		t.Fatalf("默认 Kphase() = %q, want %q", got, want)
	}
}

func TestWithKphaseDirRespectsTestRoot(t *testing.T) {
	p := (Paths{Root: "/tmp/root"}).WithKphaseDir("/srv/kphase")
	if got, want := p.Kphase(), "/tmp/root/srv/kphase"; got != want {
		t.Fatalf("Kphase() = %q, want %q", got, want)
	}
	if got, want := p.Artifacts(), "/tmp/root/srv/kphase/artifacts"; got != want {
		t.Fatalf("Artifacts() = %q, want %q", got, want)
	}
}
