package reset

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	clusterconfig "github.com/onmk613/kphase/internal/config"
	"github.com/onmk613/kphase/internal/constants"
	"github.com/onmk613/kphase/internal/hostinit"
	"github.com/onmk613/kphase/internal/util/output"
)

// fakeHost 是内存文件系统/挂载点。
type fakeHost struct {
	exists      map[string]bool
	dirs        map[string][]string
	mounts      []string
	copies      [][2]string
	removed     []string
	moved       [][2]string
	unmounted   []string
	copyErr     error
	removeErrOn map[string]error
	// removeFn / unmountFn 可选地接管真实文件系统动作（需要真删文件的用例）。
	removeFn  func(ctx context.Context, path string) error
	unmountFn func(ctx context.Context, target string) error
}

func newFakeHost() *fakeHost {
	return &fakeHost{exists: map[string]bool{}, dirs: map[string][]string{}, removeErrOn: map[string]error{}}
}

func (f *fakeHost) Exists(path string) bool { return f.exists[path] }

func (f *fakeHost) CopyTree(_ context.Context, src, dst string) error {
	if f.copyErr != nil {
		return f.copyErr
	}
	f.copies = append(f.copies, [2]string{src, dst})
	return nil
}

func (f *fakeHost) RemoveAll(ctx context.Context, path string) error {
	if err := f.removeErrOn[path]; err != nil {
		return err
	}
	if f.removeFn != nil {
		if err := f.removeFn(ctx, path); err != nil {
			return err
		}
	}
	delete(f.exists, path)
	f.removed = append(f.removed, path)
	return nil
}

func (f *fakeHost) ListMounts(_ context.Context, _ string) ([]string, error) { return f.mounts, nil }

func (f *fakeHost) Unmount(ctx context.Context, target string) error {
	f.unmounted = append(f.unmounted, target)
	if f.unmountFn != nil {
		return f.unmountFn(ctx, target)
	}
	return nil
}

func (f *fakeHost) hasRemoved(path string) bool {
	return slices.Contains(f.removed, path)
}

// fakeNetwork 记录网络清理清单。
type fakeNetwork struct {
	calls   int
	targets []NetworkTargets
	err     error
}

func (f *fakeNetwork) CleanNetwork(_ context.Context, targets NetworkTargets) error {
	f.calls++
	f.targets = append(f.targets, targets)
	return f.err
}

// fakeRuntime / fakeHostInit 记录"是否被调用"。

type fakeHostInit struct {
	calls   int
	paths   []constants.Paths
	revertE error
}

func (f *fakeHostInit) Revert(_ context.Context, paths constants.Paths) error {
	f.calls++
	f.paths = append(f.paths, paths)
	return f.revertE
}

// fakeRunner 记录 systemctl 调用。
type fakeRunner struct {
	calls  []string
	active map[string]bool
}

func newFakeRunner() *fakeRunner { return &fakeRunner{active: map[string]bool{}} }

func (f *fakeRunner) Run(_ context.Context, name string, args ...string) ([]byte, error) {
	call := name + " " + strings.Join(args, " ")
	f.calls = append(f.calls, call)
	switch {
	case name == "systemctl" && len(args) > 1 && args[0] == "is-active":
		if f.active[strings.TrimSuffix(args[1], ".service")] {
			return []byte("active\n"), nil
		}
		return []byte("inactive\n"), nil
	case name == "ctr" && len(args) >= 4 && args[0] == "-n" && args[2] == "tasks" && args[3] == "list":
		return []byte("ctr-1\n"), nil
	case name == "ctr" && len(args) >= 6 && args[0] == "--address" && args[2] == "-n" && args[4] == "tasks" && args[5] == "list":
		return []byte("ctr-1\n"), nil
	}
	return nil, nil
}

func (f *fakeRunner) hasPrefix(prefix string) bool {
	for _, call := range f.calls {
		if strings.HasPrefix(call, prefix) {
			return true
		}
	}
	return false
}

// harness 组装一次 reset 所需的全部 fake。
type harness struct {
	root    string
	paths   constants.Paths
	host    *fakeHost
	network *fakeNetwork
	hostin  *fakeHostInit
	runner  *fakeRunner
	opts    *Options
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	paths := constants.Paths{Root: t.TempDir()}
	h := &harness{
		root:    paths.Root,
		paths:   paths,
		host:    newFakeHost(),
		network: &fakeNetwork{},
		hostin:  &fakeHostInit{},
		runner:  newFakeRunner(),
	}
	h.runner.active["kubelet"] = true
	for _, unit := range ControlPlaneUnits {
		h.runner.active[strings.TrimSuffix(unit, ".service")] = true
	}

	h.host.exists[paths.PKI()] = true
	h.host.exists[paths.Kubernetes()] = true
	h.host.exists[paths.Kphase()] = true
	h.host.exists[paths.NodeConfig()] = true
	h.host.exists[paths.ClusterConfig()] = true
	h.host.exists[paths.Desired()] = true
	h.host.exists[paths.Kubelet()] = true
	h.host.exists[paths.EtcdData()] = true
	h.host.exists[paths.ManifestPath("kube-apiserver")] = true
	h.host.dirs[paths.Manifests()] = []string{"kube-apiserver.yaml", "etcd.yaml"}
	h.host.mounts = []string{
		filepath.Join(paths.Kubelet(), "pods", "1", "volumes"),
		filepath.Join(paths.Kubelet(), "pods", "2", "volumes"),
	}

	h.opts = &Options{
		Paths:     paths,
		CNIPlugin: clusterconfig.PluginKubeRouter,
		Now:       func() time.Time { return time.Date(2024, 5, 1, 12, 0, 0, 0, time.UTC) },
		Report:    output.Discard(),
		Deps: Deps{
			Runner:   h.runner,
			Host:     h.host,
			Network:  h.network,
			HostInit: h.hostin,
		},
	}
	return h
}

