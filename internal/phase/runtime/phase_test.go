package runtime

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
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

// newFakeProvider 构造与集群配置匹配的假 provider。
func newFakeProvider(cluster *clusterconfig.Cluster, root, installDir string) *fakeProvider {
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

// TestPhaseMetadata 校验注册名与适用性。
func TestPhaseMetadata(t *testing.T) {
	p := &Phase{}
	if p.Applies(&phase.Context{}) {
		t.Error("没有 Host 时 runtime phase 不应适用")
	}
	if p.Applies(&phase.Context{Host: &clusterconfig.Host{Name: "m1", Roles: []clusterconfig.Role{clusterconfig.RoleMaster}}}) {
		t.Error("纯控制面 master 没有容器运行时")
	}
	for _, roles := range [][]clusterconfig.Role{{clusterconfig.RoleWorker}, {clusterconfig.RoleMaster, clusterconfig.RoleWorker}} {
		if !p.Applies(&phase.Context{Host: &clusterconfig.Host{Name: "n1", Roles: roles}}) {
			t.Errorf("roles %v 应该安装运行时", roles)
		}
	}
}

// TestPhaseRendersDesiredWithoutOverride 未注入 Spec 时走 render.DefaultBuilders
// 的完整渲染路径（证明 phase 与 desired 生成器接线正确）。
func TestPhaseRendersDesiredWithoutOverride(t *testing.T) {
	root := t.TempDir()
	cluster := testCluster(t)
	c := testPhaseContext(t, cluster, root, &recordingReporter{})
	p := &Phase{
		Services: newPhaseServices(),
		Commands: &fakeRunnerForPhase{},
	}
	// 全新节点上二进制缺失：Check 必须返回 (false, nil) 而不是渲染错误。
	done, err := p.Check(context.Background(), c)
	if err != nil {
		t.Fatalf("Check 渲染 desired 失败: %v", err)
	}
	if done {
		t.Error("未安装运行时，Check 应为 false")
	}
}

// TestPhaseFreshNodeCheckRunCheck 覆盖“未就绪 → Run → 就绪”的幂等路径。
func TestPhaseFreshNodeCheckRunCheck(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	installDir := filepath.Join(root, "usr", "local", "bin")
	cluster := testCluster(t)
	report := &recordingReporter{}
	c := testPhaseContext(t, cluster, root, report)
	fp := newFakeProvider(cluster, root, installDir)
	svc := newPhaseServices() // 尚未启动 / not started yet

	p := &Phase{
		ProviderFactory: func(*phase.Context) (kphaseruntime.Provider, error) { return fp, nil },
		Services:        svc,
		ProviderOptions: kphaseruntime.Options{InstallDir: installDir},
	}

	done, err := p.Check(ctx, c)
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if done {
		t.Fatal("全新节点上 Check 应为 false")
	}

	if err := p.Run(ctx, c); err != nil {
		t.Fatalf("Run: %v", err)
	}
	for _, call := range []string{"install", "apply"} {
		if !fp.called(call) {
			t.Errorf("Run 应调用 %s，实际调用 %v", call, fp.allCalls())
		}
	}
	want := []string{"daemon-reload", "enable:containerd", "start:containerd"}
	if got := svc.recorded(); !equalStrings(got, want) {
		t.Errorf("服务动作 = %v，期望 %v", got, want)
	}

	svc.active["containerd"] = true
	done, err = p.Check(ctx, c)
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if !done {
		t.Fatalf("Run 之后 Check 应为 true；provider 调用 %v", fp.allCalls())
	}
}

// TestPhaseCheckDetectsConfigDrift 配置漂移时 Check 为 false。
func TestPhaseCheckDetectsConfigDrift(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	installDir := filepath.Join(root, "usr", "local", "bin")
	cluster := testCluster(t)
	c := testPhaseContext(t, cluster, root, output.Discard())
	fp := newFakeProvider(cluster, root, installDir)
	svc := newPhaseServices("containerd")

	p := &Phase{
		ProviderFactory: func(*phase.Context) (kphaseruntime.Provider, error) { return fp, nil },
		Services:        svc,
		ProviderOptions: kphaseruntime.Options{InstallDir: installDir},
	}
	if err := fp.Install(ctx); err != nil {
		t.Fatal(err)
	}
	fp.spec = &render.Spec{} // 摘要为空 → 与期望不一致 / empty hash → mismatch with desired
	done, err := p.Check(ctx, c)
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if done {
		t.Error("配置漂移时 Check 应为 false")
	}
}

// TestPhaseDryRunNeverCallsRun 固定 dry-run 的契约：Runner 在 dry-run 下只执行 Check，
// 从不调用 Run，因此 Run 内部不再有 c.DryRun 分支。这里经真实 Runner 走一遍，
// 确认 provider 没有被触碰、没有服务动作、没有写文件。
func TestPhaseDryRunNeverCallsRun(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	installDir := filepath.Join(root, "usr", "local", "bin")
	cluster := testCluster(t)
	c := testPhaseContext(t, cluster, root, &recordingReporter{})
	c.DryRun = true
	fp := newFakeProvider(cluster, root, installDir)
	svc := newPhaseServices()

	p := &Phase{
		ProviderFactory: func(*phase.Context) (kphaseruntime.Provider, error) { return fp, nil },
		Services:        svc,
		ProviderOptions: kphaseruntime.Options{InstallDir: installDir},
	}
	registry := phase.NewRegistry()
	if err := registry.Register(p); err != nil {
		t.Fatal(err)
	}
	summary, err := phase.NewRunner(registry, nil).Run(ctx, c, phase.Options{Only: []string{PhaseName}})
	if err != nil {
		t.Fatalf("dry-run runner: %v", err)
	}
	if len(summary.Results) != 1 || summary.Results[0].Done {
		t.Fatalf("dry-run 应报告 runtime phase 需要执行：%+v", summary.Results)
	}
	if calls := fp.allCalls(); len(calls) != 0 {
		t.Errorf("dry-run 不应调用 provider（Run/Install/ApplyConfig），实际 %v", calls)
	}
	if got := svc.recorded(); len(got) != 0 {
		t.Errorf("dry-run 不应有服务动作，实际 %v", got)
	}
	if files := filesUnder(t, root); len(files) != 0 {
		t.Errorf("dry-run 不应写任何文件，实际 %v", files)
	}
	if _, err := os.Stat(c.Paths.State()); !os.IsNotExist(err) {
		t.Errorf("dry-run 不应写 restart marker/状态目录：%v", err)
	}
}

// TestPhaseRestartsWhenRuntimeRewritten 固定：Install 改写了运行时二进制/unit 时，
// 即使配置未变（DecisionNone）也要 restart containerd——正在跑的进程仍是旧文件。
func TestPhaseRestartsWhenRuntimeRewritten(t *testing.T) {
	for _, tc := range []struct {
		name       string
		decision   kphaseruntime.ConfigDecision
		rewrote    bool
		wantAction string
	}{
		{"binaries rewritten, config unchanged", kphaseruntime.DecisionNone, true, "restart:containerd"},
		{"config restart is ApplyConfig's job", kphaseruntime.DecisionRestart, false, "start:containerd"},
		{"config restart already covers rewritten binaries (no double restart)", kphaseruntime.DecisionRestart, true, "start:containerd"},
		{"nothing changed", kphaseruntime.DecisionNone, false, "start:containerd"},
		{"certs.d reload only", kphaseruntime.DecisionReload, false, "start:containerd"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			root := t.TempDir()
			installDir := filepath.Join(root, "usr", "local", "bin")
			cluster := testCluster(t)
			c := testPhaseContext(t, cluster, root, output.Discard())
			fp := newFakeProvider(cluster, root, installDir)
			fp.decision = tc.decision
			fp.rewrote = tc.rewrote
			svc := newPhaseServices()
			p := &Phase{
				ProviderFactory: func(*phase.Context) (kphaseruntime.Provider, error) { return fp, nil },
				Services:        svc,
				ProviderOptions: kphaseruntime.Options{InstallDir: installDir},
			}
			if err := p.Run(ctx, c); err != nil {
				t.Fatalf("Run: %v", err)
			}
			recorded := svc.recorded()
			restarts := 0
			for _, action := range recorded {
				if action == "restart:containerd" {
					restarts++
				}
			}
			if tc.wantAction == "restart:containerd" && restarts != 1 {
				t.Fatalf("期望恰好一次 restart:containerd，实际 %v", recorded)
			}
			if tc.wantAction == "start:containerd" && !equalStrings(recorded, []string{"daemon-reload", "enable:containerd", "start:containerd"}) {
				t.Fatalf("期望 start 而非 restart，实际 %v", recorded)
			}
		})
	}
}

