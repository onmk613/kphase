package certs_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/onmk613/kphase/internal/join/certs"
)

// TestWriteToForceReplacesCAKeyInvalidatesItsLeaves 固定 P0：--replace-pki 真的换掉
// 一个 CA 私钥时，必须删除该 CA 签发的本机叶子证书/私钥及其 kubeconfig，否则
// certs/kubeconfig phase 会把旧叶子误判为"有效且一致"而永不重签。
// 其他 CA 的叶子、SA 密钥与证书包自带的文件不受影响。
func TestWriteToForceReplacesCAKeyInvalidatesItsLeaves(t *testing.T) {
	src := testPaths(t)
	writeRequired(t, src)
	bundle, err := certs.Build(src, stackedCluster(), "c")
	if err != nil {
		t.Fatal(err)
	}
	dst := testPaths(t)
	writeRequired(t, dst) // 与证书包内容相同：不算替换
	// 旧 CA 签发的叶子与 kubeconfig（kubernetes-ca：apiserver + admin）。
	stale := []string{"pki/apiserver.crt", "pki/apiserver.key", "pki/admin.crt", "pki/admin.key"}
	writeStale := func(path string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("stale"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, key := range stale {
		path, err := certs.TargetPath(dst, key)
		if err != nil {
			t.Fatal(err)
		}
		writeStale(path)
	}
	adminConf := dst.KubeconfigPath("admin.conf")
	writeStale(adminConf)
	// front-proxy-ca 的叶子：另一个 CA，不能被误删。
	otherLeaf, _ := certs.TargetPath(dst, "pki/front-proxy-client.crt")
	if err := os.MkdirAll(filepath.Dir(otherLeaf), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(otherLeaf, []byte("front-proxy-client"), 0o600); err != nil {
		t.Fatal(err)
	}
	caKey, _ := certs.TargetPath(dst, "pki/ca.key")
	if err := os.WriteFile(caKey, []byte("old-ca-key"), 0o600); err != nil {
		t.Fatal(err)
	}

	var lines []string
	if err := bundle.WriteTo(dst, true, func(format string, args ...any) {
		line := fmt.Sprintf(format, args...)
		lines = append(lines, line)
	}); err != nil {
		t.Fatalf("WriteTo(--replace-pki): %v", err)
	}
	for _, key := range stale {
		path, _ := certs.TargetPath(dst, key)
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Errorf("%s 由旧 CA 签发，必须被删除（err=%v）", key, err)
		}
	}
	if _, err := os.Stat(adminConf); !os.IsNotExist(err) {
		t.Errorf("引用已删除证书的 admin.conf 必须被删除，否则 kubeconfig phase 会误报完成（err=%v）", err)
	}
	if data, err := os.ReadFile(otherLeaf); err != nil || string(data) != "front-proxy-client" {
		t.Errorf("其他 CA 签发的叶子不应被删除: %q %v", data, err)
	}
	got, _ := os.ReadFile(caKey)
	if string(got) != "ca-key" {
		t.Errorf("ca.key 应已替换为证书包内容，实际 %q", got)
	}
	joined := strings.Join(lines, "\n")
	if !strings.Contains(joined, "invalidated leaf certificates signed by the old CA") {
		t.Errorf("必须报告叶子证书已失效，实际输出：\n%s", joined)
	}
}

// TestWriteToSameCAKeyKeepsLeaves 固定：--replace-pki 但 CA 私钥内容没变时，
// 不得删除任何叶子证书。
func TestWriteToSameCAKeyKeepsLeaves(t *testing.T) {
	src := testPaths(t)
	writeRequired(t, src)
	bundle, err := certs.Build(src, stackedCluster(), "c")
	if err != nil {
		t.Fatal(err)
	}
	dst := testPaths(t)
	writeRequired(t, dst)
	leaf, _ := certs.TargetPath(dst, "pki/apiserver.crt")
	if err := os.WriteFile(leaf, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := bundle.WriteTo(dst, true, nil); err != nil {
		t.Fatalf("WriteTo: %v", err)
	}
	if data, err := os.ReadFile(leaf); err != nil || string(data) != "keep" {
		t.Fatalf("CA 私钥未变化时叶子证书必须保留: %q %v", data, err)
	}
}
