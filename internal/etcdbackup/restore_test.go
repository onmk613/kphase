package etcdbackup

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

	"github.com/onmk613/kphase/internal/constants"
	"github.com/onmk613/kphase/internal/controlplane"
	"github.com/onmk613/kphase/internal/etcd"
	"github.com/onmk613/kphase/internal/util/output"
)

const (
	apiUnit  = constants.ComponentAPIServer + ".service"
	etcdUnit = etcd.ServiceName
)

// restoreFixture 组装一次恢复所需的全部 fake：已初始化的数据目录、运行中的
// apiserver/etcd、一份带 meta 的合法快照。
type restoreFixture struct {
	*fixture
	local   *Local
	file    string
	runner  *fakeRunner
	svc     *fakeServices
	health  controlplane.HealthChecker
	dataDir string
}

func newRestoreFixture(t *testing.T, masters int, snapshotClusterID string) *restoreFixture {
	t.Helper()
	f := newFixture(t, masters, "cid-local")
	rf := &restoreFixture{fixture: f, runner: newFakeRunner(), health: &fakeHealth{ready: true}}
	rf.svc = newFakeServices(apiUnit, etcdUnit)
	rf.runner.etcdutl(SnapshotStatus{Hash: 0x10, Revision: 100, TotalKey: 5, TotalSize: 4096, Version: "3.7.2"}, false)
	l := withTLS(f.local(t), writeFakePKI(t, f.dir))
	rf.local = l
	rf.dataDir = l.DataDir
	if err := os.MkdirAll(filepath.Join(rf.dataDir, "member", "snap"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(rf.dataDir, "member", "snap", "db"), []byte("old-db"), 0o600); err != nil {
		t.Fatal(err)
	}
	// 快照 clusterID 可以与本机不同，用来测试闸门。
	snapFixture := f
	if snapshotClusterID != "cid-local" {
		snapFixture = newFixture(t, masters, snapshotClusterID)
	}
	rf.file = filepath.Join(t.TempDir(), "snap.db")
	l2 := withTLS(snapFixture.local(t), writeFakePKI(t, snapFixture.dir))
	if _, err := Create(context.Background(), &CreateOptions{
		File: rf.file, Local: l2, Cluster: snapFixture.cluster,
		NewClient: func(etcd.Config) (SnapshotClient, error) {
			return &fakeClient{status: MemberStatus{MemberID: 1, Version: "3.7.2"}, snapshot: []byte("SNAPSHOT"), version: "3.7.2"}, nil
		},
		Store:  f.store,
		Utl:    EtcdUtl{Path: "etcdutl", Runner: rf.runner},
		Now:    fixedTime,
		Report: output.Discard(),
	}); err != nil {
		t.Fatalf("准备快照: %v", err)
	}
	return rf
}

func (rf *restoreFixture) opts(force bool) *RestoreOptions {
	now, sleep := fixedClock()
	return &RestoreOptions{
		File:              rf.file,
		Local:             rf.local,
		Force:             force,
		Utl:               EtcdUtl{Path: "etcdutl", Runner: rf.runner},
		Store:             rf.store,
		Services:          rf.svc,
		Health:            rf.health,
		EtcdHealthTimeout: 20 * time.Millisecond,
		APIServerTimeout:  20 * time.Millisecond,
		PollInterval:      time.Millisecond,
		Sleep:             sleep,
		Now:               now,
		Report:            output.Discard(),
	}
}

// TestRestoreRejectsForeignClusterSnapshot：clusterID 不一致必须被拒绝，且不动本机。
func TestRestoreRejectsForeignClusterSnapshot(t *testing.T) {
	rf := newRestoreFixture(t, 1, "cid-other")
	res, err := Restore(context.Background(), rf.opts(false))
	if err == nil || !strings.Contains(err.Error(), "refusing to restore") || !strings.Contains(err.Error(), "cid-other") {
		t.Fatalf("应拒绝外集群快照：%v", err)
	}
	if res.Restored || len(rf.svc.calls) != 0 || rf.runner.contains("snapshot restore") {
		t.Errorf("拒绝路径不得改动本机：res=%+v calls=%v", res, rf.svc.calls)
	}
	if !fileExists(filepath.Join(rf.dataDir, "member", "snap", "db")) {
		t.Error("旧数据目录必须原样保留")
	}
}

// TestRestoreRejectsSnapshotWithoutMetaUnlessForced：没有 meta 无法证明来源。
func TestRestoreRejectsSnapshotWithoutMetaUnlessForced(t *testing.T) {
	rf := newRestoreFixture(t, 1, "cid-local")
	delete(rf.store.metas, MetaPath(rf.file))
	if _, err := Restore(context.Background(), rf.opts(false)); err == nil || !strings.Contains(err.Error(), "no .meta.json") {
		t.Fatalf("无 meta 应拒绝：%v", err)
	}
	res, err := Restore(context.Background(), rf.opts(true))
	if err != nil {
		t.Fatalf("--force 应放行：%v", err)
	}
	if !res.Restored || len(res.Warnings) == 0 {
		t.Errorf("res = %+v", res)
	}
}

// TestRestoreRejectsMultiMemberUnlessForced：多成员默认拒绝；--force 放行
// 但还须操作者确认所有 apiserver 已停止（--cluster-quiesced）。
func TestRestoreRejectsMultiMemberUnlessForced(t *testing.T) {
	rf := newRestoreFixture(t, 3, "cid-local")
	if _, err := Restore(context.Background(), rf.opts(false)); err == nil || !strings.Contains(err.Error(), "3 stacked etcd members") {
		t.Fatalf("多成员应拒绝：%v", err)
	}
	if rf.runner.contains("snapshot restore") {
		t.Fatal("拒绝路径不得执行 etcdutl restore")
	}
	if _, err := Restore(context.Background(), rf.opts(true)); err == nil || !strings.Contains(err.Error(), "--cluster-quiesced") {
		t.Fatalf("--force 但未确认全集群停写时必须拒绝：%v", err)
	}
	opts := rf.opts(true)
	opts.ClusterQuiesced = true
	res, err := Restore(context.Background(), opts)
	if err != nil {
		t.Fatalf("--force 应放行：%v", err)
	}
	if len(res.Notes) == 0 || !strings.Contains(strings.Join(res.Notes, "\n"), "same snapshot") {
		t.Errorf("应打印多成员指引：%v", res.Notes)
	}
	// 多成员的 --initial-cluster 必须列出全部成员。
	if !rf.runner.contains("--initial-cluster node-m1=https://10.0.0.1:2380,m2=https://10.0.0.2:2380,m3=https://10.0.0.3:2380") {
		t.Errorf("etcdutl 参数 = %v", rf.runner.commands())
	}
}

// TestRestoreHappyPath：按步骤停 apiserver/etcd、改名旧目录、恢复、启动、再起 apiserver。
func TestRestoreHappyPath(t *testing.T) {
	rf := newRestoreFixture(t, 1, "cid-local")
	res, err := Restore(context.Background(), rf.opts(false))
	if err != nil {
		t.Fatalf("Restore: %v", err)
	}
	if !res.Restored || !res.ClusterIDMatched || res.RolledBack || res.Revision != 100 {
		t.Errorf("res = %+v", res)
	}
	// 旧数据目录被保留为 .pre-restore-<ts>，内容不变。
	if res.PreviousDataDir != rf.dataDir+".pre-restore-20261204T080000Z" {
		t.Errorf("PreviousDataDir = %q", res.PreviousDataDir)
	}
	old, err := os.ReadFile(filepath.Join(res.PreviousDataDir, "member", "snap", "db"))
	if err != nil || string(old) != "old-db" {
		t.Errorf("旧数据目录内容应保留：%q, %v", old, err)
	}
	if fileExists(filepath.Join(rf.dataDir, "member")) {
		t.Error("新数据目录由 etcdutl 创建，fake 不会写 member；旧 member 目录不应出现在新目录里")
	}
	if !rf.runner.contains("snapshot restore " + rf.file + " --data-dir " + rf.dataDir + " --name node-m1 --initial-cluster node-m1=https://10.0.0.1:2380 --initial-advertise-peer-urls https://10.0.0.1:2380") {
		t.Errorf("etcdutl 参数 = %v", rf.runner.commands())
	}
	// unit 动作顺序：停 apiserver → 停 etcd → 启 etcd → 启 apiserver。
	want := []string{"stop " + apiUnit, "stop " + etcdUnit, "start " + etcdUnit, "start " + apiUnit}
	if strings.Join(rf.svc.calls, "|") != strings.Join(want, "|") {
		t.Errorf("systemctl 调用 = %v，期望 %v", rf.svc.calls, want)
	}
	if !rf.svc.active[apiUnit] || !rf.svc.active[etcdUnit] {
		t.Errorf("结束后两个 unit 都应在运行：%v", rf.svc.active)
	}
	info, err := os.Stat(rf.dataDir)
	if err != nil || info.Mode().Perm() != 0o700 {
		t.Errorf("数据目录权限应为 0700：%v, %v", info, err)
	}
}

// TestRestoreDryRunPrintsPlanAndTouchesNothing。
func TestRestoreDryRunPrintsPlanAndTouchesNothing(t *testing.T) {
	rf := newRestoreFixture(t, 1, "cid-local")
	opts := rf.opts(false)
	opts.DryRun = true
	buf := &recordingReporter{}
	opts.Report = buf
	res, err := Restore(context.Background(), opts)
	if err != nil {
		t.Fatalf("dry-run: %v", err)
	}
	if !res.DryRun || res.Restored || len(rf.svc.calls) != 0 || rf.runner.contains("snapshot restore") {
		t.Errorf("dry-run 不得改动本机：res=%+v calls=%v", res, rf.svc.calls)
	}
	for _, want := range []string{"dry-run", "stop kube-apiserver.service", "snapshot restore", ".pre-restore-", "start kube-apiserver.service"} {
		if !strings.Contains(buf.String(), want) {
			t.Errorf("dry-run 输出缺少 %q：\n%s", want, buf.String())
		}
	}
}

// TestRestoreEtcdutlFailureRollsBackAndRestartsAPIServer：etcdutl 失败 → 旧目录放回、etcd 重新启动、
// apiserver 重新启动（控制面是 systemd unit，等价于“把 manifest 移回”）。
func TestRestoreEtcdutlFailureRollsBackAndRestartsAPIServer(t *testing.T) {
	rf := newRestoreFixture(t, 1, "cid-local")
	rf.runner.failRestore = true
	res, err := Restore(context.Background(), rf.opts(false))
	if err == nil || !strings.Contains(err.Error(), "rolled back") {
		t.Fatalf("etcdutl 失败应回滚并报错：%v", err)
	}
	if res == nil || !res.RolledBack || res.Restored {
		t.Fatalf("res = %+v", res)
	}
	if !fileExists(filepath.Join(rf.dataDir, "member", "snap", "db")) {
		t.Error("旧数据目录应已放回原位")
	}
	if res.PreviousDataDir != "" && fileExists(res.PreviousDataDir) {
		t.Error("放回后 .pre-restore 目录不应残留")
	}
	if !rf.svc.active[etcdUnit] || !rf.svc.active[apiUnit] {
		t.Errorf("回滚后 etcd 与 apiserver 都应重新运行：%v", rf.svc.active)
	}
	if !rf.svc.called("start " + apiUnit) {
		t.Error("apiserver 必须被重新启动")
	}
}

// TestRestoreEtcdStartFailureRollsBack：etcd 起不来 → 恢复目录移到 .restored-<ts>，旧目录放回。
func TestRestoreEtcdStartFailureRollsBack(t *testing.T) {
	rf := newRestoreFixture(t, 1, "cid-local")
	// 第一次 start（恢复目录）失败，回滚后用旧目录的 start 成功。
	rf.svc.failOnce[etcdUnit+":start"] = "Job for etcd.service failed"
	res, err := Restore(context.Background(), rf.opts(false))
	if err == nil || !strings.Contains(err.Error(), "rolled back") {
		t.Fatalf("etcd 启动失败应回滚：%v", err)
	}
	if !res.RolledBack {
		t.Fatalf("res = %+v", res)
	}
	if res.FailedDataDir != rf.dataDir+".restored-20261204T080000Z" || !fileExists(res.FailedDataDir) {
		t.Errorf("恢复出的目录应移到 .restored-<ts> 供排查：%q", res.FailedDataDir)
	}
	if !fileExists(filepath.Join(rf.dataDir, "member", "snap", "db")) {
		t.Error("旧数据目录应已放回")
	}
	if !rf.svc.called("start " + apiUnit) {
		t.Error("apiserver 必须被重新启动")
	}
}

// TestRestoreEtcdUnhealthyRollsBack：systemctl start 成功但 /health 一直不过 → 回滚。
func TestRestoreEtcdUnhealthyRollsBack(t *testing.T) {
	rf := newRestoreFixture(t, 1, "cid-local")
	rf.health = &fakeHealth{ready: false}
	_, err := Restore(context.Background(), rf.opts(false))
	if err == nil || !strings.Contains(err.Error(), "rolled back") {
		t.Fatalf("/health 超时应回滚：%v", err)
	}
	if !fileExists(filepath.Join(rf.dataDir, "member", "snap", "db")) {
		t.Error("旧数据目录应已放回")
	}
}

// TestRestoreAPIServerNotReadyKeepsRestoredData：etcd 已健康后 apiserver 未就绪不回滚——
// 数据正是用户要的；错误里要给出保留的旧目录，apiserver 保持已启动。
func TestRestoreAPIServerNotReadyKeepsRestoredData(t *testing.T) {
	rf := newRestoreFixture(t, 1, "cid-local")
	// 第一次探测（etcd /health）成功，之后（apiserver /readyz）失败。
	rf.health = &seqHealth{okFirst: 1}
	res, err := Restore(context.Background(), rf.opts(false))
	if err == nil || !strings.Contains(err.Error(), "kube-apiserver is not ready") || !strings.Contains(err.Error(), res.PreviousDataDir) {
		t.Fatalf("apiserver 未就绪应报错并指出旧目录：%v", err)
	}
	if res.RolledBack || res.Restored {
		t.Errorf("不应回滚：%+v", res)
	}
	if fileExists(filepath.Join(rf.dataDir, "member", "snap", "db")) {
		t.Error("新数据目录应保留（旧目录已挪开）")
	}
	if !rf.svc.active[apiUnit] {
		t.Error("apiserver 应已启动（等待其就绪）")
	}
}

// seqHealth 前 okFirst 次探测成功，之后失败。
type seqHealth struct {
	mu      sync.Mutex
	n       int
	okFirst int
}

func (h *seqHealth) Check(_ context.Context, hc controlplane.HealthCheck) error {
	h.mu.Lock()
	h.n++
	ok := h.n <= h.okFirst
	h.mu.Unlock()
	if ok {
		return nil
	}
	return errors.New("探测 " + hc.URL() + " 失败: connection refused")
}

// TestRestoreFailsClosedWhenSnapshotInvalid：快照本身校验不过时，连 systemctl 都不碰。
func TestRestoreFailsClosedWhenSnapshotInvalid(t *testing.T) {
	rf := newRestoreFixture(t, 1, "cid-local")
	rf.runner.on("etcdutl", func(_ ...string) ([]byte, error) {
		return nil, errors.New("snapshot file integrity check failed")
	})
	if _, err := Restore(context.Background(), rf.opts(true)); err == nil || !strings.Contains(err.Error(), "refusing to restore") {
		t.Fatalf("快照损坏应拒绝：%v", err)
	}
	if len(rf.svc.calls) != 0 {
		t.Errorf("不得改动本机：%v", rf.svc.calls)
	}
}

type ctxAwareServices struct {
	*fakeServices
}

func (s *ctxAwareServices) Action(ctx context.Context, unit, action string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return s.fakeServices.Action(ctx, unit, action)
}

func (s *ctxAwareServices) IsActive(ctx context.Context, unit string) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	return s.fakeServices.IsActive(ctx, unit)
}

