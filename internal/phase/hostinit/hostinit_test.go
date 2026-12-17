package hostinit

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/onmk613/kphase/internal/bom"
	clusterconfig "github.com/onmk613/kphase/internal/config"
	"github.com/onmk613/kphase/internal/constants"
	"github.com/onmk613/kphase/internal/hostinit"
	"github.com/onmk613/kphase/internal/phase"
	"github.com/onmk613/kphase/internal/util/fsutil"
	"github.com/onmk613/kphase/internal/util/output"
)

// fakeApplier 是内存中的主机。
type fakeApplier struct {
	files    map[string][]byte
	sysctls  map[string]string
	modules  []string
	commands []string
	// ops 记录全部会改主机的动作（写文件/sysctl/模块/命令），供断言"只做了该做的"。
	ops     []string
	failOn  string
	written map[string]int
}

func newFakeApplier() *fakeApplier {
	return &fakeApplier{files: map[string][]byte{}, sysctls: map[string]string{}, written: map[string]int{}}
}

func (f *fakeApplier) opsReset() { f.ops = nil }

func (f *fakeApplier) WriteFile(_ context.Context, path string, content []byte, _ os.FileMode) error {
	if f.failOn == "write" {
		return errors.New("read-only filesystem")
	}
	f.ops = append(f.ops, "write:"+path)
	f.written[path]++
	f.files[path] = append([]byte(nil), content...)
	return nil
}

func (f *fakeApplier) RemoveFile(_ context.Context, path string) error {
	f.ops = append(f.ops, "remove:"+path)
	delete(f.files, path)
	return nil
}

func (f *fakeApplier) Sysctl(_ context.Context, k, v string) error {
	f.ops = append(f.ops, "sysctl:"+k)
	f.sysctls[k] = v
	return nil
}
func (f *fakeApplier) LoadModule(_ context.Context, name string) error {
	f.ops = append(f.ops, "module:"+name)
	f.modules = append(f.modules, name)
	return nil
}
func (f *fakeApplier) RunCommand(_ context.Context, name string, args ...string) error {
	f.ops = append(f.ops, "cmd:"+strings.Join(args, " "))
	f.commands = append(f.commands, name+" "+strings.Join(args, " "))
	return nil
}
func (f *fakeApplier) ReadFile(_ context.Context, path string) ([]byte, error) {
	data, ok := f.files[path]
	if !ok {
		return nil, os.ErrNotExist
	}
	return data, nil
}
func (f *fakeApplier) MakeDir(context.Context, string, os.FileMode) error { return nil }

// ModuleLoaded 实现 hostinit.ModuleProbe：执行过 LoadModule 的模块视为已加载。
func (f *fakeApplier) ModuleLoaded(_ context.Context, name string) (bool, error) {
	if slices.Contains(f.modules, name) {
		return true, nil
	}
	return false, nil
}
func (f *fakeApplier) ReadSysctl(_ context.Context, k string) (string, error) {
	if v, ok := f.sysctls[k]; ok {
		return v, nil
	}
	return "", os.ErrNotExist
}

func testContext(t *testing.T) *phase.Context {
	t.Helper()
	cluster := &clusterconfig.Cluster{}
	cluster.Cluster.Hosts = []clusterconfig.Host{
		{Name: "m1", Address: "10.0.0.1", Roles: []clusterconfig.Role{clusterconfig.RoleMaster}},
		{Name: "w1", Address: "10.0.0.11", Roles: []clusterconfig.Role{clusterconfig.RoleWorker}},
	}
	cluster.Node.Host.KernelModules = []string{"overlay", "br_netfilter"}
	cluster.Node.Host.Sysctls = map[string]string{"net.ipv4.ip_forward": "1"}
	clusterconfig.SetDefaults(cluster)
	host, _ := cluster.Cluster.Hosts.FindHost("m1")
	return &phase.Context{
		Cluster: cluster, Host: host, BOM: bom.MustLoad(),
		Paths: constants.Paths{Root: t.TempDir()}, Release: bom.MustLoad().Release,
		Report: output.Discard(), Now: time.Now,
	}
}

