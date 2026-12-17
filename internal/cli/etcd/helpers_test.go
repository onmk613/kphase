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

	"github.com/onmk613/kphase/internal/cli/options"
	clusterconfig "github.com/onmk613/kphase/internal/config"
	"github.com/onmk613/kphase/internal/constants"
	"github.com/onmk613/kphase/internal/controlplane"
	etcdapi "github.com/onmk613/kphase/internal/etcd"
	"github.com/onmk613/kphase/internal/etcdbackup"
	"github.com/onmk613/kphase/internal/execx"
	"github.com/onmk613/kphase/internal/identity"
)

// 本包的测试构造 etcd 命令组并注入 fake 依赖：不执行 etcdutl/systemctl、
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