func TestRunExecutesFiveStepsInOrder(t *testing.T) {
	h := newHarness(t)
	res, err := Run(context.Background(), h.opts)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	var got []string
	for _, step := range res.Steps {
		got = append(got, string(step.Step))
		if !step.Done {
			t.Fatalf("步骤 %s 未完成：%s", step.Step, step.Error)
		}
	}
	want := []string{"control-plane", "kubelet", "network", "data", "runtime"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("步骤顺序不符：%v", got)
	}

	// 1. 控制面 unit 停止并禁用。
	for _, unit := range ControlPlaneUnits {
		if !h.runner.hasPrefix("systemctl stop " + unit) {
			t.Fatalf("未停止 %s：%v", unit, h.runner.calls)
		}
		if !h.runner.hasPrefix("systemctl disable " + unit) {
			t.Fatalf("未禁用 %s：%v", unit, h.runner.calls)
		}
	}
	// 3. kubelet 停止 + Pod 停止 + 卸载挂载点。
	if !h.runner.hasPrefix("systemctl stop kubelet.service") {
		t.Fatalf("未停止 kubelet：%v", h.runner.calls)
	}
	if !h.runner.hasPrefix("ctr -n k8s.io tasks kill -s SIGKILL ctr-1") {
		t.Fatalf("未用 ctr 停止容器：%v", h.runner.calls)
	}
	if len(h.host.unmounted) != 2 {
		t.Fatalf("应卸载 2 个挂载点：%v", h.host.unmounted)
	}
	// 4. 网络清理。
	if h.network.calls != 1 {
		t.Fatalf("网络清理调用次数 = %d", h.network.calls)
	}
	// 5. PKI 备份 + 删除。
	if len(h.host.copies) != 1 || h.host.copies[0][1] != filepath.Join(h.paths.Backup(), "20240501T120000Z", "pki") {
		t.Fatalf("PKI 备份目录不符：%v", h.host.copies)
	}
	if res.BackupDir == "" {
		t.Fatal("Result.BackupDir 未设置")
	}
	for _, path := range []string{h.paths.Kubernetes(), h.paths.NodeConfig(), h.paths.ClusterConfig(), h.paths.Desired(), h.paths.Kubelet(), h.paths.EtcdData()} {
		if !h.host.hasRemoved(path) {
			t.Fatalf("应删除 %s，实际删除 %v", path, h.host.removed)
		}
	}
	if h.hostin.calls != 1 {
		t.Fatal("默认应还原主机初始化")
	}
}

func TestDryRunDeletesNothing(t *testing.T) {
	h := newHarness(t)
	h.opts.DryRun = true

	res, err := Run(context.Background(), h.opts)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if h.hostin.calls != 0 {
		t.Fatal("dry-run 不应还原主机初始化")
	}
	if h.network.calls != 0 {
		t.Fatal("dry-run 不应执行网络清理")
	}
	if len(h.host.removed) != 0 || len(h.host.unmounted) != 0 || len(h.host.moved) != 0 {
		t.Fatalf("dry-run 不应改主机：removed=%v unmounted=%v moved=%v", h.host.removed, h.host.unmounted, h.host.moved)
	}
	if len(res.WouldDelete) == 0 {
		t.Fatal("dry-run 必须输出将删除的清单")
	}
	joined := strings.Join(res.WouldDelete, "\n")
	for _, want := range []string{h.paths.Kubernetes(), h.paths.NodeConfig(), h.paths.ClusterConfig(), h.paths.Desired(), h.paths.Kubelet(), h.paths.EtcdData()} {
		if !strings.Contains(joined, want) {
			t.Fatalf("将删除清单缺少 %s：\n%s", want, joined)
		}
	}
	if len(h.network.targets) != 0 {
		t.Fatal("dry-run 不应把清单交给清理器执行")
	}
}

