package controlplanevip

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/onmk613/kphase/internal/bom"
	clusterconfig "github.com/onmk613/kphase/internal/config"
	"github.com/onmk613/kphase/internal/constants"
	"github.com/onmk613/kphase/internal/controlplane"
	"github.com/onmk613/kphase/internal/phase"
	"github.com/onmk613/kphase/internal/util/output"
)

type fakeServiceManager struct {
	active     bool
	enabled    bool
	activeErr  error
	enabledErr error
	calls      []string
}

func (f *fakeServiceManager) record(call string) { f.calls = append(f.calls, call) }
func (f *fakeServiceManager) Enable(context.Context, string) error {
	f.record("enable")
	f.enabled = true
	return nil
}
func (f *fakeServiceManager) Restart(context.Context, string) error {
	f.record("restart")
	f.active = true
	return nil
}
func (f *fakeServiceManager) Stop(context.Context, string) error {
	f.record("stop")
	f.active = false
	return nil
}
func (f *fakeServiceManager) Disable(context.Context, string) error {
	f.record("disable")
	f.enabled = false
	return nil
}
func (f *fakeServiceManager) IsActive(context.Context, string) (bool, error) {
	return f.active, f.activeErr
}
func (f *fakeServiceManager) IsEnabled(context.Context, string) (bool, error) {
	return f.enabled, f.enabledErr
}
func (f *fakeServiceManager) DaemonReload(context.Context) error {
	f.record("daemon-reload")
	return nil
}

type fakeInstaller struct {
	changed bool
	verify  bool
	calls   []string
}

func (f *fakeInstaller) Install(context.Context, string) (string, bool, error) {
	f.calls = append(f.calls, "install")
	return "/usr/local/bin", f.changed, nil
}
func (f *fakeInstaller) Verify(context.Context, string) (bool, error) {
	f.calls = append(f.calls, "verify")
	return f.verify, nil
}

type fakeVIPHealth struct{ err error }

func (f *fakeVIPHealth) Check(context.Context, controlplane.HealthCheck) error { return f.err }

// failOnceVIPHealth 模拟“service active 但首次 VIP 探测失败，重启后恢复”。
type failOnceVIPHealth struct{ failed bool }

func (f *failOnceVIPHealth) Check(context.Context, controlplane.HealthCheck) error {
	if !f.failed {
		f.failed = true
		return errors.New("vip is not serving the API")
	}
	return nil
}

type observedClock struct {
	now    time.Time
	sleeps int
}

func (c *observedClock) Now() time.Time { return c.now }
func (c *observedClock) Sleep(d time.Duration) {
	c.sleeps++
	c.now = c.now.Add(d)
}

func testCluster() *clusterconfig.Cluster {
	c := &clusterconfig.Cluster{}
	c.Cluster.Hosts = []clusterconfig.Host{
		{Name: "m1", Address: "10.0.0.1", Roles: []clusterconfig.Role{clusterconfig.RoleMaster}},
		{Name: "m2", Address: "10.0.0.2", Roles: []clusterconfig.Role{clusterconfig.RoleMaster}},
		{Name: "w1", Address: "10.0.0.11", Roles: []clusterconfig.Role{clusterconfig.RoleWorker}},
	}
	c.ControlPlane.Endpoint = "https://10.0.0.100:6443"
	c.ControlPlane.KubeVIP = &clusterconfig.KubeVIPSpec{Enabled: true, Address: "10.0.0.100"}
	clusterconfig.SetDefaults(c)
	return c
}

