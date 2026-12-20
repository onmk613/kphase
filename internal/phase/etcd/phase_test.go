package etcd

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/onmk613/kphase/internal/constants"
	etcdapi "github.com/onmk613/kphase/internal/etcd"
	"github.com/onmk613/kphase/internal/phase"
)

func TestPhaseRegisteredAsEtcd(t *testing.T) {
	reg := phase.Default()
	if !reg.Has(PhaseName) {
		t.Fatalf("phase %q 未注册：%v", PhaseName, reg.Names())
	}
	if got := (&Phase{runMode: modeInit}).runMode; got != modeInit {
		t.Fatalf("modeInit = %s", got)
	}
}

func TestModeAutoSelectsInitForInitNode(t *testing.T) {
	cluster, hosts := testCluster(false, "m1", "m2")
	p := &Phase{}
	initCtx, _ := newPhaseContext(t, cluster, &hosts[0], nil)
	if got := p.mode(initCtx); got != modeInit {
		t.Fatalf("init 节点应选 modeInit，got %s", got)
	}
	joinCtx, _ := newPhaseContext(t, cluster, &hosts[1], nil)
	if got := p.mode(joinCtx); got != modeJoin {
		t.Fatalf("其他 master 应选 modeJoin，got %s", got)
	}
}

// TestClientConfigUsesInitEndpoints 锁定 init/join 的端点视角：init 必须包含本机
// （127.0.0.1），否则只剩尚未 join 的其它 master；join 必须排除本机。
func TestClientConfigUsesInitEndpoints(t *testing.T) {
	prov := &stubProvider{
		memberEndpoints: []string{"https://10.0.0.2:2379"},
		clientEndpoints: []string{"https://127.0.0.1:2379", "https://10.0.0.1:2379"},
	}
	p := &Phase{runMode: modeInit}
	cfg, err := p.clientConfig(nil, prov)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(cfg.Endpoints, ","); got != "https://127.0.0.1:2379,https://10.0.0.1:2379" {
		t.Fatalf("init endpoints = %s", got)
	}
	p.runMode = modeJoin
	cfg, err = p.clientConfig(nil, prov)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(cfg.Endpoints, ","); got != "https://10.0.0.2:2379" {
		t.Fatalf("join endpoints = %s", got)
	}
}

func TestAppliesMatrix(t *testing.T) {
	cluster, hosts := testCluster(false, "m1", "w1")
	worker := &hosts[1]
	// stacked 的 worker 不运行 etcd。
	local := newFakeLocal()
	pc, _ := newPhaseContext(t, cluster, worker, nil)
	p := testPhase(modeAuto, &fakeAPI{}, local, &fakeServices{}, newTestClock())
	if p.Applies(pc) {
		t.Fatal("stacked worker 不应适用 etcd phase")
	}
	// stacked master 适用。
	masterCtx, _ := newPhaseContext(t, cluster, &hosts[0], nil)
	if !p.Applies(masterCtx) {
		t.Fatal("stacked master 必须适用 etcd phase")
	}
	// external unmanaged：任何节点都不适用。
	unmanaged, uhosts := testCluster(true, "m1")
	uctx, _ := newPhaseContext(t, unmanaged, &uhosts[0], nil)
	if p.Applies(uctx) {
		t.Fatal("external+unmanaged 不应适用 etcd phase")
	}
}