func TestKeepDataAndKeepHostInitMatrix(t *testing.T) {
	cases := []struct {
		name         string
		keepData     bool
		keepHostInit bool
		wantDeleted  []string
		denyDeleted  []string
		wantHostInit int
	}{
		{
			name:         "默认：删数据、还原主机、不卸载运行时",
			wantDeleted:  []string{"kubelet", "etcd"},
			wantHostInit: 1,
		},
		{
			name:         "keep-data 保留数据目录",
			keepData:     true,
			denyDeleted:  []string{"kubelet", "etcd"},
			wantHostInit: 1,
		},
		{
			name:         "keep-hostinit 保留主机改动",
			keepHostInit: true,
			wantDeleted:  []string{"kubelet", "etcd"},
			wantHostInit: 0,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.opts.KeepData = tc.keepData
			h.opts.KeepHostInit = tc.keepHostInit

			res, err := Run(context.Background(), h.opts)
			if err != nil {
				t.Fatalf("Run: %v", err)
			}
			for _, want := range tc.wantDeleted {
				var path string
				switch want {
				case "kubelet":
					path = h.paths.Kubelet()
				case "etcd":
					path = h.paths.EtcdData()
				}
				if !h.host.hasRemoved(path) {
					t.Fatalf("应删除 %s，实际 %v", path, h.host.removed)
				}
			}
			for _, deny := range tc.denyDeleted {
				var path string
				switch deny {
				case "kubelet":
					path = h.paths.Kubelet()
				case "etcd":
					path = h.paths.EtcdData()
				}
				if h.host.hasRemoved(path) {
					t.Fatalf("--keep-data 不应删除 %s", path)
				}
				if !strings.Contains(strings.Join(res.Skipped, "\n"), path) {
					t.Fatalf("Result.Skipped 应说明保留了 %s：%v", path, res.Skipped)
				}
			}
			if h.hostin.calls != tc.wantHostInit {
				t.Fatalf("主机初始化还原调用 = %d，期望 %d", h.hostin.calls, tc.wantHostInit)
			}
		})
	}
}

func TestPKIBackupFailureAbortsDeletion(t *testing.T) {
	h := newHarness(t)
	h.host.copyErr = errors.New("磁盘已满")

	_, err := Run(context.Background(), h.opts)
	if err == nil {
		t.Fatal("PKI 备份失败时 Run 必须返回错误")
	}
	if !strings.Contains(err.Error(), "deletion aborted") {
		t.Fatalf("错误应说明已中止删除：%v", err)
	}
	if len(h.host.removed) != 0 {
		t.Fatalf("备份失败后不得删除任何东西：%v", h.host.removed)
	}
	if h.hostin.calls != 0 {
		t.Fatal("备份失败后不应执行第 5 步")
	}
}

func TestNetworkFailureStillDeletesData(t *testing.T) {
	h := newHarness(t)
	h.network.err = errors.New("权限不足")

	res, err := Run(context.Background(), h.opts)
	if err == nil {
		t.Fatal("网络清理失败时必须返回非零结果")
	}
	if len(res.NetworkErrors) == 0 {
		t.Fatal("Result.NetworkErrors 应记录失败项")
	}
	if !h.host.hasRemoved(h.paths.Kubernetes()) {
		t.Fatal("网络清理失败不应阻塞数据删除")
	}
	// Steps 里的 network 不能是 done=true：CLI 的步骤摘要要能看出未完成。
	var network StepResult
	for _, step := range res.Steps {
		if step.Step == StepNetwork {
			network = step
		}
	}
	if network.Done || !strings.Contains(network.Error, "权限不足") {
		t.Fatalf("network 步骤应标记为未完成：%+v", network)
	}
}

func TestNetworkTargetsContent(t *testing.T) {
	paths := constants.Paths{Root: ""}
	targets := DefaultNetworkTargets(paths, clusterconfig.PluginKubeRouter)
	var chains []string
	for _, item := range targets.IPTables {
		chains = append(chains, string(item.Family)+"/"+item.Table+"/"+item.Prefix)
	}
	for _, want := range []string{"ipv4/nat/KUBE-", "ipv4/filter/KUBE-", "ipv6/filter/KUBE-"} {
		if !strings.Contains(strings.Join(chains, ","), want) {
			t.Fatalf("iptables 清单缺少 %s：%v", want, chains)
		}
	}
	for _, want := range []string{"kube-ipvs0", "kube-bridge", "kube-dummy-if"} {
		if !strings.Contains(strings.Join(targets.Links, ","), want) {
			t.Fatalf("接口清单缺少 %s：%v", want, targets.Links)
		}
	}
	// 接口只按精确名字删：tun-* 这类前缀会误删用户的 VPN 接口。
	for _, link := range targets.Links {
		if strings.HasSuffix(link, "-") || link == "tun-" {
			t.Fatalf("接口清单不应含前缀项：%v", targets.Links)
		}
	}
	if strings.Join(targets.IPSetPrefixes, ",") != "kube-router-" {
		t.Fatalf("ipset 前缀应为 kube-router-：%v", targets.IPSetPrefixes)
	}
	if !targets.IPVS || !targets.RoutesViaLinks {
		t.Fatal("应清理 ipvs 与接口相关路由")
	}
	var nft []string
	for _, item := range targets.NFTables {
		nft = append(nft, item.Family+"/"+item.Name)
	}
	for _, want := range []string{"ip/kube-proxy", "ip6/kube-proxy"} {
		if !strings.Contains(strings.Join(nft, ","), want) {
			t.Fatalf("nftables 清单缺少 %s：%v", want, nft)
		}
	}
	wantPaths := []string{
		filepath.Join(paths.CNIConfig(), "10-kuberouter.conflist"),
		filepath.Join(paths.CNIConfig(), "10-kuberouter.conf"),
		filepath.Join(paths.CNIData(), "networks", "kphase"),
	}
	if !slices.Equal(targets.Paths, wantPaths) {
		t.Fatalf("CNI 清理清单应只含 kphase 自管文件：%v，want %v", targets.Paths, wantPaths)
	}
	// IPVS 只能整体清空，dry-run 清单必须把这一点说清楚。
	if desc := strings.Join(targets.Describe(), "\n"); !strings.Contains(desc, "all ipvs services") {
		t.Fatalf("清单应明示会清空全部 IPVS 服务：%s", desc)
	}
}

