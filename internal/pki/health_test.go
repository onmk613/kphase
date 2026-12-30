package pki

import (
	"crypto/x509"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestFileExists(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "f")
	mustWriteFile(t, file, []byte("x"), 0o644)
	tests := []struct {
		name string
		path string
		want bool
	}{
		{name: "普通文件", path: file, want: true},
		{name: "目录", path: dir, want: false},
		{name: "不存在", path: filepath.Join(dir, "missing"), want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := FileExists(tt.path); got != tt.want {
				t.Fatalf("FileExists() = %v, 期望 %v", got, tt.want)
			}
		})
	}
}

func mustRead(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// TestCertificateMatchesConfigChecksIssuer 固定 P0：CA 被替换后，旧 CA 签发的
// 叶子证书即使 SAN/CN/O/EKU 全部一致，也必须判定为"不一致"，让调用方重签。
func TestCertificateMatchesConfigChecksIssuer(t *testing.T) {
	ca, err := NewCA("kubernetes-ca", ECDSAP256, 0)
	if err != nil {
		t.Fatal(err)
	}
	other, err := NewCA("other-ca", ECDSAP256, 0)
	if err != nil {
		t.Fatal(err)
	}
	cfg := CertConfig{CommonName: "kube-apiserver", DNSNames: []string{"kubernetes"}, Usages: UsageServer}
	issued, err := ca.Issue(cfg)
	if err != nil {
		t.Fatal(err)
	}
	cert, key := issued.Cert, issued.Key
	dir := t.TempDir()
	certPath, keyPath := filepath.Join(dir, "apiserver.crt"), filepath.Join(dir, "apiserver.key")
	if err := WriteCertAndKey(certPath, keyPath, cert, key); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name   string
		issuer *x509.Certificate
		want   bool
	}{
		{"签发者匹配", ca.Cert, true},
		{"不校验签发者", nil, true},
		{"CA 已被替换", other.Cert, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := CertificateMatchesConfig(certPath, cfg, tc.issuer)
			if err != nil {
				t.Fatalf("CertificateMatchesConfig: %v", err)
			}
			if got != tc.want {
				t.Fatalf("CertificateMatchesConfig = %v, want %v", got, tc.want)
			}
		})
	}
	// 文件损坏仍上抛错误而不是当作"不匹配"。
	mustWriteFile(t, certPath, []byte("not a pem"), 0o644)
	if _, err := CertificateMatchesConfig(certPath, cfg, ca.Cert); err == nil {
		t.Fatal("证书不可解析时必须返回错误")
	}
}

// TestExpiresWithin 固定续期窗口的唯一实现：certrenew 与本包共用它。
func TestExpiresWithin(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	if !ExpiresWithin(nil, time.Hour, now) {
		t.Fatal("nil 证书必须视为需要续期")
	}
	expiring := &x509.Certificate{NotAfter: now.Add(30 * time.Minute)}
	if !ExpiresWithin(expiring, time.Hour, now) {
		t.Fatal("30 分钟后到期、窗口 1h：应判定为到期窗口之内")
	}
	valid := &x509.Certificate{NotAfter: now.Add(90 * time.Minute)}
	if ExpiresWithin(valid, time.Hour, now) {
		t.Fatal("90 分钟后到期、窗口 1h：不应判定为到期窗口之内")
	}
	expired := &x509.Certificate{NotAfter: now.Add(-time.Minute)}
	if !ExpiresWithin(expired, time.Hour, now) {
		t.Fatal("已过期证书必须判定为到期窗口之内")
	}
}