func TestInitRunStartsLocalEtcdAndWaitsHealthy(t *testing.T) {
	cluster, hosts := testCluster(false, "m1")
	clock := newTestClock()
	api := &fakeAPI{}
	statusCalls := 0
	api.statusFn = func(context.Context, string) (etcdapi.Status, error) {
		statusCalls++
		if statusCalls < 3 {
			return etcdapi.Status{}, context.DeadlineExceeded
		}
		return etcdapi.Status{Healthy: true, MemberID: 1, RaftIndex: 42}, nil
	}
	api.membersFn = func(context.Context) ([]etcdapi.Member, error) {
		return []etcdapi.Member{memberHealthy(1, "m1")}, nil
	}
	local := newFakeLocal()
	svc := &fakeServices{}
	paths := constants.Paths{Root: t.TempDir()}
	pc, _ := newPhaseContext(t, cluster, &hosts[0], clock)
	pc.Paths = paths
	p := testPhase(modeInit, api, local, svc, clock)

	if err := p.Run(context.Background(), pc); err != nil {
		t.Fatalf("Run: %v", err)
	}
	// 数据目录就绪 + etcd.service 落盘 + systemd enable/start。
	prepared, _ := local.snapshot()
	if len(prepared) != 1 || prepared[0] != constants.EtcdDataDir {
		t.Fatalf("prepared = %v", prepared)
	}
	if len(svc.actions) == 0 {
		t.Fatal("unit 模式必须调用 systemd")
	}
	data, err := os.ReadFile(paths.Resolve("/etc/systemd/system/" + etcdapi.ServiceName))
	if err != nil {
		t.Fatalf("清单未写入：%v", err)
	}
	if !strings.Contains(string(data), "--initial-cluster-state=new") {
		t.Fatalf("清单内容不正确：%s", data)
	}
	if statusCalls < 3 {
		t.Fatalf("应当轮询等待健康，statusCalls = %d", statusCalls)
	}
	// 幂等：再跑一次不报错，内容不变。
	if err := p.Run(context.Background(), pc); err != nil {
		t.Fatalf("第二次 Run（幂等）失败：%v", err)
	}
	again, err := os.ReadFile(paths.Resolve("/etc/systemd/system/" + etcdapi.ServiceName))
	if err != nil {
		t.Fatal(err)
	}
	if string(again) != string(data) {
		t.Fatal("重复执行不应改变清单内容")
	}
}

func TestInitRunBinaryModeUsesSystemd(t *testing.T) {
	cluster, hosts := testCluster(false, "m1")
	clock := newTestClock()
	api := &fakeAPI{}
	api.statusFn = func(context.Context, string) (etcdapi.Status, error) {
		return etcdapi.Status{Healthy: true, MemberID: 1}, nil
	}
	api.membersFn = func(context.Context) ([]etcdapi.Member, error) {
		return []etcdapi.Member{memberHealthy(1, "m1")}, nil
	}
	local := newFakeLocal()
	svc := &fakeServices{}
	paths := constants.Paths{Root: t.TempDir()}
	pc, _ := newPhaseContext(t, cluster, &hosts[0], clock)
	pc.Paths = paths
	p := testPhase(modeInit, api, local, svc, clock)
	// unit 模式必须先安装 etcd 宿主二进制；测试里注入假实现（temp root 没有物料）。
	var installed []string
	p.InstallBinary = func(_ context.Context, _ *phase.Context, component string) (bool, error) {
		installed = append(installed, component)
		return false, nil
	}

	if err := p.Run(context.Background(), pc); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(installed) != 1 || installed[0] != "etcd" {
		t.Fatalf("unit 模式必须先安装 etcd 二进制，实际 %v", installed)
	}
	got := strings.Join(svc.recorded(), ",")
	if got != "enable:"+etcdapi.ServiceName+",start:"+etcdapi.ServiceName {
		t.Fatalf("systemd 动作 = %q", got)
	}
	if svc.reloads != 1 {
		t.Fatalf("daemon-reload 次数 = %d, want 1", svc.reloads)
	}
	if _, err := os.Stat(paths.Resolve("/etc/systemd/system/" + etcdapi.ServiceName)); err != nil {
		t.Fatalf("unit 未写入：%v", err)
	}
}

