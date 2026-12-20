package certs

import (
	"context"
	"os"
	"strings"
	"testing"

	clusterconfig "github.com/onmk613/kphase/internal/config"
	"github.com/onmk613/kphase/internal/constants"
	"github.com/onmk613/kphase/internal/pki"
)

// TestInstalledNodeRefusesToCreateMissingCA 固定 CA 缺失时的 fail-closed：
// 没有 --force-init 的同步/修复不能凭空生成第二套信任根。
func TestInstalledNodeRefusesToCreateMissingCA(t *testing.T) {
	cluster, host := testCluster()
	c := testContext(t, cluster, host)
	c.IsInitNode = false
	c.Node = &clusterconfig.NodeConfig{NodeName: "m1", ClusterID: "cid-1"}
	err := (&Phase{}).Run(context.Background(), c)
	if err == nil || !strings.Contains(err.Error(), "do not generate a new CA automatically") {
		t.Fatalf("CA 缺失时应拒绝重建，实际 %v", err)
	}
	if pki.FileExists(c.Paths.CertPath(constants.CACertName)) {
		t.Fatal("拒绝后不应写出新 CA")
	}
}

// TestInstalledNodeRefusesToRegenerateMismatchedSA 固定 SA 密钥 fail-closed：
// 只缺一个文件时不能自动重建，否则本机与其他 master 的 SA 公钥会分叉。
func TestInstalledNodeRefusesToRegenerateMismatchedSA(t *testing.T) {
	cluster, host := testCluster()
	c := testContext(t, cluster, host)
	// 先以 init 身份生成完整 PKI，再模拟 sa.pub 丢失。
	if err := (&Phase{}).Run(context.Background(), c); err != nil {
		t.Fatalf("initial Run: %v", err)
	}
	if err := os.Remove(c.Paths.ServiceAccountPub()); err != nil {
		t.Fatal(err)
	}
	c.IsInitNode = false
	c.Node = &clusterconfig.NodeConfig{NodeName: "m1", ClusterID: "cid-1"}
	err := (&Phase{}).Run(context.Background(), c)
	if err == nil || !strings.Contains(err.Error(), "refusing to recreate") {
		t.Fatalf("SA 缺失时应拒绝重建，实际 %v", err)
	}
	if pki.FileExists(c.Paths.ServiceAccountPub()) {
		t.Fatal("拒绝后不应写出新的 SA 公钥")
	}
}
