package certs

import (
	"context"
	"os"
	"slices"
	"testing"

	clusterconfig "github.com/onmk613/kphase/internal/config"
	"github.com/onmk613/kphase/internal/constants"
	"github.com/onmk613/kphase/internal/phase"
)

// TestAPIServerSANScopedToNode 固定"证书只断言本节点身份"：在 m2 上签发的
// apiserver 证书不得包含 m1 / w1 的名字与地址。
func TestAPIServerSANScopedToNode(t *testing.T) {
	cluster, _ := testCluster()
	m2, ok := cluster.Cluster.Hosts.FindHost("m2")
	if !ok {
		t.Fatal("fixture 缺少 m2")
	}
	c := testContext(t, cluster, m2)
	if err := (&Phase{}).Run(context.Background(), c); err != nil {
		t.Fatalf("Run: %v", err)
	}
	cert := parseCert(t, c.Paths.CertPath(constants.APIServerCertName))
	if !contains(cert.DNSNames, "m2") {
		t.Errorf("m2 的 apiserver SAN 缺少本机名字（现有 %v）", cert.DNSNames)
	}
	if !containsIP(cert.IPAddresses, "10.0.0.2") {
		t.Errorf("m2 的 apiserver SAN 缺少本机地址（现有 %v）", cert.IPAddresses)
	}
	for _, dns := range []string{"m1", "w1"} {
		if contains(cert.DNSNames, dns) {
			t.Errorf("m2 的 apiserver SAN 不应包含 %q（现有 %v）", dns, cert.DNSNames)
		}
	}
	for _, ip := range []string{"10.0.0.1", "10.0.0.11"} {
		if containsIP(cert.IPAddresses, ip) {
			t.Errorf("m2 的 apiserver SAN 不应包含 %s（现有 %v）", ip, cert.IPAddresses)
		}
	}
}

// TestAddingMasterKeepsExistingAPIServerCert 固定 SAN 收窄带来的运维性质：
// 集群新增一台 master 不会改变存量 master 的 desired SAN，因此 node repair
// 不会把它们的 apiserver 证书判成漂移（否则每次扩容都要全量重签 + 重启）。
func TestAddingMasterKeepsExistingAPIServerCert(t *testing.T) {
	cluster, host := testCluster()
	c := testContext(t, cluster, host)
	ctx := context.Background()
	if err := (&Phase{}).Run(ctx, c); err != nil {
		t.Fatalf("Run: %v", err)
	}
	cluster.Cluster.Hosts = append(cluster.Cluster.Hosts, clusterconfig.Host{
		Name: "m3", Address: "10.0.0.3", Roles: []clusterconfig.Role{clusterconfig.RoleMaster},
	})
	done, err := (&Phase{}).Check(ctx, c)
	if err != nil {
		t.Fatalf("Check after adding master: %v", err)
	}
	if !done {
		t.Fatal("新增 master 不应让存量 master 的证书判成漂移")
	}
}

// TestAPIServerSANIncludesExternalEndpoint 断言 controlPlane.endpoint 与
// kubeVip.address 自动进入 apiserver SAN。
func TestAPIServerSANIncludesExternalEndpoint(t *testing.T) {
	cluster, host := testCluster()
	cluster.ControlPlane.Endpoint = "https://api.example.com:6443"
	cluster.ControlPlane.KubeVIP = &clusterconfig.KubeVIPSpec{Enabled: true, Address: "10.0.0.200"}
	c := testContext(t, cluster, host)
	if err := (&Phase{}).Run(context.Background(), c); err != nil {
		t.Fatalf("Run: %v", err)
	}
	cert := parseCert(t, c.Paths.CertPath(constants.APIServerCertName))
	if !contains(cert.DNSNames, "api.example.com") {
		t.Fatalf("apiserver SAN 缺少 controlPlane.endpoint 的 DNS 名（现有 %v）", cert.DNSNames)
	}
	if !containsIP(cert.IPAddresses, "10.0.0.200") {
		t.Fatalf("apiserver SAN 缺少 kubeVip.address 的 IP（现有 %v）", cert.IPAddresses)
	}
}

func TestSANChangeReissuesAPIServerCertificate(t *testing.T) {
	cluster, host := testCluster()
	c := testContext(t, cluster, host)
	ctx := context.Background()
	if err := (&Phase{}).Run(ctx, c); err != nil {
		t.Fatalf("Run: %v", err)
	}
	before, err := os.ReadFile(c.Paths.CertPath(constants.APIServerCertName))
	if err != nil {
		t.Fatal(err)
	}
	// 新增一个 apiserver SAN：必须重签并重启组件。
	cluster.ControlPlane.CertSANs = append(cluster.ControlPlane.CertSANs, "api2.internal.example.com")
	done, err := (&Phase{}).Check(ctx, c)
	if err != nil {
		t.Fatalf("Check after SAN change: %v", err)
	}
	if done {
		t.Fatal("SAN 变化后 Check 必须为 false")
	}
	if err := (&Phase{}).Run(ctx, c); err != nil {
		t.Fatalf("Run after SAN change: %v", err)
	}
	after, err := os.ReadFile(c.Paths.CertPath(constants.APIServerCertName))
	if err != nil {
		t.Fatal(err)
	}
	if string(before) == string(after) {
		t.Fatal("SAN 变化后 apiserver 证书必须重签")
	}
	cert := parseCert(t, c.Paths.CertPath(constants.APIServerCertName))
	if !slices.Contains(cert.DNSNames, "api2.internal.example.com") {
		t.Fatalf("新证书缺少 SAN: %v", cert.DNSNames)
	}
}

// TestSANChangeRestartsAPIServer 固定 P0-4：
// certSANs 变化重签 apiserver 证书后，必须重启 apiserver 才会加载新证书；
// 仅写文件会让“重签”看起来成功、实际仍在用旧 SAN。
func TestSANChangeRestartsAPIServer(t *testing.T) {
	cluster, host := testCluster()
	c := testContext(t, cluster, host)
	restarter := &recordingRestarter{}
	p := newTestPhase(func(_ context.Context, _ *phase.Context, components map[string]bool) error {
		return restarter.Restart(context.Background(), sortedNames(components))
	})
	if err := p.Run(context.Background(), c); err != nil {
		t.Fatalf("initial Run: %v", err)
	}
	restarter.components = nil

	cluster.ControlPlane.CertSANs = append(cluster.ControlPlane.CertSANs, "api2.internal.example.com")
	done, err := p.Check(context.Background(), c)
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if done {
		t.Fatal("SAN 变化后 Check 必须为 false")
	}
	if err := p.Run(context.Background(), c); err != nil {
		t.Fatalf("Run after SAN change: %v", err)
	}
	if !slices.Contains(restarter.components, constants.ComponentAPIServer) {
		t.Fatalf("SAN 变化后必须重启 apiserver，实际重启 %v", restarter.components)
	}
}