type cancelOnReturnHealth struct {
	cancel       context.CancelFunc
	canceledOnce bool
}

func (h *cancelOnReturnHealth) Check(ctx context.Context, _ controlplane.HealthCheck) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !h.canceledOnce {
		h.canceledOnce = true
		h.cancel()
		return context.Canceled
	}
	return nil
}

// TestRestoreCancellationStillRollsBack 固定 P1-7：即使用户 Ctrl-C 或超时让
// 主 ctx 取消，回滚与兜底启动也必须用独立 ctx 把旧数据放回、etcd/apiserver
// 拉起来；不能因为同一个已取消的 ctx 让回滚直接失败。
func TestRestoreCancellationStillRollsBack(t *testing.T) {
	rf := newRestoreFixture(t, 1, "cid-local")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	services := &ctxAwareServices{fakeServices: rf.svc}
	opts := rf.opts(false)
	opts.Services = services
	opts.Health = &cancelOnReturnHealth{cancel: cancel}

	res, err := Restore(ctx, opts)
	if err == nil {
		t.Fatal("取消后 Restore 必须返回失败")
	}
	if res == nil || !res.RolledBack {
		t.Fatalf("ctx 取消后仍必须完成回滚: res=%+v err=%v", res, err)
	}
	db, readErr := os.ReadFile(filepath.Join(rf.dataDir, "member", "snap", "db"))
	if readErr != nil || string(db) != "old-db" {
		t.Fatalf("旧数据目录应在原路径恢复: content=%q err=%v", db, readErr)
	}
	activeETCD, _ := rf.svc.IsActive(context.Background(), etcdUnit)
	activeAPI, _ := rf.svc.IsActive(context.Background(), apiUnit)
	if !activeETCD {
		t.Error("回滚后 etcd 应重新启动")
	}
	if !activeAPI {
		t.Error("回滚/返回前必须把 kube-apiserver 重新拉起")
	}
}