// TestCorruptJournalIsPreserved 守住 reset 的可还原性：hostinit.json 损坏时
// 不能被"当成没有记录"再整份覆盖，否则 /etc/hosts、sysctl、时区等 Before 值
// 永久丢失，`kphase reset` 之后再也回不到原状。改名备份只在 Run 的写入前发生；
// Check/journal() 必须只读。
func TestCorruptJournalIsPreserved(t *testing.T) {
	pc := testContext(t)
	path := pc.Paths.HostInitRecord()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	const corrupt = "{ this is not a valid journal"
	if err := os.WriteFile(path, []byte(corrupt), 0o600); err != nil {
		t.Fatal(err)
	}

	// Check 路径：只读，不改名、不写入。
	got := (&Phase{}).journal(pc)
	if got == nil || len(got.Entries) != 0 || got.Path != path {
		t.Fatalf("损坏记录应重建成指向同一路径的空 journal：%+v", got)
	}
	done, err := (&Phase{Applier: newFakeApplier()}).Check(context.Background(), pc)
	if err != nil || done {
		t.Fatalf("损坏记录时 Check 应为 (false, nil)，得到 (%v, %v)", done, err)
	}
	if data, _ := os.ReadFile(path); string(data) != corrupt {
		t.Fatalf("Check/journal() 不得改动损坏文件：%q", data)
	}
	if entries, _ := os.ReadDir(filepath.Dir(path)); len(entries) != 1 {
		t.Fatalf("Check 不应生成备份文件：%v", entries)
	}

	// Run 路径：写入前改名备份，再用注入的时钟生成文件名。
	pc.Now = func() time.Time { return time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC) }
	ap := newFakeApplier()
	if err := (&Phase{Applier: ap}).Run(context.Background(), pc); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("Run 后应重建记录: %v", err)
	}
	backup := path + ".corrupt-" + fsutil.Timestamp(pc.Clock())
	data, err := os.ReadFile(backup)
	if err != nil {
		t.Fatalf("损坏的 hostinit.json 必须在 Run 写入前改名备份: %v", err)
	}
	if string(data) != corrupt {
		t.Fatalf("备份内容被改写：%q", data)
	}
}

// TestRunOnlyAppliesPendingSteps 固定步骤级 diff：第二次 Run 只重写漂移的步骤，
// 已在位的文件/sysctl/模块/hook 不会重写或重跑。
func TestRunOnlyAppliesPendingSteps(t *testing.T) {
	pc := testContext(t)
	pc.Cluster.Hooks.PreHostInit = []string{"echo first"}
	ap := newFakeApplier()
	p := &Phase{Applier: ap}
	ctx := context.Background()
	if err := p.Run(ctx, pc); err != nil {
		t.Fatalf("首次 Run: %v", err)
	}
	hookRuns := countCommand(ap, "sh -c echo first")
	if hookRuns != 1 {
		t.Fatalf("首次 Run 应执行 preHostInit 钩子 1 次，实际 %d", hookRuns)
	}
	// 第二次 Run：全部在位，什么都不执行。
	before := len(ap.commands) + len(ap.ops)
	if err := p.Run(ctx, pc); err != nil {
		t.Fatalf("二次 Run: %v", err)
	}
	if len(ap.commands)+len(ap.ops) != before {
		t.Fatalf("全部在位时不应重写任何步骤：commands=%v", ap.commands)
	}
	if countCommand(ap, "sh -c echo first") != 1 {
		t.Fatal("未变化的钩子不应重跑")
	}
	// 一个文件漂移：只重写它，其他步骤与钩子不动。
	modulesPath := pc.Paths.Resolve("/etc/modules-load.d/kphase.conf")
	ap.files[modulesPath] = []byte("drifted\n")
	ap.opsReset()
	if err := p.Run(ctx, pc); err != nil {
		t.Fatalf("修复 Run: %v", err)
	}
	ops := ap.ops
	if len(ops) != 1 || ops[0] != "write:"+modulesPath {
		t.Fatalf("只应重写漂移的文件，实际操作 %v", ops)
	}
	// 钩子命令变化：按摘要判定为未执行，重跑一次并记录新摘要。
	pc.Cluster.Hooks.PreHostInit = []string{"echo second"}
	if err := p.Run(ctx, pc); err != nil {
		t.Fatalf("钩子变化后的 Run: %v", err)
	}
	if countCommand(ap, "sh -c echo second") != 1 {
		t.Fatal("命令变化的钩子应重跑")
	}
	loaded, err := hostinit.Load(pc.Paths.HostInitRecord())
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, e := range loaded.Entries {
		if e.Kind == hostinit.KindHook && e.After == hookDigestOf("echo second") {
			found = true
			if e.Target != "echo second" || e.Revertible {
				t.Fatalf("hook 记录应为预览 + 摘要且不可还原：%+v", e)
			}
		}
	}
	if !found {
		t.Fatal("journal 应记录新命令的 hook 摘要")
	}
}

