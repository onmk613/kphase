package kubeconfig

import (
	"context"
	"os"
	"testing"

	clusterconfig "github.com/onmk613/kphase/internal/config"
	"github.com/onmk613/kphase/internal/constants"
	"github.com/onmk613/kphase/internal/phase"
	"github.com/onmk613/kphase/internal/util/output"
)

func TestKubeVIPKubeconfigOnlyWhenProviderEnabled(t *testing.T) {
	cluster := testCluster()
	cluster.ControlPlane.Endpoint = "https://10.0.0.100:6443"
	cluster.ControlPlane.KubeVIP = &clusterconfig.KubeVIPSpec{Enabled: true, Address: "10.0.0.100"}
	clusterconfig.SetDefaults(cluster)
	c := testContext(t, cluster, "m1")
	prepareCA(t, c)
	if err := (&Phase{}).Run(context.Background(), c); err != nil {
		t.Fatalf("Run: %v", err)
	}
	path := c.Paths.KubeconfigPath(constants.KubeVIPKubeconfigName)
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("kube-vip.conf 未生成: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("kube-vip.conf 权限 = %04o", info.Mode().Perm())
	}
	cfg, err := loadKubeconfig(t, path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.user != constants.UserKubeVIP || cfg.server != "https://127.0.0.1:6443" {
		t.Fatalf("kube-vip.conf = %+v", cfg)
	}
	assertSubject(t, c.Paths.CertPath(constants.KubeVIPClientCertName), constants.UserKubeVIP, []string{constants.GroupKubeVIP})
	if done, err := (&Phase{}).Check(context.Background(), c); err != nil || !done {
		t.Fatalf("Check after Run = (%v, %v)", done, err)
	}

	// 关闭 provider 后不再生成/要求 kube-vip.conf；旧文件由 control-plane-vip 清理。
	offCluster := testCluster()
	offHost, _ := offCluster.Cluster.Hosts.FindHost("m1")
	off := &phase.Context{
		Cluster: offCluster,
		Host:    offHost,
		Paths:   constants.Paths{Root: t.TempDir()},
		Report:  output.Discard(),
	}
	prepareCA(t, off)
	if err := (&Phase{}).Run(context.Background(), off); err != nil {
		t.Fatalf("Run(no kube-vip): %v", err)
	}
	if _, err := os.Stat(off.Paths.KubeconfigPath(constants.KubeVIPKubeconfigName)); !os.IsNotExist(err) {
		t.Fatalf("未启用 kube-vip 时不应生成 kube-vip.conf: %v", err)
	}
}
