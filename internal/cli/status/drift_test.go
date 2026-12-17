package status

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/onmk613/kphase/internal/constants"
	"github.com/onmk613/kphase/internal/render"
)

// TestIgnorableEtcdBootstrapDrift 覆盖多 master/扩容场景：数据目录已初始化后
// etcd 不再读取 --initial-cluster*，status 不能把这类 unit 差异报成漂移。
func TestIgnorableEtcdBootstrapDrift(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "etcd.service")
	live := "--name=m1\n--initial-cluster=m1=https://10.0.0.1:2380\n--initial-cluster-state=new\n--quota-backend-bytes=2147483648\n"
	if err := os.WriteFile(path, []byte(live), 0o644); err != nil {
		t.Fatal(err)
	}
	item := func(desired string) render.DriftItem {
		return render.DriftItem{
			File: render.File{
				Path:      path,
				Content:   []byte(desired),
				Mode:      0o644,
				Component: constants.ComponentEtcd,
			},
			State: render.DriftModified,
		}
	}
	bootstrapOnly := "--name=m1\n--initial-cluster=m1=https://10.0.0.1:2380,m2=https://10.0.0.2:2380\n--initial-cluster-state=existing\n--quota-backend-bytes=2147483648\n"
	if !ignorableEtcdBootstrapDrift(item(bootstrapOnly), true) {
		t.Fatal("已初始化后仅 bootstrap flag 不同应被忽略")
	}
	if ignorableEtcdBootstrapDrift(item(bootstrapOnly), false) {
		t.Fatal("未初始化时 bootstrap flag 不同必须报漂移")
	}
	quotaChanged := strings.Replace(bootstrapOnly, "2147483648", "1073741824", 1)
	if ignorableEtcdBootstrapDrift(item(quotaChanged), true) {
		t.Fatal("其他 flag 变化必须报漂移")
	}
	modeChanged := item(bootstrapOnly)
	modeChanged.File.Mode = 0o600
	if ignorableEtcdBootstrapDrift(modeChanged, true) {
		t.Fatal("权限变化必须报漂移")
	}
	notEtcd := item(bootstrapOnly)
	notEtcd.File.Component = "kubelet"
	if ignorableEtcdBootstrapDrift(notEtcd, true) {
		t.Fatal("非 etcd 文件不能套用该规则")
	}
}