func countCommand(ap *fakeApplier, want string) int {
	n := 0
	for _, c := range ap.commands {
		if c == want {
			n++
		}
	}
	return n
}

func hookDigestOf(command string) string {
	h := sha256.Sum256([]byte(command))
	return "sha256:" + hex.EncodeToString(h[:])
}

func TestAppliesEverywhere(t *testing.T) {
	pc := testContext(t)
	if !(&Phase{}).Applies(pc) {
		t.Fatal("每个节点都需要 host-init")
	}
}

func TestRunAppliesPlanAndWritesJournal(t *testing.T) {
	pc := testContext(t)
	ap := newFakeApplier()
	p := &Phase{Applier: ap}
	ctx := context.Background()

	done, err := p.Check(ctx, pc)
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if done {
		t.Fatal("空 journal 时不应报告完成")
	}
	if err := p.Run(ctx, pc); err != nil {
		t.Fatalf("Run: %v", err)
	}
	// journal 落盘。
	journalPath := pc.Paths.HostInitRecord()
	if _, err := os.Stat(journalPath); err != nil {
		t.Fatalf("hostinit.json 未写入: %v", err)
	}
	loaded, err := hostinit.Load(journalPath)
	if err != nil || loaded == nil {
		t.Fatalf("Load: %v", err)
	}
	if len(loaded.Entries) == 0 {
		t.Fatal("journal 为空")
	}
	// 关键动作确实被执行。
	if len(ap.modules) == 0 {
		t.Error("未加载任何内核模块")
	}
	if _, ok := ap.sysctls["net.ipv4.ip_forward"]; !ok {
		t.Errorf("未设置 ip_forward（已设置：%v）", ap.sysctls)
	}
	if _, ok := ap.files[pc.Paths.Resolve("/etc/modules-load.d/kphase.conf")]; !ok {
		t.Error("未写入 modules-load.d")
	}
	if _, ok := ap.files[pc.Paths.Resolve("/etc/sysctl.d/99-kphase.conf")]; !ok {
		t.Error("未写入 sysctl.d")
	}
	// 再次 Check 应通过（journal 覆盖全部步骤且 swap 已关闭）。
	done, err = p.Check(ctx, pc)
	if err != nil || !done {
		t.Fatalf("Run 后 Check(done=%v err=%v)", done, err)
	}
}

func TestDryRunWritesNothing(t *testing.T) {
	pc := testContext(t)
	pc.DryRun = true
	ap := newFakeApplier()
	p := &Phase{Applier: ap}
	reg := phase.NewRegistry()
	if err := reg.Register(p); err != nil {
		t.Fatal(err)
	}
	if _, err := phase.NewRunner(reg, nil).Run(context.Background(), pc, phase.Options{}); err != nil {
		t.Fatalf("dry-run: %v", err)
	}
	if len(ap.files) != 0 || len(ap.modules) != 0 {
		t.Fatal("dry-run 不得修改主机")
	}
	if _, err := os.Stat(pc.Paths.HostInitRecord()); !os.IsNotExist(err) {
		t.Fatal("dry-run 不得写 journal")
	}
}

