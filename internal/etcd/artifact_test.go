package etcd

import (
	"os"
	"path/filepath"
	"testing"
)

func TestArtifactMatchesIgnoresBootstrapFlagsWhenInitialized(t *testing.T) {
	live := []byte("--name=m1\n--initial-cluster=m1=https://10.0.0.1:2380\n--initial-cluster-state=new\n--quota-backend-bytes=2147483648\n")
	same := []byte("--name=m1\n--initial-cluster=m1=https://10.0.0.1:2380,m2=https://10.0.0.2:2380\n--initial-cluster-state=existing\n--quota-backend-bytes=2147483648\n")
	if !ArtifactMatches(live, same, true) {
		t.Fatal("初始化后 initial-cluster* 变化不应判成漂移")
	}
	if ArtifactMatches(live, same, false) {
		t.Fatal("未初始化时 initial-cluster* 不同必须判成漂移")
	}
	changed := []byte("--name=m1\n--initial-cluster=m1=https://10.0.0.1:2380\n--initial-cluster-state=new\n--quota-backend-bytes=1073741824\n")
	if ArtifactMatches(live, changed, true) {
		t.Fatal("quota 变化必须判成漂移")
	}
}

func TestArtifactMatchesHandlesRenderedFlagTokens(t *testing.T) {
	live := []byte(`ExecStart=/usr/local/bin/etcd \
    --name=m1 \
    --initial-cluster=m1=https://10.0.0.1:2380,m2=https://10.0.0.2:2380 \
    --initial-cluster-state=existing \
    --data-dir=/var/lib/etcd
`)
	base := []byte(`ExecStart=/usr/local/bin/etcd \
    --name=m1 \
    --initial-cluster=m1=https://10.0.0.1:2380 \
    --initial-cluster-state=new \
    --data-dir=/var/lib/etcd
`)
	if !ArtifactMatches(live, base, true) {
		t.Fatal("初始化后 initial-cluster* 变化不应判成漂移")
	}
	changed := []byte(`ExecStart=/usr/local/bin/etcd \
    --name=m1 \
    --initial-cluster=m1=https://10.0.0.1:2380 \
    --initial-cluster-state=new \
    --quota-backend-bytes=2147483648 \
    --data-dir=/var/lib/etcd
`)
	if ArtifactMatches(live, changed, true) {
		t.Fatal("新增 quota flag 必须判成漂移")
	}
}

func TestDataInitialized(t *testing.T) {
	dir := t.TempDir()
	if DataInitialized(dir) {
		t.Fatal("空目录不应视为已初始化")
	}
	if err := os.MkdirAll(filepath.Join(dir, "member", "snap"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "member", "snap", "db"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !DataInitialized(dir) {
		t.Fatal("存在 member/snap/db 时应视为已初始化")
	}
}