func TestBinaryModeStopsAndDisablesControlPlane(t *testing.T) {
	h := newHarness(t)
	for _, unit := range ControlPlaneUnits {
		h.runner.active[strings.TrimSuffix(unit, ".service")] = true
	}

	if _, err := Run(context.Background(), h.opts); err != nil {
		t.Fatalf("Run: %v", err)
	}
	for _, unit := range ControlPlaneUnits {
		if !h.runner.hasPrefix("systemctl stop " + unit) {
			t.Fatalf("未停止 %s：%v", unit, h.runner.calls)
		}
		if !h.runner.hasPrefix("systemctl disable " + unit) {
			t.Fatalf("未禁用 %s：%v", unit, h.runner.calls)
		}
	}
	if len(h.host.moved) != 0 {
		t.Fatal("binary 模式不应移动静态 Pod 清单")
	}
}

func TestRemoveFailureAbortsBeforeFurtherDeletion(t *testing.T) {
	h := newHarness(t)
	h.host.removeErrOn[h.paths.Kubernetes()] = errors.New("设备忙")

	_, err := Run(context.Background(), h.opts)
	if err == nil {
		t.Fatal("删除失败必须返回错误")
	}
	if h.host.hasRemoved(h.paths.NodeConfig()) {
		t.Fatal("删除失败后不应继续删除后续路径")
	}
}

func TestHostInitRevertFailureIsReportedAsWarning(t *testing.T) {
	h := newHarness(t)
	h.hostin.revertE = errors.New("有 2 项不可自动还原")

	res, err := Run(context.Background(), h.opts)
	if err != nil {
		t.Fatalf("主机初始化还原不完整不应让 reset 失败：%v", err)
	}
	if len(res.Warnings) == 0 {
		t.Fatal("还原不完整必须出现在 Warnings 里")
	}
}

// TestRemovalGuards 固定破坏性删除的守卫：系统目录、根目录、相对路径、
// 含 ".." 的路径都被拒绝；测试根下的路径按生产布局判定（/etc 仍被拒绝）。
func TestRemovalGuards(t *testing.T) {
	for _, bad := range []string{"", "/", "relative/path", "/etc", "/var/lib", "/etc/kubernetes/..", "/usr/local/kphase/../.."} {
		if err := assertRemovable(constants.Paths{}, bad); err == nil {
			t.Fatalf("assertRemovable(%q) 应当报错", bad)
		}
	}
	for _, ok := range []string{"/etc/kubernetes", "/var/lib/etcd", "/usr/local/kphase", "/var/lib/kubelet/pods/x/volumes/y"} {
		if err := assertRemovable(constants.Paths{}, ok); err != nil {
			t.Fatalf("受管路径 %q 不应被拒绝：%v", ok, err)
		}
	}
	// 测试根：同一个逻辑路径得到同样的判定。
	paths := constants.Paths{Root: "/tmp/root"}
	if err := assertRemovable(paths, "/tmp/root/etc/kubernetes"); err != nil {
		t.Fatalf("测试根下的受管路径不应被拒绝：%v", err)
	}
	if err := assertRemovable(paths, "/tmp/root/etc"); err == nil {
		t.Fatal("测试根下的 /etc 也必须被拒绝")
	}
	if err := assertRemovable(paths, "/tmp/other/etc/kubernetes"); err == nil {
		t.Fatal("不在根目录下的路径必须被拒绝")
	}
	if err := assertRemovableAll(paths, "/tmp/root/etc/kubernetes", "/tmp/root/var/lib"); err == nil {
		t.Fatal("AssertRemovableAll 应在第二个目标上失败")
	}
}

