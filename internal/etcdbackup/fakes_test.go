package etcdbackup

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	clusterconfig "github.com/onmk613/kphase/internal/config"
	"github.com/onmk613/kphase/internal/constants"
	"github.com/onmk613/kphase/internal/controlplane"
	"github.com/onmk613/kphase/internal/identity"
	"github.com/onmk613/kphase/internal/jsonx"
)

// ---- 内存 fake：Store ----

// memStore 是内存 Store：快照存字节，meta 存结构体。
type memStore struct {
	mu    sync.Mutex
	files map[string][]byte
	metas map[string]*Meta
	dirs  map[string]bool
}

func newMemStore() *memStore {
	return &memStore{files: map[string][]byte{}, metas: map[string]*Meta{}, dirs: map[string]bool{}}
}

func (m *memStore) Exists(file string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	_, ok := m.files[file]
	return ok
}

func (m *memStore) Size(file string) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	b, ok := m.files[file]
	if !ok {
		return 0, os.ErrNotExist
	}
	return int64(len(b)), nil
}

func (m *memStore) SHA256(file string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	b, ok := m.files[file]
	if !ok {
		return "", os.ErrNotExist
	}
	sum := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(sum[:]), nil
}

func (m *memStore) WriteSnapshot(file string, write func(io.Writer) error) error {
	var buf bytes.Buffer
	if err := write(&buf); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.files[file] = append([]byte(nil), buf.Bytes()...)
	return nil
}

func (m *memStore) WriteMeta(file string, meta *Meta) error {
	data, err := MarshalMeta(meta)
	if err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.metas[MetaPath(file)] = meta
	m.files[MetaPath(file)] = data
	return nil
}

func (m *memStore) ReadMeta(file string) (*Meta, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if meta, ok := m.metas[MetaPath(file)]; ok {
		return meta, nil
	}
	return nil, nil
}

// put 直接放入一份快照字节（模拟已有文件）。
func (m *memStore) put(file string, data []byte) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.files[file] = append([]byte(nil), data...)
}

// ---- 内存 fake：execx.Runner ----

// fakeRunner 按命令名分发，并记录全部调用供断言。
type fakeRunner struct {
	mu          sync.Mutex
	calls       []string
	handlers    map[string]func(args ...string) ([]byte, error)
	failRestore bool
}

func newFakeRunner() *fakeRunner {
	return &fakeRunner{handlers: map[string]func(args ...string) ([]byte, error){}}
}

func (r *fakeRunner) on(name string, h func(args ...string) ([]byte, error)) {
	r.handlers[name] = h
}

func (r *fakeRunner) Run(_ context.Context, name string, args ...string) ([]byte, error) {
	r.mu.Lock()
	r.calls = append(r.calls, strings.TrimSpace(name+" "+strings.Join(args, " ")))
	h := r.handlers[filepath.Base(name)]
	r.mu.Unlock()
	if h == nil {
		return nil, fmt.Errorf("fake runner: 未预期的命令 %s %s", name, strings.Join(args, " "))
	}
	return h(args...)
}

func (r *fakeRunner) commands() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.calls...)
}

// contains 报告是否执行过包含 sub 的命令。
func (r *fakeRunner) contains(sub string) bool {
	for _, c := range r.commands() {
		if strings.Contains(c, sub) {
			return true
		}
	}
	return false
}

// etcdutlJSON 让 etcdutl snapshot status 返回给定 JSON；snapshot verify 按 supported 决定。
func (r *fakeRunner) etcdutl(status SnapshotStatus, verifySupported bool) {
	r.on("etcdutl", func(args ...string) ([]byte, error) {
		switch {
		case len(args) > 1 && args[0] == "snapshot" && args[1] == "status":
			b, _ := jsonx.Marshal(status)
			return append([]byte("{\"level\":\"info\",\"msg\":\"etcdutl\"}\n"), append(b, '\n')...), nil
		case len(args) > 1 && args[0] == "snapshot" && args[1] == "verify":
			if !verifySupported {
				return nil, errors.New(`Error: unknown command "verify" for "etcdutl snapshot"`)
			}
			return []byte("verify ok\n"), nil
		case len(args) > 1 && args[0] == "snapshot" && args[1] == "restore":
			// 真实 etcdutl 会创建数据目录；fake 同样建出来，让后续的 chmod/改名有对象。
			for i, a := range args {
				if a == "--data-dir" && i+1 < len(args) {
					// 真实 etcdutl 会创建数据目录；fake 同样建出来（无权限时忽略）。
					_ = os.MkdirAll(args[i+1], 0o755)
				}
			}
			if r.failRestore {
				return nil, errors.New("Error: snapshot integrity check failed")
			}
			return []byte("restored\n"), nil
		}
		return nil, fmt.Errorf("fake etcdutl: 未知参数 %v", args)
	})
}

// ---- 内存 fake：ServiceManager ----

type fakeServices struct {
	mu       sync.Mutex
	active   map[string]bool
	fail     map[string]string // "unit:action" → 错误（每次都失败）
	failOnce map[string]string // "unit:action" → 只失败一次（模拟恢复目录起不来、旧目录能起）
	calls    []string
}