func testContext(t *testing.T, node string, withKubeconfig bool) *phase.Context {
	t.Helper()
	cluster := testCluster()
	host, ok := cluster.Cluster.Hosts.FindHost(node)
	if !ok {
		t.Fatalf("host %s not in config", node)
	}
	pc := &phase.Context{
		Cluster:   cluster,
		Host:      host,
		BOM:       bom.MustLoad(),
		Paths:     constants.Paths{Root: t.TempDir()},
		Release:   bom.MustLoad().Release,
		ClusterID: "cid-1",
		Report:    output.Discard(),
		Now:       func() time.Time { return time.Unix(1700000000, 0).UTC() },
	}
	if withKubeconfig {
		path := pc.Paths.KubeconfigPath(constants.KubeVIPKubeconfigName)
		if err := os.MkdirAll(pc.Paths.Kubernetes(), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("apiVersion: v1\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		cert := pc.Paths.CertPath(constants.KubeVIPClientCertName)
		if err := os.MkdirAll(filepath.Dir(cert), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(cert, []byte("cert"), 0o600); err != nil {
			t.Fatal(err)
		}
		key := pc.Paths.CertPath(constants.KubeVIPClientKeyName)
		if err := os.WriteFile(key, []byte("key"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return pc
}

func newTestPhase() (*Phase, *fakeServiceManager, *fakeInstaller, *fakeVIPHealth, *observedClock) {
	svc := &fakeServiceManager{}
	inst := &fakeInstaller{verify: true}
	health := &fakeVIPHealth{}
	clock := &observedClock{now: time.Unix(1700000000, 0).UTC()}
	return &Phase{
		ServiceManager: svc,
		Installer:      inst,
		Health:         health,
		WaitKnobs: phase.WaitKnobs{
			Timeout: 5 * time.Second, Interval: time.Second,
			Sleep: clock.Sleep, Clock: clock.Now,
		},
	}, svc, inst, health, clock
}

func TestAppliesOnlyToMasters(t *testing.T) {
	p := &Phase{}
	if !p.Applies(testContext(t, "m1", true)) {
		t.Fatal("master 必须运行 control-plane-vip")
	}
	if p.Applies(testContext(t, "w1", false)) {
		t.Fatal("worker 不应运行 control-plane-vip")
	}
}

func TestRunAndCheckEnabled(t *testing.T) {
	pc := testContext(t, "m1", true)
	p, svc, inst, _, _ := newTestPhase()
	ctx := context.Background()
	done, err := p.Check(ctx, pc)
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if done {
		t.Fatal("首次安装前 Check 不应为完成")
	}
	if err := p.Run(ctx, pc); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !svc.enabled || !svc.active {
		t.Fatalf("service 未 enable/start: %+v", svc)
	}
	if !strings.Contains(strings.Join(inst.calls, ","), "install") {
		t.Fatalf("未安装 kube-vip 二进制: %v", inst.calls)
	}
	cfg, err := os.ReadFile(pc.Paths.Resolve(constants.KubeVIPConfigPath))
	if err != nil {
		t.Fatalf("kube-vip config: %v", err)
	}
	for _, want := range []string{"address: \"10.0.0.100\"", "port: 6443", "enableARP: true"} {
		if !strings.Contains(string(cfg), want) {
			t.Errorf("config 缺少 %q:\n%s", want, cfg)
		}
	}
	unit := pc.Paths.Resolve("/etc/systemd/system/kube-vip.service")
	if _, err := os.Stat(unit); err != nil {
		t.Fatalf("kube-vip.service: %v", err)
	}
	if done, err := p.Check(ctx, pc); err != nil || !done {
		t.Fatalf("Run 后 Check = (%v, %v)", done, err)
	}
}

func TestRunRequiresKubeconfig(t *testing.T) {
	pc := testContext(t, "m1", false)
	p, _, _, _, _ := newTestPhase()
	if err := p.Run(context.Background(), pc); err == nil || !strings.Contains(err.Error(), "kube-vip.conf") {
		t.Fatalf("缺少 kube-vip.conf 必须报错: %v", err)
	}
}

func TestRunRestartsOnBinaryChange(t *testing.T) {
	pc := testContext(t, "m1", true)
	p, svc, inst, _, _ := newTestPhase()
	ctx := context.Background()
	if err := p.Run(ctx, pc); err != nil {
		t.Fatal(err)
	}
	svc.calls = nil
	inst.changed = true
	if err := p.Run(ctx, pc); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(svc.calls, ","), "restart") {
		t.Fatalf("二进制变化后必须重启 kube-vip: %v", svc.calls)
	}
}

func TestRunRestartsOnExtraArgsChange(t *testing.T) {
	pc := testContext(t, "m1", true)
	p, svc, _, _, _ := newTestPhase()
	ctx := context.Background()
	if err := p.Run(ctx, pc); err != nil {
		t.Fatal(err)
	}
	svc.calls = nil
	pc.Cluster.ControlPlane.KubeVIP.ExtraArgs = map[string]string{"log": "5"}
	done, err := p.Check(ctx, pc)
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if done {
		t.Fatal("extraArgs 变化后 Check 应为未完成")
	}
	if err := p.Run(ctx, pc); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !strings.Contains(strings.Join(svc.calls, ","), "restart") {
		t.Fatalf("extraArgs 变化后必须重启 kube-vip: %v", svc.calls)
	}
	unit, err := os.ReadFile(pc.Paths.Resolve("/etc/systemd/system/kube-vip.service"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(unit), "--log=5") {
		t.Fatalf("kube-vip.service 缺少透传参数:\n%s", unit)
	}
}

func TestVIPFailureKeepsPhaseIncomplete(t *testing.T) {
	pc := testContext(t, "m1", true)
	p, _, _, health, _ := newTestPhase()
	ctx := context.Background()
	if err := p.Run(ctx, pc); err != nil {
		t.Fatal(err)
	}
	health.err = errors.New("vip unreachable")
	done, err := p.Check(ctx, pc)
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if done {
		t.Fatal("VIP 不可达时 Check 应为未完成")
	}
}

// TestRunRestartsWhenVIPUnhealthy 固定：unit active、文件未变但 VIP 探针失败时，
// repair 必须重启 kube-vip 自愈，而不是只等待到超时。
func TestRunRestartsWhenVIPUnhealthy(t *testing.T) {
	pc := testContext(t, "m1", true)
	p, svc, _, _, _ := newTestPhase()
	ctx := context.Background()
	if err := p.Run(ctx, pc); err != nil {
		t.Fatal(err)
	}
	svc.calls = nil
	p.Health = &failOnceVIPHealth{}
	if err := p.Run(ctx, pc); err != nil {
		t.Fatalf("Run must restart kube-vip once and recover: %v", err)
	}
	if !strings.Contains(strings.Join(svc.calls, ","), "restart") {
		t.Fatalf("VIP 不健康时必须重启 kube-vip: %v", svc.calls)
	}
}

func TestDisabledProviderCleansUp(t *testing.T) {
	pc := testContext(t, "m1", true)
	p, svc, inst, _, _ := newTestPhase()
	ctx := context.Background()
	if err := p.Run(ctx, pc); err != nil {
		t.Fatal(err)
	}
	cert := pc.Paths.CertPath(constants.KubeVIPClientCertName)
	if err := os.MkdirAll(filepath.Dir(cert), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cert, []byte("cert"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := phase.WriteRestartMarker(pc, restartMarkerName, []string{kubeVIPUnit}, "pending test restart"); err != nil {
		t.Fatal(err)
	}
	svc.calls = nil
	inst.calls = nil
	pc.Cluster.ControlPlane.KubeVIP = nil
	if err := p.Run(ctx, pc); err != nil {
		t.Fatalf("disable Run: %v", err)
	}
	joined := strings.Join(svc.calls, ",")
	for _, want := range []string{"stop", "disable", "daemon-reload"} {
		if !strings.Contains(joined, want) {
			t.Errorf("清理时未调用 %s: %v", want, svc.calls)
		}
	}
	for _, path := range p.managedPaths(pc) {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Errorf("关闭 provider 后仍残留 %s", path)
		}
	}
	done, err := p.Check(ctx, pc)
	if err != nil || !done {
		t.Fatalf("清理后 Check = (%v, %v)", done, err)
	}
}

func TestDisabledProviderNoop(t *testing.T) {
	pc := testContext(t, "m1", false)
	pc.Cluster.ControlPlane.KubeVIP = nil
	p, svc, _, _, _ := newTestPhase()
	if done, err := p.Check(context.Background(), pc); err != nil || !done {
		t.Fatalf("未启用且无残留时 Check = (%v, %v)", done, err)
	}
	if err := p.Run(context.Background(), pc); err != nil {
		t.Fatal(err)
	}
	if len(svc.calls) != 0 {
		t.Fatalf("未启用且无残留时不应操作 systemd: %v", svc.calls)
	}
}

func TestDisabledCheckPropagatesSystemdErrors(t *testing.T) {
	pc := testContext(t, "m1", false)
	pc.Cluster.ControlPlane.KubeVIP = nil
	p, svc, _, _, _ := newTestPhase()
	svc.activeErr = errors.New("systemd unavailable")
	if done, err := p.Check(context.Background(), pc); err == nil || done {
		t.Fatalf("systemd 查询失败时 Check = (%v, %v), want (false, error)", done, err)
	}
}

func TestDescribeDryRunReadOnly(t *testing.T) {
	pc := testContext(t, "m1", true)
	p, _, _, _, _ := newTestPhase()
	lines, err := p.DescribeDryRun(context.Background(), pc)
	if err != nil {
		t.Fatal(err)
	}
	if len(lines) == 0 {
		t.Fatal("预览应说明要执行的动作")
	}
	if _, err := os.Stat(pc.Paths.Resolve(constants.KubeVIPConfigPath)); !os.IsNotExist(err) {
		t.Fatal("DescribeDryRun 不应写入配置")
	}
}
