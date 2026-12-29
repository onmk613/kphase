package certs

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/onmk613/kphase/internal/constants"
	"github.com/onmk613/kphase/internal/phase"
)

func TestAppliesOnlyOnCAPossessingNodes(t *testing.T) {
	cluster, host := testCluster()
	c := testContext(t, cluster, host)
	if !(&Phase{}).Applies(c) {
		t.Fatal("master must run the certs phase")
	}
	worker, _ := cluster.Cluster.Hosts.FindHost("w1")
	c.Host = worker
	if (&Phase{}).Applies(c) {
		t.Fatal("worker must not run the certs phase (its CA comes from the join exchange)")
	}
}

func TestRunCreatesFullPKI(t *testing.T) {
	cluster, host := testCluster()
	c := testContext(t, cluster, host)
	ctx := context.Background()

	done, err := (&Phase{}).Check(ctx, c)
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if done {
		t.Fatal("fresh node must not report the phase as done")
	}
	if err := (&Phase{}).Run(ctx, c); err != nil {
		t.Fatalf("Run: %v", err)
	}
	done, err = (&Phase{}).Check(ctx, c)
	if err != nil || !done {
		t.Fatalf("Check after Run: done=%v err=%v", done, err)
	}

	// 每个 CA 的证书与私钥都在，且权限正确。
	for _, ca := range caPairs(c) {
		certPath, keyPath := ca.Paths(c.Paths)
		assertFile(t, certPath, 0o644)
		assertFile(t, keyPath, 0o600)
	}
	assertFile(t, c.Paths.ServiceAccountPub(), 0o644)
	assertFile(t, c.Paths.ServiceAccountKey(), 0o600)
	assertFile(t, c.Paths.CertPath(constants.APIServerCertName), 0o644)
	assertFile(t, c.Paths.CertPath(constants.APIServerKeyName), 0o600)
	assertFile(t, c.Paths.CertPath(constants.APIServerKubeletClientCertName), 0o644)
	assertFile(t, c.Paths.CertPath(constants.FrontProxyClientCertName), 0o644)
	assertFile(t, c.Paths.EtcdCertPath("server.crt"), 0o644)
	assertFile(t, c.Paths.EtcdCertPath("peer.crt"), 0o644)
	assertFile(t, c.Paths.CertPath(constants.APIServerEtcdClientCertName), 0o644)
	assertFile(t, c.Paths.EtcdCertPath(constants.EtcdKphaseClientCertName), 0o644)

	// apiserver 证书的 SAN 只覆盖本节点、Service 地址、外部端点与 certSANs。
	// 其它 master 的名字/地址不得出现：证书只断言持有者实际能服务的端点。
	cert := parseCert(t, c.Paths.CertPath(constants.APIServerCertName))
	if cert.Subject.CommonName != constants.APIServerCertCN {
		t.Fatalf("apiserver CN = %s", cert.Subject.CommonName)
	}
	wantDNS := []string{
		"kubernetes.default.svc." + cluster.Cluster.Network.DNSDomain,
		"m1", "api.internal.example.com", "k8s.example.com",
	}
	for _, dns := range wantDNS {
		if !contains(cert.DNSNames, dns) {
			t.Errorf("apiserver SAN 缺少 DNS %q（现有 %v）", dns, cert.DNSNames)
		}
	}
	for _, dns := range []string{"m2", "w1"} {
		if contains(cert.DNSNames, dns) {
			t.Errorf("apiserver SAN 不应包含其它节点的 DNS %q（现有 %v）", dns, cert.DNSNames)
		}
	}
	wantIPs := []string{"10.0.0.1", "10.96.0.1", "127.0.0.1"}
	for _, ip := range wantIPs {
		if !containsIP(cert.IPAddresses, ip) {
			t.Errorf("apiserver SAN 缺少 IP %s（现有 %v）", ip, cert.IPAddresses)
		}
	}
	for _, ip := range []string{"10.0.0.2", "10.0.0.11"} {
		if containsIP(cert.IPAddresses, ip) {
			t.Errorf("apiserver SAN 不应包含其它节点的 IP %s（现有 %v）", ip, cert.IPAddresses)
		}
	}

	// apiserver-kubelet-client 绑定 system:kubelet-api-admin。
	kubeletClient := parseCert(t, c.Paths.CertPath(constants.APIServerKubeletClientCertName))
	if got := kubeletClient.Subject.Organization; len(got) != 1 || got[0] != "system:kubelet-api-admin" {
		t.Fatalf("apiserver-kubelet-client O = %v", got)
	}
	if kubeletClient.Subject.CommonName != constants.UserAPIServerKubeletClient {
		t.Fatalf("apiserver-kubelet-client CN = %s", kubeletClient.Subject.CommonName)
	}

	// 叶子证书必须由对应的 CA 签发（而不是自签）。
	ca := parseCert(t, c.Paths.CertPath(constants.CACertName))
	if err := cert.CheckSignatureFrom(ca); err != nil {
		t.Fatalf("apiserver 证书不是由 kubernetes-ca 签发的: %v", err)
	}
	frontProxyCA := parseCert(t, c.Paths.CertPath(constants.FrontProxyCACertName))
	frontProxyClient := parseCert(t, c.Paths.CertPath(constants.FrontProxyClientCertName))
	if err := frontProxyClient.CheckSignatureFrom(frontProxyCA); err != nil {
		t.Fatalf("front-proxy-client 不是由 front-proxy-ca 签发的: %v", err)
	}
	etcdCA := parseCert(t, c.Paths.EtcdCertPath(constants.CACertName))
	etcdServer := parseCert(t, c.Paths.EtcdCertPath("server.crt"))
	if err := etcdServer.CheckSignatureFrom(etcdCA); err != nil {
		t.Fatalf("etcd server 证书不是由 etcd-ca 签发的: %v", err)
	}
}

func TestRunIsIdempotentAndNeverReissuesTheCA(t *testing.T) {
	cluster, host := testCluster()
	c := testContext(t, cluster, host)
	ctx := context.Background()
	if err := (&Phase{}).Run(ctx, c); err != nil {
		t.Fatal(err)
	}
	caBefore, err := os.ReadFile(c.Paths.CertPath(constants.CACertName))
	if err != nil {
		t.Fatal(err)
	}
	leafBefore, err := os.ReadFile(c.Paths.CertPath(constants.APIServerCertName))
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(10 * time.Millisecond)
	if err := (&Phase{}).Run(ctx, c); err != nil {
		t.Fatalf("second Run: %v", err)
	}
	caAfter, _ := os.ReadFile(c.Paths.CertPath(constants.CACertName))
	if string(caBefore) != string(caAfter) {
		t.Fatal("重复执行 certs 不允许重签 CA")
	}
	leafAfter, _ := os.ReadFile(c.Paths.CertPath(constants.APIServerCertName))
	if string(leafBefore) != string(leafAfter) {
		t.Fatal("已存在且有效的叶子证书不应被重签")
	}
}

func TestDryRunWritesNothing(t *testing.T) {
	cluster, host := testCluster()
	c := testContext(t, cluster, host)
	c.DryRun = true
	p := &Phase{}
	reg := phase.NewRegistry()
	if err := reg.Register(p); err != nil {
		t.Fatal(err)
	}
	if _, err := phase.NewRunner(reg, nil).Run(context.Background(), c, phase.Options{}); err != nil {
		t.Fatalf("dry-run Run: %v", err)
	}
	if _, err := os.Stat(c.Paths.CertPath(constants.CACertName)); !os.IsNotExist(err) {
		t.Fatalf("dry-run 不能写文件: %v", err)
	}
}