// TestRuntimeDaemonReloadBeforeApplyConfig 固定 P1-2：ApplyConfig 的
// DecisionRestart 会直接 systemctl restart containerd。unit 被 Install 改写时
// 必须先 daemon-reload，否则 systemd 用内存中的旧 unit 重启，之后 start 对
// active unit 是 no-op，新 unit 内容永远不生效。
func TestRuntimeDaemonReloadBeforeApplyConfig(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	installDir := filepath.Join(root, "usr", "local", "bin")
	cluster := testCluster(t)
	c := testPhaseContext(t, cluster, root, output.Discard())
	fp := newFakeProvider(cluster, root, installDir)
	fp.decision = kphaseruntime.DecisionRestart
	svc := newPhaseServices()
	var atApply []string
	fp.onApply = func() { atApply = svc.recorded() }
	p := &Phase{
		ProviderFactory: func(*phase.Context) (kphaseruntime.Provider, error) { return fp, nil },
		Services:        svc,
		ProviderOptions: kphaseruntime.Options{InstallDir: installDir},
	}
	if err := p.Run(ctx, c); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !slices.Contains(atApply, "daemon-reload") {
		t.Fatalf("ApplyConfig 触发 restart 之前必须先 daemon-reload，实际此时 actions=%v", atApply)
	}
}