// TestRunRejectsUnsafeTargetsBeforeTouchingHost 固定 P0 守卫：Paths 指向系统目录
// 或 unit 名不合法时，Run 必须在任何 systemctl/删除之前失败。
func TestRunRejectsUnsafeTargetsBeforeTouchingHost(t *testing.T) {
	h := newHarness(t)
	h.paths = constants.Paths{Root: h.root}.WithKphaseDir("/etc").WithDataDirs("/var/lib", "/var/lib/etcd")
	h.opts.Paths = h.paths
	h.opts.Purge = true
	res, err := Run(context.Background(), h.opts)
	if err == nil {
		t.Fatal("系统目录作为目标时 Run 必须拒绝")
	}
	if len(h.runner.calls) != 0 || len(h.host.removed) != 0 || h.hostin.calls != 0 {
		t.Fatalf("守卫必须在任何主机动作之前生效：calls=%v removed=%v", h.runner.calls, h.host.removed)
	}
	if res == nil || res.Purge != true {
		t.Fatalf("拒绝时也应返回 Result 供 CLI 输出：%+v", res)
	}
}

// TestUnitFilePathRejectsBadUnitName 固定 unit 路径守卫：unit 名拼进
// /etc/systemd/system 后会被 RemoveAll，含路径分隔符或 ".." 时必须报错。
func TestUnitFilePathRejectsBadUnitName(t *testing.T) {
	paths := constants.Paths{Root: "/tmp/root"}
	for _, bad := range []string{"../../etc/passwd", "foo/bar.service", "", "kubelet", "a b.service"} {
		if _, err := unitFilePath(paths, bad); err == nil {
			t.Fatalf("unitFilePath(%q) 应当报错", bad)
		}
	}
	got, err := unitFilePath(paths, "kubelet.service")
	if err != nil {
		t.Fatalf("合法 unit 名: %v", err)
	}
	if got != "/tmp/root/etc/systemd/system/kubelet.service" {
		t.Fatalf("unit 路径 = %q", got)
	}
}

func TestUnitAndBinaryPathsAreRooted(t *testing.T) {
	paths := constants.Paths{Root: "/tmp/root"}
	got, err := unitFilePath(paths, "kubelet.service")
	if err != nil {
		t.Fatalf("unitFilePath: %v", err)
	}
	if got != "/tmp/root/etc/systemd/system/kubelet.service" {
		t.Fatalf("unit 路径 = %q", got)
	}
	if got := filepath.Join(paths.LocalBin(), "kubelet"); got != "/tmp/root/usr/local/bin/kubelet" {
		t.Fatalf("二进制路径 = %q", got)
	}
}

func TestUnescapeMount(t *testing.T) {
	if got := unescapeMount(`/var/lib/kubelet/pods/a\040b`); got != "/var/lib/kubelet/pods/a b" {
		t.Fatalf("转义还原失败：%q", got)
	}
	if got := unescapeMount("/var/lib/kubelet"); got != "/var/lib/kubelet" {
		t.Fatalf("无转义时不应改变：%q", got)
	}
}

// TestMountPrefixRespectsPathBoundary 固定 P2-7：/var/lib/kubelet 的清理
// 不能把 /var/lib/kubelet2、/var/lib/kubelet-data 这类前缀相同的无关挂载
// 也当成子挂载卸载。
func TestMountPrefixRespectsPathBoundary(t *testing.T) {
	if !isMountUnderPrefix("/var/lib/kubelet/pods/1", "/var/lib/kubelet") ||
		!isMountUnderPrefix("/var/lib/kubelet", "/var/lib/kubelet") {
		t.Fatal("真正的子挂载/本身应匹配")
	}
	for _, mount := range []string{"/var/lib/kubelet2", "/var/lib/kubelet-data/x"} {
		if isMountUnderPrefix(mount, "/var/lib/kubelet") {
			t.Errorf("前缀相似的无关挂载 %s 不应匹配 /var/lib/kubelet", mount)
		}
	}
}

func TestStepNamesMatchSpec(t *testing.T) {
	order := []Step{StepControlPlane, StepKubelet, StepNetwork, StepData, StepRuntime}
	names := []string{"control-plane", "kubelet", "network", "data", "runtime"}
	for i, step := range order {
		if string(step) != names[i] {
			t.Fatalf("步骤 %d 名称不符：%q != %q", i, step, names[i])
		}
	}
	if fmt.Sprint(StepData) != "data" {
		t.Fatal("StepData 的字符串形式应为 data")
	}
}

// TestDefaultNetworkTargetsCoverReinstallTraps 锁住重装时必踩的坑：
//   - kube-bridge（以及旧 kphase0）：kube-router 的 CNI 网桥。不删它，重装到
//     新集群时 bridge 插件会报 IP 冲突，Pod 永远起不来。
//   - 只清 kphase 自己的 CNI conflist 与 host-local 网络状态，绝不整目录
//     删除 /etc/cni/net.d 或 /var/lib/cni（plugin:none 时那是第三方 CNI 的）。
func TestDefaultNetworkTargetsCoverReinstallTraps(t *testing.T) {
	paths := constants.Paths{Root: "/"}
	targets := DefaultNetworkTargets(paths, clusterconfig.PluginKubeRouter)

	hasLink := false
	for _, l := range targets.Links {
		if l == "kphase0" {
			hasLink = true
		}
	}
	if !hasLink {
		t.Fatalf("清理目标必须包含 kphase0 网桥，实际：%v", targets.Links)
	}
	desc := strings.Join(targets.Describe(), "、")
	for _, want := range []string{
		filepath.Join(paths.CNIConfig(), "10-kuberouter.conflist"),
		filepath.Join(paths.CNIData(), "networks", "kphase"),
	} {
		if !strings.Contains(desc, want) {
			t.Errorf("清理目标缺少 %s：%s", want, desc)
		}
	}
	for _, thirdParty := range []string{
		"1-cilium.conflist",
		filepath.Join(paths.CNIData(), "networks", "cilium"),
	} {
		if strings.Contains(desc, thirdParty) {
			t.Errorf("不应清理第三方 CNI 文件 %s：%s", thirdParty, desc)
		}
	}
	if none := DefaultNetworkTargets(paths, clusterconfig.PluginNone); len(none.Paths) != 0 {
		t.Fatalf("plugin=none 不得清任何 CNI 配置/状态：%v", none.Paths)
	}
}

