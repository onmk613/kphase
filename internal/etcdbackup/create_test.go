package etcdbackup

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/onmk613/kphase/internal/constants"
	"github.com/onmk613/kphase/internal/etcd"
	"github.com/onmk613/kphase/internal/util/output"
)

// TestCreateWritesSnapshotAndMeta：快照字节、sha256、etcdutl 字段与 meta 全部落盘。
func TestCreateWritesSnapshotAndMeta(t *testing.T) {
	f := newFixture(t, 1, "cid-1")
	l := f.local(t)
	pki := writeFakePKI(t, f.dir)
	l = withTLS(l, pki)
	runner := newFakeRunner()
	runner.etcdutl(SnapshotStatus{Hash: 0xabc123, Revision: 42, TotalKey: 7, TotalSize: 1234, Version: "3.7.2"}, false)
	client := &fakeClient{status: MemberStatus{MemberID: 0xbeef, Version: "3.7.2", RaftIndex: 9}, snapshot: []byte("ETCD-SNAPSHOT-BYTES"), version: "3.7.2"}
	file := filepath.Join(t.TempDir(), "snap.db")

	res, err := Create(context.Background(), &CreateOptions{
		File:      file,
		Local:     l,
		Cluster:   f.cluster,
		NewClient: func(etcd.Config) (SnapshotClient, error) { return client, nil },
		Store:     f.store,
		Utl:       EtcdUtl{Path: "etcdutl", Runner: runner},
		Now:       fixedTime,
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if !res.Verified || res.Revision != 42 || res.TotalKey != 7 || res.Hash != "abc123" {
		t.Errorf("结果 = %+v", res)
	}
	if res.Size != int64(len("ETCD-SNAPSHOT-BYTES")) || !strings.HasPrefix(res.SHA256, "sha256:") {
		t.Errorf("摘要 = %+v", res)
	}
	if res.MemberID != "beef" || res.EtcdVersion != "3.7.2" || res.KubernetesVersion == "" {
		t.Errorf("版本/成员 = %+v", res)
	}
	if !client.closed {
		t.Error("客户端连接应被关闭")
	}
	if !runner.contains("snapshot status " + file + " -w json") {
		t.Errorf("快照后应立即校验：%v", runner.commands())
	}
	meta, err := f.store.ReadMeta(file)
	if err != nil || meta == nil {
		t.Fatalf("meta 未写出：%v, %v", meta, err)
	}
	if meta.ClusterID != "cid-1" || meta.NodeName != "node-m1" || meta.MemberID != "beef" ||
		meta.Snapshot.SHA256 != res.SHA256 || meta.Snapshot.Hash != "abc123" || meta.Snapshot.Revision != 42 {
		t.Errorf("meta = %+v", meta)
	}
	if !meta.TakenAt.Equal(fixedTime()) {
		t.Errorf("takenAt = %v", meta.TakenAt)
	}
	if res.MetaFile != MetaPath(file) {
		t.Errorf("MetaFile = %q", res.MetaFile)
	}
}

// TestCreateRefusesSnapshotWithoutQuorum 固定 P2-1：只有 Status RPC 成功
// 不代表成员还能读到最新已提交数据；Health 的线性一致读失败时不能开始写
// 一份会被标成 verified 的陈旧快照。
func TestCreateRefusesSnapshotWithoutQuorum(t *testing.T) {
	f := newFixture(t, 1, "cid-1")
	l := withTLS(f.local(t), writeFakePKI(t, f.dir))
	runner := newFakeRunner()
	runner.etcdutl(SnapshotStatus{}, false)
	file := filepath.Join(t.TempDir(), "snap.db")
	client := &fakeClient{healthErr: errors.New("etcdserver: request timed out")}
	_, err := Create(context.Background(), &CreateOptions{
		File: file, Local: l, Cluster: f.cluster,
		NewClient: func(etcd.Config) (SnapshotClient, error) { return client, nil },
		Store:     f.store, Utl: EtcdUtl{Path: "etcdutl", Runner: runner}, Now: fixedTime,
	})
	if err == nil || !strings.Contains(err.Error(), "quorum") {
		t.Fatalf("无 quorum 时创建快照必须被拒绝，got %v", err)
	}
	if f.store.Exists(file) || f.store.Exists(MetaPath(file)) {
		t.Fatal("拒绝路径不能在磁盘上留下快照/meta")
	}
	if runner.contains("snapshot status") {
		t.Fatal("无 quorum 拒绝路径不应运行 etcdutl verify")
	}
}

// TestCreateRefusesExistingSnapshot：备份工具不能悄悄覆盖已有快照。
func TestCreateRefusesExistingSnapshot(t *testing.T) {
	f := newFixture(t, 1, "cid-1")
	l := withTLS(f.local(t), writeFakePKI(t, f.dir))
	runner := newFakeRunner()
	runner.etcdutl(SnapshotStatus{}, false)
	file := filepath.Join(t.TempDir(), "snap.db")
	f.store.put(file, []byte("old"))
	_, err := Create(context.Background(), &CreateOptions{
		File: file, Local: l, Cluster: f.cluster,
		NewClient: func(etcd.Config) (SnapshotClient, error) { return &fakeClient{}, nil },
		Store:     f.store, Utl: EtcdUtl{Path: "etcdutl", Runner: runner}, Now: fixedTime,
	})
	if err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("已有快照应被拒绝，实际 %v", err)
	}
}

// TestCreateDryRunTouchesNothing：dry-run 不连接 etcd、不写文件。
func TestCreateDryRunTouchesNothing(t *testing.T) {
	f := newFixture(t, 1, "cid-1")
	l := withTLS(f.local(t), writeFakePKI(t, f.dir))
	runner := newFakeRunner()
	runner.etcdutl(SnapshotStatus{}, false)
	var dialed bool
	file := filepath.Join(t.TempDir(), "snap.db")
	res, err := Create(context.Background(), &CreateOptions{
		File: file, Local: l, Cluster: f.cluster, DryRun: true,
		NewClient: func(etcd.Config) (SnapshotClient, error) { dialed = true; return &fakeClient{}, nil },
		Store:     f.store, Utl: EtcdUtl{Path: "etcdutl", Runner: runner}, Now: fixedTime, Report: output.Discard(),
	})
	if err != nil {
		t.Fatalf("dry-run: %v", err)
	}
	if !res.DryRun || dialed || f.store.Exists(file) {
		t.Errorf("dry-run 不应连接或写文件：res=%+v dialed=%v exists=%v", res, dialed, f.store.Exists(file))
	}
}

// TestCreateRejectsSnapshotInsideEtcdDataDir：放在数据目录里的快照会在 restore 改名时消失。
func TestCreateRejectsSnapshotInsideEtcdDataDir(t *testing.T) {
	f := newFixture(t, 1, "cid-1")
	l := withTLS(f.local(t), writeFakePKI(t, f.dir))
	runner := newFakeRunner()
	runner.etcdutl(SnapshotStatus{}, false)
	file := filepath.Join(l.DataDir, "snap.db")
	_, err := Create(context.Background(), &CreateOptions{
		File: file, Local: l, Cluster: f.cluster,
		NewClient: func(etcd.Config) (SnapshotClient, error) { return &fakeClient{}, nil },
		Store:     f.store, Utl: EtcdUtl{Path: "etcdutl", Runner: runner}, Now: fixedTime,
	})
	if err == nil || !strings.Contains(err.Error(), "cannot be stored inside the etcd data directory") {
		t.Fatalf("应拒绝数据目录内的快照路径，实际 %v", err)
	}
}

// TestCreateRequiresEtcdUtlBeforeSnapshot：etcdutl 缺失要在拉快照之前失败，而不是写出
// 一份无法校验的数 GiB 文件。
func TestCreateRequiresEtcdUtlBeforeSnapshot(t *testing.T) {
	f := newFixture(t, 1, "cid-1")
	l := withTLS(f.local(t), writeFakePKI(t, f.dir))
	var dialed bool
	_, err := Create(context.Background(), &CreateOptions{
		File: filepath.Join(t.TempDir(), "snap.db"), Local: l, Cluster: f.cluster,
		BinDir:    t.TempDir(),
		NewClient: func(etcd.Config) (SnapshotClient, error) { dialed = true; return &fakeClient{}, nil },
		Store:     f.store, Now: fixedTime,
	})
	if !errors.Is(err, ErrEtcdUtlNotFound) || dialed {
		t.Fatalf("期望 ErrEtcdUtlNotFound 且未连接 etcd，实际 %v（dialed=%v）", err, dialed)
	}
}

// TestCreateKeepsFileWhenVerificationFails：校验失败时保留文件、不写 meta、返回错误。
func TestCreateKeepsFileWhenVerificationFails(t *testing.T) {
	f := newFixture(t, 1, "cid-1")
	l := withTLS(f.local(t), writeFakePKI(t, f.dir))
	runner := newFakeRunner()
	runner.on("etcdutl", func(_ ...string) ([]byte, error) {
		return nil, errors.New("snapshot file integrity check failed")
	})
	file := filepath.Join(t.TempDir(), "snap.db")
	res, err := Create(context.Background(), &CreateOptions{
		File: file, Local: l, Cluster: f.cluster,
		NewClient: func(etcd.Config) (SnapshotClient, error) {
			return &fakeClient{snapshot: []byte("bytes"), version: "3.7.2"}, nil
		},
		Store: f.store, Utl: EtcdUtl{Path: "etcdutl", Runner: runner}, Now: fixedTime,
	})
	if err == nil || !strings.Contains(err.Error(), "validation failed") {
		t.Fatalf("校验失败应返回错误：%v", err)
	}
	if res == nil || res.Verified {
		t.Fatalf("结果应回传且 Verified=false：%+v", res)
	}
	if !f.store.Exists(file) {
		t.Error("快照文件应保留供排查")
	}
	if meta, _ := f.store.ReadMeta(file); meta != nil {
		t.Error("校验失败不应写 meta")
	}
}

// withTLS 覆盖 Local 的 TLS 三件套路径（指向测试生成的文件）。
func withTLS(l *Local, pki etcd.TLSFiles) *Local {
	l.Provider = &staticTLSProvider{Provider: l.Provider, tls: pki}
	return l
}

// staticTLSProvider 让 ClientConfig 返回指定 TLS 三件套（测试用）。
type staticTLSProvider struct {
	etcd.Provider
	tls etcd.TLSFiles
}

func (p *staticTLSProvider) ClientConfig() (etcd.Config, error) {
	cfg, err := p.Provider.ClientConfig()
	if err != nil {
		return cfg, err
	}
	cfg.TLS = p.tls
	return cfg, nil
}

// writeFakePKI 在临时目录放三个“证书”文件，CheckPKI 只检查存在性。
func writeFakePKI(t *testing.T, dir string) etcd.TLSFiles {
	t.Helper()
	pki := filepath.Join(dir, "pki", "etcd")
	files := etcd.TLSFiles{
		CAFile:   filepath.Join(pki, constants.CACertName),
		CertFile: filepath.Join(pki, constants.EtcdKphaseClientCertName),
		KeyFile:  filepath.Join(pki, constants.EtcdKphaseClientKeyName),
	}
	for _, p := range []string{files.CAFile, files.CertFile, files.KeyFile} {
		if err := osWriteFile(p); err != nil {
			t.Fatal(err)
		}
	}
	return files
}