// statErrorFS 让对指定路径的 Stat 返回注入的错误，其余操作走真实文件系统。
type statErrorFS struct {
	FileSystem
	path string
	err  error
}

func (f *statErrorFS) Stat(path string) (os.FileInfo, error) {
	if path == f.path {
		return nil, f.err
	}
	return f.FileSystem.Stat(path)
}

// failFirstRenameFS 让第一次 Rename 失败，模拟数据目录本身是挂载点（EBUSY）
// 等导致旧目录无法改名的故障；后续 Rename 仍可用。
type failFirstRenameFS struct {
	FileSystem
	err    error
	failed bool
}

func (f *failFirstRenameFS) Rename(oldpath, newpath string) error {
	if !f.failed {
		f.failed = true
		return f.err
	}
	return f.FileSystem.Rename(oldpath, newpath)
}

// TestRestorePreserveDirRenameFailureRestartsEtcd：停服务后旧目录改名失败时，
// 旧数据必须留在原地，且本命令停掉的 etcd/apiserver 都要重新启动。
func TestRestorePreserveDirRenameFailureRestartsEtcd(t *testing.T) {
	rf := newRestoreFixture(t, 1, "cid-local")
	opts := rf.opts(false)
	opts.FS = &failFirstRenameFS{
		FileSystem: NewOSFileSystem(),
		err:        errors.New("simulated rename failure: device or resource busy"),
	}
	res, err := Restore(context.Background(), opts)
	if err == nil || !strings.Contains(err.Error(), "device or resource busy") {
		t.Fatalf("旧目录改名失败应返回错误：%v", err)
	}
	if !strings.Contains(err.Error(), "old etcd data directory is unchanged") {
		t.Fatalf("错误应说明旧数据目录未改动并已重启 etcd：%v", err)
	}
	if res == nil || res.Restored || res.RolledBack || res.PreviousDataDir != "" {
		t.Fatalf("不应报告恢复或回滚成功：%+v", res)
	}
	db, readErr := os.ReadFile(filepath.Join(rf.dataDir, "member", "snap", "db"))
	if readErr != nil || string(db) != "old-db" {
		t.Fatalf("旧数据目录必须保留在原地：content=%q err=%v", db, readErr)
	}
	if matches, _ := filepath.Glob(rf.dataDir + ".pre-restore-*"); len(matches) != 0 {
		t.Errorf("改名失败不应产生备份目录：%v", matches)
	}
	if rf.runner.contains("snapshot restore") {
		t.Errorf("旧目录改名失败后不得执行 etcdutl restore：%v", rf.runner.commands())
	}
	if !rf.svc.active[etcdUnit] || !rf.svc.active[apiUnit] {
		t.Errorf("etcd 与 apiserver 都应恢复运行：%v", rf.svc.active)
	}
	if !rf.svc.called("start " + etcdUnit) {
		t.Errorf("etcd 必须被重新启动：%v", rf.svc.calls)
	}
	if !rf.svc.called("start " + apiUnit) {
		t.Errorf("apiserver 必须被重新启动：%v", rf.svc.calls)
	}
}

