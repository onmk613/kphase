package etcd

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/spf13/cobra"

	"github.com/onmk613/kphase/internal/cli/options"
	clusterconfig "github.com/onmk613/kphase/internal/config"
	"github.com/onmk613/kphase/internal/constants"
	"github.com/onmk613/kphase/internal/controlplane"
	etcdapi "github.com/onmk613/kphase/internal/etcd"
	"github.com/onmk613/kphase/internal/etcdbackup"
	"github.com/onmk613/kphase/internal/execx"
	"github.com/onmk613/kphase/internal/identity"
)

// 本文件的测试构造 etcd 命令组并注入 fake 依赖：不执行 etcdutl/systemctl、
// 不连 etcd、不探测端口；快照与数据目录都在 t.TempDir()。

const (
	apiUnit  = constants.ComponentAPIServer + ".service"
	etcdUnit = etcdapi.ServiceName
)

// fakeRunner 按命令名分发并记录调用。
type fakeRunner struct {
	mu       sync.Mutex
	calls    []string
	status   string
	failRest bool
}

func (r *fakeRunner) Run(_ context.Context, name string, args ...string) ([]byte, error) {
	r.mu.Lock()
	r.calls = append(r.calls, strings.TrimSpace(name+" "+strings.Join(args, " ")))
	status := r.status
	fail := r.failRest
	r.mu.Unlock()
	switch filepath.Base(name) {
	case "etcdutl":
		switch {
		case len(args) > 1 && args[0] == "snapshot" && args[1] == "status":
			return []byte(status + "\n"), nil
		case len(args) > 1 && args[0] == "snapshot" && args[1] == "verify":
			return nil, errors.New(`Error: unknown command "verify" for "etcdutl snapshot"`)
		case len(args) > 1 && args[0] == "snapshot" && args[1] == "restore":
			if fail {
				return nil, errors.New("Error: snapshot integrity check failed")
			}
			for i, a := range args {
				if a == "--data-dir" && i+1 < len(args) {
					_ = os.MkdirAll(args[i+1], 0o755)
				}
			}
			return []byte("restored\n"), nil
		}
	}
	return nil, fmt.Errorf("fake runner: 未预期的命令 %s %v", name, args)
}

func (r *fakeRunner) called(sub string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, c := range r.calls {
		if strings.Contains(c, sub) {
			return true
		}
	}
	return false
}

// fakeServices 记录 unit 动作。
type fakeServices struct {
	mu     sync.Mutex
	active map[string]bool
	calls  []string
}

func (s *fakeServices) Action(_ context.Context, unit, action string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, action+" "+unit)
	if action == "start" {
		s.active[unit] = true
	}
	if action == "stop" {
		s.active[unit] = false
	}
	return nil
}

func (s *fakeServices) IsActive(_ context.Context, unit string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.active[unit], nil
}

func (s *fakeServices) called(sub string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, c := range s.calls {
		if strings.Contains(c, sub) {
			return true
		}
	}
	return false
}

// fakeHealth 永远就绪。
type fakeHealth struct{}

func (fakeHealth) Check(context.Context, controlplane.HealthCheck) error { return nil }

// fakeClient 返回固定快照字节。
type fakeClient struct{}

func (fakeClient) Status(context.Context) (etcdbackup.MemberStatus, error) {
	return etcdbackup.MemberStatus{MemberID: 0xbeef, Version: "3.7.2"}, nil
}

func (fakeClient) Healthy(context.Context) error { return nil }

func (fakeClient) Snapshot(context.Context) (*etcdbackup.SnapshotStream, error) {
	return &etcdbackup.SnapshotStream{Version: "3.7.2", Body: io.NopCloser(strings.NewReader("SNAPSHOT-BYTES"))}, nil
}

func (fakeClient) Close() error { return nil }

// testDeps 是当前测试使用的命令依赖；installFakes 会替换它。
var testDeps = defaultDeps()

// installFakes 把命令依赖换成 fake，并在测试结束后还原。
func installFakes(t *testing.T) (*fakeRunner, *fakeServices) {
	t.Helper()
	runner := &fakeRunner{status: `{"hash":11184829,"revision":42,"totalKey":7,"totalSize":8192,"version":"3.7.2"}`}
	svc := &fakeServices{active: map[string]bool{apiUnit: true, etcdUnit: true}}
	orig := testDeps
	testDeps = Deps{
		UtlPath:  func(string) (string, error) { return "etcdutl", nil },
		Runner:   func() execx.Runner { return runner },
		Store:    etcdbackup.NewOSStore,
		FS:       etcdbackup.NewOSFileSystem,
		Services: func() etcdbackup.ServiceManager { return svc },
		Health:   func() controlplane.HealthChecker { return fakeHealth{} },
		Client:   func(etcdapi.Config) (etcdbackup.SnapshotClient, error) { return fakeClient{}, nil },
		CheckPKI: func(etcdapi.TLSFiles) error { return nil },
	}
	t.Cleanup(func() { testDeps = orig })
	return runner, svc
}

