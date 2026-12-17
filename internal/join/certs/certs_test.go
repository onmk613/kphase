package certs_test

import (
	"errors"
	"os"
	"testing"

	"github.com/onmk613/kphase/internal/join/certs"
)

func TestBuildAndWriteRoundTrip(t *testing.T) {
	src := testPaths(t)
	writeRequired(t, src)
	bundle, err := certs.Build(src, stackedCluster(), "cluster-1")
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if err := bundle.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}
	dst := testPaths(t)
	if err := bundle.WriteTo(dst, false, nil); err != nil {
		t.Fatalf("WriteTo: %v", err)
	}
	for _, key := range []string{certs.FileCACert, "pki/ca.key", "pki/etcd/ca.key"} {
		target, _ := certs.TargetPath(dst, key)
		got, err := os.ReadFile(target)
		if err != nil {
			t.Fatalf("read %s: %v", target, err)
		}
		want, _ := bundle.Files[key]
		if string(got) != string(want) {
			t.Errorf("%s 内容不一致", key)
		}
	}
	// 私钥必须是 0600。
	keyPath, _ := certs.TargetPath(dst, "pki/ca.key")
	info, err := os.Stat(keyPath)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("ca.key 权限 = %04o, want 0600", info.Mode().Perm())
	}
}

func TestBuildMissingRequiredFileFails(t *testing.T) {
	paths := testPaths(t)
	cluster := stackedCluster()
	if _, err := certs.Build(paths, cluster, "c"); err == nil {
		t.Fatal("缺少 CA 时 Build 必须失败")
	}
}

func TestUnknownFileRejected(t *testing.T) {
	b := certs.New("c")
	b.Files["pki/evil"] = []byte("x")
	if err := b.Validate(); !errors.Is(err, certs.ErrUnknownFile) {
		t.Fatalf("err = %v, want ErrUnknownFile", err)
	}
}