func newFakeServices(active ...string) *fakeServices {
	s := &fakeServices{active: map[string]bool{}, fail: map[string]string{}, failOnce: map[string]string{}}
	for _, u := range active {
		s.active[u] = true
	}
	return s
}

func (s *fakeServices) Action(_ context.Context, unit, action string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, action+" "+unit)
	if msg, ok := s.fail[unit+":"+action]; ok {
		return errors.New(msg)
	}
	if msg, ok := s.failOnce[unit+":"+action]; ok {
		delete(s.failOnce, unit+":"+action)
		return errors.New(msg)
	}
	switch action {
	case "start":
		s.active[unit] = true
	case "stop":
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
	return slices.Contains(s.calls, sub)
}

// ---- 内存 fake：HealthChecker ----

type fakeHealth struct {
	mu     sync.Mutex
	ready  bool
	calls  int
	onCall func()
}

func (h *fakeHealth) Check(_ context.Context, hc controlplane.HealthCheck) error {
	h.mu.Lock()
	h.calls++
	h.mu.Unlock()
	if h.onCall != nil {
		h.onCall()
	}
	h.mu.Lock()
	ready := h.ready
	h.mu.Unlock()
	if !ready {
		return fmt.Errorf("探测 %s 失败: connection refused", hc.URL())
	}
	return nil
}

// ---- 内存 fake：SnapshotClient ----

type fakeClient struct {
	status      MemberStatus
	statusErr   error
	healthErr   error
	snapshot    []byte
	version     string
	snapshotErr error
	closed      bool
}

func (c *fakeClient) Status(context.Context) (MemberStatus, error) { return c.status, c.statusErr }

func (c *fakeClient) Healthy(context.Context) error { return c.healthErr }

func (c *fakeClient) Snapshot(context.Context) (*SnapshotStream, error) {
	if c.snapshotErr != nil {
		return nil, c.snapshotErr
	}
	return &SnapshotStream{Version: c.version, Body: io.NopCloser(bytes.NewReader(c.snapshot))}, nil
}

func (c *fakeClient) Close() error { c.closed = true; return nil }

// ---- 夹具 ----

// fixture 是一组测试用的本机身份：临时 data-dir 里放 cluster.yaml 与 node.yaml。
type fixture struct {
	dir     string
	paths   constants.Paths
	cluster *clusterconfig.Cluster
	store   *memStore
}

// newFixture 写出 cluster.yaml（masters 个 master）与 node.yaml（本机为 m1）。
func newFixture(t *testing.T, masters int, clusterID string) *fixture {
	t.Helper()
	dir := t.TempDir()
	dataDir := filepath.Join(dir, "var-lib-etcd")
	var sb strings.Builder
	sb.WriteString("cluster:\n  hosts:\n")
	for i := 1; i <= masters; i++ {
		fmt.Fprintf(&sb, "    - {name: m%d, address: 10.0.0.%d, roles: [master]}\n", i, i)
	}
	fmt.Fprintf(&sb, "controlPlane:\n  etcd:\n    local:\n      dataDir: %s\n", dataDir)
	cluster, err := clusterconfig.LoadCluster([]byte(sb.String()))
	if err != nil {
		t.Fatalf("解析测试 cluster.yaml: %v", err)
	}
	paths := constants.Paths{Root: ""}.WithKphaseDir(dir)
	node := &clusterconfig.NodeConfig{
		ClusterID: clusterID,
		HostName:  "m1",
		NodeName:  "node-m1",
		Address:   "10.0.0.1",
		Roles:     []clusterconfig.Role{clusterconfig.RoleMaster},
		Release:   "v1.37.1-kp.1",
	}
	if err := (&identity.Store{Dir: dir}).Save(node); err != nil {
		t.Fatalf("写入测试 node.yaml: %v", err)
	}
	return &fixture{dir: dir, paths: paths, cluster: cluster, store: newMemStore()}
}

func (f *fixture) local(t *testing.T) *Local {
	t.Helper()
	l, err := ResolveLocal(f.cluster, f.paths)
	if err != nil {
		t.Fatalf("ResolveLocal: %v", err)
	}
	return l
}

// fixedClock 返回固定时间与不阻塞的 Sleep。
func fixedClock() (func() time.Time, func(time.Duration)) {
	now := time.Date(2026, 12, 4, 8, 0, 0, 0, time.UTC)
	return func() time.Time { return now }, func(time.Duration) {}
}

// fixedTime 是测试里统一的“现在”。
func fixedTime() time.Time { return time.Date(2026, 12, 4, 8, 0, 0, 0, time.UTC) }

// clusterConfigPaths 返回以 dir 为 kphase 数据目录的路径解析器。
func clusterConfigPaths(dir string) constants.Paths {
	return constants.Paths{Root: ""}.WithKphaseDir(dir)
}

// writeFileNode 写入 node.yaml（经 identity.Store，格式与生产一致）。
func writeFileNode(dir string, node *clusterconfig.NodeConfig) error {
	return (&identity.Store{Dir: dir}).Save(node)
}

// osWriteFile 建目录并写一个小文件（模拟证书）。
func osWriteFile(path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return os.WriteFile(path, []byte("fake"), 0o600)
}

// createTestSnapshot 用 create 流程产出一份带 meta 的快照（供 verify/restore 测试）。
