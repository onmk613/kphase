package controlplane

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/onmk613/kphase/internal/bom"
	clusterconfig "github.com/onmk613/kphase/internal/config"
	"github.com/onmk613/kphase/internal/constants"
	"github.com/onmk613/kphase/internal/controlplane"
	"github.com/onmk613/kphase/internal/phase"
	"github.com/onmk613/kphase/internal/render"
	"github.com/onmk613/kphase/internal/util/output"
)

// fakeRunner 记录 phase 要求 runner 执行的操作，并通过把 unit 写入
// /etc/systemd/system 来模拟 systemd 加载该 unit。
type fakeRunner struct {
	paths   constants.Paths
	applied []controlplane.Component
	// restarts 记录 RenderedSpec.Restart 为 true 的组件（二进制变化/待重启）。
	restarts []controlplane.Component
	units    map[controlplane.Component][]byte
	healthy  map[controlplane.Component]error
	applyErr map[controlplane.Component]error
}

// noInstall 在测试里跳过宿主二进制安装（报告“未替换”），但为 kubectl 造一个可检查的真实文件。
func noInstall(_ context.Context, c *phase.Context, component string) (bool, error) {
	if component != constants.ComponentKubectl {
		return false, nil
	}
	target := filepath.Join(c.Paths.LocalBin(), "kubectl")
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return false, err
	}
	if err := os.WriteFile(target, []byte("kubectl"), 0o755); err != nil {
		return false, err
	}
	return false, nil
}

func newFakeRunner(paths constants.Paths) *fakeRunner {
	return &fakeRunner{
		paths:    paths,
		healthy:  map[controlplane.Component]error{},
		applyErr: map[controlplane.Component]error{},
		units:    map[controlplane.Component][]byte{},
	}
}

func (f *fakeRunner) Apply(_ context.Context, spec *controlplane.RenderedSpec) error {
	r := f
	if err := f.applyErr[spec.Component]; err != nil {
		return err
	}
	f.applied = append(f.applied, spec.Component)
	if spec.Restart {
		f.restarts = append(f.restarts, spec.Component)
	}
	f.units[spec.Component] = spec.Unit
	// 模拟 systemd 生效：把 unit 写到 /etc/systemd/system。
	target := r.paths.Resolve("/etc/systemd/system/" + string(spec.Component) + ".service")
	if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
		return err
	}
	return os.WriteFile(target, spec.Unit, 0o644)
}

func (f *fakeRunner) Restart(context.Context, controlplane.Component) error { return nil }
func (f *fakeRunner) Health(_ context.Context, c controlplane.Component) error {
	return f.healthy[c]
}

func testSetup(t *testing.T, node string) (*clusterconfig.Cluster, *phase.Context, *render.Spec, *fakeRunner) {
	t.Helper()
	cluster := &clusterconfig.Cluster{}
	cluster.Cluster.Hosts = []clusterconfig.Host{
		{Name: "m1", Address: "10.0.0.1", Roles: []clusterconfig.Role{clusterconfig.RoleMaster}},
		{Name: "w1", Address: "10.0.0.11", Roles: []clusterconfig.Role{clusterconfig.RoleWorker}},
	}
	clusterconfig.SetDefaults(cluster)
	host, _ := cluster.Cluster.Hosts.FindHost(node)

	paths := constants.Paths{Root: t.TempDir()}
	pc := &phase.Context{
		Cluster:    cluster,
		Host:       host,
		BOM:        bom.MustLoad(),
		Paths:      paths,
		Release:    bom.MustLoad().Release,
		IsInitNode: true,
		Report:     output.Discard(),
		Now:        func() time.Time { return time.Unix(1700000000, 0).UTC() },
	}
	spec, err := phase.DesiredSpec(pc)
	if err != nil {
		t.Fatalf("render: %v", err)
	}
	return cluster, pc, spec, newFakeRunner(paths)
}

// testPhase 把 phase 的 Run/Check 接到测试给定的 runner 与安装器上。
type testPhase struct {
	*Phase
	runner  controlplane.Runner
	install installBinaryFunc
}

func newTestPhase(runner controlplane.Runner, install installBinaryFunc) *testPhase {
	return &testPhase{Phase: &Phase{}, runner: runner, install: install}
}

func (p *testPhase) Run(ctx context.Context, c *phase.Context) error {
	return p.Phase.run(ctx, c, p.runner, p.install)
}

func (p *testPhase) Check(ctx context.Context, c *phase.Context) (bool, error) {
	return p.Phase.check(ctx, c, p.runner)
}