// nodeFixture 在 dir 下写 cluster.yaml 与 node.yaml（本机 m1，dataDir 指向 dir），
// 并准备一个“已初始化”的旧数据目录。
func nodeFixture(t *testing.T, dir string, masters int, clusterID, etcdYAML string) string {
	t.Helper()
	dataDir := filepath.Join(dir, "var-lib-etcd")
	var sb strings.Builder
	sb.WriteString("cluster:\n  hosts:\n")
	for i := 1; i <= masters; i++ {
		fmt.Fprintf(&sb, "    - {name: m%d, address: 10.0.0.%d, roles: [master]}\n", i, i)
	}
	if etcdYAML == "" {
		fmt.Fprintf(&sb, "controlPlane:\n  etcd:\n    local:\n      dataDir: %s\n", dataDir)
	} else {
		sb.WriteString(etcdYAML)
	}
	if err := os.WriteFile(filepath.Join(dir, "cluster.yaml"), []byte(sb.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	node := &clusterconfig.NodeConfig{
		ClusterID: clusterID, HostName: "m1", NodeName: "node-m1", Address: "10.0.0.1",
		Roles: []clusterconfig.Role{clusterconfig.RoleMaster}, Release: "v1.37.1-kp.1",
	}
	if err := (&identity.Store{Dir: dir}).Save(node); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dataDir, "member", "snap"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dataDir, "member", "snap", "db"), []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	return dataDir
}

// createViaCLI 通过命令树创建一份带 meta 的快照。
func createViaCLI(t *testing.T, dir, file string) {
	t.Helper()
	out, err := executeEtcd(t, "snapshot", "create", file, "--data-dir", dir, "--output", "json")
	if err != nil {
		t.Fatalf("create via CLI: %v\n%s", err, out)
	}
}

// TestEtcdHelpRenders：命令组与三条子命令的帮助都能渲染，并列出各自的 flag。
func TestEtcdHelpRenders(t *testing.T) {
	cases := []struct {
		args []string
		want []string
	}{
		{[]string{"etcd", "--help"}, []string{"snapshot", "Usage:"}},
		{[]string{"etcd", "snapshot", "--help"}, []string{"create", "verify", "restore"}},
		{[]string{"etcd", "snapshot", "create", "--help"}, []string{"<file>", "--output", "--dry-run", "--data-dir", "-f, --config"}},
		{[]string{"etcd", "snapshot", "verify", "--help"}, []string{"<file>", "--output", "--data-dir"}},
		{[]string{"etcd", "snapshot", "restore", "--help"}, []string{"<file>", "--force", "--cluster-quiesced", "--assume-yes", "--dry-run", "--output"}},
	}
	for _, tc := range cases {
		out, err := executeEtcd(t, tc.args...)
		if err != nil {
			t.Fatalf("kphase %s: %v\n%s", strings.Join(tc.args, " "), err, out)
		}
		for _, want := range tc.want {
			if !strings.Contains(out, want) {
				t.Errorf("kphase %s --help 缺少 %q:\n%s", strings.Join(tc.args, " "), want, out)
			}
		}
	}
}

// TestEtcdGroupRequiresSubcommand：命令组不带子命令时报错。
func TestEtcdGroupRequiresSubcommand(t *testing.T) {
	if out, err := executeEtcd(t); err == nil || !strings.Contains(err.Error(), "需要指定子命令") {
		t.Fatalf("kphase etcd 应要求子命令：%v\n%s", err, out)
	}
	if out, err := executeEtcd(t, "snapshot"); err == nil {
		t.Fatalf("kphase etcd snapshot 应要求子命令：%v\n%s", err, out)
	}
}

// TestSnapshotCreateAndRestoreRequireRoot：create/restore 打 root 标记，verify 不打。
func TestSnapshotCreateAndRestoreRequireRoot(t *testing.T) {
	group := New(options.Default())
	var snapshot *cobra.Command
	for _, c := range group.Commands() {
		if c.Name() == "snapshot" {
			snapshot = c
		}
	}
	if snapshot == nil {
		t.Fatal("etcd 命令组缺少 snapshot")
	}
	for path, want := range map[string]bool{"create": true, "restore": true, "verify": false} {
		var cmd *cobra.Command
		for _, leaf := range snapshot.Commands() {
			if leaf.Name() == path {
				cmd = leaf
			}
		}
		if cmd == nil {
			t.Fatalf("找不到 etcd snapshot %s", path)
		}
		if got := cmd.Annotations[options.AnnotationRequiresRoot] == "true"; got != want {
			t.Errorf("etcd snapshot %s requires-root = %v，期望 %v", path, got, want)
		}
	}
}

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
	if out, err := executeEtcd(t, "snapshot", "restore", file, "--data-dir", dir); err == nil || !strings.Contains(err.Error(), "已取消") {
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
	if err == nil || !strings.Contains(err.Error(), "拒绝恢复") || !strings.Contains(err.Error(), "cid-other") {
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
	if out, err = executeEtcd(t, "snapshot", "restore", same, "-y", "--data-dir", multi); err == nil || !strings.Contains(err.Error(), "3 个堆叠 etcd 成员") {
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
	for _, want := range []string{"同一份快照", "多成员集群恢复指引", "不会自动启动", "systemctl start kube-apiserver"} {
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
	if err == nil || !strings.Contains(err.Error(), "已回滚") {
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
	for _, want := range []string{"dry-run", "停止 kube-apiserver.service", "snapshot restore", ".pre-restore-", "启动 kube-apiserver.service"} {
		if !strings.Contains(out, want) {
			t.Errorf("dry-run 输出缺少 %q：\n%s", want, out)
		}
	}
	if len(svc.calls) != 0 || runner.called("snapshot restore") {
		t.Errorf("dry-run 不得改动本机：svc=%v runner=%v", svc.calls, runner.calls)
	}
}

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

func executeEtcd(t *testing.T, args ...string) (string, error) {
	t.Helper()
	if len(args) > 0 && args[0] == "etcd" {
		args = args[1:]
	}
	cmd := newWithDeps(options.Default(), testDeps)
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetIn(strings.NewReader(""))
	cmd.SetArgs(args)
	err := cmd.Execute()
	return out.String(), err
}