// 默认 reset 只停服务，不删除 /usr/local/bin 与 /opt/cni/bin：
// 删除已被其他组件引用的二进制会让 containerd/kubelet 进入 203/EXEC 循环。
func TestDefaultResetPreservesInstalledBinaries(t *testing.T) {
	h := newHarness(t)
	binaries := []string{
		h.paths.Resolve("/usr/local/bin/containerd"),
		h.paths.Resolve("/usr/local/bin/kubelet"),
		filepath.Join(h.paths.CNIBin(), "bridge"),
	}
	for _, path := range binaries {
		h.host.exists[path] = true
	}

	if _, err := Run(context.Background(), h.opts); err != nil {
		t.Fatalf("Run: %v", err)
	}
	for _, path := range binaries {
		if h.host.hasRemoved(path) {
			t.Fatalf("默认 reset 不应删除 %s", path)
		}
	}
	// containerd 监视 /etc/cni/net.d；默认保留运行时的情况下目录必须留着。
	if _, err := os.Stat(h.paths.CNIConfig()); err != nil {
		t.Fatalf("默认 reset 应保留 CNI 配置目录: %v", err)
	}

	targets, err := deletionList(h.opts)
	if err != nil {
		t.Fatalf("deletionList: %v", err)
	}
	for _, path := range binaries {
		for _, target := range targets {
			if target == path {
				t.Fatalf("deletionList 不应包含已安装二进制 %s", path)
			}
		}
	}
}

// TestDataBacksUpEncryptionConfig 固定 P0-8：
// reset 必须同时备份 /etc/kubernetes/encryption；只备份 PKI 时，
// --keep-data 保留下来的 etcd 数据里所有 Secret 都无法再解密。
func TestDataBacksUpEncryptionConfig(t *testing.T) {
	h := newHarness(t)
	h.host.exists[h.paths.EncryptionConfig()] = true
	res, err := Run(context.Background(), h.opts)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	want := filepath.Join(h.paths.Backup(), "20240501T120000Z", "encryption")
	found := false
	for _, cp := range h.host.copies {
		if cp[1] == want {
			found = true
		}
	}
	if !found {
		t.Fatalf("未备份 encryption 配置到 %s：%v", want, h.host.copies)
	}
	if res.BackupDir == "" {
		t.Fatal("Result.BackupDir 未设置")
	}
}

