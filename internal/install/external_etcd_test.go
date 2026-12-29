package install

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	clusterconfig "github.com/onmk613/kphase/internal/config"
)

// TestInitExternalEtcdIgnoresLocalEtcdData：external etcd 下本机不运行本地
// etcd，残留的 local.dataDir（默认 /var/lib/etcd 或其他路径）不应触发
// “本机有 etcd 数据，必须 --force-init”。这是有效配置语义的一部分。
func TestInitExternalEtcdIgnoresLocalEtcdData(t *testing.T) {
	opts := initOptions(t, "m1")
	opts.Cluster.ControlPlane.Etcd.External = clusterconfig.ExternalEtcdSpec{
		Endpoints: []string{"https://10.0.0.31:2379"},
		CAFile:    "/etc/etcd/ca.crt",
		CertFile:  "/etc/etcd/client.crt",
		KeyFile:   "/etc/etcd/client.key",
	}
	data := opts.Paths.EtcdData()
	if err := os.MkdirAll(data, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(data, "member"), []byte("stale"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Decide(context.Background(), opts); err != nil {
		t.Fatalf("external etcd init 不应被本机 etcd 残留阻止: %v", err)
	}
}