// healthyInitFixture 组装“init 节点、本机 etcd 健康”的测试夹具。
func healthyInitFixture(t *testing.T) (*Phase, *fakeAPI, *fakeLocal, *fakeServices, *phase.Context, *testClock, constants.Paths) {
	t.Helper()
	cluster, hosts := testCluster(false, "m1")
	clock := newTestClock()
	api := &fakeAPI{}
	api.statusFn = func(context.Context, string) (etcdapi.Status, error) {
		return etcdapi.Status{Healthy: true, MemberID: 1}, nil
	}
	api.membersFn = func(context.Context) ([]etcdapi.Member, error) {
		return []etcdapi.Member{memberHealthy(1, "m1")}, nil
	}
	local := newFakeLocal()
	svc := &fakeServices{}
	paths := constants.Paths{Root: t.TempDir()}
	pc, _ := newPhaseContext(t, cluster, &hosts[0], clock)
	pc.Paths = paths
	return testPhase(modeInit, api, local, svc, clock), api, local, svc, pc, clock, paths
}

// TestPatchUpgradeRestartsEtcd：unit 内容没变、etcd 已在运行，只要 release 变了
// （二进制换了）Check 必须为 false、Run 必须 restart 而不是 start；同一 release 的
// 幂等重跑则只 start（对 active unit 是 no-op），不打断 etcd。
func TestPatchUpgradeRestartsEtcd(t *testing.T) {
	ctx := context.Background()
	p, _, _, svc, pc, _, _ := healthyInitFixture(t)
	if err := p.Run(ctx, pc); err != nil {
		t.Fatalf("首次 Run: %v", err)
	}
	if done, err := p.Check(ctx, pc); err != nil || !done {
		t.Fatalf("首次 Run 后 Check 应为完成（done=%v err=%v）", done, err)
	}

	// 模拟 release 变化：二进制换了（InstallBinary 报告 changed），unit 内容不变。
	svc.actions = nil
	svc.active = true
	p.InstallBinary = func(context.Context, *phase.Context, string) (bool, error) { return true, nil }
	pc.PreviousRelease = pc.Release
	pc.Release = "v1.31.5-kp.1"
	done, err := p.Check(ctx, pc)
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if done {
		t.Fatal("release 变化时即使 unit 未变 Check 也必须为 false（否则二进制换了却不重启）")
	}
	if err := p.Run(ctx, pc); err != nil {
		t.Fatalf("升级 Run: %v", err)
	}
	if got := svc.recorded(); !containsCall(got, "restart:"+etcdapi.ServiceName) || containsCall(got, "start:"+etcdapi.ServiceName) {
		t.Fatalf("升级后必须 restart 已在运行的 etcd，实际 %q", got)
	}
	// node.yaml 更新后（PreviousRelease == Release）且二进制已是新版本，恢复为已收敛，
	// 幂等重跑只 start。
	pc.PreviousRelease = pc.Release
	p.InstallBinary = func(context.Context, *phase.Context, string) (bool, error) { return false, nil }
	svc.actions = nil
	if done, err := p.Check(ctx, pc); err != nil || !done {
		t.Fatalf("升级完成后 Check 应为完成（done=%v err=%v）", done, err)
	}
	if err := p.Run(ctx, pc); err != nil {
		t.Fatalf("幂等 Run: %v", err)
	}
	if got := svc.recorded(); !containsCall(got, "start:"+etcdapi.ServiceName) || containsCall(got, "restart:"+etcdapi.ServiceName) {
		t.Fatalf("同 release 幂等重跑不应 restart，实际 %q", got)
	}
}