// TestPurgeDeletionListIncludesRuntimeArtifacts 固定 --purge 的范围：
// 运行二进制、CNI、containerd 配置/数据、/usr/local/kphase 与运行时 unit 都必须在清单里。
func TestPurgeDeletionListIncludesRuntimeArtifacts(t *testing.T) {
	h := newHarness(t)
	h.opts.Purge = true
	h.opts.ContainerdDataDir = "/var/lib/containerd"

	for _, p := range []string{
		filepath.Join(h.paths.LocalBin(), "kubelet"),
		filepath.Join(h.paths.CNIBin(), "bridge"),
		filepath.Join(h.paths.Resolve("/etc/containerd"), "config.toml"),
	} {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("x"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	unitPath, err := unitFilePath(h.paths, "containerd.service")
	if err != nil {
		t.Fatal(err)
	}
	list, err := deletionList(h.opts)
	if err != nil {
		t.Fatalf("deletionList: %v", err)
	}
	for _, want := range []string{
		h.paths.LocalBin() + "/kubelet",
		h.paths.CNIBin() + "/bridge",
		h.paths.Kphase(),
		h.paths.Resolve("/etc/containerd"),
		h.paths.Resolve("/var/lib/containerd"),
		unitPath,
	} {
		if !slices.Contains(list, want) {
			t.Fatalf("--purge 清单缺少 %s：%v", want, list)
		}
	}
}

// TestPurgeRunRemovesAllManagedTargets 验证实际执行：运行二进制/CNI/数据目录被删；
// PKI 备份路径记录在 <kphase-root>/backup（成功 purge 时随根目录一起删除）。
func TestPurgeRunRemovesAllManagedTargets(t *testing.T) {
	h := newHarness(t)
	h.opts.Purge = true
	h.opts.ContainerdDataDir = "/var/lib/containerd"
	for _, p := range []string{
		filepath.Join(h.paths.LocalBin(), "kubelet"),
		filepath.Join(h.paths.CNIBin(), "bridge"),
		filepath.Join(h.paths.Kphase(), "artifacts", "v1", "meta.json"),
		h.paths.Resolve("/var/lib/containerd"),
	} {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("x"), 0o755); err != nil {
			t.Fatal(err)
		}
		h.host.exists[p] = true
	}
	h.host.exists[h.paths.Resolve("/var/lib/containerd")] = true
	res, err := Run(context.Background(), h.opts)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.BackupBase == "" || !strings.Contains(res.BackupBase, "usr/local/kphase/backup") {
		t.Fatalf("purge 备份目录 %q 应在 kphase 根目录下", res.BackupBase)
	}
	for _, p := range []string{
		filepath.Join(h.paths.LocalBin(), "kubelet"),
		filepath.Join(h.paths.CNIBin(), "bridge"),
		h.paths.Kphase(),
		h.paths.Resolve("/var/lib/containerd"),
	} {
		if !h.host.hasRemoved(p) {
			t.Errorf("purge 未删除 %s", p)
		}
	}
}

// TestNetworkCleanupStopsContainerdAndRebuildsCNIDirs 固定：CleanNetwork 会删 CNI
// 目录，非 purge 的 reset 先停 containerd，再重建空目录，否则 containerd 的
// cni monitor 会因目录消失而 fatal。
func TestNetworkCleanupStopsContainerdAndRebuildsCNIDirs(t *testing.T) {
	h := newHarness(t)
	h.runner.active["containerd"] = true
	// 模拟 CleanNetwork 删掉了目录。
	for _, dir := range []string{h.paths.CNIConfig(), h.paths.CNIData()} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	h.network.err = nil
	h.opts.Deps.Network = &deletingNetwork{t: t, dirs: []string{h.paths.CNIConfig(), h.paths.CNIData()}}
	if _, err := Run(context.Background(), h.opts); err != nil {
		t.Fatalf("Run: %v", err)
	}
	for _, dir := range []string{h.paths.CNIConfig(), h.paths.CNIData()} {
		info, err := os.Stat(dir)
		if err != nil || !info.IsDir() {
			t.Fatalf("reset 后 CNI 目录 %s 必须存在: %v", dir, err)
		}
	}
	if !h.runner.hasPrefix("systemctl stop containerd.service") {
		t.Fatalf("非 purge 的 reset 也必须停 containerd：%v", h.runner.calls)
	}
}

// deletingNetwork 是会真的删除目标目录的 NetworkCleaner（验证重建逻辑）。
type deletingNetwork struct {
	t    *testing.T
	dirs []string
}

func (d *deletingNetwork) CleanNetwork(_ context.Context, _ NetworkTargets) error {
	for _, dir := range d.dirs {
		if err := os.RemoveAll(dir); err != nil {
			d.t.Fatalf("CleanNetwork 删除 %s: %v", dir, err)
		}
	}
	return nil
}

// TestPurgeKeepsBackupWhenHostInitRevertFails 固定：--purge 下主机初始化还原有失败项时，
// kphase 根目录下除 backup/ 之外全部删除，备份（含刚写入的 PKI）保留并打印路径。
func TestPurgeKeepsBackupWhenHostInitRevertFails(t *testing.T) {
	h := newHarness(t)
	h.opts.Purge = true
	h.hostin.revertE = errors.New("有 2 项不可自动还原")
	// 真实目录结构：根目录下有 artifacts/ 与 backup/<ts>/pki/ca.crt。
	root := h.paths.Kphase()
	for _, p := range []string{
		filepath.Join(root, "artifacts", "v1", "meta.json"),
		filepath.Join(root, "backup", "20240501T120000Z", "pki", "ca.crt"),
	} {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		h.host.exists[p] = true
	}
	h.host.removeFn = func(_ context.Context, path string) error { return os.RemoveAll(path) }

	res, err := Run(context.Background(), h.opts)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if h.host.hasRemoved(root) {
		t.Fatal("还原失败时不得整体删除 kphase 根目录")
	}
	if _, err := os.Stat(filepath.Join(root, "backup", "20240501T120000Z", "pki", "ca.crt")); err != nil {
		t.Fatalf("还原失败时必须保留备份目录: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "artifacts")); !os.IsNotExist(err) {
		t.Fatalf("根目录下除 backup 之外应被删除: %v", err)
	}
	joined := strings.Join(res.Warnings, "\n")
	if !strings.Contains(joined, h.paths.Backup()) {
		t.Fatalf("Warnings 应打印保留的备份路径：%v", res.Warnings)
	}
}

// TestPurgeDeletesBackupAfterOnlyNonRevertibleItems 固定 P1-4：正常首装会
// journal 目录/模块等“不可自动还原”项，但这不是还原失败。purge 必须继续
// 删除含 CA 私钥/encryption key 的 backup，而不是每次都以手工处理为名留下。
func TestPurgeDeletesBackupAfterOnlyNonRevertibleItems(t *testing.T) {
	h := newHarness(t)
	h.opts.Purge = true
	h.hostin.revertE = &hostinit.ResetIncompleteError{NonRevertible: []string{"dir /etc/kubernetes/pki"}}
	root := h.paths.Kphase()
	backupFile := filepath.Join(root, "backup", "20240501T120000Z", "pki", "ca.crt")
	if err := os.MkdirAll(filepath.Dir(backupFile), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(backupFile, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	h.host.removeFn = func(_ context.Context, path string) error { return os.RemoveAll(path) }
	h.host.exists[backupFile] = true

	res, err := Run(context.Background(), h.opts)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !h.host.hasRemoved(root) {
		t.Fatalf("只有不可自动还原项时 purge 必须删除整个根目录（含 backup）：removed=%v", h.host.removed)
	}
	if _, err := os.Stat(backupFile); !os.IsNotExist(err) {
		t.Fatalf("含 CA 私钥的备份应被删除: %v", err)
	}
	if !strings.Contains(strings.Join(res.Warnings, "\n"), "host-init revert incomplete") {
		t.Fatalf("不可还原项仍必须向运维告警：%v", res.Warnings)
	}
}

// TestPurgeSaysBackupIsNotKept 固定 --purge 的备份提示：dry-run 与真实执行都要
// 明说备份随根目录一起删除，而不是只打印"备份目录：…"。
func TestPurgeSaysBackupIsNotKept(t *testing.T) {
	for _, dryRun := range []bool{true, false} {
		h := newHarness(t)
		h.opts.Purge = true
		h.opts.DryRun = dryRun
		report := &recordingReporter{}
		h.opts.Report = report
		if _, err := Run(context.Background(), h.opts); err != nil {
			t.Fatalf("Run(dryRun=%v): %v", dryRun, err)
		}
		joined := strings.Join(report.infos, "\n")
		if !strings.Contains(joined, "deleted with") {
			t.Fatalf("--purge 应明示备份随根目录删除，实际输出：\n%s", joined)
		}
		if dryRun && !report.contains("backing up") {
			t.Fatalf("dry-run 仍应列出备份动作：%s", joined)
		}
	}
}

// TestKubeletRootMountIsKept 固定：kubelet 根目录本身是独立挂载点时不卸载、
// 不删除目录本身，只清空内容并给出提示。
func TestKubeletRootMountIsKept(t *testing.T) {
	h := newHarness(t)
	root := h.paths.Kubelet()
	for _, p := range []string{filepath.Join(root, "pods", "1", "x.yaml"), filepath.Join(root, "plugins", "y")} {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	h.host.mounts = []string{root, filepath.Join(root, "pods", "1", "volumes")}
	h.host.removeFn = func(_ context.Context, path string) error { return os.RemoveAll(path) }
	res, err := Run(context.Background(), h.opts)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if slices.Contains(h.host.unmounted, root) {
		t.Fatalf("kubelet 根目录挂载点不应被卸载：%v", h.host.unmounted)
	}
	if !slices.Contains(h.host.unmounted, filepath.Join(root, "pods", "1", "volumes")) {
		t.Fatalf("子挂载点仍应被卸载：%v", h.host.unmounted)
	}
	if info, err := os.Stat(root); err != nil || !info.IsDir() {
		t.Fatalf("kubelet 根目录本身应保留: %v", err)
	}
	entries, _ := os.ReadDir(root)
	if len(entries) != 0 {
		t.Fatalf("根目录内容应被清空，实际 %d 项", len(entries))
	}
	if !slices.Contains(res.Warnings, root+" is a separate mount point; the mount and directory were kept") {
		t.Fatalf("应给出保留提示：%v", res.Warnings)
	}
}

// TestPodStopperUsesDefaultContainerdSocket 固定 ctr 使用 containerd 的默认 socket。
func TestPodStopperUsesDefaultContainerdSocket(t *testing.T) {
	if got := (podStopper{}).commandLine("tasks", "list", "-q"); got != "ctr -n k8s.io tasks list -q" {
		t.Fatalf("空 socket 不应传 --address：%q", got)
	}

	h := newHarness(t)
	if _, err := Run(context.Background(), h.opts); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !h.runner.hasPrefix("ctr -n k8s.io tasks kill -s SIGKILL ctr-1") {
		t.Fatalf("ctr 停止容器应使用默认 socket：%v", h.runner.calls)
	}
}

// recordingReporter 收集 Info 消息供断言。
type recordingReporter struct{ infos []string }

func (r *recordingReporter) Debugf(string, ...any)   {}
func (r *recordingReporter) Errorf(string, ...any)   {}
func (r *recordingReporter) Warnf(string, ...any)    {}
func (r *recordingReporter) Step(string) func(error) { return func(error) {} }
func (r *recordingReporter) Result(bool, string, ...any) {
}
func (r *recordingReporter) Infof(format string, args ...any) {
	r.infos = append(r.infos, fmt.Sprintf(format, args...))
}
func (r *recordingReporter) contains(sub string) bool {
	return slices.ContainsFunc(r.infos, func(m string) bool { return strings.Contains(m, sub) })
}