// TestPhaseRestartsOnPatchUpgrade 固定：release 变化（PreviousRelease 与
// Release 不同）即使配置与二进制都未变化也重启 containerd。
func TestPhaseRestartsOnPatchUpgrade(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	installDir := filepath.Join(root, "usr", "local", "bin")
	cluster := testCluster(t)
	c := testPhaseContext(t, cluster, root, output.Discard())
	c.PreviousRelease = "v1.31.3-kp.1"
	fp := newFakeProvider(cluster, root, installDir)
	fp.decision = kphaseruntime.DecisionNone
	svc := newPhaseServices()
	p := &Phase{
		ProviderFactory: func(*phase.Context) (kphaseruntime.Provider, error) { return fp, nil },
		Services:        svc,
		ProviderOptions: kphaseruntime.Options{InstallDir: installDir},
	}
	if err := p.Run(ctx, c); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !slices.Contains(svc.recorded(), "restart:containerd") {
		t.Fatalf("期望 restart:containerd，实际 %v", svc.recorded())
	}
}

// InstallRewroteRuntime 实现 kphaseruntime.InstallReporter。
func (f *fakeProvider) InstallRewroteRuntime() bool { return f.rewrote }

// fakeRunnerForPhase 是 phase 测试用的命令执行器；dry-run 下不应被调用。
type fakeRunnerForPhase struct{}

// Run 实现 kphaseruntime.CommandRunner（execx.Runner）。
func (*fakeRunnerForPhase) Run(context.Context, string, ...string) ([]byte, error) {
	return nil, errors.New("dry-run 不应执行命令")
}

