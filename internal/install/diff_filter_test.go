package install

import (
	"testing"

	"github.com/onmk613/kphase/internal/constants"
	renderpkg "github.com/onmk613/kphase/internal/render"
)

// TestFilterEtcdBootstrapChanges 覆盖 --diff 与 etcd phase 的口径一致性。
func TestFilterEtcdBootstrapChanges(t *testing.T) {
	prev := "--name=m1\n--initial-cluster=m1=https://10.0.0.1:2380\n--initial-cluster-state=new\n--quota-backend-bytes=2147483648\n"
	bootstrapOnly := "--name=m1\n--initial-cluster=m1=https://10.0.0.1:2380,m2=https://10.0.0.2:2380\n--initial-cluster-state=existing\n--quota-backend-bytes=2147483648\n"
	quotaChanged := "--name=m1\n--initial-cluster=m1=https://10.0.0.1:2380\n--initial-cluster-state=new\n--quota-backend-bytes=1073741824\n"
	change := func(desired string) renderpkg.FileChange {
		previous := renderpkg.File{Path: "/etc/systemd/system/etcd.service", Content: []byte(prev), Mode: 0o644, Component: constants.ComponentEtcd}
		return renderpkg.FileChange{
			Kind:     renderpkg.ChangeModified,
			File:     renderpkg.File{Path: previous.Path, Content: []byte(desired), Mode: 0o644, Component: constants.ComponentEtcd},
			Previous: &previous,
		}
	}
	changes := []renderpkg.FileChange{change(bootstrapOnly), change(quotaChanged)}
	got := filterEtcdBootstrapChanges(changes, true)
	if len(got) != 1 || string(got[0].File.Content) != quotaChanged {
		t.Fatalf("已初始化后只应保留真实变化，got %d 项", len(got))
	}
	if got := filterEtcdBootstrapChanges(changes, false); len(got) != 2 {
		t.Fatalf("未初始化时两项都必须保留，got %d 项", len(got))
	}
	modeChanged := change(bootstrapOnly)
	modeChanged.File.Mode = 0o600
	if got := filterEtcdBootstrapChanges([]renderpkg.FileChange{modeChanged}, true); len(got) != 1 {
		t.Fatal("权限变化必须保留")
	}
}
