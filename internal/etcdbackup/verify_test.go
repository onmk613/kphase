package etcdbackup

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/onmk613/kphase/internal/etcd"
	"github.com/onmk613/kphase/internal/util/output"
)

// TestVerifyWithoutMeta：没有 meta 的快照（例如 etcdctl 产生的）也可以校验。
func TestVerifyWithoutMeta(t *testing.T) {
	store := newMemStore()
	file := filepath.Join(t.TempDir(), "snap.db")
	store.put(file, []byte("bytes"))
	runner := newFakeRunner()
	runner.etcdutl(SnapshotStatus{Hash: 0xff, Revision: 5, TotalKey: 2, TotalSize: 100, Version: "3.7.2"}, false)

	res, err := Verify(context.Background(), &VerifyOptions{File: file, Utl: EtcdUtl{Path: "etcdutl", Runner: runner}, Store: store})
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if res.Meta != nil || res.MetaMatch || res.IntegrityChecked || res.IntegrityOK {
		t.Errorf("没有 meta/verify 支持时的结果 = %+v", res)
	}
	if len(res.Warnings) != 1 || !strings.Contains(res.Warnings[0], "does not support snapshot verify") {
		t.Errorf("应提示 etcdutl 不支持 snapshot verify：%v", res.Warnings)
	}
	if res.HashHex() != "ff" || res.Revision != 5 || res.Size != 5 {
		t.Errorf("etcdutl 字段 = %+v", res)
	}
}

// TestVerifyDetectsMetaMismatch：文件被改动/覆盖时 meta 的 sha256 对不上。
func TestVerifyDetectsMetaMismatch(t *testing.T) {
	f := newFixture(t, 1, "cid-1")
	l := withTLS(f.local(t), writeFakePKI(t, f.dir))
	file := filepath.Join(t.TempDir(), "snap.db")
	runner := newFakeRunner()
	runner.etcdutl(SnapshotStatus{Hash: 0x1, Revision: 1, TotalKey: 1, TotalSize: 10, Version: "3.7.2"}, false)
	if _, err := Create(context.Background(), &CreateOptions{
		File: file, Local: l, Cluster: f.cluster,
		NewClient: func(etcd.Config) (SnapshotClient, error) {
			return &fakeClient{snapshot: []byte("good"), version: "3.7.2"}, nil
		},
		Store: f.store, Utl: EtcdUtl{Path: "etcdutl", Runner: runner}, Now: fixedTime,
	}); err != nil {
		t.Fatal(err)
	}
	// 覆盖快照字节（模拟传输损坏或误覆盖）。
	f.store.put(file, []byte("evil"))
	_, err := Verify(context.Background(), &VerifyOptions{File: file, Utl: EtcdUtl{Path: "etcdutl", Runner: runner}, Store: f.store})
	if !errors.Is(err, ErrMetaMismatch) {
		t.Fatalf("期望 ErrMetaMismatch，实际 %v", err)
	}
	if !strings.Contains(err.Error(), "sha256") {
		t.Errorf("错误应指出不一致的字段：%v", err)
	}
}

// TestVerifyAcceptsMatchingMeta：create 产出的快照随后 verify 应通过。
func TestVerifyAcceptsMatchingMeta(t *testing.T) {
	f := newFixture(t, 1, "cid-1")
	l := withTLS(f.local(t), writeFakePKI(t, f.dir))
	file := filepath.Join(t.TempDir(), "snap.db")
	runner := newFakeRunner()
	runner.etcdutl(SnapshotStatus{Hash: 0x2, Revision: 2, TotalKey: 2, TotalSize: 20, Version: "3.7.2"}, false)
	if _, err := Create(context.Background(), &CreateOptions{
		File: file, Local: l, Cluster: f.cluster,
		NewClient: func(etcd.Config) (SnapshotClient, error) {
			return &fakeClient{snapshot: []byte("good"), version: "3.7.2"}, nil
		},
		Store: f.store, Utl: EtcdUtl{Path: "etcdutl", Runner: runner}, Now: fixedTime,
	}); err != nil {
		t.Fatal(err)
	}
	res, err := Verify(context.Background(), &VerifyOptions{File: file, Utl: EtcdUtl{Path: "etcdutl", Runner: runner}, Store: f.store, Report: output.Discard()})
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if !res.MetaMatch || res.Meta == nil || res.Meta.ClusterID != "cid-1" {
		t.Errorf("应比对通过并带回 meta：%+v", res)
	}
}

// TestVerifyRequiresExistingFile：文件不存在直接报错，不调用 etcdutl。
func TestVerifyRequiresExistingFile(t *testing.T) {
	runner := newFakeRunner()
	runner.etcdutl(SnapshotStatus{}, false)
	_, err := Verify(context.Background(), &VerifyOptions{File: filepath.Join(t.TempDir(), "nope.db"), Utl: EtcdUtl{Path: "etcdutl", Runner: runner}, Store: newMemStore()})
	if err == nil || !strings.Contains(err.Error(), "does not exist") {
		t.Fatalf("文件不存在应报错：%v", err)
	}
	if len(runner.commands()) != 0 {
		t.Errorf("不应执行 etcdutl：%v", runner.commands())
	}
}

// TestVerifyIntegrityCommandFailureIsError：支持 snapshot verify 但校验不过 → 错误。
func TestVerifyIntegrityCommandFailureIsError(t *testing.T) {
	store := newMemStore()
	file := filepath.Join(t.TempDir(), "snap.db")
	store.put(file, []byte("bytes"))
	runner := newFakeRunner()
	runner.etcdutl(SnapshotStatus{Hash: 1, Revision: 1, TotalKey: 1, TotalSize: 1, Version: "3.7.2"}, true)
	runner.on("etcdutl", func(args ...string) ([]byte, error) {
		if len(args) > 1 && args[1] == "verify" {
			return []byte("hash mismatch"), errors.New("exit status 1")
		}
		return []byte("{\"hash\":1,\"revision\":1,\"totalKey\":1,\"totalSize\":1,\"version\":\"3.7.2\"}\n"), nil
	})
	res, err := Verify(context.Background(), &VerifyOptions{File: file, Utl: EtcdUtl{Path: "etcdutl", Runner: runner}, Store: store})
	if err == nil || !strings.Contains(err.Error(), "snapshot verify") {
		t.Fatalf("verify 失败应报错：%v", err)
	}
	if res == nil || res.IntegrityChecked && res.IntegrityOK {
		t.Errorf("结果 = %+v", res)
	}
}