// TestPhaseCRITimeoutNamesSocket CRI 始终无应答时有界超时，错误里带 socket。
func TestPhaseCRITimeoutNamesSocket(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	installDir := filepath.Join(root, "usr", "local", "bin")
	cluster := testCluster(t)
	c := testPhaseContext(t, cluster, root, &recordingReporter{})
	fp := newFakeProvider(cluster, root, installDir)
	fp.statusErr = errors.New("dial unix /run/containerd/containerd.sock: connect: no such file or directory")
	svc := newPhaseServices()

	p := &Phase{
		ProviderFactory: func(*phase.Context) (kphaseruntime.Provider, error) { return fp, nil },
		Services:        svc,
		WaitKnobs: phase.WaitKnobs{
			Sleep:    func(time.Duration) {},
			Timeout:  5 * time.Millisecond,
			Interval: time.Millisecond,
		},
		ProviderOptions: kphaseruntime.Options{InstallDir: installDir},
	}
	err := p.Run(ctx, c)
	if err == nil {
		t.Fatal("CRI 无应答时应超时报错")
	}
	msg := err.Error()
	for _, want := range []string{kphaseruntime.DefaultCRISocket, "应答", "journalctl", "/var/lib/containerd"} {
		if !strings.Contains(msg, want) {
			t.Errorf("超时错误应包含 %q: %v", want, msg)
		}
	}
	if n := fp.callCount("status"); n == 0 || n > 10 {
		t.Errorf("等待应有界且至少探测一次，实际 %d 次", n)
	}
}

// TestPhaseRecordsConfigDecision 记录并上报重启 / 热加载判定。
func TestPhaseRecordsConfigDecision(t *testing.T) {
	cases := []struct {
		decision kphaseruntime.ConfigDecision
		wantMsg  string
	}{
		{kphaseruntime.DecisionRestart, "重启"},
		{kphaseruntime.DecisionReload, "热加载"},
		{kphaseruntime.DecisionNone, ""},
	}
	for _, tc := range cases {
		t.Run(string(tc.decision), func(t *testing.T) {
			ctx := context.Background()
			root := t.TempDir()
			installDir := filepath.Join(root, "usr", "local", "bin")
			cluster := testCluster(t)
			report := &recordingReporter{}
			c := testPhaseContext(t, cluster, root, report)
			fp := newFakeProvider(cluster, root, installDir)
			fp.decision = tc.decision
			svc := newPhaseServices()

			p := &Phase{
				ProviderFactory: func(*phase.Context) (kphaseruntime.Provider, error) { return fp, nil },
				Services:        svc,
				ProviderOptions: kphaseruntime.Options{InstallDir: installDir},
			}
			if err := p.Run(ctx, c); err != nil {
				t.Fatalf("Run: %v", err)
			}
			if !fp.called("apply") {
				t.Error("provider 应走 ApplyConfig")
			}
			plan := fp.lastPlan
			if plan == nil {
				t.Fatal("LastPlan 不应为 nil")
			}
			if plan.Decision != tc.decision {
				t.Errorf("记录的判定 = %s，期望 %s", plan.Decision, tc.decision)
			}
			if tc.wantMsg != "" && !report.contains(tc.wantMsg) {
				t.Errorf("上报消息应包含 %q，实际 %v", tc.wantMsg, report.messages())
			}
		})
	}
}

// TestPhaseRollbackRestoresFiles 回滚恢复配置并重启服务。

// TestRuntimeCheckDetectsUnitDriftAndPendingRestart：containerd.service 不在
// render.Spec 里，Check 必须单独比较它；写后未重启的 marker 也必须让 Check 为 false。
func TestRuntimeCheckDetectsUnitDriftAndPendingRestart(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	installDir := filepath.Join(root, "usr", "local", "bin")
	cluster := testCluster(t)
	c := testPhaseContext(t, cluster, root, output.Discard())
	fp := newFakeProvider(cluster, root, installDir)
	svc := newPhaseServices()
	p := &Phase{
		ProviderFactory: func(*phase.Context) (kphaseruntime.Provider, error) { return fp, nil },
		Services:        svc,
		ProviderOptions: kphaseruntime.Options{InstallDir: installDir},
	}
	if err := p.Run(ctx, c); err != nil {
		t.Fatalf("Run: %v", err)
	}
	svc.active["containerd"] = true
	done, err := p.Check(ctx, c)
	if err != nil || !done {
		t.Fatalf("Run 后 Check 应为 true（done=%v err=%v）", done, err)
	}
	unitPath := c.Paths.Resolve(kphaseruntime.UnitPath)
	if err := os.WriteFile(unitPath, []byte("drifted"), 0o644); err != nil {
		t.Fatal(err)
	}
	done, err = p.Check(ctx, c)
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if done {
		t.Fatal("containerd.service 漂移时 Check 必须为 false")
	}
	if err := p.Run(ctx, c); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if err := phase.WriteRestartMarker(c, restartMarkerName, []string{"containerd"}, "test"); err != nil {
		t.Fatal(err)
	}
	done, err = p.Check(ctx, c)
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if done {
		t.Fatal("存在待重启标记时 Check 必须为 false")
	}
}

