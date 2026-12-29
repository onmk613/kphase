package runtime

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/onmk613/kphase/internal/bom"
	clusterconfig "github.com/onmk613/kphase/internal/config"
	"github.com/onmk613/kphase/internal/constants"
	"github.com/onmk613/kphase/internal/phase"
	"github.com/onmk613/kphase/internal/render"
	kphaseruntime "github.com/onmk613/kphase/internal/runtime"
	"github.com/onmk613/kphase/internal/util/output"
)

// recordingReporter 记录所有 Infof 消息，便于断言 phase 的上报内容。
type recordingReporter struct {
	mu    sync.Mutex
	infos []string
}

func (r *recordingReporter) Debugf(string, ...any)       {}
func (r *recordingReporter) Infof(f string, a ...any)    { r.add(f, a...) }
func (r *recordingReporter) Warnf(string, ...any)        {}
func (r *recordingReporter) Errorf(string, ...any)       {}
func (r *recordingReporter) Step(string) func(error)     { return func(error) {} }
func (r *recordingReporter) Result(bool, string, ...any) {}

func (r *recordingReporter) add(format string, args ...any) {
	r.mu.Lock()
	r.infos = append(r.infos, fmt.Sprintf(format, args...))
	r.mu.Unlock()
}

// messages 返回记录到的消息。
func (r *recordingReporter) messages() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.infos...)
}

// contains 判断是否记录到包含某子串的消息。
func (r *recordingReporter) contains(sub string) bool {
	for _, m := range r.messages() {
		if strings.Contains(m, sub) {
			return true
		}
	}
	return false
}

// phaseServices 是 phase 测试用的 ServiceManager（记录动作与 active 状态）。
type phaseServices struct {
	mu      sync.Mutex
	active  map[string]bool
	actions []string
}

// newPhaseServices 返回一个把给定 unit 视为 active 的服务管理器。
func newPhaseServices(active ...string) *phaseServices {
	s := &phaseServices{active: map[string]bool{}}
	for _, unit := range active {
		s.active[unit] = true
	}
	return s
}

// Action 实现 kphaseruntime.ServiceManager。
func (s *phaseServices) Action(_ context.Context, unit, action string) error {
	s.mu.Lock()
	s.actions = append(s.actions, action+":"+unit)
	s.mu.Unlock()
	return nil
}

// DaemonReload 实现 kphaseruntime.ServiceManager。
func (s *phaseServices) DaemonReload(context.Context) error {
	s.mu.Lock()
	s.actions = append(s.actions, "daemon-reload")
	s.mu.Unlock()
	return nil
}

// IsActive 实现 kphaseruntime.ServiceManager。
func (s *phaseServices) IsActive(_ context.Context, unit string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.active[unit], nil
}

// recorded 返回全部动作。
func (s *phaseServices) recorded() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.actions...)
}

// equalStrings 比较两个字符串切片。
func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// testCluster 返回一个含一个 master、一个 worker 的集群配置。
func testCluster(t *testing.T) *clusterconfig.Cluster {
	t.Helper()
	c := &clusterconfig.Cluster{}
	c.Cluster.Hosts = []clusterconfig.Host{
		{Name: "m1", Address: "10.0.0.1", Roles: []clusterconfig.Role{clusterconfig.RoleMaster}},
		{Name: "w1", Address: "10.0.0.11", Roles: []clusterconfig.Role{clusterconfig.RoleWorker}},
	}
	clusterconfig.SetDefaults(c)
	return c
}

// testPhaseContext 返回指向临时目录的 phase.Context（w1 节点）。
func testPhaseContext(t *testing.T, cluster *clusterconfig.Cluster, root string, report output.Reporter) *phase.Context {
	t.Helper()
	host, ok := cluster.Cluster.Hosts.FindHost("w1")
	if !ok {
		t.Fatal("配置里没有 w1")
	}
	return &phase.Context{
		Cluster: cluster,
		Host:    host,
		BOM:     bom.MustLoad(),
		Paths:   constants.Paths{Root: root},
		Release: "v1.31.4-kp.1",
		Report:  report,
		Now:     time.Now,
	}
}

// fakeProvider 是 phase 测试用的运行时实现。
type fakeProvider struct {
	paths      constants.Paths
	installDir string
	bins       []kphaseruntime.Binary
	spec       *render.Spec
	decision   kphaseruntime.ConfigDecision
	lastPlan   *kphaseruntime.Plan
	healthy    bool
	statusErr  error
	// missingImages / imagesErr 控制 MissingImages 查询结果，供镜像收敛测试使用。
	missingImages []string
	imagesErr     error
	// imageQueries 记录每次 MissingImages 查询的引用集合。
	imageQueries [][]string
	// rewrote 模拟 Install 改写了运行时二进制/unit（InstallReporter）。
	rewrote bool
	// onApply 在 ApplyConfig 开头调用，供顺序断言观察此刻已经发生的 service 动作。
	onApply func()

	mu        sync.Mutex
	calls     []string
	installed bool
}

func (f *fakeProvider) record(call string) {
	f.mu.Lock()
	f.calls = append(f.calls, call)
	f.mu.Unlock()
}