// TestDescribeDryRunIsReadOnly：dry-run 预览只做只读查询，不动本机、不改成员。
func TestDescribeDryRunIsReadOnly(t *testing.T) {
	cluster, hosts := testCluster(false, "m1", "m2")
	clock := newTestClock()
	members := []etcdapi.Member{memberHealthy(1, "m1")}
	api := &fakeAPI{}
	api.membersFn = func(context.Context) ([]etcdapi.Member, error) {
		return append([]etcdapi.Member(nil), members...), nil
	}
	local := newFakeLocal()
	svc := &fakeServices{}
	p := testPhase(modeJoin, api, local, svc, clock)
	pc, _ := newPhaseContext(t, cluster, &hosts[1], clock)

	lines, err := p.DescribeDryRun(context.Background(), pc)
	if err != nil {
		t.Fatalf("DescribeDryRun: %v", err)
	}
	if !api.closed {
		t.Fatal("预览用的 etcd 客户端必须 Close")
	}
	joined := strings.Join(lines, "\n")
	if !strings.Contains(joined, "learner") || !strings.Contains(joined, constants.EtcdDataDir) {
		t.Fatalf("预览应说明将准备数据目录并以 learner 加入：%v", lines)
	}
	// 已是投票成员时预览说明“只做启动与健康检查”。
	members = append(members, memberHealthy(2, "m2"))
	lines, _ = p.DescribeDryRun(context.Background(), pc)
	if !strings.Contains(strings.Join(lines, "\n"), "is already a voting member") {
		t.Fatalf("已是成员时预览应说明只做启动与健康检查：%v", lines)
	}
	for _, call := range api.Calls() {
		if strings.HasPrefix(call, "AddLearner") || strings.HasPrefix(call, "Promote") || strings.HasPrefix(call, "RemoveMember") {
			t.Fatalf("dry-run 预览不得有写操作：%v", api.Calls())
		}
	}
	if prepared, removed := local.snapshot(); len(prepared)+len(removed) != 0 || len(svc.recorded()) != 0 {
		t.Fatalf("dry-run 预览不得动本机：%v %v %v", prepared, removed, svc.recorded())
	}
}

func TestInitRunRefusesWhenNodeDoesNotRunEtcd(t *testing.T) {
	cluster, hosts := testCluster(false, "m1", "w1")
	clock := newTestClock()
	pc, _ := newPhaseContext(t, cluster, &hosts[1], clock)
	p := testPhase(modeInit, &fakeAPI{}, newFakeLocal(), &fakeServices{}, clock)
	err := p.Run(context.Background(), pc)
	if err == nil || !strings.Contains(err.Error(), "does not run an etcd member") {
		t.Fatalf("err = %v", err)
	}
}