// TestRuntimeRunRetriesPendingRestart：上次“写配置后重启失败”的标记必须让
// 本次 Run 补一次 restart（即使 ApplyConfig 判定无变化）。
func TestRuntimeRunRetriesPendingRestart(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	installDir := filepath.Join(root, "usr", "local", "bin")
	cluster := testCluster(t)
	c := testPhaseContext(t, cluster, root, output.Discard())
	fp := newFakeProvider(cluster, root, installDir)
	fp.decision = kphaseruntime.DecisionNone
	svc := newPhaseServices()
	svc.active["containerd"] = true
	p := &Phase{
		ProviderFactory: func(*phase.Context) (kphaseruntime.Provider, error) { return fp, nil },
		Services:        svc,
		ProviderOptions: kphaseruntime.Options{InstallDir: installDir},
	}
	if err := phase.WriteRestartMarker(c, restartMarkerName, []string{"containerd"}, "test"); err != nil {
		t.Fatal(err)
	}
	if err := p.Run(ctx, c); err != nil {
		t.Fatalf("Run: %v", err)
	}
	want := "restart:containerd"
	if slices.Contains(svc.recorded(), want) {
		return
	}
	t.Fatalf("Run 应补 restart，实际动作 %v", svc.recorded())
}

// TestPhaseDescribeDryRunIsReadOnly：dry-run 预览只读——不调用 provider 的
// Install/ApplyConfig、不写文件、不动服务，但会说明将安装什么与是否重启。
func TestPhaseDescribeDryRunIsReadOnly(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	installDir := filepath.Join(root, "usr", "local", "bin")
	cluster := testCluster(t)
	c := testPhaseContext(t, cluster, root, &recordingReporter{})
	fp := newFakeProvider(cluster, root, installDir)
	svc := newPhaseServices()
	p := &Phase{
		ProviderFactory: func(*phase.Context) (kphaseruntime.Provider, error) { return fp, nil },
		Services:        svc,
		ProviderOptions: kphaseruntime.Options{InstallDir: installDir},
	}
	lines, err := p.DescribeDryRun(ctx, c)
	if err != nil {
		t.Fatalf("DescribeDryRun: %v", err)
	}
	joined := strings.Join(lines, "\n")
	for _, want := range []string{"containerd", "CNI 插件", "运行时配置", "不重启"} {
		if !strings.Contains(joined, want) {
			t.Errorf("预览应包含 %q：%v", want, lines)
		}
	}
	if calls := fp.allCalls(); len(calls) != 0 {
		t.Errorf("预览不应调用 provider，实际 %v", calls)
	}
	if len(svc.recorded()) != 0 || len(filesUnder(t, root)) != 0 {
		t.Errorf("预览不应有服务动作或写文件：%v %v", svc.recorded(), filesUnder(t, root))
	}
	// release 变化时预览应说明因二进制变化而重启。
	c.PreviousRelease = "v1.31.3-kp.1"
	lines, _ = p.DescribeDryRun(ctx, c)
	if !strings.Contains(strings.Join(lines, "\n"), "release 变化") {
		t.Errorf("release 变化时预览应说明重启原因：%v", lines)
	}
}
