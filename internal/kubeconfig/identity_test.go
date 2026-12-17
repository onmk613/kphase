package kubeconfig

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"k8s.io/client-go/tools/clientcmd"

	"github.com/onmk613/kphase/internal/pki"
)

// TestGroupOEncoding 覆盖「分组写进客户端证书 O」的路径：
// kubeconfig 不携带分组成员，分组必须由证书 Subject 的 O 表达。
func TestGroupOEncoding(t *testing.T) {
	cfg := Config{
		User:           "kubernetes-admin",
		Server:         "https://127.0.0.1:6443",
		ClientCertPath: "/c.crt",
		ClientKeyPath:  "/c.key",
	}
	built := Build(cfg)
	if len(built.AuthInfos) != 1 {
		t.Fatalf("users = %+v", built.AuthInfos)
	}
	for name, user := range built.AuthInfos {
		if len(user.ImpersonateGroups) != 0 || user.Impersonate != "" {
			t.Fatalf("用户 %q 不应使用模拟身份: %+v", name, user)
		}
	}
	data, err := clientcmd.Write(built)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "act-as") {
		t.Fatalf("kubeconfig 不应包含 act-as:\n%s", data)
	}

	ca, err := pki.NewCA("kubernetes-ca", pki.ECDSAP256, 10*365*24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	cn, orgs := cfg.UserName(), []string{GroupClusterAdminsForTest}
	issued, err := ca.Issue(pki.CertConfig{CommonName: cn, Organizations: orgs, Usages: pki.UsageClient})
	if err != nil {
		t.Fatal(err)
	}
	cert := issued.Cert
	if cert.Subject.CommonName != "kubernetes-admin" {
		t.Fatalf("CN = %q", cert.Subject.CommonName)
	}
	if len(cert.Subject.Organization) != 1 || cert.Subject.Organization[0] != GroupClusterAdminsForTest {
		t.Fatalf("O = %v, 期望 [%s]", cert.Subject.Organization, GroupClusterAdminsForTest)
	}
}

// TestClientIdentityUsesCertificateCN 固定 P2-14：kubeconfig 的 AuthInfo
// 条目名可以随便写，真实身份必须以客户端证书的 CN 为准。
func TestClientIdentityUsesCertificateCN(t *testing.T) {
	dir := t.TempDir()
	ca, err := pki.NewCA("kubernetes-ca", pki.ECDSAP256, 24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	issued, err := ca.Issue(pki.CertConfig{CommonName: "actual-user", Usages: pki.UsageClient})
	if err != nil {
		t.Fatal(err)
	}
	certPath := filepath.Join(dir, "client.crt")
	keyPath := filepath.Join(dir, "client.key")
	if err := pki.WriteCertAndKey(certPath, keyPath, issued.Cert, issued.Key); err != nil {
		t.Fatal(err)
	}
	cfg := Build(Config{
		User: "pretend-user", Server: "https://127.0.0.1:6443",
		ClientCertPath: certPath, ClientKeyPath: keyPath,
	})
	got, err := ClientIdentity(&cfg, filepath.Join(dir, "config"))
	if err != nil {
		t.Fatal(err)
	}
	if got != "actual-user" {
		t.Fatalf("ClientIdentity = %q, 必须读取证书 CN 而不是 entry 名", got)
	}
	tokenCfg := Build(Config{User: "token-user", Server: "https://127.0.0.1:6443", Token: "x"})
	if got, err := ClientIdentity(&tokenCfg, filepath.Join(dir, "config")); err != nil || got != "token-user" {
		t.Fatalf("token 凭据应回退到条目名: %q, %v", got, err)
	}
}