func TestCheckReportsCompletion(t *testing.T) {
	cluster, hosts := testCluster(false, "m1")
	clock := newTestClock()
	paths := constants.Paths{Root: t.TempDir()}
	dbPath := constants.EtcdDataDir + "/member/snap/db"

	newAPI := func(members []etcdapi.Member, healthy bool) *fakeAPI {
		api := &fakeAPI{}
		api.membersFn = func(context.Context) ([]etcdapi.Member, error) { return members, nil }
		api.statusFn = func(_ context.Context, ep string) (etcdapi.Status, error) {
			return etcdapi.Status{Endpoint: ep, Healthy: healthy, MemberID: 1}, nil
		}
		return api
	}

	t.Run("数据目录未初始化且清单缺失时未完成", func(t *testing.T) {
		pc, _ := newPhaseContext(t, cluster, &hosts[0], clock)
		pc.Paths = paths
		p := testPhase(modeInit, newAPI([]etcdapi.Member{memberHealthy(1, "m1")}, true), newFakeLocal(), &fakeServices{}, clock)
		done, err := p.Check(context.Background(), pc)
		if err != nil {
			t.Fatal(err)
		}
		if done {
			t.Fatal("清单还没写，Check 必须为 false")
		}
	})

	t.Run("数据目录未初始化但清单与期望一致时算完成", func(t *testing.T) {
		local := newFakeLocal()
		pc, _ := newPhaseContext(t, cluster, &hosts[0], clock)
		pc.Paths = paths
		if err := os.MkdirAll(paths.Resolve("/etc/systemd/system"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(paths.Resolve("/etc/systemd/system/"+etcdapi.ServiceName), desiredUnit(t, pc), 0o644); err != nil {
			t.Fatal(err)
		}
		p := testPhase(modeInit, newAPI([]etcdapi.Member{memberHealthy(1, "m1")}, true), local, &fakeServices{}, clock)
		done, err := p.Check(context.Background(), pc)
		if err != nil || !done {
			t.Fatalf("done = %v, err = %v", done, err)
		}
	})

	t.Run("数据目录已初始化时只看成员与健康", func(t *testing.T) {
		local := newFakeLocal(dbPath)
		pc, _ := newPhaseContext(t, cluster, &hosts[0], clock)
		pc.Paths = paths
		p := testPhase(modeInit, newAPI([]etcdapi.Member{memberHealthy(1, "m1")}, true), local, &fakeServices{}, clock)
		done, err := p.Check(context.Background(), pc)
		if err != nil || !done {
			t.Fatalf("done = %v, err = %v", done, err)
		}
	})

	t.Run("成员不在集群里时未完成", func(t *testing.T) {
		local := newFakeLocal(dbPath)
		pc, _ := newPhaseContext(t, cluster, &hosts[0], clock)
		pc.Paths = paths
		p := testPhase(modeInit, newAPI([]etcdapi.Member{memberHealthy(9, "other")}, true), local, &fakeServices{}, clock)
		done, err := p.Check(context.Background(), pc)
		if err != nil || done {
			t.Fatalf("done = %v, err = %v", done, err)
		}
	})

	t.Run("本机 endpoint 不健康时未完成", func(t *testing.T) {
		local := newFakeLocal(dbPath)
		pc, _ := newPhaseContext(t, cluster, &hosts[0], clock)
		pc.Paths = paths
		p := testPhase(modeInit, newAPI([]etcdapi.Member{memberHealthy(1, "m1")}, false), local, &fakeServices{}, clock)
		done, err := p.Check(context.Background(), pc)
		if err != nil || done {
			t.Fatalf("done = %v, err = %v", done, err)
		}
	})

	t.Run("learner 在 join 模式下未完成", func(t *testing.T) {
		joinCluster, joinHosts := testCluster(false, "m1", "m2")
		local := newFakeLocal(dbPath)
		pc, _ := newPhaseContext(t, joinCluster, &joinHosts[1], clock)
		pc.Paths = paths
		learner := memberHealthy(2, "m2")
		learner.IsLearner = true
		p := testPhase(modeJoin, newAPI([]etcdapi.Member{memberHealthy(1, "m1"), learner}, true), local, &fakeServices{}, clock)
		done, err := p.Check(context.Background(), pc)
		if err != nil || done {
			t.Fatalf("done = %v, err = %v", done, err)
		}
	})
}

func TestCheckJoinComparesInitialClusterStateBeforeFirstStart(t *testing.T) {
	cluster, hosts := testCluster(false, "m1", "m2")
	clock := newTestClock()
	paths := constants.Paths{Root: t.TempDir()}
	// 本机是 m2，已是投票成员但没有数据目录：Check 必须比对 initial-cluster-state。
	if err := os.MkdirAll(paths.Manifests(), 0o700); err != nil {
		t.Fatal(err)
	}
	api := &fakeAPI{}
	api.membersFn = func(context.Context) ([]etcdapi.Member, error) {
		return []etcdapi.Member{memberHealthy(1, "m1"), memberHealthy(2, "m2")}, nil
	}
	api.statusFn = func(_ context.Context, ep string) (etcdapi.Status, error) {
		return etcdapi.Status{Endpoint: ep, Healthy: true, MemberID: 2, RaftIndex: 10}, nil
	}
	pc, _ := newPhaseContext(t, cluster, &hosts[1], clock)
	pc.Paths = paths
	local := newFakeLocal()
	p := testPhase(modeJoin, api, local, &fakeServices{}, clock)

	if err := os.MkdirAll(paths.Resolve("/etc/systemd/system"), 0o700); err != nil {
		t.Fatal(err)
	}
	patched := desiredUnit(t, pc)
	stateNew := strings.Replace(string(patched), "--initial-cluster-state=existing", "--initial-cluster-state=new", 1)
	if err := os.WriteFile(paths.Resolve("/etc/systemd/system/"+etcdapi.ServiceName), []byte(stateNew), 0o644); err != nil {
		t.Fatal(err)
	}
	done, err := p.Check(context.Background(), pc)
	if err != nil {
		t.Fatal(err)
	}
	if done {
		t.Fatal("state=new 的加入者不算完成")
	}
	// 写入正确的 patched 内容后应为完成（与 expectedArtifact 同口径：
	// 真实成员列表 + state=existing）。
	if err := os.WriteFile(paths.Resolve("/etc/systemd/system/"+etcdapi.ServiceName), patched, 0o644); err != nil {
		t.Fatal(err)
	}
	done, err = p.Check(context.Background(), pc)
	if err != nil || !done {
		t.Fatalf("done = %v, err = %v", done, err)
	}
}

// TestEtcdArtifactMatches：数据目录初始化后只忽略 initial-cluster* 两行，
// 其它 flag（quota/extraArgs）漂移必须被 Check 发现。
func TestEtcdArtifactMatches(t *testing.T) {
	live := []byte("--name=m1\n--initial-cluster=m1=https://10.0.0.1:2380\n--initial-cluster-state=new\n--quota-backend-bytes=2147483648\n")
	same := []byte("--name=m1\n--initial-cluster=m1=https://10.0.0.1:2380,m2=https://10.0.0.2:2380\n--initial-cluster-state=existing\n--quota-backend-bytes=2147483648\n")
	if !etcdArtifactMatches(live, same, true) {
		t.Fatal("初始化后 initial-cluster* 变化不应判成漂移")
	}
	changed := []byte("--name=m1\n--initial-cluster=m1=https://10.0.0.1:2380\n--initial-cluster-state=new\n--quota-backend-bytes=1073741824\n")
	if etcdArtifactMatches(live, changed, true) {
		t.Fatal("quota 变化必须判成漂移")
	}
	if etcdArtifactMatches(live, same, false) {
		t.Fatal("未初始化时 initial-cluster 不同必须判成漂移")
	}

	// 真实 unit 形态：每个 flag 是带引号的独立 token、独占一行并以 \ 续行。
	quotedLive := []byte(`ExecStart="/usr/local/bin/etcd" \
    "--name=m1" \
    "--initial-cluster=m1=https://10.0.0.1:2380,m2=https://10.0.0.2:2380" \
    "--initial-cluster-state=existing" \
    "--data-dir=/var/lib/etcd"
`)
	quotedBase := []byte(`ExecStart="/usr/local/bin/etcd" \
    "--name=m1" \
    "--initial-cluster=m1=https://10.0.0.1:2380" \
    "--initial-cluster-state=new" \
    "--data-dir=/var/lib/etcd"
`)
	if !etcdArtifactMatches(quotedLive, quotedBase, true) {
		t.Fatal("带引号的 token 形态下，初始化后 initial-cluster* 变化不应判成漂移")
	}
	quotedQuota := []byte(`ExecStart="/usr/local/bin/etcd" \
    "--name=m1" \
    "--initial-cluster=m1=https://10.0.0.1:2380" \
    "--initial-cluster-state=new" \
    "--quota-backend-bytes=2147483648" \
    "--data-dir=/var/lib/etcd"
`)
	if etcdArtifactMatches(quotedLive, quotedQuota, true) {
		t.Fatal("新增 quota flag 必须判成漂移")
	}
}

// desiredUnit 用真实渲染器产出本节点的 etcd unit 内容。
func desiredUnit(t *testing.T, pc *phase.Context) []byte {
	t.Helper()
	spec, err := (&Phase{}).render(pc.RenderContext())
	if err != nil {
		t.Fatalf("render: %v", err)
	}
	f, ok := spec.Find(pc.Paths.Resolve("/etc/systemd/system/" + etcdapi.ServiceName))
	if !ok {
		t.Fatalf("渲染结果缺少 %s", etcdapi.ServiceName)
	}
	return f.Content
}
