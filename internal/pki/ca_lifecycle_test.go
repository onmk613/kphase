package pki

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// CA 进入叶子证书的 30 天续期窗口时，CAExists 必须仍为 true；
// 只有 CertificateExists（叶子语义）会返回 false。否则 certs phase 会重建 CA。
func TestCAExistsIgnoresLeafRenewalWindow(t *testing.T) {
	dir := t.TempDir()
	certPath := filepath.Join(dir, "ca.crt")
	keyPath := filepath.Join(dir, "ca.key")
	ca, err := NewCA("kubernetes-ca", RSA2048, 48*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if err := ca.WriteToDisk(certPath, keyPath); err != nil {
		t.Fatal(err)
	}
	if CertificateExists(certPath, keyPath) {
		t.Fatal("CertificateExists 对 48h 到期的 CA 应返回 false（叶子续期窗口）")
	}
	if !caExists(certPath, keyPath) {
		t.Fatal("CAExists 对仍可用的 CA 应返回 true，不能套用叶子续期窗口")
	}
	loaded, present, err := LoadCAIfExists(certPath, keyPath)
	if err != nil || !present || loaded == nil {
		t.Fatalf("LoadCAIfExists = (%v, %v, %v), want loaded CA", loaded, present, err)
	}
}

func TestLoadCAIfExistsIncompleteAndMissing(t *testing.T) {
	dir := t.TempDir()
	certPath := filepath.Join(dir, "ca.crt")
	keyPath := filepath.Join(dir, "ca.key")

	if ca, present, err := LoadCAIfExists(certPath, keyPath); ca != nil || present || err != nil {
		t.Fatalf("两个文件都不存在时应返回 (nil,false,nil)，实际 (%v,%v,%v)", ca, present, err)
	}

	ca, err := NewCA("kubernetes-ca", RSA2048, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if err := ca.WriteToDisk(certPath, keyPath); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(keyPath); err != nil {
		t.Fatal(err)
	}
	if _, present, err := LoadCAIfExists(certPath, keyPath); !present || err == nil {
		t.Fatalf("只有证书、没有私钥时必须 present=true 且报错，实际 present=%v err=%v", present, err)
	}
	if caExists(certPath, keyPath) {
		t.Fatal("不完整的 CA 材料不能报告为可用")
	}
}

// 叶子证书的有效期不得超过 CA：否则 CA 到期后叶子证书仍然"看起来有效"，
// 组件会在 CA 过期后突然全部拒绝。超过时不再报错，而是钳制到 CA 到期时间并
// 以 Warnings 告知——报错只会在 CA 临近到期时让 certs phase / cert renew 整体失败。
func TestIssueClampsLeafToCAExpiry(t *testing.T) {
	ca, err := NewCA("kubernetes-ca", RSA2048, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	issued, err := ca.Issue(CertConfig{
		CommonName: "kube-apiserver",
		Validity:   2 * time.Hour,
	})
	if err != nil {
		t.Fatalf("有效期 2h 超过 CA 的 1h，Issue 应钳制而不是报错: %v", err)
	}
	if !issued.Cert.NotAfter.Equal(ca.Cert.NotAfter) {
		t.Fatalf("NotAfter = %s，期望钳制到 CA 到期时间 %s", issued.Cert.NotAfter, ca.Cert.NotAfter)
	}
	if len(issued.Warnings) != 1 || !strings.Contains(issued.Warnings[0], "kube-apiserver") || !strings.Contains(issued.Warnings[0], "clamped") {
		t.Fatalf("钳制必须附带一条说明证书与原因的告警，实际 %v", issued.Warnings)
	}
	issued, err = ca.Issue(CertConfig{
		CommonName: "kube-apiserver",
		Validity:   30 * time.Minute,
	})
	if err != nil {
		t.Fatalf("30m 在 CA 有效期内，应成功: %v", err)
	}
	if len(issued.Warnings) != 0 {
		t.Fatalf("未钳制时不应有告警: %v", issued.Warnings)
	}
}

// CA 自身已过期时签发必须硬错误：钳制只会得到一张出生即过期的证书。
func TestIssueRejectsExpiredCA(t *testing.T) {
	now := time.Now()
	expiredCert, _, key := generatedKeyPair(t, t.TempDir(), "expired-ca", now.Add(-48*time.Hour), now.Add(-time.Hour), true)
	certs, err := ParseCertsPEM(mustRead(t, expiredCert))
	if err != nil {
		t.Fatal(err)
	}
	ca := &CA{Cert: certs[0], Key: key}
	if _, err := ca.Issue(CertConfig{CommonName: "kube-apiserver", Validity: time.Hour}); !errors.Is(err, errCertExpired) {
		t.Fatalf("已过期 CA 签发应返回 errCertExpired，实际 %v", err)
	}
}

func TestLoadCertificate(t *testing.T) {
	dir := t.TempDir()
	certPath := filepath.Join(dir, "ca.crt")
	keyPath := filepath.Join(dir, "ca.key")
	ca, err := NewCA("kubernetes-ca", ECDSAP256, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if err := ca.WriteToDisk(certPath, keyPath); err != nil {
		t.Fatal(err)
	}
	got, err := LoadCertificate(certPath)
	if err != nil {
		t.Fatal(err)
	}
	if !got.IsCA || got.Subject.CommonName != "kubernetes-ca" {
		t.Fatalf("LoadCertificate 返回了错误的证书: %+v", got.Subject)
	}
}

// caExists 是测试内的"CA 仍可用"判定（两个文件都在、可加载）。
func caExists(certPath, keyPath string) bool {
	ca, present, err := LoadCAIfExists(certPath, keyPath)
	return present && err == nil && ca != nil
}
