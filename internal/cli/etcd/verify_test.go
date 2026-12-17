package etcd

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
)

// TestSnapshotVerifyReportsMissingEtcdUtl：找不到 etcdutl 时提示 bundle load。
func TestSnapshotVerifyReportsMissingEtcdUtl(t *testing.T) {
	installFakes(t)
	orig := testDeps
	testDeps.UtlPath = func(string) (string, error) {
		return "", errors.New("找不到 etcdutl：请先执行 kphase bundle load")
	}
	t.Cleanup(func() { testDeps = orig })
	out, err := executeEtcd(t, "snapshot", "verify", filepath.Join(t.TempDir(), "x.db"))
	if err == nil || !strings.Contains(err.Error(), "bundle load") {
		t.Fatalf("缺 etcdutl 应提示 bundle load：%v\n%s", err, out)
	}
}
