package certs

import (
	"bytes"
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	clusterconfig "github.com/onmk613/kphase/internal/config"
	"github.com/onmk613/kphase/internal/constants"
	"github.com/onmk613/kphase/internal/pki"
)

func TestRunImportsExternalCA(t *testing.T) {
	externalDir := t.TempDir()
	external, err := pki.NewCA("enterprise-ca", pki.ECDSAP256, 10*365*24*time.Hour)
	if err != nil {
		t.Fatalf("NewCA: %v", err)
	}
	externalCert := filepath.Join(externalDir, "ca.crt")
	externalKey := filepath.Join(externalDir, "ca.key")
	if err := external.WriteToDisk(externalCert, externalKey); err != nil {
		t.Fatalf("WriteToDisk: %v", err)
	}

	cluster, host := testCluster()
	cluster.ControlPlane.PKI.ExternalCA = clusterconfig.ExternalCASpec{CertFile: externalCert, KeyFile: externalKey}
	c := testContext(t, cluster, host)
	ctx := context.Background()
	done, err := (&Phase{}).Check(ctx, c)
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if done {
		t.Fatal("尚未导入 externalCA 时 Check 必须为 false")
	}
	if err := (&Phase{}).Run(ctx, c); err != nil {
		t.Fatalf("Run: %v", err)
	}
	got, err := pki.LoadCA(c.Paths.CertPath(constants.CACertName), c.Paths.CertPath(constants.CAKeyName))
	if err != nil {
		t.Fatalf("加载导入后的 CA: %v", err)
	}
	if !bytes.Equal(got.Cert.Raw, external.Cert.Raw) {
		t.Fatal("集群 CA 不是 externalCA 指定的企业 CA")
	}
	done, err = (&Phase{}).Check(ctx, c)
	if err != nil || !done {
		t.Fatalf("导入后 Check = %v/%v", done, err)
	}
}

// TestRunImportsExternalCAsForAllDomains 固定三个信任域都可以导入企业 CA：
// kubernetes-ca / front-proxy-ca / etcd-ca，各自签发的叶子必须来自对应 CA。
func TestRunImportsExternalCAsForAllDomains(t *testing.T) {
	mk := func(name string) (*pki.CA, string, string) {
		t.Helper()
		dir := t.TempDir()
		ca, err := pki.NewCA(name, pki.ECDSAP256, 10*365*24*time.Hour)
		if err != nil {
			t.Fatalf("NewCA(%s): %v", name, err)
		}
		certPath := filepath.Join(dir, "ca.crt")
		keyPath := filepath.Join(dir, "ca.key")
		if err := ca.WriteToDisk(certPath, keyPath); err != nil {
			t.Fatalf("WriteToDisk(%s): %v", name, err)
		}
		return ca, certPath, keyPath
	}
	kubeCA, kubeCert, kubeKey := mk("corp-kubernetes-ca")
	frontCA, frontCert, frontKey := mk("corp-front-proxy-ca")
	etcdCA, etcdCert, etcdKey := mk("corp-etcd-ca")

	cluster, host := testCluster()
	cluster.ControlPlane.PKI.ExternalCA = clusterconfig.ExternalCASpec{CertFile: kubeCert, KeyFile: kubeKey}
	cluster.ControlPlane.PKI.ExternalFrontProxyCA = clusterconfig.ExternalCASpec{CertFile: frontCert, KeyFile: frontKey}
	cluster.ControlPlane.PKI.ExternalEtcdCA = clusterconfig.ExternalCASpec{CertFile: etcdCert, KeyFile: etcdKey}
	c := testContext(t, cluster, host)
	ctx := context.Background()

	if done, err := (&Phase{}).Check(ctx, c); err != nil || done {
		t.Fatalf("导入前 Check = %v/%v，期望 false", done, err)
	}
	if err := (&Phase{}).Run(ctx, c); err != nil {
		t.Fatalf("Run: %v", err)
	}
	for _, tc := range []struct {
		name string
		path string
		want *pki.CA
	}{
		{"kubernetes-ca", c.Paths.CertPath(constants.CACertName), kubeCA},
		{"front-proxy-ca", c.Paths.CertPath(constants.FrontProxyCACertName), frontCA},
		{"etcd-ca", c.Paths.EtcdCertPath(constants.CACertName), etcdCA},
	} {
		got, err := pki.LoadCA(tc.path, strings.TrimSuffix(tc.path, ".crt")+".key")
		if err != nil {
			t.Fatalf("LoadCA(%s): %v", tc.name, err)
		}
		if !bytes.Equal(got.Cert.Raw, tc.want.Cert.Raw) {
			t.Fatalf("%s 未使用导入的企业 CA", tc.name)
		}
	}
	for _, tc := range []struct {
		name string
		path string
		ca   *pki.CA
	}{
		{"apiserver", c.Paths.CertPath(constants.APIServerCertName), kubeCA},
		{"front-proxy-client", c.Paths.CertPath(constants.FrontProxyClientCertName), frontCA},
		{"etcd-server", c.Paths.EtcdCertPath(constants.EtcdServerCertName), etcdCA},
	} {
		cert, err := pki.LoadCertificate(tc.path)
		if err != nil {
			t.Fatalf("LoadCertificate(%s): %v", tc.name, err)
		}
		if err := cert.CheckSignatureFrom(tc.ca.Cert); err != nil {
			t.Fatalf("%s 不是由 %s 签发: %v", tc.name, tc.ca.Cert.Subject.CommonName, err)
		}
	}
	if done, err := (&Phase{}).Check(ctx, c); err != nil || !done {
		t.Fatalf("导入后 Check = %v/%v，期望 true", done, err)
	}
}
