package etcd

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/onmk613/kphase/internal/etcdbackup"
)

// TestSnapshotCreateThenVerifyThenRestore：create → verify(json) → restore 的完整链路。
func TestSnapshotCreateThenVerifyThenRestore(t *testing.T) {
	runner, svc := installFakes(t)
	dir := t.TempDir()
	dataDir := nodeFixture(t, dir, 1, "cid-local", "")
	file := filepath.Join(t.TempDir(), "snap.db")

	// create：非 dry-run，走 fake client 与 etcdutl。
	createViaCLI(t, dir, file)
	if _, err := os.Stat(file); err != nil {
		t.Fatalf("快照应已写出：%v", err)
	}
	if _, err := os.Stat(etcdbackup.MetaPath(file)); err != nil {
		t.Fatalf("meta 应已写出：%v", err)
	}

	// verify --output json：etcdutl 字段原样透出。
	out, err := executeEtcd(t, "snapshot", "verify", file, "--output", "json")
	if err != nil {
		t.Fatalf("verify: %v\n%s", err, out)
	}
	for _, want := range []string{`"hash": 11184829`, `"revision": 42`, `"totalKey": 7`, `"metaMatch": true`, `"integrityChecked": false`} {
		if !strings.Contains(out, want) {
			t.Errorf("verify json 缺少 %s：\n%s", want, out)
		}
	}

	// restore：非交互必须显式 -y。
	if out, err := executeEtcd(t, "snapshot", "restore", file, "--data-dir", dir); err == nil || !strings.Contains(err.Error(), "canceled") {
		t.Fatalf("非交互 restore 应取消：%v\n%s", err, out)
	}
	if svc.called("stop " + etcdUnit) {
		t.Fatal("取消后不得停 etcd")
	}

	// restore -y：停 apiserver → 停 etcd → 起 etcd → 起 apiserver，旧目录保留。
	out, err = executeEtcd(t, "snapshot", "restore", file, "-y", "--data-dir", dir)
	if err != nil {
		t.Fatalf("restore: %v\n%s", err, out)
	}
	for _, want := range []string{"restored", "previousDataDir", ".pre-restore-"} {
		if !strings.Contains(out, want) {
			t.Errorf("restore 输出缺少 %q：\n%s", want, out)
		}
	}
	if !svc.called("stop "+apiUnit) || !svc.called("stop "+etcdUnit) || !svc.called("start "+etcdUnit) || !svc.called("start "+apiUnit) {
		t.Errorf("systemctl 调用不完整：%v", svc.calls)
	}
	if !runner.called("snapshot restore " + file) {
		t.Errorf("应执行 etcdutl restore：%v", runner.calls)
	}
	matches, _ := filepath.Glob(dataDir + ".pre-restore-*")
	if len(matches) != 1 {
		t.Errorf("应保留一份旧数据目录：%v", matches)
	}
}
