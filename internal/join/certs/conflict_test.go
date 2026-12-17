package certs_test

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/onmk613/kphase/internal/join/certs"
)

func TestCAKeyConflictRequiresForce(t *testing.T) {
	src := testPaths(t)
	writeRequired(t, src)
	bundle, err := certs.Build(src, stackedCluster(), "c")
	if err != nil {
		t.Fatal(err)
	}
	dst := testPaths(t)
	caKey, _ := certs.TargetPath(dst, "pki/ca.key")
	if err := os.MkdirAll(filepath.Dir(caKey), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(caKey, []byte("another-ca"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := bundle.WriteTo(dst, false, nil); !errors.Is(err, certs.ErrCAKeyConflict) {
		t.Fatalf("err = %v, want ErrCAKeyConflict", err)
	}
	if err := bundle.WriteTo(dst, true, nil); err != nil {
		t.Fatalf("--force 应允许覆盖: %v", err)
	}
}

// TestWriteToPreflightsEncryptionConflict：证书包按 key 排序写盘，encryption/
// ca.crt/sa.key 都排在 ca.key 之前；冲突必须在写任何文件之前发现。
func TestWriteToPreflightsEncryptionConflict(t *testing.T) {
	src := testPaths(t)
	writeRequired(t, src)
	bundle, err := certs.Build(src, stackedCluster(), "c")
	if err != nil {
		t.Fatal(err)
	}
	dst := testPaths(t)
	writeRequired(t, dst)
	enc, _ := certs.TargetPath(dst, certs.FileEncryptionConfig)
	if err := os.WriteFile(enc, []byte("another-encryption-key"), 0o600); err != nil {
		t.Fatal(err)
	}
	// 记录 ca.crt 的原始内容：冲突时不能被改写。
	caCertPath, _ := certs.TargetPath(dst, certs.FileCACert)
	before, err := os.ReadFile(caCertPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := bundle.WriteTo(dst, false, nil); !errors.Is(err, certs.ErrCAKeyConflict) {
		t.Fatalf("err = %v, want ErrCAKeyConflict", err)
	}
	after, err := os.ReadFile(caCertPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Fatal("冲突时不能改写 ca.crt（预检必须先于所有写操作）")
	}
	gotEnc, _ := os.ReadFile(enc)
	if string(gotEnc) != "another-encryption-key" {
		t.Fatal("冲突时不能改写 encryption/config.yaml")
	}
}