// TestRestoreFailsBeforeChangingAnythingWhenDataDirStatFails：权限/IO 错误
// 不能被当成“数据目录不存在”。必须停服务之前失败，旧目录原地不动。
func TestRestoreFailsBeforeChangingAnythingWhenDataDirStatFails(t *testing.T) {
	rf := newRestoreFixture(t, 1, "cid-local")
	opts := rf.opts(false)
	opts.FS = &statErrorFS{
		FileSystem: NewOSFileSystem(),
		path:       rf.dataDir,
		err:        &os.PathError{Op: "stat", Path: rf.dataDir, Err: os.ErrPermission},
	}
	res, err := Restore(context.Background(), opts)
	if err == nil {
		t.Fatal("数据目录 Stat 失败时必须拒绝恢复")
	}
	if !errors.Is(err, os.ErrPermission) || !strings.Contains(err.Error(), "before restore") {
		t.Fatalf("错误应保留权限原因并说明在恢复前失败：%v", err)
	}
	if len(rf.svc.calls) != 0 {
		t.Errorf("Stat 失败发生在停服务之前，systemctl 不应被调用：%v", rf.svc.calls)
	}
	if rf.runner.contains("snapshot restore") {
		t.Errorf("Stat 失败后不得执行 etcdutl restore：%v", rf.runner.commands())
	}
	if res == nil || res.Restored || res.RolledBack || res.PreviousDataDir != "" {
		t.Errorf("不应报告恢复或回滚成功：%+v", res)
	}
	db, readErr := os.ReadFile(filepath.Join(rf.dataDir, "member", "snap", "db"))
	if readErr != nil || string(db) != "old-db" {
		t.Fatalf("旧数据目录必须保留在原地：content=%q err=%v", db, readErr)
	}
	if matches, _ := filepath.Glob(rf.dataDir + ".pre-restore-*"); len(matches) != 0 {
		t.Errorf("不应改名旧目录：%v", matches)
	}
	if !rf.svc.active[apiUnit] || !rf.svc.active[etcdUnit] {
		t.Errorf("拒绝恢复后 apiserver 与 etcd 应保持原状态：%v", rf.svc.active)
	}
}

// fileExists 报告路径存在。
func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// recordingReporter 收集 Infof/Warnf 便于断言。
type recordingReporter struct {
	mu   sync.Mutex
	text strings.Builder
}

func (r *recordingReporter) Debugf(string, ...any) {}
func (r *recordingReporter) Errorf(string, ...any) {}
func (r *recordingReporter) Step(string) func(error) {
	return func(error) {}
}
func (r *recordingReporter) Result(bool, string, ...any) {}
func (r *recordingReporter) Infof(format string, args ...any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	fmt.Fprintf(&r.text, format+"\n", args...)
}
func (r *recordingReporter) Warnf(format string, args ...any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	fmt.Fprintf(&r.text, "warning: "+format+"\n", args...)
}

func (r *recordingReporter) String() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.text.String()
}