func TestApplyFailureIsReported(t *testing.T) {
	pc := testContext(t)
	ap := newFakeApplier()
	ap.failOn = "write"
	p := &Phase{Applier: ap}
	err := p.Run(context.Background(), pc)
	if err == nil {
		t.Fatal("写入失败必须报错")
	}
	if !strings.Contains(err.Error(), "主机变更") && !strings.Contains(err.Error(), "应用步骤") {
		t.Fatalf("错误信息应指出失败的步骤: %v", err)
	}
}

func TestPlanIsDeterministic(t *testing.T) {
	pc := testContext(t)
	p := &Phase{}
	first, err := p.steps(context.Background(), pc)
	if err != nil {
		t.Fatal(err)
	}
	second, err := p.steps(context.Background(), pc)
	if err != nil {
		t.Fatal(err)
	}
	if len(first) != len(second) {
		t.Fatalf("两次 Plan 的步骤数不同: %d vs %d", len(first), len(second))
	}
	for i := range first {
		if first[i].ID != second[i].ID {
			t.Fatalf("Plan 顺序不稳定: %s vs %s", first[i].ID, second[i].ID)
		}
	}
}

func TestApplyRealApplierWritesFiles(t *testing.T) {
	// 真实 Applier 的文件部分在 darwin 上也可用：确认 WriteFile/ReadFile 往返。
	root := t.TempDir()
	a := NewApplier()
	path := filepath.Join(root, "nested", "file.conf")
	if err := a.WriteFile(context.Background(), path, []byte("hello"), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	data, err := a.ReadFile(context.Background(), path)
	if err != nil || string(data) != "hello" {
		t.Fatalf("ReadFile = %q, err=%v", data, err)
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o644 {
		t.Fatalf("权限不正确: %v %v", info.Mode(), err)
	}
	if err := a.RemoveFile(context.Background(), path); err != nil {
		t.Fatalf("RemoveFile: %v", err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("文件未删除")
	}
}

// TestEveryPathPayloadIsRelocatedUnderRoot 保证测试根演练绝不碰真实主机。
func TestEveryPathPayloadIsRelocatedUnderRoot(t *testing.T) {
	pc := testContext(t)
	p := &Phase{}
	steps, err := p.steps(context.Background(), pc)
	if err != nil {
		t.Fatal(err)
	}
	if len(steps) == 0 {
		t.Fatal("计划为空")
	}
	for _, st := range steps {
		for _, path := range stepPaths(st) {
			if path == "" {
				continue
			}
			if !strings.HasPrefix(path, pc.Paths.Root) {
				t.Errorf("步骤 %s 的路径 %q 未重定位到 %s", st.ID, path, pc.Paths.Root)
			}
		}
	}
	// 生产环境（无 root）必须保持真实路径。
	prod := testContext(t)
	prod.Paths = constants.Paths{}
	steps, err = p.steps(context.Background(), prod)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, st := range steps {
		if p, ok := st.Payload.(hostinit.FilePayload); ok && p.Path == "/etc/modules-load.d/kphase.conf" {
			found = true
		}
	}
	if !found {
		t.Error("生产环境应使用真实 /etc/hosts 路径")
	}
}

// stepPaths 返回步骤中所有需要重定位的绝对路径字段。
func stepPaths(st hostinit.Step) []string {
	switch p := st.Payload.(type) {
	case hostinit.FilePayload:
		return []string{p.Path}
	case hostinit.DirPayload:
		return []string{p.Path}
	default:
		return nil
	}
}

func TestRunRefusesPathPrefixWithRealApplier(t *testing.T) {
	pc := testContext(t)
	err := (&Phase{}).Run(context.Background(), pc)
	if err == nil || !strings.Contains(err.Error(), "路径前缀") {
		t.Fatalf("真实 applier + 路径前缀必须拒绝执行: %v", err)
	}
}

// TestVerifyDetectsManagedFileDrift 保护受管文件的内容漂移：
// Verify 必须复用 Apply 的读/算逻辑，不能因为只看 FilePayload.Content
// 就漏掉漂移。
func TestVerifyDetectsManagedFileDrift(t *testing.T) {
	pc := testContext(t)
	ap := newFakeApplier()
	p := &Phase{Applier: ap}
	steps, err := p.steps(context.Background(), pc)
	if err != nil {
		t.Fatalf("steps: %v", err)
	}
	if err := hostinit.ApplyWithOptions(context.Background(), steps, ap, &hostinit.Journal{}, hostinit.ApplyOptions{}); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	// 内存 fake 没有真实目录，目录步骤由生产路径的 os.Stat 校验；这里只验证
	// 文件/受管区块/sysctl 等可比较项。
	var comparable []hostinit.Step
	for _, st := range steps {
		if st.Kind != hostinit.KindDir {
			comparable = append(comparable, st)
		}
	}
	ok, err := hostinit.VerifyWithJournal(context.Background(), nil, comparable, ap, true)
	if err != nil || !ok {
		t.Fatalf("Apply 后 Verify(ok=%v err=%v)", ok, err)
	}
	modulesPath := pc.Paths.Resolve("/etc/modules-load.d/kphase.conf")
	if _, ok := ap.files[modulesPath]; !ok {
		t.Fatal("计划里没有 modules-load.d 步骤")
	}
	ap.files[modulesPath] = []byte("# operator removed the managed modules\n")
	ok, err = hostinit.VerifyWithJournal(context.Background(), nil, comparable, ap, true)
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if ok {
		t.Fatal("modules-load.d 漂移后 Verify 必须为 false")
	}
}

// TestRelocateKphaseDirsToCustomDataDir 固定 --data-dir 下 host-init 不会去创建默认根目录。
func TestRelocateKphaseDirsToCustomDataDir(t *testing.T) {
	c := &phase.Context{Paths: constants.Paths{Root: ""}.WithKphaseDir("/srv/kphase")}
	steps := []hostinit.Step{{
		ID: "dir-artifacts", Kind: hostinit.KindDir,
		Payload: hostinit.DirPayload{Path: constants.ArtifactsDir, Mode: 0o755},
	}}
	got := relocate(c, steps)
	p, ok := got[0].Payload.(hostinit.DirPayload)
	if !ok {
		t.Fatalf("payload 类型 = %T", got[0].Payload)
	}
	if p.Path != "/srv/kphase/artifacts" {
		t.Fatalf("自定义 data-dir 下目录 = %q", p.Path)
	}
}

type blockingRunner struct{}

func (blockingRunner) Run(ctx context.Context, _ string, _ ...string) ([]byte, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

// TestRunCommandHonorsContextDeadline 固定 RunCommand 不再叠加自己的超时：
// hook 的超时由 hostinit.runHook 通过 ctx 传入，ctx 结束即返回。
func TestRunCommandHonorsContextDeadline(t *testing.T) {
	a := NewApplier()
	a.Runner = blockingRunner{}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	start := time.Now()
	if err := a.RunCommand(ctx, "sh", "-c", "sleep 10"); err == nil {
		t.Fatal("超时后 RunCommand 必须返回错误")
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("RunCommand 没有遵循 ctx 的 deadline，耗时 %s", elapsed)
	}
}

// TestMakeDirConvergesPermissions 固定目录权限收敛：已存在但权限不符的目录会被
// chmod 到计划值（os.MkdirAll 不会改已存在目录的权限）。
func TestMakeDirConvergesPermissions(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "pki")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	a := NewApplier()
	if err := a.MakeDir(context.Background(), dir, 0o700); err != nil {
		t.Fatalf("MakeDir: %v", err)
	}
	info, err := os.Stat(dir)
	if err != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("权限未收敛: %v %v", info.Mode().Perm(), err)
	}
	if ok, err := a.ModuleLoaded(context.Background(), ""); ok || err != nil {
		t.Fatalf("空模块名应视为未加载: %v %v", ok, err)
	}
	mode, err := a.FileMode(context.Background(), dir)
	if err != nil || mode != 0o700 {
		t.Fatalf("FileMode = %o, %v", mode, err)
	}
}