func (f *fakeProvider) called(call string) bool { return f.callCount(call) > 0 }

func (f *fakeProvider) callCount(call string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.calls {
		if c == call {
			n++
		}
	}
	return n
}

func (f *fakeProvider) allCalls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...)
}

// Name 实现 kphaseruntime.Provider。
func (f *fakeProvider) Name() string { return "fake" }

// Install 实现 kphaseruntime.Provider：把必需二进制写入临时目录。
func (f *fakeProvider) Install(context.Context) error {
	f.record("install")
	for _, b := range f.bins {
		if !b.Required {
			continue
		}
		dst := kphaseruntime.LinkPath(f.installDir, b.Name)
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(dst, []byte(b.Name), 0o755); err != nil {
			return err
		}
	}
	// 补齐 Check 需要的 CNI 插件。
	cniDir := f.paths.CNIBin()
	if err := os.MkdirAll(cniDir, 0o755); err != nil {
		return err
	}
	for _, name := range kphaseruntime.CNIPlugins(bom.MustLoad()) {
		if err := os.WriteFile(filepath.Join(cniDir, name), []byte(name), 0o755); err != nil {
			return err
		}
	}
	f.installed = true
	return nil
}

// ApplyConfig 实现 kphaseruntime.Provider。
func (f *fakeProvider) ApplyConfig(_ context.Context, spec *render.Spec) (*kphaseruntime.Plan, error) {
	f.record("apply")
	if f.onApply != nil {
		f.onApply()
	}
	f.spec = spec
	// 生产实现会同时渲染 containerd.service；fake 也写同一份 unit，
	// 这样 Check 的 unit 内容比较在被测路径上成立。
	unit, err := kphaseruntime.RenderUnit()
	if err != nil {
		return nil, err
	}
	unitPath := f.paths.Resolve(kphaseruntime.UnitPath)
	if err := os.MkdirAll(filepath.Dir(unitPath), 0o755); err != nil {
		return nil, err
	}
	if err := os.WriteFile(unitPath, unit, 0o644); err != nil {
		return nil, err
	}
	plan := &kphaseruntime.Plan{Decision: f.decision}
	f.lastPlan = plan
	return plan, nil
}

// Status 实现 kphaseruntime.Provider。
func (f *fakeProvider) Status(context.Context) (kphaseruntime.Status, error) {
	f.record("status")
	if f.statusErr != nil {
		return kphaseruntime.Status{}, f.statusErr
	}
	hash := ""
	if f.spec != nil {
		hash = kphaseruntime.DesiredConfigHash(f.spec)
	}
	st := kphaseruntime.Status{Running: f.installed && f.healthy, ConfigHash: hash}
	if st.Running {
		st.Message = "containerd 运行中"
	}
	return st, nil
}

// MissingImages 实现 kphaseruntime.Provider：返回预设的缺失引用或查询错误。
func (f *fakeProvider) MissingImages(_ context.Context, refs []string) ([]string, error) {
	f.record("images")
	f.mu.Lock()
	f.imageQueries = append(f.imageQueries, append([]string(nil), refs...))
	missing := append([]string(nil), f.missingImages...)
	err := f.imagesErr
	f.mu.Unlock()
	if err != nil {
		return nil, err
	}
	return missing, nil
}

// imageQueryCount 返回 MissingImages 被调用的次数。
func (f *fakeProvider) imageQueryCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.imageQueries)
}

// lastImageQuery 返回最近一次 MissingImages 查询的引用集合。
func (f *fakeProvider) lastImageQuery() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.imageQueries) == 0 {
		return nil
	}
	return append([]string(nil), f.imageQueries[len(f.imageQueries)-1]...)
}

// newFakeProvider 构造与集群配置匹配的假 provider。
func newFakeProvider(root, installDir string) *fakeProvider {
	return &fakeProvider{
		paths:      constants.Paths{Root: root},
		installDir: installDir,
		bins:       kphaseruntime.Binaries(bom.MustLoad()),
		healthy:    true,
	}
}

// filesUnder 返回 root 下的普通文件相对路径。
func filesUnder(t *testing.T, root string) []string {
	t.Helper()
	var out []string
	err := filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !d.Type().IsRegular() {
			return nil
		}
		rel, rerr := filepath.Rel(root, p)
		if rerr != nil {
			return rerr
		}
		out = append(out, filepath.ToSlash(rel))
		return nil
	})
	if err != nil {
		t.Fatalf("遍历 %s: %v", root, err)
	}
	return out
}

// InstallRewroteRuntime 实现 kphaseruntime.InstallReporter。
func (f *fakeProvider) InstallRewroteRuntime() bool { return f.rewrote }

// fakeRunnerForPhase 是 phase 测试用的命令执行器；dry-run 下不应被调用。
type fakeRunnerForPhase struct{}

// Run 实现 kphaseruntime.CommandRunner（execx.Runner）。
func (*fakeRunnerForPhase) Run(context.Context, string, ...string) ([]byte, error) {
	return nil, errors.New("dry-run 不应执行命令")
}
