package etcd

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestSnapshotRestoreRejectsForeignClusterAndMultiMember：clusterID 不一致 / 多成员默认拒绝。
func TestSnapshotRestoreRejectsForeignClusterAndMultiMember(t *testing.T) {
	_, svc := installFakes(t)
	local := t.TempDir()
	nodeFixture(t, local, 1, "cid-local", "")
	other := t.TempDir()
	nodeFixture(t, other, 1, "cid-other", "")
	file := filepath.Join(t.TempDir(), "foreign.db")
	createViaCLI(t, other, file)

	out, err := executeEtcd(t, "snapshot", "restore", file, "-y", "--data-dir", local)
	if err == nil || !strings.Contains(err.Error(), "refusing to restore") || !strings.Contains(err.Error(), "cid-other") {
		t.Fatalf("外集群快照应被拒绝：%v\n%s", err, out)
	}
	if len(svc.calls) != 0 {
		t.Errorf("拒绝路径不得执行 systemctl：%v", svc.calls)
	}

	// 多成员：默认拒绝；--force 后仍须确认全集群 apiserver 已停止，才能恢复。
	multi := t.TempDir()
	nodeFixture(t, multi, 3, "cid-local", "")
	same := filepath.Join(t.TempDir(), "same.db")
	createViaCLI(t, multi, same)
	if out, err = executeEtcd(t, "snapshot", "restore", same, "-y", "--data-dir", multi); err == nil || !strings.Contains(err.Error(), "3 stacked etcd members") {
		t.Fatalf("多成员应默认拒绝：%v\n%s", err, out)
	}
	out, err = executeEtcd(t, "snapshot", "restore", same, "-y", "--force", "--data-dir", multi)
	if err == nil || !strings.Contains(err.Error(), "--cluster-quiesced") {
		t.Fatalf("--force 但未确认全集群停写时必须拒绝：%v\n%s", err, out)
	}
	out, err = executeEtcd(t, "snapshot", "restore", same, "-y", "--force", "--cluster-quiesced", "--data-dir", multi)
	if err != nil {
		t.Fatalf("--force --cluster-quiesced 应放行：%v\n%s", err, out)
	}
	for _, want := range []string{"same snapshot", "multi-member cluster restore guide", "does not start kube-apiserver", "systemctl start kube-apiserver"} {
		if !strings.Contains(out, want) {
			t.Errorf("多成员恢复输出缺少 %q：\n%s", want, out)
		}
	}
}

// TestSnapshotRestoreFailureRestartsAPIServer：etcdutl 失败 → 回滚旧目录、apiserver 被重新拉起。
func TestSnapshotRestoreFailureRestartsAPIServer(t *testing.T) {
	runner, svc := installFakes(t)
	dir := t.TempDir()
	dataDir := nodeFixture(t, dir, 1, "cid-local", "")
	file := filepath.Join(t.TempDir(), "snap.db")
	createViaCLI(t, dir, file)
	runner.failRest = true

	out, err := executeEtcd(t, "snapshot", "restore", file, "-y", "--data-dir", dir)
	if err == nil || !strings.Contains(err.Error(), "rolled back") {
		t.Fatalf("etcdutl 失败应回滚并报错：%v\n%s", err, out)
	}
	if old, err := os.ReadFile(filepath.Join(dataDir, "member", "snap", "db")); err != nil || string(old) != "old" {
		t.Errorf("旧数据目录应已放回：%q %v", old, err)
	}
	if !svc.called("start " + apiUnit) {
		t.Errorf("apiserver 必须被重新启动：%v", svc.calls)
	}
}

// TestSnapshotRestoreDryRun：dry-run 打印步骤，不执行 systemctl/etcdutl restore。
func TestSnapshotRestoreDryRun(t *testing.T) {
	runner, svc := installFakes(t)
	dir := t.TempDir()
	nodeFixture(t, dir, 1, "cid-local", "")
	file := filepath.Join(t.TempDir(), "snap.db")
	createViaCLI(t, dir, file)
	svc.calls = nil
	runner.calls = nil

	out, err := executeEtcd(t, "snapshot", "restore", file, "--dry-run", "--data-dir", dir)
	if err != nil {
		t.Fatalf("dry-run: %v\n%s", err, out)
	}
	for _, want := range []string{"dry-run", "stop kube-apiserver.service", "snapshot restore", ".pre-restore-", "start kube-apiserver.service"} {
		if !strings.Contains(out, want) {
			t.Errorf("dry-run 输出缺少 %q：\n%s", want, out)
		}
	}
	if len(svc.calls) != 0 || runner.called("snapshot restore") {
		t.Errorf("dry-run 不得改动本机：svc=%v runner=%v", svc.calls, runner.calls)
	}
}
