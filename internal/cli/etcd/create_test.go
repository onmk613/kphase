package etcd

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestSnapshotCreateDryRun：dry-run 打印计划，不写文件。
func TestSnapshotCreateDryRun(t *testing.T) {
	installFakes(t)
	dir := t.TempDir()
	nodeFixture(t, dir, 1, "cid-local", "")
	file := filepath.Join(t.TempDir(), "snap.db")
	out, err := executeEtcd(t, "snapshot", "create", file, "--dry-run", "--data-dir", dir)
	if err != nil {
		t.Fatalf("dry-run: %v\n%s", err, out)
	}
	for _, want := range []string{"dry-run", "https://127.0.0.1:2379", file, "meta.json"} {
		if !strings.Contains(out, want) {
			t.Errorf("dry-run 输出缺少 %q：\n%s", want, out)
		}
	}
	if _, err := os.Stat(file); err == nil {
		t.Error("dry-run 不应写快照")
	}
}

// TestSnapshotCreateRejectsExternalEtcd：external etcd 直接拒绝并指向 etcdctl。
func TestSnapshotCreateRejectsExternalEtcd(t *testing.T) {
	installFakes(t)
	dir := t.TempDir()
	nodeFixture(t, dir, 1, "cid-local", `controlPlane:
  etcd:
    external:
      endpoints: [https://10.0.0.9:2379]
      caFile: /etc/kubernetes/pki/etcd/ca.crt
      certFile: /etc/kubernetes/pki/etcd/tls.crt
      keyFile: /etc/kubernetes/pki/etcd/tls.key
`)
	out, err := executeEtcd(t, "snapshot", "create", filepath.Join(t.TempDir(), "s.db"), "--data-dir", dir)
	if err == nil || !strings.Contains(err.Error(), "external etcd") || !strings.Contains(err.Error(), "etcdctl snapshot save") {
		t.Fatalf("external etcd 应被拒绝：%v\n%s", err, out)
	}
}
